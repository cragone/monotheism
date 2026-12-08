package config

import "os"

type Config struct {
	Port string

	ESP32Host     string
	ESP32APIToken string

	MicAPIToken string

	PiperBinary    string
	PiperModelPath string

	WhisperBinary    string
	WhisperModelPath string
	WhisperPrompt    string

	UrsusBaseURL     string
	UrsusAPIToken    string
	UrsusStationName string

	// VecnaBaseURL is vecna's device-control API (see VECNA.md) -- a
	// separate app from ursus, reachable in-cluster (same k3s cluster as
	// gear-box itself, unlike ursus which runs on a separate home-LAN
	// host) with no auth at all, so there's no companion token setting.
	VecnaBaseURL string

	// WakeWord gates the mic -> ursus -> speaker loop: a heard utterance's
	// transcript must contain one of these phrases before anything after
	// it is treated as a question and sent to ursus. "|"-separated so more
	// than one phrase can match -- whisper.cpp reliably mis-transcribes
	// "ursus" as "versus" (the common English word it sounds closest to)
	// even with WhisperPrompt's steer, so both are accepted by default. An
	// empty string disables the loop entirely (every utterance is just
	// transcribed and shown in the UI, as before).
	WakeWord string
}

func Load() Config {
	return Config{
		Port: getenv("PORT", "80"),

		ESP32Host:     getenv("ESP32_HOST", "soundmachine.local"),
		ESP32APIToken: getenv("ESP32_API_TOKEN", ""),

		// Checked against the X-Token header on /hear, the mic device's
		// upload endpoint. Leave unset to disable token auth there (mirrors
		// ESP32_API_TOKEN's own default-open behavior).
		MicAPIToken: getenv("MIC_API_TOKEN", ""),

		PiperBinary:    getenv("PIPER_BINARY", "piper"),
		PiperModelPath: getenv("PIPER_MODEL_PATH", "/models/voice.onnx"),

		WhisperBinary:    getenv("WHISPER_BINARY", "whisper-cli"),
		WhisperModelPath: getenv("WHISPER_MODEL_PATH", "/models/whisper-base.en.bin"),
		// Primes whisper.cpp's decoder toward this exact wording (see
		// whisper.Transcriber.Prompt's doc) -- without it, "ursus" was
		// consistently transcribed as "versus", the common English word it
		// sounds closest to. Its own env var, independent of WAKE_WORD
		// below, since changing one doesn't necessarily mean changing the
		// other (WAKE_WORD also accepts known mis-hearings directly, see
		// its doc, as a second layer of defense against this same problem).
		WhisperPrompt: getenv("WHISPER_PROMPT", "Ursus is a voice assistant you can talk to."),

		// See URSUS.md: ursus-agent-api.charlesragone.com is super-badger's
		// own control-plane API (station CRUD + opencode passthrough), not
		// opencode directly, gated by a Bearer token (never committed --
		// read from /etc/ursus-agent/public-web-token on the ursus box
		// itself). gear-box gets its own dedicated station (by name, created
		// on first use) rather than sharing the one the ursus.charlesragone.com
		// web client uses, so a voice question never shows up in -- or
		// derails -- that separate conversation.
		UrsusBaseURL:     getenv("URSUS_BASE_URL", "https://ursus-agent-api.charlesragone.com"),
		UrsusAPIToken:    getenv("URSUS_API_TOKEN", ""),
		UrsusStationName: getenv("URSUS_STATION_NAME", "gear-box-voice"),

		// In-cluster Kubernetes DNS -- gear-box and vecna share a
		// namespace (default) in the bw-server's own k3s cluster, so this
		// resolves and reaches vecna directly with no further setup,
		// unlike ESP32_HOST/URSUS_BASE_URL which need a real LAN address.
		VecnaBaseURL: getenv("VECNA_BASE_URL", "http://prod-vecna-service.default.svc.cluster.local"),

		WakeWord: getenv("WAKE_WORD", "ursus|versus"),
	}
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
