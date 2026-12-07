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

	UrsusBaseURL     string
	UrsusAPIToken    string
	UrsusStationName string

	// WakeWord gates the mic -> ursus -> speaker loop: a heard utterance's
	// transcript must contain this phrase before anything after it is
	// treated as a question and sent to ursus. Empty disables the loop
	// entirely (every utterance is just echoed and transcribed, as before).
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

		WakeWord: getenv("WAKE_WORD", "big bear"),
	}
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
