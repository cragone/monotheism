package handlers

import (
	"context"
	"encoding/binary"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/cragone/lorena-teaches-brazilian/gear-box/server/internal/piper"
	"github.com/cragone/lorena-teaches-brazilian/gear-box/server/internal/sse"
)

// MaxHearBytes mirrors piper.MaxOutputBytes -- the same 20s-of-audio
// sanity cap on the speaker side, applied here to the mic's upload.
const MaxHearBytes = 882000

// transcribeTimeout bounds the background whisper.cpp subprocess call
// kicked off after each utterance. It's independent of mic_listener's own
// 15s HTTP timeout (see Hear) -- just a ceiling so a stuck subprocess
// can't accumulate indefinitely across repeated utterances.
const transcribeTimeout = 20 * time.Second

// askTimeout bounds one wake-word-triggered round trip to ursus: station
// lookup/create plus a full agent turn on a local model, which (see
// ursus.Client) can run well past a typical API call if the agent reaches
// for a tool. Independent of transcribeTimeout -- this only starts once a
// wake word is actually found in that utterance's transcript.
const askTimeout = 100 * time.Second

// waveformPoints is the fixed size of the downsampled amplitude envelope
// sent to the frontend for visualization -- small enough to keep the SSE
// payload light, the browser never needs the full PCM.
const waveformPoints = 150

// Transcriber is the subset of whisper.Transcriber the handlers need,
// defined here so tests can supply a mock instead of shelling out to the
// real whisper-cli binary.
type Transcriber interface {
	Transcribe(ctx context.Context, pcm []byte) (string, error)
}

// Broadcaster fans out a heard utterance's transcript + waveform to any
// currently-connected SSE clients. Broadcast must never block on a
// slow/absent client -- see sse.Hub, the real implementation.
type Broadcaster interface {
	Broadcast(event sse.HeardEvent)
}

// Asker is the subset of ursus.Client the handlers need, defined here so
// tests can supply a mock instead of reaching the real ursus API.
type Asker interface {
	Ask(ctx context.Context, question string) (string, error)
}

// HearHandlers receives raw PCM audio pushed by the mic_listener ESP32,
// transcribes it in the background, and broadcasts the result to any
// browser tabs listening on /api/hear-events. Nothing is echoed back to
// sound_machine just for being heard -- the speaker only ever plays
// ursus's answer (or a failure apology) when the transcript contains
// wakeWord, never the mic's own raw audio (see askAndSpeak); a heard
// utterance without the wake word is transcribed and shown in the UI and
// nothing more.
type HearHandlers struct {
	esp32       Pusher
	synth       Synthesizer
	transcriber Transcriber
	broadcaster Broadcaster
	asker       Asker
	token       string
	wakeWords   []string

	lastBigBear lastBigBearStore
}

// NewHearHandlers splits wakeWord on "|" into one or more accepted wake
// phrases (see config.Config.WakeWord's doc) -- any of them found in a
// transcript triggers the ursus round trip.
func NewHearHandlers(pusher Pusher, synth Synthesizer, transcriber Transcriber, broadcaster Broadcaster, asker Asker, token, wakeWord string) *HearHandlers {
	var words []string
	for w := range strings.SplitSeq(wakeWord, "|") {
		if w = strings.TrimSpace(w); w != "" {
			words = append(words, w)
		}
	}
	return &HearHandlers{
		esp32: pusher, synth: synth, transcriber: transcriber,
		broadcaster: broadcaster, asker: asker, token: token, wakeWords: words,
	}
}

// lastBigBearStore holds the single most recent wake-word turn (asked,
// then updated in place to answered/answer_failed) in memory, so a
// question/answer is readable from the web UI even if nobody had it open
// live when it happened, or sound_machine itself is the thing not
// working -- the whole point of this being asked for. Deliberately not a
// history: only ever one turn, the same "no backlog" posture as the rest
// of gear-box (see sse package doc), just not zero retention for this one
// thing specifically.
type lastBigBearStore struct {
	mu    sync.Mutex
	event *sse.HeardEvent
}

func (s *lastBigBearStore) set(e sse.HeardEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.event = &e
}

func (s *lastBigBearStore) get() *sse.HeardEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.event
}

// LastBigBear returns the most recent wake-word question and its answer
// (if any yet), 204 if the wake word hasn't fired since this server
// started. Polled once on page load by BigBearChat, which otherwise only
// hears about turns live over /api/hear-events.
func (h *HearHandlers) LastBigBear(c *gin.Context) {
	e := h.lastBigBear.get()
	if e == nil {
		c.Status(http.StatusNoContent)
		return
	}
	c.JSON(http.StatusOK, e)
}

func (h *HearHandlers) Hear(c *gin.Context) {
	if h.token != "" && c.GetHeader("X-Token") != h.token {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}

	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, MaxHearBytes)
	pcm, err := io.ReadAll(c.Request.Body)
	if err != nil {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "audio too large"})
		return
	}
	if len(pcm) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "empty body"})
		return
	}

	// Fire-and-forget: transcription (and, if the wake word is in it, the
	// whole ursus round trip -- tens of seconds on a local model, see
	// askTimeout) happens entirely in the background. mic_listener just
	// needs to know its upload succeeded; nothing downstream of that
	// should make it wait.
	go h.transcribeAndBroadcast(pcm)

	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// transcribeAndBroadcast is a method (not an inline goroutine closure) so
