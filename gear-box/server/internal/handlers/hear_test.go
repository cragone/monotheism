package handlers

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/cragone/lorena-teaches-brazilian/gear-box/server/internal/sse"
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

type hearFixture struct {
	engine      *gin.Engine
	pusher      *mockPusher
	synth       *mockSynthesizer
	transcriber *mockTranscriber
	broadcaster *mockBroadcaster
	asker       *mockAsker
	h           *HearHandlers
}

func setupHear(t *testing.T, token string) hearFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)

	pusher := &mockPusher{}
	synth := &mockSynthesizer{pcm: []byte{0x01, 0x02}}
	transcriber := &mockTranscriber{text: "hello"}
	broadcaster := &mockBroadcaster{}
	asker := &mockAsker{answer: "four"}
	h := NewHearHandlers(pusher, synth, transcriber, broadcaster, asker, token, "big bear")

	engine := gin.New()
	engine.POST("/hear", h.Hear)

	return hearFixture{engine: engine, pusher: pusher, synth: synth, transcriber: transcriber, broadcaster: broadcaster, asker: asker, h: h}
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

func TestHearPushesToESP32(t *testing.T) {
	fx := setupHear(t, "")

	rec := doRawRequest(fx.engine, []byte{0x01, 0x02, 0x03}, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if len(fx.pusher.pushed) != 1 || !bytes.Equal(fx.pusher.pushed[0], []byte{0x01, 0x02, 0x03}) {
		t.Fatalf("expected one Speak push with the uploaded bytes, got %+v", fx.pusher.pushed)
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

func TestHearReturnsBadGatewayWhenPushFails(t *testing.T) {
	fx := setupHear(t, "")
	fx.pusher.err = context.DeadlineExceeded

	rec := doRawRequest(fx.engine, []byte{0x01}, "")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 when esp32 push fails, got %d: %s", rec.Code, rec.Body.String())
	}
}

// Transcription must not depend on sound_machine being reachable: the mic
// captured real speech either way, so a speaker outage shouldn't also
// silence the live transcript feed.
func TestHearStillTranscribesWhenPushFails(t *testing.T) {
	fx := setupHear(t, "")
	fx.pusher.err = context.DeadlineExceeded

	rec := doRawRequest(fx.engine, []byte{0x01, 0x02}, "")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 when esp32 push fails, got %d: %s", rec.Code, rec.Body.String())
	}

	if !waitFor(func() bool { return fx.broadcaster.count() == 1 }) {
		t.Fatalf("expected a broadcast event despite the failed push, got %d", fx.broadcaster.count())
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
		transcript, wakeWord, want string
		ok                         bool
	}{
		{"big bear what time is it", "big bear", "what time is it", true},
		{"Big Bear, what time is it?", "big bear", "what time is it?", true},
		{"hey BIG BEAR: turn off the lights", "big bear", "turn off the lights", true},
		{"turn on the lights", "big bear", "", false},
		{"big bear", "big bear", "", false},
		{"big bear   ", "big bear", "", false},
		{"big bear tell me a joke", "", "", false},
	}
	for _, c := range cases {
		got, ok := extractWakeWordQuestion(c.transcript, c.wakeWord)
		if ok != c.ok || got != c.want {
			t.Errorf("extractWakeWordQuestion(%q, %q) = %q, %v; want %q, %v",
				c.transcript, c.wakeWord, got, ok, c.want, c.ok)
		}
	}
}

// Wake-word utterances still echo immediately (see askAndSpeak's doc) and
// still broadcast the plain "heard" event -- the ursus round trip is
// additional, not a replacement.
func TestTranscribeAndBroadcastAsksUrsusOnWakeWord(t *testing.T) {
	fx := setupHear(t, "")
	fx.transcriber.text = "big bear what is two plus two"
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
	// Just the spoken answer here -- the raw echo is Hear's own Speak call
	// (see hear.go), not transcribeAndBroadcast's, and this test calls
	// transcribeAndBroadcast directly rather than going through Hear.
	if !waitFor(func() bool { return len(fx.pusher.pushed) == 1 }) {
		t.Fatalf("expected 1 Speak push (the spoken answer), got %d", len(fx.pusher.pushed))
	}
}

func TestTranscribeAndBroadcastSpeaksFallbackWhenUrsusFails(t *testing.T) {
	fx := setupHear(t, "")
	fx.transcriber.text = "big bear are you there"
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
