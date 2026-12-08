# gear-box — local text-to-speech for the house sound machine

A Go+Gin backend and a React+TS+Tailwind+daisyUI frontend that synthesizes
speech with [Piper](https://github.com/rhasspy/piper) (local, offline,
neural TTS) and pushes the finished audio over the LAN to an ESP32-S3
("sound_machine") that plays it through a speaker. A second ESP32-S3
("mic_listener") captures audio with an I2S mic and pushes what it heard
back to gear-box, closing the loop — see "Hardware: the mic_listener
ESP32" below.

## Why this is simple

gear-box owns the TTS engine; the ESP32 only ever receives. There's no
device registry, no database, and no polling: the website posts text,
gear-box runs Piper, and the resulting PCM gets POSTed straight to the
ESP32's `/speak` endpoint. gear-box doesn't retain any record of what was
spoken — no history, in memory or otherwise — the text is synthesized,
pushed, and forgotten. The ESP32 is speech-only: it used to also run a set
of ambient noise-machine generators (white/pink/brown/rain/ocean/fan/tone),
but driving them at high volume was pulling enough current through the I2S
amp to brown out the chip mid-playback, so that whole feature — the
generators in firmware and the mode/volume/power controls in gear-box's
UI — was removed rather than chasing a safe volume ceiling for a feature
nobody needed.

## Hardware: the sound_machine ESP32

Firmware lives at `gear-box/firmware/sound_machine/`. It's an Arduino
sketch for an ESP32-S3, built/flashed with `arduino-cli`:

```
arduino-cli compile --fqbn esp32:esp32:esp32s3 gear-box/firmware/sound_machine
arduino-cli upload  --fqbn esp32:esp32:esp32s3 -p <serial-port> gear-box/firmware/sound_machine
```

Before compiling, copy `secrets.example.h` to `secrets.h` in that same
directory (gitignored, never committed) and fill in your home WiFi
SSID/password and, optionally, an `API_TOKEN` the ESP32 will require on
every request (gear-box sends it as `X-Token` if `ESP32_API_TOKEN` is set).

The device joins your home WiFi and answers to `soundmachine.local` via
mDNS, but **production should point `ESP32_HOST` at a static LAN IP
instead** — relying on mDNS resolving from inside a k3s pod's network
namespace is an extra moving part not worth debugging. Find its IP via your
router's device list or `nmap -sn <subnet>`, then set a DHCP reservation so
it doesn't change.

### Wire contract: `POST /speak`

gear-box is the only thing that ever calls this. Body is **raw PCM: mono,
16-bit signed little-endian, 22050Hz — no WAV header, no length prefix
beyond the HTTP `Content-Length` header itself**. A GET to the same path
returns 405. This must stay in sync with `piper.SampleRate`/
`piper.MaxOutputBytes` in `gear-box/server/internal/piper/piper.go` and
`SPEAK_MAX_BYTES`/`SPEAK_RING_BYTES` in the firmware — it's the one seam
between two independently-deployed pieces of code.

The firmware **streams** the body into a small fixed-size ring buffer
(`speakRing`, 16KB, static — never resized) as it arrives, via `WebServer`'s
raw-body callback mechanism (`handleSpeakRaw`, registered as the upload
function in `server.on()`), rather than buffering a whole clip in one
`malloc`. Two things ruled out the more obvious approaches, both found by
testing against the real device:
- `server.arg("plain")` buffers the body through a C-string
  (`String(plainBuf)`), which truncates at the first zero byte — and raw
  16-bit PCM is full of zero bytes.
- A single `malloc`'d buffer per clip (even freeing the previous one before
  allocating the next) ran into real heap fragmentation on this chip: a
  handful of requests dropped `ESP.getMaxAllocHeap()` to well under 100KB
  regardless of allocation order, making more than a couple of seconds of
  speech unreliable. A small *static* ring sidesteps this for
  clips of any length, since nothing is ever allocated from the heap for
  this feature at all — confirmed by pushing clips up to 650KB with a flat,
  stable `free_heap`/`max_alloc_heap` across repeated varied-size requests
  (`/status` reports both fields for exactly this kind of check).
