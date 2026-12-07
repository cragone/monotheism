package handlers

import (
	"context"
	"encoding/binary"
	"io"
	"log"
	"net/http"
	"strings"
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
// pushes it straight to the sound_machine ESP32 to play back, and -- once
// that echo has succeeded -- transcribes it in the background and
// broadcasts the result to any browser tabs listening on /api/hear-events.
// If the transcript contains wakeWord, everything after it is treated as
// a question for ursus, and its answer is spoken back through the same
// Pusher once it replies (see askAndSpeak).
type HearHandlers struct {
	esp32       Pusher
	synth       Synthesizer
	transcriber Transcriber
	broadcaster Broadcaster
	asker       Asker
	token       string
	wakeWord    string
}

func NewHearHandlers(pusher Pusher, synth Synthesizer, transcriber Transcriber, broadcaster Broadcaster, asker Asker, token, wakeWord string) *HearHandlers {
	return &HearHandlers{
		esp32: pusher, synth: synth, transcriber: transcriber,
		broadcaster: broadcaster, asker: asker, token: token, wakeWord: wakeWord,
	}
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

	// Fire-and-forget, and deliberately independent of whether the echo
	// below succeeds: the mic captured real speech either way, and
	// whether sound_machine happens to be reachable right now shouldn't
	// decide whether that speech gets transcribed. mic_listener's HTTP
	// client times out at 15s, and an 8s clip transcribed on CPU isn't
	// guaranteed to fit comfortably inside that (especially with Piper
	// synthesis possibly running concurrently on the same box) -- a
	// transcription failure here is logged, not surfaced to the mic.
	go h.transcribeAndBroadcast(pcm)

	if err := h.esp32.Speak(c.Request.Context(), pcm); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "failed to reach sound machine"})
		return
	}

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

	// This utterance was also already echoed straight to sound_machine
	// (see Hear) before transcription even started -- deliberately: an
	// 8s capture plus a CPU whisper pass is real added latency, and
	// delaying the existing "closes the loop" echo until we know whether
	// this was a wake-word question would make every utterance, not just
	// ones meant for ursus, wait on that. ursus's answer (if any) is
	// spoken as a second, separate clip after the echo, not instead of it.
	if question, ok := extractWakeWordQuestion(text, h.wakeWord); ok {
		h.askAndSpeak(question)
	}
}

// extractWakeWordQuestion reports whether transcript contains wakeWord
// (case-insensitive), and if so, the non-empty text after it -- trimmed,
// with the leading punctuation people naturally address it with ("big
// bear, what time is it") stripped so it doesn't start the question sent
// to ursus. ok is false (not just question == "") for an empty wakeWord,
// no match, or a match with nothing meaningful after it (just the wake
// phrase alone, or trailing punctuation).
func extractWakeWordQuestion(transcript, wakeWord string) (question string, ok bool) {
	if wakeWord == "" {
		return "", false
	}
	idx := strings.Index(strings.ToLower(transcript), strings.ToLower(wakeWord))
	if idx == -1 {
		return "", false
	}
	rest := strings.TrimSpace(strings.TrimLeft(transcript[idx+len(wakeWord):], " ,:.-"))
	return rest, rest != ""
}

// askAndSpeak sends question to ursus and, once it replies, synthesizes
// and speaks the answer -- broadcasting progress at each stage so the web
// UI can show the exchange live (see sse.HeardEvent's Kind doc).
func (h *HearHandlers) askAndSpeak(question string) {
	ctx, cancel := context.WithTimeout(context.Background(), askTimeout)
	defer cancel()

	h.broadcaster.Broadcast(sse.HeardEvent{Kind: "asked", Transcript: question, Timestamp: time.Now()})

	answer, err := h.asker.Ask(ctx, question)
	if err != nil {
		log.Printf("warn: ursus ask failed: %v", err)
		h.broadcaster.Broadcast(sse.HeardEvent{Kind: "answer_failed", Transcript: question, Timestamp: time.Now()})
		h.speak(ctx, "Sorry, I couldn't reach ursus just now.")
		return
	}

	h.broadcaster.Broadcast(sse.HeardEvent{Kind: "answered", Transcript: question, Answer: answer, Timestamp: time.Now()})
	h.speak(ctx, answer)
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
