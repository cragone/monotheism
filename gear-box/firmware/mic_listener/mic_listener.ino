#include <WiFi.h>
#include <WiFiClientSecure.h>
#include <HTTPClient.h>
#include <math.h>
#include "mic.h"
#include "mic_config.h"
#include "secrets.h"

// Captures an utterance (RMS-threshold VAD, see mic_config.h) and POSTs it
// to gear-box's /hear endpoint as raw PCM -- mono, 16-bit signed
// little-endian, MIC_SAMPLE_RATE Hz, where it's transcribed and (if it
// contains the wake word) turned into a question for ursus.
//
// Two utterance buffers, not one: sendUtterance's HTTP POST runs on its
// own task (uploadTask below), not inline in loop(), specifically so
// capturing the *next* utterance never has to wait on the *previous*
// one's upload. That used to run inline here, which meant loop() stopped
// calling micRead() for the whole HTTP round trip (up to ~90s worst case,
// one retry at a 45s timeout each) -- during which mic.cpp's ring buffer
// fills and starts silently dropping incoming audio, i.e. the mic goes
// deaf exactly while gear-box is busiest. Both buffers are allocated once
// from PSRAM at startup and reused forever -- same anti-fragmentation
// reasoning as speakRing/micRing elsewhere in this codebase.
static uint8_t *utteranceBuf[2] = {nullptr, nullptr};
static volatile bool bufferBusy[2] = {false, false};
static int activeBuf = 0; // index loop() is currently filling
static size_t utteranceLen = 0;
static bool speaking = false;
static unsigned long speechStartedAt = 0;
static unsigned long lastLoudAt = 0;

struct UploadJob {
  int bufIndex;
  size_t len;
};
static QueueHandle_t uploadQueue = nullptr;

static void connectWiFi() {
  WiFi.mode(WIFI_STA);
  // Default modem-sleep power save only wakes the radio at the AP's
  // beacon/DTIM interval, which measured as 26-230ms of jitter and
  // occasional dropped connects to gear-box on this specific network --
  // made worse by the I2S capture task on the other core competing for
  // scheduling. Trading a bit more power draw for a radio that's always
  // listening fixes both.
  WiFi.setSleep(false);
  WiFi.begin(WIFI_SSID, WIFI_PASS);
  Serial.print("Connecting to WiFi");
  unsigned long start = millis();
  while (WiFi.status() != WL_CONNECTED && millis() - start < 20000) {
    delay(300);
    Serial.print(".");
  }
  Serial.println();
  if (WiFi.status() == WL_CONNECTED) {
    Serial.print("WiFi connected, IP: ");
    Serial.println(WiFi.localIP());
  } else {
    Serial.println("WiFi not connected yet, will keep retrying in loop()");
  }
}

// GEARBOX_HOST is gear-box's public hostname (reached through the same
// Cloudflare Tunnel + Traefik path-scoped carve-out as a browser hitting
// gear-box.charlesragone.com/hear directly, see gear-box-ingress.yaml) --
// not the LAN NodePort this used to hit. The mic's direct LAN connects to
// that NodePort were reliably refused for reasons that looked like
// router-level device isolation (ICMP to it was clean, other LAN clients
// reached it fine, only this device's outbound TCP connects there failed),
// so this routes around the LAN entirely instead of fighting that.
// setInsecure() skips certificate validation -- pragmatic for a
// constrained device reaching through Cloudflare's edge rather than
// pinning/rotating a CA cert, at the cost of not verifying who's on the
// other end of the TLS handshake. MIC_API_TOKEN is what actually gates
// this now that it's reachable from the public internet, not the TLS
// session itself.
//
// This house's WiFi is documented elsewhere in this codebase as middling
// and occasionally flaky (see esp32.Client.Speak's own retry-once, on the
// other leg of this same round trip) -- one retry on a dropped connection
// shouldn't fail the whole utterance.
static int sendUtteranceOnce(const uint8_t *pcm, size_t len) {
  WiFiClientSecure client;
  client.setInsecure();

  HTTPClient http;
  String url = String("https://") + GEARBOX_HOST + "/hear";
  http.begin(client, url);
  // 15s (the old LAN-only value) wasn't enough once this goes out over the
  // internet and back through Cloudflare instead of one LAN hop -- a real
  // utterance upload got HTTPC_ERROR_READ_TIMEOUT (-11) at 15s despite the
  // TCP/TLS connect and the upload itself succeeding. gear-box's own
  // response can also be delayed by its push to sound_machine internally
  // (esp32.Client.Speak retries once with up to a 30s timeout per attempt
  // before Hear replies), so this needs real margin on top of normal
  // network overhead, not just enough for a fast LAN round trip.
  http.setTimeout(45000);
  http.addHeader("Content-Type", "application/octet-stream");
  if (strlen(GEARBOX_API_TOKEN) > 0) {
    http.addHeader("X-Token", GEARBOX_API_TOKEN);
  }

  int status = http.POST((uint8_t *)pcm, len);
  http.end();
  return status;
}

static void sendUtterance(const uint8_t *pcm, size_t len) {
  int status = sendUtteranceOnce(pcm, len);
  if (status != HTTP_CODE_OK) {
    Serial.printf("send failed (status=%d, %s), rssi=%d, retrying once\n", status,
                  HTTPClient::errorToString(status).c_str(), (int)WiFi.RSSI());
    delay(1000);
    status = sendUtteranceOnce(pcm, len);
  }
  Serial.printf("sent %u bytes to gear-box, status=%d\n", (unsigned)len, status);
}