- Streaming also means request duration now scales with the clip's length
  (paced to real-time playback, not transferred as fast as the network
  allows) — `esp32.Client`'s 30s timeout accounts for a near-`MaxTextChars`
  clip.

## Hardware: the mic_listener ESP32

Firmware lives at `gear-box/firmware/mic_listener/` — a second, separate
ESP32-S3 (an ESP32-S3-N16R8 dev board: 16MB **quad** flash, 8MB **octal**
PSRAM) with an SPH0645 I2S MEMS mic, built/flashed the same way as
sound_machine. `sketch.yaml` in that folder sets the board, so from the
repo root:

```
arduino-cli core install esp32:esp32        # once; needs core 3.x (ESP_I2S.h)
arduino-cli compile gear-box/firmware/mic_listener
arduino-cli upload -p <serial-port> gear-box/firmware/mic_listener   # e.g. /dev/ttyACM0 or COM5
arduino-cli monitor -p <serial-port> -c baudrate=115200
```

(Equivalent explicit FQBN: `esp32:esp32:esp32s3:FlashMode=qio,PSRAM=opi,FlashSize=16M,PartitionScheme=default_16MB,CDCOnBoot=cdc`.
Use the board's **USB/UART** port if `-p` doesn't see it; `CDCOnBoot=cdc`
is for the native USB port. Don't pick `FlashMode=opi` — that's for
WROOM-2-style octal *flash* and the N16R8's quad flash won't boot with it.)

Wiring: mic 3V→3V3, GND→GND, SEL→GND (left), BCLK→GPIO4, DOUT→GPIO5,
LRCL→GPIO6 (named constants at the top of `mic_config.h`).

**Check the mic first:** with the monitor open at 115200 you should see a
live `peak=… rms=… |####   |` line every 250ms (`MIC_LEVEL_PRINT_MS`).
Clap or talk and the numbers/bar should jump; quiet room is typically a
peak of a few dozen to a few hundred. If it's **all zeros or a constant
value/noise that doesn't react to sound**, check the wiring in this order:
BCLK (GPIO4) and LRCL (GPIO6) must both reach the mic — the mic outputs
nothing without a clock; DOUT (GPIO5) must go to the mic's DOUT pin, not
swapped with BCLK/LRCL; SEL must be tied to GND (SEL high moves data to the
right slot, which this firmware doesn't read); 3V pin on 3V3, not 5V; and
look for cold solder joints or shorts between adjacent pins.

Pin assignments, sample rate, and the mic-capture internals (FreeRTOS task
+ ring buffer, in `mic.c`/`mic.h`) are documented in `mic_config.h`'s
comments. Like sound_machine, copy `secrets.example.h` to `secrets.h`
(gitignored) and fill in WiFi credentials, `GEARBOX_HOST` (gear-box's
public hostname — see "Reaching gear-box" below for why this isn't a LAN
address), and `GEARBOX_API_TOKEN` (must match the `MIC_API_TOKEN` Secret).

The firmware runs a crude RMS-threshold voice-activity gate (see
`MIC_VAD_*` in `mic_config.h`): once a window of audio crosses a loudness
threshold it starts buffering an "utterance" into a PSRAM-backed buffer
(allocated once at boot, reused forever — the same anti-fragmentation
reasoning as `speakRing`/`micRing`), and once RMS has stayed below
threshold for `MIC_VAD_SILENCE_MS` it POSTs the whole utterance to
gear-box and resets. There's no real VAD/noise-floor calibration — the
threshold is a hand-picked constant, tune it against your actual room.

### Reaching gear-box: the public hostname, not the LAN NodePort

gear-box's production `Service` is still `NodePort` (see
`kubernetes/gear-box-production.yaml`), and the bw server's LAN IP on port
**30080** still reaches gear-box directly with no basic auth, same trust
model `sound_machine`'s own `/speak` already has — this was the original
plan, since the *only* other way in was the `gear-box.charlesragone.com`
Traefik `IngressRoute`, gated by `vecna-basic-auth` for the whole host
with no path-scoped carve-out, and mic_listener can't do an interactive
login.

