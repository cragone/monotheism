package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/cragone/lorena-teaches-brazilian/gear-box/server/internal/sse"
	"github.com/cragone/lorena-teaches-brazilian/gear-box/server/internal/vecna"
)

type mockTranscriber struct {
	text string
	err  error
	got  [][]byte
}

func (m *mockTranscriber) Transcribe(_ context.Context, pcm []byte) (string, error) {
	m.got = append(m.got, pcm)
	return m.text, m.err
}

// mockBroadcaster is safe for concurrent use: Hear's transcribeAndBroadcast
// runs in its own goroutine (see hear.go), so tests that exercise it
// through Hear (rather than calling it directly) read these fields from a
// different goroutine than the one writing them.
type mockBroadcaster struct {
	mu     sync.Mutex
	events []sse.HeardEvent
}

func (m *mockBroadcaster) Broadcast(event sse.HeardEvent) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, event)
}

func (m *mockBroadcaster) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.events)
}

type mockAsker struct {
	answer string
	err    error
	got    []string
}

func (m *mockAsker) Ask(_ context.Context, question string) (string, error) {
	m.got = append(m.got, question)
	return m.answer, m.err
}

type mockDeviceController struct {
	devices  []vecna.Device
	listErr  error
	powerErr error
	powered  []struct {
		id uint
		on bool
	}
}

func (m *mockDeviceController) ListDevices(_ context.Context) ([]vecna.Device, error) {
	return m.devices, m.listErr
}

func (m *mockDeviceController) SetPower(_ context.Context, id uint, on bool) (vecna.Device, error) {
	m.powered = append(m.powered, struct {
		id uint
		on bool
	}{id, on})
	if m.powerErr != nil {
		return vecna.Device{}, m.powerErr
	}
	for _, d := range m.devices {
		if d.ID == id {
			if on {
				d.LastPowerState = "ON"
			} else {
				d.LastPowerState = "OFF"
			}
			return d, nil
		}
	}
	return vecna.Device{}, nil
}

type hearFixture struct {
	engine      *gin.Engine
	pusher      *mockPusher
	synth       *mockSynthesizer
	transcriber *mockTranscriber
	broadcaster *mockBroadcaster
	asker       *mockAsker
	devices     *mockDeviceController
	h           *HearHandlers
}

// setupHear's devices is nil by default (a literal untyped nil, so
// HearHandlers.devices == nil holds -- see tryDeviceCommand's early-out):
// most tests have nothing to do with vecna. Tests that do call
// setupHearWithDevices instead.
func setupHear(t *testing.T, token string) hearFixture {
	t.Helper()
	return setupHearWithDevices(t, token, nil)
}

func setupHearWithDevices(t *testing.T, token string, devices *mockDeviceController) hearFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)

	pusher := &mockPusher{}
	synth := &mockSynthesizer{pcm: []byte{0x01, 0x02}}
	transcriber := &mockTranscriber{text: "hello"}
	broadcaster := &mockBroadcaster{}
	asker := &mockAsker{answer: "four"}
	var dc DeviceController
	if devices != nil {
		dc = devices
	}
	h := NewHearHandlers(pusher, synth, transcriber, broadcaster, asker, dc, token, "ursus")

	engine := gin.New()
	engine.POST("/hear", h.Hear)
	engine.GET("/api/big-bear/last", h.LastBigBear)

	return hearFixture{engine: engine, pusher: pusher, synth: synth, transcriber: transcriber, broadcaster: broadcaster, asker: asker, devices: devices, h: h}
}

func doRawRequest(engine *gin.Engine, body []byte, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/hear", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/octet-stream")
	if token != "" {
		req.Header.Set("X-Token", token)
	}
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	return rec
}