// tests can call it directly and synchronously instead of racing a `go`
// statement.
func (h *HearHandlers) transcribeAndBroadcast(pcm []byte) {
	ctx, cancel := context.WithTimeout(context.Background(), transcribeTimeout)
	defer cancel()

	text, err := h.transcriber.Transcribe(ctx, pcm)
	if err != nil {
		log.Printf("warn: transcription failed: %v", err)
		return
	}

	h.broadcaster.Broadcast(sse.HeardEvent{
		Kind:       "heard",
		Transcript: text,
		Waveform:   downsampleWaveform(pcm, waveformPoints),
		Timestamp:  time.Now(),
	})

	// Everything else an utterance without the wake word in it does is
	// already done above (transcribed, shown in the UI) -- it's never
	// spoken back. Only a wake-word question ever reaches sound_machine.
	if question, ok := extractWakeWordQuestion(text, h.wakeWords); ok {
		h.askAndSpeak(question)
	}
}

// extractWakeWordQuestion reports whether transcript contains any of
// wakeWords (case-insensitive -- whichever comes first in the transcript
// wins if more than one matches), and if so, the non-empty text after it
// -- trimmed, with the leading punctuation people naturally address it
// with ("ursus, what time is it") stripped so it doesn't start the
// question sent to ursus. ok is false (not just question == "") for no
// wake words configured, no match, or a match with nothing meaningful
// after it (just the wake phrase alone, or trailing punctuation).
func extractWakeWordQuestion(transcript string, wakeWords []string) (question string, ok bool) {
	lower := strings.ToLower(transcript)
	bestIdx := -1
	bestLen := 0
	for _, w := range wakeWords {
		idx := strings.Index(lower, strings.ToLower(w))
		if idx != -1 && (bestIdx == -1 || idx < bestIdx) {
			bestIdx, bestLen = idx, len(w)
		}
	}
	if bestIdx == -1 {
		return "", false
	}
	rest := strings.TrimSpace(strings.TrimLeft(transcript[bestIdx+bestLen:], " ,:.-"))
	return rest, rest != ""
}

// askAndSpeak sends question to ursus and, once it replies, synthesizes
// and speaks the answer -- broadcasting progress at each stage so the web
// UI can show the exchange live (see sse.HeardEvent's Kind doc).
func (h *HearHandlers) askAndSpeak(question string) {
	ctx, cancel := context.WithTimeout(context.Background(), askTimeout)
	defer cancel()

	h.broadcast(sse.HeardEvent{Kind: "asked", Transcript: question, Timestamp: time.Now()})

	answer, err := h.asker.Ask(ctx, question)
	if err != nil {
		log.Printf("warn: ursus ask failed: %v", err)
		h.broadcast(sse.HeardEvent{Kind: "answer_failed", Transcript: question, Timestamp: time.Now()})
		h.speak(ctx, "Sorry, I couldn't reach ursus just now.")
		return
	}

	h.broadcast(sse.HeardEvent{Kind: "answered", Transcript: question, Answer: answer, Timestamp: time.Now()})
	h.speak(ctx, answer)
}

// broadcast fans a wake-word-turn event out over SSE and -- since this is
// always an asked/answered/answer_failed event, never a plain "heard" one
// (see transcribeAndBroadcast, the only other Broadcast call site) --
// also updates lastBigBearStore, so a tab that opens after the fact still
// sees it (see LastBigBear).
func (h *HearHandlers) broadcast(e sse.HeardEvent) {
	h.broadcaster.Broadcast(e)
	h.lastBigBear.set(e)
}

// speak synthesizes text via Piper and pushes it to sound_machine,
// truncating to piper.MaxTextChars first -- ursus is steered toward a
// short reply (see ursus.Client.Ask) but a local model won't always
// listen, and Synthesize flatly rejects anything over that cap rather
// than truncating it itself.
func (h *HearHandlers) speak(ctx context.Context, text string) {
	if len(text) > piper.MaxTextChars {
		text = text[:piper.MaxTextChars]
	}
	pcm, err := h.synth.Synthesize(ctx, text)
	if err != nil {
		log.Printf("warn: synth failed: %v", err)
		return
	}
	if err := h.esp32.Speak(ctx, pcm); err != nil {
		log.Printf("warn: speak failed: %v", err)
	}
}

// downsampleWaveform buckets mono 16-bit signed little-endian PCM into a
// fixed number of points, taking each bucket's peak absolute amplitude --
// a lightweight envelope suitable for a simple client-side plot, computed
// server-side so the browser never needs the full PCM.
func downsampleWaveform(pcm []byte, points int) []int16 {
	n := len(pcm) / 2
	if n == 0 {
		return []int16{}
	}
	if points > n {
		points = n
	}

	out := make([]int16, points)
	bucketSize := n / points
	for i := range points {
		start := i * bucketSize
		end := start + bucketSize
		if i == points-1 {
			end = n // last bucket absorbs any remainder
		}

		var peak int16
		var peakAbs int32
		for s := start; s < end; s++ {
			v := int16(binary.LittleEndian.Uint16(pcm[s*2 : s*2+2]))
			if vAbs := abs32(int32(v)); vAbs > peakAbs {
				peak, peakAbs = v, vAbs
			}
		}
		out[i] = peak
	}
	return out
}

func abs32(v int32) int32 {
	if v < 0 {
		return -v
	}
	return v
}