**In practice the NodePort didn't work for mic_listener specifically.**
Its outbound TCP connects to `<bw-server-ip>:30080` were reliably refused
(`HTTPC_ERROR_CONNECTION_REFUSED`), even after confirming: ICMP to the
device was clean (0% loss, normal LAN latency), other LAN clients reached
the same NodePort fine with real-sized payloads, disabling WiFi modem
sleep (`WiFi.setSleep(false)`, a real fix worth keeping regardless —
see mic_listener.ino) didn't change it, and gear-box's own health/logs
showed nothing wrong server-side. That combination (ICMP fine, this one
device's outbound TCP to this one port blocked, everything else clean)
looks like router-level device isolation on whatever WiFi SSID/band the
mic joined — we don't have router admin access to confirm or fix it
directly.

So mic_listener now talks to `gear-box.charlesragone.com/hear` instead,
over HTTPS through the same Cloudflare Tunnel as the browser-facing site,
via a **path-scoped carve-out** in `kubernetes/gear-box-ingress.yaml`
(`PathPrefix(`/hear`)`, no `vecna-basic-auth` middleware, higher Traefik
priority than the host-wide rule) — routing around whatever's isolating
it on the LAN by going out to the internet and back instead. The LAN
NodePort is left in place for any other LAN device that doesn't hit
whatever is blocking this one.

**This makes `MIC_API_TOKEN` load-bearing, not optional.** `/hear` is now
reachable from the public internet; an unset token would let anyone push
arbitrary audio to the house's speaker. The token is created as a
Kubernetes Secret on the host, never committed:
```
sudo k3s kubectl -n default create secret generic gear-box-mic-token \
  --from-literal=token="$(openssl rand -hex 24)"
```
`kubernetes/gear-box-production.yaml` references it by name
(`secretKeyRef`); `gear-box/firmware/mic_listener/secrets.h`'s
`GEARBOX_API_TOKEN` must match it exactly.

### Wire contract: `POST /hear`

The mirror image of `/speak`: `mic_listener` is the only thing that ever
calls this, now over HTTPS to the public hostname (see above) rather than
the LAN NodePort. Body is **raw PCM: mono, 16-bit signed little-endian,
22050Hz** (mic_listener samples straight at this rate so no resampling is
needed on either end) — same shape `/speak` expects, since gear-box
currently just forwards the body through unchanged. Capped at
`MaxHearBytes` (882000 bytes / 20s, mirroring `piper.MaxOutputBytes`); a
larger body gets 413. Authenticated via `X-Token`, checked against
`MIC_API_TOKEN` (see above).

**`Hear` never echoes the raw upload to sound_machine.** Earlier versions
of this did — pushing the uploaded PCM straight to `esp32.Client.Speak`
unconditionally, so the speaker played back literally everything the mic
picked up. In practice that meant the speaker playing random ambient
noise whenever the VAD triggered on something that wasn't speech meant
for it. The speaker now only ever plays Piper-synthesized speech: a
`POST /api/speak` request, or a wake-word question's answer (or failure
apology) from ursus (see "Chat" below) — never the mic's own raw audio,
wake word or not.

`Hear` reads the body, kicks off transcription in a background goroutine,
and responds `200` immediately — mic_listener just needs to know its
upload was received; nothing downstream (transcription, and the whole
ursus round trip if the wake word matches) should make it wait. Once
transcribed, the result is broadcast to any browser tabs listening on
`GET /api/hear-events` (see "Live push: the `/api/hear-events` SSE feed"
below) regardless of whether the wake word was present. A transcription
failure is logged server-side and simply means no broadcast happens; it
never surfaces as an HTTP error to the mic, since the response was already
sent before transcription even starts.

### Speech-to-text: whisper.cpp