// Hear itself never pushes the raw upload to sound_machine -- see hear.go's
// doc: the speaker only ever plays a wake-word answer (or its failure
// apology), decided after transcription, never the mic's own audio. This
// just checks the immediate synchronous behavior of Hear (which doesn't
// wait on transcription); TestTranscribeAndBroadcastSendsEvent and friends
// cover what happens once transcription completes.
func TestHearAcceptsUploadWithoutTouchingESP32(t *testing.T) {
	fx := setupHear(t, "")

	rec := doRawRequest(fx.engine, []byte{0x01, 0x02, 0x03}, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if len(fx.pusher.pushed) != 0 {
		t.Fatalf("expected Hear itself to never push to ESP32, got %+v", fx.pusher.pushed)
	}
}

func TestHearRejectsEmptyBody(t *testing.T) {
	fx := setupHear(t, "")

	rec := doRawRequest(fx.engine, []byte{}, "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty body, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHearRejectsOversizedBody(t *testing.T) {
	fx := setupHear(t, "")

	rec := doRawRequest(fx.engine, make([]byte, MaxHearBytes+1), "")
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized body, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHearRequiresTokenWhenConfigured(t *testing.T) {
	fx := setupHear(t, "secret")

	rec := doRawRequest(fx.engine, []byte{0x01}, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with no token, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = doRawRequest(fx.engine, []byte{0x01}, "wrong")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong token, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = doRawRequest(fx.engine, []byte{0x01}, "secret")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with correct token, got %d: %s", rec.Code, rec.Body.String())
	}
}

// Transcription (and the transcript broadcast) must not depend on
// sound_machine being reachable at all -- there's no longer a synchronous
// push to it in Hear to even fail (see hear.go), and a wake-word answer's
// own Speak failure is handled, and logged, inside askAndSpeak, not here.
func TestHearStillTranscribesWhenESP32Unreachable(t *testing.T) {
	fx := setupHear(t, "")
	fx.pusher.err = context.DeadlineExceeded

	rec := doRawRequest(fx.engine, []byte{0x01, 0x02}, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 regardless of ESP32 reachability, got %d: %s", rec.Code, rec.Body.String())
	}

	if !waitFor(func() bool { return fx.broadcaster.count() == 1 }) {
		t.Fatalf("expected a broadcast event despite ESP32 being unreachable, got %d", fx.broadcaster.count())
	}
}

func waitFor(condition func() bool) bool {
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return true
		}
		time.Sleep(time.Millisecond)
	}
	return condition()
}

// The following tests call transcribeAndBroadcast directly rather than
// going through Hear's `go` statement, since that method exists
// specifically so tests can exercise it synchronously (see hear.go).

func TestTranscribeAndBroadcastSendsEvent(t *testing.T) {
	fx := setupHear(t, "")
	fx.transcriber.text = "turn on the lights"

	pcm := make([]byte, 100)
	fx.h.transcribeAndBroadcast(pcm)

	if len(fx.transcriber.got) != 1 || !bytes.Equal(fx.transcriber.got[0], pcm) {
		t.Fatalf("expected Transcribe to be called with the heard pcm, got %+v", fx.transcriber.got)
	}
	if len(fx.broadcaster.events) != 1 {
		t.Fatalf("expected one broadcast event, got %d", len(fx.broadcaster.events))
	}
	if fx.broadcaster.events[0].Transcript != "turn on the lights" {
		t.Fatalf("expected transcript %q, got %q", "turn on the lights", fx.broadcaster.events[0].Transcript)
	}
	if fx.broadcaster.events[0].Kind != "heard" {
		t.Fatalf("expected kind %q, got %q", "heard", fx.broadcaster.events[0].Kind)
	}
	if len(fx.broadcaster.events[0].Waveform) == 0 {
		t.Fatal("expected a non-empty waveform envelope")
	}
	if len(fx.asker.got) != 0 {
		t.Fatalf("expected no ursus call without the wake word, got %+v", fx.asker.got)
	}
}

func TestTranscribeAndBroadcastSkipsBroadcastOnFailure(t *testing.T) {
	fx := setupHear(t, "")
	fx.transcriber.err = context.DeadlineExceeded

	fx.h.transcribeAndBroadcast(make([]byte, 100))

	if len(fx.broadcaster.events) != 0 {
		t.Fatalf("expected no broadcast when transcription fails, got %d", len(fx.broadcaster.events))
	}
}

func TestExtractWakeWordQuestion(t *testing.T) {
	cases := []struct {
		transcript string
		wakeWords  []string
		want       string
		ok         bool
	}{
		{"ursus what time is it", []string{"ursus"}, "what time is it", true},
		{"Ursus, what time is it?", []string{"ursus"}, "what time is it?", true},
		{"hey URSUS: turn off the lights", []string{"ursus"}, "turn off the lights", true},
		{"turn on the lights", []string{"ursus"}, "", false},
		{"ursus", []string{"ursus"}, "", false},
		{"ursus   ", []string{"ursus"}, "", false},
		{"ursus tell me a joke", nil, "", false},
		// whisper.cpp reliably mis-transcribes "ursus" as "versus" -- both
		// are accepted (see config.Config.WakeWord's doc).
		{"versus what time is it", []string{"ursus", "versus"}, "what time is it", true},
		// Whichever configured phrase appears first in the transcript wins.
		{"ursus versus what time is it", []string{"versus", "ursus"}, "versus what time is it", true},
	}
	for _, c := range cases {
		got, ok := extractWakeWordQuestion(c.transcript, c.wakeWords)
		if ok != c.ok || got != c.want {
			t.Errorf("extractWakeWordQuestion(%q, %q) = %q, %v; want %q, %v",
				c.transcript, c.wakeWords, got, ok, c.want, c.ok)
		}
	}
}

// A wake-word utterance still broadcasts the plain "heard" event like any
// other transcribed utterance -- the ursus round trip (asked/answered) is
// additional, not a replacement -- but only its answer ever reaches the
// speaker (see the pusher assertion below): the heard event itself never
// triggers a Speak call.
func TestTranscribeAndBroadcastAsksUrsusOnWakeWord(t *testing.T) {
	fx := setupHear(t, "")
	fx.transcriber.text = "ursus what is two plus two"
	fx.asker.answer = "four"

	fx.h.transcribeAndBroadcast(make([]byte, 100))

	if !waitFor(func() bool { return fx.broadcaster.count() == 3 }) {
		t.Fatalf("expected 3 broadcast events (heard, asked, answered), got %d", fx.broadcaster.count())
	}
	if len(fx.asker.got) != 1 || fx.asker.got[0] != "what is two plus two" {
		t.Fatalf("expected ursus asked %q, got %+v", "what is two plus two", fx.asker.got)
	}

	fx.broadcaster.mu.Lock()
	events := append([]sse.HeardEvent(nil), fx.broadcaster.events...)
	fx.broadcaster.mu.Unlock()

	if events[0].Kind != "heard" {
		t.Fatalf("expected first event kind %q, got %q", "heard", events[0].Kind)
	}
	if events[1].Kind != "asked" || events[1].Transcript != "what is two plus two" {
		t.Fatalf("expected asked event with the question, got %+v", events[1])
	}
	if events[2].Kind != "answered" || events[2].Answer != "four" {
		t.Fatalf("expected answered event with ursus's reply, got %+v", events[2])
	}

	if !waitFor(func() bool { return len(fx.synth.got) == 1 }) {
		t.Fatalf("expected the answer to be synthesized, got %+v", fx.synth.got)
	}
	if fx.synth.got[0] != "four" {
		t.Fatalf("expected Synthesize(%q), got %q", "four", fx.synth.got[0])
	}
	// Exactly one Speak push -- the synthesized answer. There is no raw
	// echo to also account for (see hear.go's doc): the speaker never
	// plays the mic's own audio, wake word or not.
	if !waitFor(func() bool { return len(fx.pusher.pushed) == 1 }) {
		t.Fatalf("expected 1 Speak push (the spoken answer), got %d", len(fx.pusher.pushed))
	}
}

func TestTranscribeAndBroadcastSpeaksFallbackWhenUrsusFails(t *testing.T) {
	fx := setupHear(t, "")
	fx.transcriber.text = "ursus are you there"
	fx.asker.err = context.DeadlineExceeded

	fx.h.transcribeAndBroadcast(make([]byte, 100))

	if !waitFor(func() bool { return fx.broadcaster.count() == 3 }) {
		t.Fatalf("expected 3 broadcast events (heard, asked, answer_failed), got %d", fx.broadcaster.count())
	}
	fx.broadcaster.mu.Lock()
	last := fx.broadcaster.events[2]
	fx.broadcaster.mu.Unlock()
	if last.Kind != "answer_failed" {
		t.Fatalf("expected kind %q, got %q", "answer_failed", last.Kind)
	}

	if !waitFor(func() bool { return len(fx.synth.got) == 1 }) {
		t.Fatalf("expected a spoken fallback, got %+v", fx.synth.got)
	}
}

func TestLastBigBearNoContentBeforeAnyWakeWord(t *testing.T) {
	fx := setupHear(t, "")

	rec := doGetRequest(fx.engine, "/api/big-bear/last")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 before any wake-word turn, got %d: %s", rec.Code, rec.Body.String())
	}
}

