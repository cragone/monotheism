package main

import (
	"crypto/ed25519"
	"strings"
	"testing"
)

func testKey() ed25519.PrivateKey {
	seed := make([]byte, 32)
	for i := range seed {
		seed[i] = byte(i + 1)
	}
	return ed25519.NewKeyFromSeed(seed)
}

// The same vector is asserted in the TS client (spam/scripts/vector.test.mjs).
func vectorEnvelope() *Envelope {
	e := &Envelope{Type: "post", Target: "", Body: "hello <spam>   é世", TS: 1700000000}
	signEnvelope(testKey(), e)
	return e
}

func TestEnvelopeVector(t *testing.T) {
	e := vectorEnvelope()
	t.Logf("author=%s uid=%s sig=%s", e.Author, e.UID, e.Sig)
	if err := e.Verify(); err != nil {
		t.Fatal(err)
	}
	if e.UID != wantVectorUID || e.Sig != wantVectorSig {
		t.Fatalf("vector mismatch\nuid=%s\nsig=%s", e.UID, e.Sig)
	}
}

func TestEnvelopeTamper(t *testing.T) {
	cases := map[string]func(e *Envelope){
		"body":   func(e *Envelope) { e.Body += "x" },
		"author": func(e *Envelope) { e.Author = strings.Repeat("a", 64) },
		"ts":     func(e *Envelope) { e.TS++ },
		"target": func(e *Envelope) { e.Target = strings.Repeat("b", 64) },
		"sig":    func(e *Envelope) { e.Sig = strings.Repeat("0", 128) },
		"type":   func(e *Envelope) { e.Type = "profile" },
	}
	for name, f := range cases {
		e := vectorEnvelope()
		f(e)
		if e.Verify() == nil {
			t.Errorf("%s tamper not detected", name)
		}
	}
	// a valid signature can't be reused with a recomputed uid by someone else
	e := vectorEnvelope()
	e.Body = "forged"
	e.UID = e.computeUID()
	if e.Verify() == nil {
		t.Error("forged body with recomputed uid verified")
	}
}

func TestEnvelopeProfileLimits(t *testing.T) {
	e := &Envelope{Type: "profile", Username: "alice", DisplayName: "Alice", Home: "a.example", Seq: 1, TS: 1}
	signEnvelope(testKey(), e)
	if err := e.Verify(); err != nil {
		t.Fatal(err)
	}
	e2 := &Envelope{Type: "profile", Username: "bad name!", DisplayName: "x", Home: "a.example", Seq: 1, TS: 1}
	signEnvelope(testKey(), e2)
	if e2.Verify() == nil {
		t.Fatal("bad username accepted")
	}
}