`internal/whisper` runs [whisper.cpp](https://github.com/ggml-org/whisper.cpp)'s
`whisper-cli` as a subprocess, the same architectural pattern as the
Piper integration above: binary + model baked into the Docker image at
build time, invoked per-utterance, no runtime fetch.

- **Sample rate mismatch**: mic_listener captures at 22050Hz (to match
  Piper/sound_machine — see above), but whisper.cpp's stock English
  models expect 16kHz, and whisper.cpp's own audio reader does not
  resample for you. `internal/whisper/resample.go` does a simple
  linear-interpolation resample from 22050Hz to 16000Hz in Go before
  anything is handed to the subprocess — deliberately not a
  windowed-sinc/anti-aliasing resampler, since this is a mild downsample
  feeding a model that already tolerates noisy input, not a
  mastering-quality requirement.
- **Why a WAV header**: `whisper-cli` reads audio containers (wav/mp3/flac/ogg)
  from stdin via `-f -`; it has no raw-headerless-PCM stdin mode.
  `internal/whisper/wav.go` wraps the resampled PCM in a minimal 44-byte
  WAV header purely so whisper-cli's reader recognizes it — this never
  touches disk, it's piped straight to the subprocess's stdin.
- **Binary pin**: whisper.cpp has no binary releases under stable version
  tags, only under rolling nightly `b<N>` build tags that upstream
  periodically prunes (confirmed: `v1.9.5` ships no binary assets at
  all). `gear-box/dockerfile`'s `WHISPER_BUILD` arg pins one such tag. If
  a build ever fails to fetch it, check whether that tag still exists at
  <https://github.com/ggml-org/whisper.cpp/releases> before assuming
  anything else broke.
- **Model**: `ggml-base.en.bin` (~142MB), set via `WHISPER_MODEL_PATH`.
  Chosen over `tiny.en` for better accuracy given mic_listener's crude
  RMS-VAD already clips word boundaries on a cheap MEMS mic, and over
  `small.en` to avoid its much larger size/build-time cost for what are
  short home-automation voice commands.
- **glibc caveat, the Piper lesson repeated**: whisper-cli's nightly
  binary is glibc-linked (confirmed via `readelf -V`: needs up to
  `GLIBC_2.34`, bookworm ships 2.36) and bundles its own
  `libwhisper`/`libggml*.so` next to the binary (resolved via its
  `$ORIGIN` RUNPATH — no `LD_LIBRARY_PATH` needed as long as the binary
  and its `.so` files stay in the same directory). Unlike Piper's
  tarball, though, it does **not** bundle `libstdc++`/`libgomp` —
  confirmed missing via `ldd` against the real binary — so the
  Dockerfile explicitly `apt-get install`s `libstdc++6 libgomp1` in the
  final stage.
- **`WHISPER_PROMPT`** is passed through as whisper-cli's own `--prompt`
  (an "initial prompt" that biases decoding toward the vocabulary it
  contains). Without it, "ursus" was consistently transcribed as
  "versus" — the common English word it sounds closest to — which
  silently broke wake-word matching every time, not just occasionally.
  Default: `"Ursus is a voice assistant you can talk to."`. This helps but
  doesn't guarantee a fix on its own, which is why `WAKE_WORD` (see "Chat"
  below) also accepts "versus" directly as a second layer of defense.

### Live push: the `/api/hear-events` SSE feed

`GET /api/hear-events` (under `/api`, browser-facing — unlike `/hear`
itself) is a Server-Sent Events stream. Each time `Hear` finishes
transcribing an utterance, it broadcasts one `heard` event to every
currently-connected client:

```
event: heard
data: {"transcript": "turn on the lights", "waveform": [12, 340, ...], "timestamp": "2026-11-22T10:00:00Z"}
```

`waveform` is a fixed-size (150-point) downsampled peak-amplitude
envelope of the utterance's PCM, computed server-side so the payload
stays small and the browser never needs the full audio.

**There is no backlog or replay.** `internal/sse.Hub` holds no history —
a client that connects after an event was broadcast simply never sees
it, by design. This is not a gap to fix: it's the same "retain nothing"
philosophy as the rest of gear-box (see "Why this is simple" above), and
this package is explicitly not a revival of the old `internal/history/ring.go`
removed in a previous commit — don't add a buffer here to make a
refreshing tab "feel" more complete; that reverses a deliberate choice.

