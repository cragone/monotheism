package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func testServer(t *testing.T, cfg Config) (*Server, http.Handler) {
	t.Helper()
	if cfg.Blocked == nil {
		cfg.Blocked = map[string]bool{}
	}
	if cfg.BlockedKeys == nil {
		cfg.BlockedKeys = map[string]bool{}
	}
	db, err := openDB(filepath.Join(t.TempDir(), "t.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{db: db, limiter: newLimiter(), nonces: newNonceCache(), dataDir: t.TempDir(), cfg: cfg, fed: newFedClient(false)}
	mux := http.NewServeMux()
	s.routes(mux)
	return s, securityHeaders(mux)
}

// signedReq builds a request signed exactly like the browser client does.
func signedReq(priv ed25519.PrivateKey, method, path, host string, body any) *http.Request {
	var payload []byte
	if body != nil {
		payload, _ = json.Marshal(body)
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	nonce := strconv.FormatInt(time.Now().UnixNano(), 16)
	bh := sha256.Sum256(payload)
	msg := method + "\n" + path + "\n" + ts + "\n" + nonce + "\n" + host + "\n" + hex.EncodeToString(bh[:])
	r := httptest.NewRequest(method, path, bytes.NewReader(payload))
	r.Host = host
	r.Header.Set("X-Spam-Key", hex.EncodeToString(priv.Public().(ed25519.PublicKey)))
	r.Header.Set("X-Spam-Ts", ts)
	r.Header.Set("X-Spam-Nonce", nonce)
	r.Header.Set("X-Spam-Sig", hex.EncodeToString(ed25519.Sign(priv, []byte(msg))))
	return r
}

func profileEvent(priv ed25519.PrivateKey, name, home string) *Envelope {
	e := &Envelope{Type: "profile", Username: name, DisplayName: name, Home: home, Seq: time.Now().UnixMilli(), TS: time.Now().Unix()}
	signEnvelope(priv, e)
	return e
}

func TestRequestBoundToNodeHost(t *testing.T) {
	_, h := testServer(t, Config{Host: "a.example"})
	priv := testKey()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, signedReq(priv, "GET", "/api/me", "a.example", nil))
	if rec.Code != 200 {
		t.Fatalf("request signed for this node rejected: %d %s", rec.Code, rec.Body)
	}
	// same key, same request signed for another node must not be accepted here
	rec = httptest.NewRecorder()
	r := signedReq(priv, "GET", "/api/me", "b.example", nil)
	r.Host = "a.example" // attacker forwards it to node A
	h.ServeHTTP(rec, r)
	if rec.Code != 401 {
		t.Fatalf("replay of a request meant for another node got %d", rec.Code)
	}
	// and a client lying about the Host header can't flip the audience when PUBLIC_URL is set
	rec = httptest.NewRecorder()
	r = signedReq(priv, "GET", "/api/me", "evil.example", nil)
	h.ServeHTTP(rec, r)
	if rec.Code != 401 {
		t.Fatalf("request for foreign host accepted: %d", rec.Code)
	}
}

func TestForwardedIPOnlyTrustedBehindProxy(t *testing.T) {
	s, _ := testServer(t, Config{})
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "203.0.113.9:5555"
	r.Header.Set("CF-Connecting-IP", "1.2.3.4")
	r.Header.Set("X-Forwarded-For", "5.6.7.8")
	if got := s.clientIP(r); got != "203.0.113.9" {
		t.Fatalf("spoofable header trusted: %s", got)
	}
	s.cfg.TrustProxy = true
	if got := s.clientIP(r); got != "1.2.3.4" {
		t.Fatalf("trusted proxy header ignored: %s", got)
	}
}

func TestBlockedKeyAndSignupLimit(t *testing.T) {
	bad := testKey()
	badHex := hex.EncodeToString(bad.Public().(ed25519.PublicKey))
	s, h := testServer(t, Config{Host: "a.example", BlockedKeys: map[string]bool{badHex: true}})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, signedReq(bad, "POST", "/api/events", "a.example", profileEvent(bad, "mallory", "a.example")))
	if rec.Code != 403 {
		t.Fatalf("blocked key could claim a profile: %d", rec.Code)
	}
	// a federated event from a blocked key is refused before anything is stored
	e := &Envelope{Type: "post", Body: "x", TS: time.Now().Unix()}
	signEnvelope(bad, e)
	if s.ingestEvent(e) == nil {
		t.Fatal("blocked remote author accepted")
	}

	// per-address signup limit (10/hour)
	for i := 0; i < 12; i++ {
		seed := make([]byte, 32)
		seed[0], seed[1] = byte(i+1), 99
		k := ed25519.NewKeyFromSeed(seed)
		rec = httptest.NewRecorder()
		r := signedReq(k, "POST", "/api/events", "a.example", profileEvent(k, "user"+strconv.Itoa(i), "a.example"))
		r.RemoteAddr = "198.51.100.7:1000"
		h.ServeHTTP(rec, r)
		if i < 10 && rec.Code != 200 {
			t.Fatalf("signup %d rejected: %d %s", i, rec.Code, rec.Body)
		}
		if i >= 10 && rec.Code != 429 {
			t.Fatalf("signup %d not rate limited: %d", i, rec.Code)
		}
	}
}

func TestSecurityHeaders(t *testing.T) {
	_, h := testServer(t, Config{})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/health", nil))
	for _, k := range []string{"Content-Security-Policy", "X-Content-Type-Options", "X-Frame-Options", "Referrer-Policy"} {
		if rec.Header().Get(k) == "" {
			t.Errorf("missing %s", k)
		}
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !bytes.Contains([]byte(csp), []byte("frame-ancestors 'none'")) || bytes.Contains([]byte(csp), []byte("script-src 'self' 'unsafe")) {
		t.Errorf("weak csp: %s", csp)
	}
}
