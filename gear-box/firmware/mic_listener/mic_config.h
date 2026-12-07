#pragma once

#include <ESP_I2S.h>

// ---- I2S microphone wiring (ESP32-S3-N16R8 dev board + SPH0645) ----
// Mic 3V -> 3V3 (never 5V), GND -> GND, SEL -> GND (left channel).
// Avoid GPIO 26-37 (flash + octal PSRAM), strapping pins 0/3/45/46, and the
// USB pins 19/20 -- the pins below steer clear of all of them.
#ifndef MIC_BCLK_PIN
#define MIC_BCLK_PIN 4 // Mic BCLK -> GPIO 4 (I2S bck)
#endif
#ifndef MIC_DIN_PIN
#define MIC_DIN_PIN 5 // Mic DOUT -> GPIO 5 (I2S data_in; mic's output, this chip's input)
#endif
#ifndef MIC_WS_PIN
#define MIC_WS_PIN 6 // Mic LRCL -> GPIO 6 (I2S ws)
#endif

// Serial level meter: print peak + RMS of the live mic signal every
// MIC_LEVEL_PRINT_MS so you can confirm the mic works by making noise.
// Set MIC_LEVEL_PRINT_MS to 0 to turn it off.
#ifndef MIC_LEVEL_PRINT_MS
#define MIC_LEVEL_PRINT_MS 250
#endif

// 22050Hz matches sound_machine's fixed I2S playback rate (and
// piper.SampleRate on the server) exactly, so a captured utterance can be
// forwarded to gear-box and on to the speaker with no resampling step.
#ifndef MIC_SAMPLE_RATE
#define MIC_SAMPLE_RATE 22050
#endif

// SPH0645 (and similar I2S MEMS breakouts) output an 18-bit sample
// left-justified in a 32-bit I2S slot, not real 16-bit
// audio, so the driver is configured for the full 32-bit slot and mic.cpp
// shifts the result down to 16 bits afterward (see MIC_SAMPLE_SHIFT).
// Asking the driver for a 16-bit slot directly would read the wrong 16
// bits of that frame.
#ifndef MIC_BIT_WIDTH
#define MIC_BIT_WIDTH I2S_DATA_BIT_WIDTH_32BIT
#endif

// Shift applied to each 32-bit I2S slot to produce a 16-bit sample. 14 is
// right for SPH0645: 18 valid bits left-aligned in 32, with a one-bit
// timing offset in silicon. If the level looks about half (or double) what
// you expect, try 13 or 15; other mics (ICS-43434/INMP441) want 16.
#ifndef MIC_SAMPLE_SHIFT
#define MIC_SAMPLE_SHIFT 14
#endif

#ifndef MIC_RING_FRAMES
#define MIC_RING_FRAMES 4096 // 16-bit samples held in mic.cpp's ring buffer
#endif

#ifndef MIC_READ_FRAMES
#define MIC_READ_FRAMES 512 // frames pulled from the I2S driver per read() call
#endif

#ifndef MIC_TASK_STACK
#define MIC_TASK_STACK 4096
#endif
#ifndef MIC_TASK_PRIORITY
#define MIC_TASK_PRIORITY 5
#endif
#ifndef MIC_TASK_CORE
#define MIC_TASK_CORE 1
#endif

// ---- Utterance capture (simple RMS-threshold VAD) ----
// This is a deliberately crude voice-activity gate, not real VAD: a window
// of audio counts as "speech" once its RMS crosses MIC_VAD_RMS_THRESHOLD,
// and the utterance ends once RMS has stayed below that for
// MIC_VAD_SILENCE_MS straight. Tune the threshold against your actual
// room/mic -- there's no calibration step.
//
// 600 (the original value) turned out to be close to this room's actual
// ambient noise floor -- per the serial level meter's own troubleshooting
// guidance in GEAR-BOX.md ("quiet room is typically a peak of a few dozen
// to a few hundred"), 600 left almost no margin, so nearly everything
// (HVAC, footsteps, background chatter) counted as "speech" and got
// uploaded, transcribed by whisper.cpp on gear-box, and -- since every
// transcript is scanned for the wake word -- added real CPU load for
// clips that were never meant for it. Raised well above that reported
// range so only a deliberately louder, closer voice triggers it. This is
// still a guess, not a measurement against this exact mic/room -- if it's
// now missing real speech or still triggering on noise, watch the serial
// level meter (MIC_LEVEL_PRINT_MS below) while talking normally and
// adjust from what it actually reports.
#ifndef MIC_VAD_RMS_THRESHOLD
#define MIC_VAD_RMS_THRESHOLD 2500
#endif
#ifndef MIC_VAD_SILENCE_MS
#define MIC_VAD_SILENCE_MS 800
#endif
#ifndef MIC_VAD_MIN_UTTERANCE_MS
// Raised from 300: also filters brief non-speech blips (a cough, a door)
// that happen to cross the RMS threshold momentarily.
#define MIC_VAD_MIN_UTTERANCE_MS 500
#endif

// Sanity cap on a single utterance, well under both gear-box's own upload
// cap and the speaker firmware's SPEAK_MAX_BYTES, since this buffer gets
// forwarded almost as-is from mic to speaker.
#ifndef MIC_VAD_MAX_SECONDS
#define MIC_VAD_MAX_SECONDS 8
#endif
#define MIC_VAD_MAX_BYTES ((size_t)MIC_VAD_MAX_SECONDS * (size_t)MIC_SAMPLE_RATE * sizeof(int16_t))