### Chat: the "ursus" wake word

Once an utterance is transcribed (see "Speech-to-text" above), `Hear`
checks the transcript for a wake phrase (`WAKE_WORD`, `"|"`-separated —
default `"ursus|versus"`, case-insensitive — this used to be "big bear",
changed since saying "ursus" to address ursus is the more natural
phrasing). `"versus"` is accepted alongside `"ursus"` by default because
whisper.cpp reliably mis-transcribes it that way (see `WHISPER_PROMPT`
above, which also helps but doesn't fully fix this on its own); whichever
configured phrase appears first in the transcript wins if more than one
matches. If found, everything after the phrase is checked against
`internal/vecna` first (below) for a device on/off command; only if
that doesn't match does it become a question for [ursus](URSUS.md) —
either way, that's the *only* thing that ever reaches sound_machine (see
"Wire contract: `POST /hear`" above: there is no raw echo, wake word or
not):

1. `internal/ursus.Client` sends the question (with a short steering
   preamble asking for a terse, markdown-free, spoken-style reply — the
   target is super-badger's `build` agent, a full coding agent with
   tool/shell access, not a plain chat endpoint, so without that nudge it
   answers like one) to a **dedicated station** (`URSUS_STATION_NAME`,
   default `gear-box-voice`) on ursus, found by name or created on first
   use — its own persistent conversation, separate from whatever the
   `ursus.charlesragone.com` web client's own session is doing.
2. The call blocks until ursus's agent finishes its turn (`POST
   /stations/:id/prompt` — see super-badger's own `server/api/api.go` and
   `server/station/station.go`), then the reply is synthesized with Piper
   (truncated to `piper.MaxTextChars` first — ursus is asked to stay under
   that but a local model won't always listen) and pushed to sound_machine.
3. Each stage broadcasts its own `/api/hear-events` event — `asked` (just
   the question), then `answered` (question + answer) or `answer_failed`
   — so a browser tab can show the exchange live (`BigBearChat.tsx`).

A failed/unreachable ursus speaks a short apology ("Sorry, I couldn't
reach ursus just now.") instead of staying silent — this still "closes the
loop" the mic_listener firmware's own comments describe, just with a
failure instead of an answer.

**`GET /api/big-bear/last`** returns the single most recent wake-word
turn (`204` if none yet this server run) — an exception to gear-box's
usual "retain nothing" posture (see "Live push" below), made specifically
so the exchange is still readable from a tab opened after the fact, or
when checking it *because* sound_machine itself might be the thing not
working. `BigBearChat.tsx` fetches this once on load, then switches to the
live SSE feed for anything after that.

### Device control: "ursus, turn on/off ___" -> vecna

Handled by gear-box directly, **not** by routing through ursus's own
agent — deliberately. [vecna](VECNA.md) controls the house's Shelly
plugs/switches and runs in the **same k3s cluster** as gear-box itself
(unlike ursus, which runs on a separate home-LAN host entirely outside
this cluster and so has no way to reach vecna's in-cluster address at
all). gear-box reaching vecna directly is also just simpler: vecna's API
has **no auth at all** at the app level (only its public-facing
`vecna.charlesragone.com` IngressRoute is BasicAuth-gated, irrelevant to
an in-cluster call — see VECNA.md), so there's no token to manage, unlike
`URSUS_API_TOKEN`/`MIC_API_TOKEN`.

Before asking ursus anything, `tryDeviceCommand` checks the question for
a clear on/off verb phrase ("turn on", "switch off", "power on", etc. —
deliberately not a bare "on"/"off", so an ordinary question like "is the
light on right now" isn't misread as a command) and, if found, fetches
vecna's device list (`GET /api/devices`) and looks for one whose
registered name appears in the question (case-insensitive substring,
longest match wins if more than one device's name would match). A match
calls `POST /api/devices/:id/power` and speaks a short confirmation
("Turned on the Living Room Window Light."); on any uncertainty at all
-- vecna unreachable, no on/off phrase, no device name recognized -- the
question falls through to ursus instead of guessing at real hardware
control, exactly the same `asked`/`answered`/`answer_failed` events and
`BigBearChat.tsx` display as an ursus turn use either way.

**This only works for a device whose name you actually say.** There's no
fuzzy matching beyond substring containment — "turn off the light" won't
match a device named "Living Room Window Light" unless that's really
what's registered and you say enough of it to be an unambiguous
substring. Rename devices (vecna's own `/settings`) to short, sayable
names if this misses things.

```
VECNA_BASE_URL=http://prod-vecna-service.default.svc.cluster.local   # in-cluster k8s DNS, no setup needed in production
```

**Requires the local model server actually running on ursus** —
`nixllm status`/`nixllm start` on the ursus box (see URSUS.md); a station
reachable:false there means this will time out, not silently no-op.

**Requires `ca-certificates` in the production image.** `internal/ursus`
was the first thing in this server to make an outbound HTTPS call, and
`gear-box/dockerfile`'s final `debian:bookworm-slim` stage ships no CA
bundle at all — without it, every `Ask` call failed with `x509: certificate
signed by unknown authority` even though the cert itself was fine. Fixed by
adding `ca-certificates` alongside `libstdc++6 libgomp1` in that stage; if
this error ever resurfaces, check that package is still actually in the
image before assuming anything else is wrong.

**`URSUS_BASE_URL` is ursus's direct LAN address, not its public
hostname.** `ursus-agent-api.charlesragone.com` goes through a Cloudflare
Tunnel, which enforces its own ~100s edge timeout (a `524`) *regardless*
of whatever timeout gear-box's own HTTP client is given — and a local
7B model's own agent turn (`POST /stations/:id/prompt`, see above) can
legitimately take longer than that, especially past a cold cache or if
the agent reaches for a tool. Confirmed (`exec`'d into the running pod):
plain `http://192.168.1.104:8082` reaches ursus directly, no TLS, no
Cloudflare hop, and resolves in well under a second once the session's
context is warm. Unlike mic_listener's ESP32 (see "Reaching gear-box"
above), there's no known LAN-isolation issue forcing gear-box onto the
public hostname instead — both it and ursus are normal hosts on the same
home LAN, so there's no reason not to use the direct path.