// The whole point of this endpoint (see hear.go's LastBigBear doc): a tab
// opened after the fact, or checked because the speaker itself might be
// the thing not working, still sees the exchange.
func TestLastBigBearReflectsMostRecentTurn(t *testing.T) {
	fx := setupHear(t, "")
	fx.transcriber.text = "ursus what is two plus two"
	fx.asker.answer = "four"

	fx.h.transcribeAndBroadcast(make([]byte, 100))

	if !waitFor(func() bool {
		rec := doGetRequest(fx.engine, "/api/big-bear/last")
		return rec.Code == http.StatusOK && bytes.Contains(rec.Body.Bytes(), []byte(`"answered"`))
	}) {
		t.Fatal("expected /api/big-bear/last to eventually reflect the answered turn")
	}

	rec := doGetRequest(fx.engine, "/api/big-bear/last")
	var got sse.HeardEvent
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Kind != "answered" || got.Transcript != "what is two plus two" || got.Answer != "four" {
		t.Fatalf("expected the answered turn, got %+v", got)
	}
}

func doGetRequest(engine *gin.Engine, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	return rec
}

func TestParseOnOff(t *testing.T) {
	cases := []struct {
		question string
		wantOn   bool
		wantOk   bool
	}{
		{"turn on the living room window light", true, true},
		{"switch on the lamp", true, true},
		{"power on the fan", true, true},
		{"turn off the lamp", false, true},
		{"switch off the fan", false, true},
		{"is the light on right now", false, false}, // bare "on", no verb phrase
		{"what time is it", false, false},
	}
	for _, c := range cases {
		on, ok := parseOnOff(c.question)
		if on != c.wantOn || ok != c.wantOk {
			t.Errorf("parseOnOff(%q) = %v, %v; want %v, %v", c.question, on, ok, c.wantOn, c.wantOk)
		}
	}
}