// uploadTask runs sendUtterance off the main loop (see the doc above
// utteranceBuf) so capturing the next utterance is never blocked on the
// previous one's HTTP round trip. Clears bufferBusy only after the upload
// actually finishes -- that's what tells loop() a buffer is safe to reuse.
static void uploadTask(void *param) {
  (void)param;
  UploadJob job;
  for (;;) {
    if (xQueueReceive(uploadQueue, &job, portMAX_DELAY) == pdTRUE) {
      sendUtterance(utteranceBuf[job.bufIndex], job.len);
      bufferBusy[job.bufIndex] = false;
    }
  }
}

void setup() {
  Serial.begin(115200);
  delay(200);

  for (int i = 0; i < 2; i++) {
    utteranceBuf[i] = (uint8_t *)heap_caps_malloc(MIC_VAD_MAX_BYTES, MALLOC_CAP_SPIRAM);
    if (!utteranceBuf[i]) {
      Serial.println("failed to allocate utterance buffer from PSRAM");
      while (true) delay(1000);
    }
  }

  uploadQueue = xQueueCreate(1, sizeof(UploadJob));
  if (!uploadQueue) {
    Serial.println("failed to create upload queue");
    while (true) delay(1000);
  }
  xTaskCreatePinnedToCore(uploadTask, "upload", 8192, nullptr, 4, nullptr, 0);

  if (!micInit()) {
    Serial.println("mic init failed");
    while (true) delay(1000);
  }
  micStart();

  connectWiFi();
  Serial.println("listening");
}

void loop() {
  static int16_t buf[MIC_READ_FRAMES];

  static unsigned long lastWifiCheck = 0;
  if (millis() - lastWifiCheck > 15000) {
    lastWifiCheck = millis();
    wl_status_t st = WiFi.status();
    if (st == WL_DISCONNECTED || st == WL_CONNECTION_LOST || st == WL_CONNECT_FAILED || st == WL_NO_SSID_AVAIL) {
      Serial.printf("WiFi status %d, reconnecting...\n", (int)st);
      WiFi.reconnect();
    }
  }

  size_t n = micRead(buf, MIC_READ_FRAMES);
  if (n == 0) {
    delay(2);
    return;
  }

  double sumSquares = 0;
  for (size_t i = 0; i < n; i++) {
    sumSquares += (double)buf[i] * (double)buf[i];
  }
  double rms = sqrt(sumSquares / n);

#if MIC_LEVEL_PRINT_MS > 0
  // Live level meter on Serial (115200). Peak/RMS are over everything read
  // since the last print, not just this chunk.
  static int peakSince = 0;
  static double sumSqSince = 0;
  static size_t countSince = 0;
  static unsigned long lastLevelPrint = 0;
  for (size_t i = 0; i < n; i++) {
    int a = buf[i] < 0 ? -(int)buf[i] : (int)buf[i];
    if (a > peakSince) peakSince = a;
  }
  sumSqSince += sumSquares;
  countSince += n;
  if (millis() - lastLevelPrint >= MIC_LEVEL_PRINT_MS) {
    lastLevelPrint = millis();
    int rmsSince = (int)sqrt(sumSqSince / countSince);
    int bar = peakSince * 40 / 32767;
    char barStr[42];
    for (int i = 0; i < 40; i++) barStr[i] = i < bar ? '#' : ' ';
    barStr[40] = 0;
    Serial.printf("peak=%5d rms=%5d |%s|\n", peakSince, rmsSince, barStr);
    peakSince = 0;
    sumSqSince = 0;
    countSince = 0;
  }
#endif

  bool loud = rms > MIC_VAD_RMS_THRESHOLD;

  if (loud) {
    if (!speaking) {
      speaking = true;
      utteranceLen = 0;
      speechStartedAt = millis();
      Serial.println("speech start");
    }
    lastLoudAt = millis();
  }

  if (speaking) {
    size_t bytesIn = n * sizeof(int16_t);
    size_t room = MIC_VAD_MAX_BYTES - utteranceLen;
    size_t toCopy = bytesIn < room ? bytesIn : room;
    memcpy(utteranceBuf[activeBuf] + utteranceLen, (const uint8_t *)buf, toCopy);
    utteranceLen += toCopy;

    bool silenceTimedOut = millis() - lastLoudAt > MIC_VAD_SILENCE_MS;
    bool full = utteranceLen >= MIC_VAD_MAX_BYTES;

    if (silenceTimedOut || full) {
      speaking = false;
      unsigned long durationMs = millis() - speechStartedAt;

      if (durationMs >= MIC_VAD_MIN_UTTERANCE_MS && utteranceLen > 0) {
        Serial.printf("speech end: %lums, %u bytes\n", durationMs, (unsigned)utteranceLen);
        int otherBuf = 1 - activeBuf;
        if (WiFi.status() != WL_CONNECTED) {
          Serial.println("WiFi down, dropping utterance");
        } else if (bufferBusy[otherBuf]) {
          // The other buffer is still mid-upload from a previous
          // utterance -- this one would have nowhere safe to go next, so
          // it's dropped rather than risking a torn/overwritten buffer.
          // Only happens if speech starts again within the previous
          // upload's round trip, which the whole point of this
          // double-buffering was to make rare, not impossible.
          Serial.println("previous upload still in flight, dropping this utterance");
        } else {
          bufferBusy[activeBuf] = true;
          UploadJob job = {activeBuf, utteranceLen};
          xQueueSend(uploadQueue, &job, 0);
          activeBuf = otherBuf;
        }
      } else {
        Serial.println("speech too short, dropped");
      }
      utteranceLen = 0;
    }
  }
}