```
URSUS_BASE_URL=http://192.168.1.104:8082   # direct LAN, not the Cloudflare-tunneled public hostname (see above)
URSUS_API_TOKEN=<bearer token>               # /etc/ursus-agent/public-web-token on the ursus box
URSUS_STATION_NAME=gear-box-voice             # created on first use if it doesn't exist
WAKE_WORD="ursus|versus"                       # "|"-separated; empty disables the whole loop
```

In production, `URSUS_API_TOKEN` is a Kubernetes Secret, same pattern as
`MIC_API_TOKEN` above:
```
sudo k3s kubectl -n default create secret generic gear-box-ursus-token \
  --from-literal=token="$(sudo ssh nixos@192.168.1.104 cat /etc/ursus-agent/public-web-token)"
```
`kubernetes/gear-box-production.yaml` references it by name
(`secretKeyRef`) — it must be the same token value that file reads on the
ursus box itself.

## Local dev (no Docker)

`gear-box/flake.nix` / `gear-box/shell.nix` (`nix develop` or `nix-shell`
from `gear-box/`) put `gear-box/scripts/` on `PATH` and include `piper-tts`
from nixpkgs:

- `run-server.sh` — the Go backend (`:8083`). Requires `ESP32_HOST` (the
  device's real LAN IP/hostname) — **the ESP32 can't be mocked**, it's a
  physical device, so local dev talks to the real one. `PIPER_MODEL_PATH`
  defaults to `./models/voice.onnx`; point it at a real voice model you've
  downloaded locally (see [Piper's voice samples](https://rhasspy.github.io/piper-samples/)
  — pick one, download its `.onnx`/`.onnx.json` pair into `gear-box/models/`,
  which is gitignored).
- `run-frontend.sh` — the Vite dev server, proxying `/api` to the backend.

There's no basic-auth gate in local dev — Traefik's BasicAuth Middleware
only exists in the production ingress (see Deployment below).

Or from the repo root's shared dev shell: `run-gearbox` (same two processes,
same ports).

## API

- `POST /api/speak` — `{"text": "..."}` (max 200 chars). Synthesizes with
  Piper and pushes the result to the ESP32. Nothing about the text is
  retained afterward.
- `GET /api/health`
- `GET /api/hear-events` — SSE stream of
  `{kind, transcript, waveform?, answer?, timestamp}` events: `heard` for
  each transcribed utterance, plus `asked`/`answered`/`answer_failed` for
  a wake-word question's progress through ursus (see "Chat" above). No
  backlog: a client connecting after an event fires sees nothing until the
  next one.
- `GET /api/big-bear/last` — the most recent wake-word turn as a single
  `HeardEvent` JSON object, `204` if none yet (see "Chat" above). The one
  exception to the no-backlog rule above.
- `POST /hear` — raw PCM from mic_listener (see its wire contract above).
  Not under `/api`: it's device-to-server traffic, not a browser-facing
  endpoint, same as `/speak` is for sound_machine.

## Where things live

- `gear-box/` — React+TS+Tailwind+daisyUI frontend (Vite).
- `gear-box/server/` — Go+Gin backend. No GORM/SQLite/migrations — this is
  the one deliberate scope-cut from vecna's stack, since there's no
  persistent state worth a database here.
- `gear-box/server/internal/ursus/` — client for the "ursus" wake-word
  chat's ursus calls (see "Chat" above). Not opencode's own API, and not
  vendoring any of [URSUS.md](URSUS.md)'s `super-badger` — just an HTTP
  client for its control-plane routes.
- `gear-box/server/internal/vecna/` — client for "ursus, turn on/off
  ___" device commands (see "Device control" above) — a separate app
  from ursus, reached directly rather than through it.
- `gear-box/firmware/sound_machine/` — the speaker's ESP32-S3 Arduino sketch.
- `gear-box/firmware/mic_listener/` — the mic's ESP32-S3 Arduino sketch.
- `docker-compose.yml` service: `gear-box` — reads `ESP32_HOST` from the
  environment.
- `kubernetes/gear-box-production.yaml` / `kubernetes/gear-box-ingress.yaml`
  — production manifests (see Deployment below).

## Deployment

Same situation as vecna: gear-box needs to run on hardware physically on
the same LAN as the ESP32, so it deploys to **the bw server**
(`192.168.1.91`), which already runs vecna on its own single-node k3s
cluster — not the main cloud cluster.

The actual deploy logic lives in `gear-box/scripts/deploy-local.sh`, which
runs *on* the bw server: pulls, `docker build`s the image from
`gear-box/dockerfile` (which also fetches the Piper binary and a voice
model at build time — see the Dockerfile's comments, and verify the
HuggingFace `piper-voices` URL shape still matches before relying on it in
CI), imports it directly into k3s's containerd with `k3s ctr images
import` (no registry), then applies the manifests and rolls out the new
image. Invoked two ways:

- **By hand**: `gear-box/scripts/deploy-bw-server.sh [branch]` — SSHes in
  and runs `deploy-local.sh` remotely.
- **By CI** (`.github/workflows/production_gear_box.yml`, on push to
  `main`): same reasoning as vecna — no SSH access for CI on a public repo
  controlling physical hardware. It POSTs a shared secret
  (`GEAR_BOX_DEPLOY_TOKEN`, in both the repo's GitHub Actions secrets and a
  local `.env`) to a token-gated webhook on the host (config in
  `gear-box/scripts/hooks.json`, never committed — see
  `hooks.json.example`), which runs `deploy-local.sh`.

`gear-box.charlesragone.com` is reached via the same Cloudflare Tunnel
already running on the host for vecna, pointed at k3s's built-in Traefik on
`localhost:80`. The deploy webhook needs its own tunnel route too
(`deploy-gear-box.charlesragone.com`), pointed at the webhook process.

### Auth: reuses vecna's exact login

`kubernetes/gear-box-ingress.yaml` points its `IngressRoute` at the
**existing** `vecna-basic-auth` Traefik Middleware/Secret from
`kubernetes/vecna-ingress.yaml` — no new Secret is created. The same
username/password that unlocks `vecna.charlesragone.com` unlocks
`gear-box.charlesragone.com`.

### Host setup (external, not in this repo)

On the bw server's own `nixos-config` flake, alongside vecna's existing
`vecna-deploy-webhook` unit: either add gear-box's hook object into that
same `webhook -hooks ... ` invocation's hooks file (simplest — one webhook
process can serve multiple hook ids), or stand up a second
`systemd.services.gear-box-deploy-webhook` unit on its own port. Either way,
add a Cloudflare Tunnel ingress rule for `gear-box.charlesragone.com` (→
`localhost:80`, shared with vecna) and `deploy-gear-box.charlesragone.com`
(→ the webhook port).

## Verification before trusting a deploy

1. **Piper alone**: `piper --model <model> --output-raw --sample_rate 22050 <<< "test" > out.pcm`.
2. **Firmware alone**: flash the rewritten sketch, then
   `curl -X POST --data-binary @out.pcm -H "Content-Type: application/octet-stream" http://<esp32-ip>/speak`
   — confirms the POST handler and playback work, and resolves the
   body-read question flagged above, before any Go code is involved.
3. **mic_listener alone**: flash it, then
   `curl -X POST --data-binary @out.pcm -H "Content-Type: application/octet-stream" -H "X-Token: <MIC_API_TOKEN>" https://gear-box.charlesragone.com/hear`
   to check `/hear` and the forward-to-speaker path independent of the
   mic's own VAD; then talk near the mic and confirm sound_machine plays
   back what you said (and check the mic's Serial log for `speech
   start`/`speech end` lines matching your actual speech, to sanity-check
   `MIC_VAD_RMS_THRESHOLD`).
4. **whisper.cpp alone**: run the baked binary directly against a known
   sample WAV (e.g. whisper.cpp's own `jfk.wav` test file):
   `whisper-cli -m /models/whisper-base.en.bin -f jfk.wav -nt -np --output-json -of -`,
   and `ldd whisper-cli` to confirm no "not found" lines (the
   `libstdc++`/`libgomp` risk noted above) before any Go code is involved.
5. **Resampling + whisper.cpp together, local**: capture a real 22050Hz
   utterance (e.g. the `out.pcm` from step 1, or a real one saved off
   `/hear`), run it through a small one-off Go harness that calls
   `whisper.Resample` + the subprocess, and sanity-check the transcript is
   plausible — catches resampling-ratio bugs before they're hidden behind
   the HTTP layer.
6. **gear-box server, local, against the real device**:
   `ESP32_HOST=<esp32-ip> run-server.sh`, then
   `curl -X POST localhost:8083/api/speak -d '{"text":"hello"}' -H 'Content-Type: application/json'`.
7. **Transcript broadcast, local**: with the server from step 6 still
   running, `curl -N localhost:8083/api/hear-events` in one terminal and
   `curl -X POST --data-binary @out.pcm -H "Content-Type: application/octet-stream" localhost:8083/hear`
   in another — confirm the `curl -N` stream prints a `heard` event with
   the expected transcript/waveform shape, isolating the SSE fan-out path
   from the browser entirely.
8. **Frontend, local**: `run-frontend.sh`, use the real page in a
   browser, trigger `/hear` as in step 7, and confirm the "Listening"
   panel updates without a page refresh. Also open a **second** tab
   *after* sending an utterance and confirm it shows nothing until the
   next one — the explicit zero-backlog check, easy to accidentally break
   later with a well-intentioned "cache the last event" fix.
9. **Container build, local, still against the real device**:
   `docker build -t gear-box:dev -f gear-box/dockerfile gear-box/` then
   `docker run -p 8083:80 -e ESP32_HOST=<esp32-ip> gear-box:dev` — catches
   any Piper-fetch/whisper-fetch/packaging issue before it reaches the bw
   server.
10. Only after 1–9 pass, run `deploy-bw-server.sh` by hand once before
    trusting CI's webhook trigger.