func TestMatchDevicePrefersLongestName(t *testing.T) {
	devices := []vecna.Device{
		{ID: 1, Name: "Light"},
		{ID: 2, Name: "Living Room Window Light"},
	}
	got := matchDevice("turn on the living room window light", devices)
	if got == nil || got.ID != 2 {
		t.Fatalf("expected the more specific device (id 2), got %+v", got)
	}
}

func TestMatchDeviceReturnsNilWhenNoneMatch(t *testing.T) {
	devices := []vecna.Device{{ID: 1, Name: "Living Room Window Light"}}
	if got := matchDevice("turn on the fan", devices); got != nil {
		t.Fatalf("expected no match, got %+v", got)
	}
}

func TestDeviceCommandTurnsDeviceOnAndSpeaksConfirmation(t *testing.T) {
	devices := &mockDeviceController{devices: []vecna.Device{{ID: 2, Name: "Living Room Window Light"}}}
	fx := setupHearWithDevices(t, "", devices)
	fx.transcriber.text = "ursus turn on the living room window light"

	fx.h.transcribeAndBroadcast(make([]byte, 100))

	if !waitFor(func() bool { return len(devices.powered) == 1 }) {
		t.Fatal("expected SetPower to be called")
	}
	if devices.powered[0].id != 2 || !devices.powered[0].on {
		t.Fatalf("expected device 2 powered on, got %+v", devices.powered[0])
	}
	if !waitFor(func() bool { return len(fx.synth.got) == 1 }) {
		t.Fatal("expected a spoken confirmation")
	}
	if fx.synth.got[0] != "Turned on the Living Room Window Light." {
		t.Fatalf("expected a confirmation naming the device, got %q", fx.synth.got[0])
	}
	// ursus must never be asked -- this was handled entirely by vecna.
	if len(fx.asker.got) != 0 {
		t.Fatalf("expected ursus not to be asked, got %+v", fx.asker.got)
	}
}

func TestDeviceCommandFallsThroughToUrsusWhenNoDeviceMatches(t *testing.T) {
	devices := &mockDeviceController{devices: []vecna.Device{{ID: 2, Name: "Living Room Window Light"}}}
	fx := setupHearWithDevices(t, "", devices)
	fx.transcriber.text = "ursus turn on the disco ball"

	fx.h.transcribeAndBroadcast(make([]byte, 100))

	if !waitFor(func() bool { return len(fx.asker.got) == 1 }) {
		t.Fatal("expected the question to fall through to ursus when no device matched")
	}
	if len(devices.powered) != 0 {
		t.Fatalf("expected no device to be powered, got %+v", devices.powered)
	}
}

func TestDeviceCommandFallsThroughToUrsusWhenVecnaUnreachable(t *testing.T) {
	devices := &mockDeviceController{listErr: context.DeadlineExceeded}
	fx := setupHearWithDevices(t, "", devices)
	fx.transcriber.text = "ursus turn on the living room window light"

	fx.h.transcribeAndBroadcast(make([]byte, 100))

	if !waitFor(func() bool { return len(fx.asker.got) == 1 }) {
		t.Fatal("expected the question to fall through to ursus when vecna is unreachable")
	}
}
