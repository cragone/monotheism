package main

import (
	"crypto/ed25519"
	"encoding/hex"
	"testing"
	"time"
)

func newUser(t *testing.T, s *Server, n byte, name string) ed25519.PrivateKey {
	t.Helper()
	seed := make([]byte, 32)
	seed[0], seed[1] = n, 7
	k := ed25519.NewKeyFromSeed(seed)
	if _, err := s.applyLocal(profileEvent(k, name, s.cfg.Host), s.cfg.Host, "1.1.1."+name); err != nil {
		t.Fatalf("profile %s: %v", name, err)
	}
	return k
}

func event(t *testing.T, s *Server, k ed25519.PrivateKey, typ, target, body string, ts int64) *apiErr {
	t.Helper()
	e := &Envelope{Type: typ, Target: target, Body: body, TS: ts}
	signEnvelope(k, e)
	if err := e.Verify(); err != nil {
		t.Fatalf("%s failed verification: %v", typ, err)
	}
	_, aerr := s.applyLocal(e, s.cfg.Host, "ip")
	return aerr
}

func counts(t *testing.T, s *Server, uid, viewer string) (likes, dislikes int, liked, disliked bool) {
	t.Helper()
	id, ok := s.postIDByUID(uid)
	if !ok {
		t.Fatal("post missing")
	}
	p, err := s.postByID(id, viewer)
	if err != nil || p == nil {
		t.Fatalf("postByID: %v", err)
	}
	return p.Likes, p.Dislikes, p.Liked, p.Disliked
}

func TestLikesAndDislikesAreSeparate(t *testing.T) {
	s, _ := testServer(t, Config{Host: "a.example"})
	alice, bob, carol := newUser(t, s, 1, "alice"), newUser(t, s, 2, "bob"), newUser(t, s, 3, "carol")
	pubOf := func(k ed25519.PrivateKey) string { return hexKey(k) }
	now := time.Now().Unix()

	e := &Envelope{Type: "post", Body: "hello", TS: now}
	signEnvelope(alice, e)
	if _, aerr := s.applyLocal(e, s.cfg.Host, "ip"); aerr != nil {
		t.Fatal(aerr)
	}
	uid := e.UID

	// bob likes, carol dislikes: counted separately, never combined
	if aerr := event(t, s, bob, "like", uid, "", now); aerr != nil {
		t.Fatal(aerr)
	}
	if aerr := event(t, s, carol, "dislike", uid, "", now); aerr != nil {
		t.Fatal(aerr)
	}
	if l, d, _, _ := counts(t, s, uid, ""); l != 1 || d != 1 {
		t.Fatalf("want 1 like and 1 dislike, got %d and %d", l, d)
	}
	if l, d, liked, disliked := counts(t, s, uid, pubOf(bob)); l != 1 || d != 1 || !liked || disliked {
		t.Fatalf("bob's view wrong: %d %d liked=%v disliked=%v", l, d, liked, disliked)
	}
	if _, _, liked, disliked := counts(t, s, uid, pubOf(carol)); liked || !disliked {
		t.Fatal("carol's view wrong")
	}

	// bob changes his mind: his like moves to a dislike (one reaction per person)
	if aerr := event(t, s, bob, "dislike", uid, "", now+1); aerr != nil {
		t.Fatal(aerr)
	}
	if l, d, liked, disliked := counts(t, s, uid, pubOf(bob)); l != 0 || d != 2 || liked || !disliked {
		t.Fatalf("after switching: likes=%d dislikes=%d liked=%v disliked=%v", l, d, liked, disliked)
	}
	// and back again
	if aerr := event(t, s, bob, "like", uid, "", now+2); aerr != nil {
		t.Fatal(aerr)
	}
	if l, d, _, _ := counts(t, s, uid, ""); l != 1 || d != 1 {
		t.Fatalf("after switching back: %d likes %d dislikes", l, d)
	}
	// undo removes only that reaction
	if aerr := event(t, s, bob, "unlike", uid, "", now+3); aerr != nil {
		t.Fatal(aerr)
	}
	if l, d, _, _ := counts(t, s, uid, ""); l != 0 || d != 1 {
		t.Fatalf("after unlike: %d likes %d dislikes", l, d)
	}
	if aerr := event(t, s, carol, "undislike", uid, "", now+3); aerr != nil {
		t.Fatal(aerr)
	}
	if l, d, _, _ := counts(t, s, uid, ""); l != 0 || d != 0 {
		t.Fatalf("after undislike: %d %d", l, d)
	}
}

// Federation can deliver a person's reactions out of order; the newest must win.
func TestReactionOrderingIsTimestampBased(t *testing.T) {
	s, _ := testServer(t, Config{Host: "a.example"})
	alice, bob := newUser(t, s, 1, "alice"), newUser(t, s, 2, "bob")
	now := time.Now().Unix()
	e := &Envelope{Type: "post", Body: "x", TS: now}
	signEnvelope(alice, e)
	s.applyLocal(e, s.cfg.Host, "ip")

	// the newer dislike arrives first, then a stale like: the like must not resurrect
	if aerr := event(t, s, bob, "dislike", e.UID, "", now); aerr != nil {
		t.Fatal(aerr)
	}
	stale := &Envelope{Type: "like", Target: e.UID, TS: now - 100}
	signEnvelope(bob, stale)
	if aerr := s.storeLike(stale, true); aerr != nil {
		t.Fatal(aerr)
	}
	if l, d, _, _ := counts(t, s, e.UID, ""); l != 0 || d != 1 {
		t.Fatalf("stale like overrode newer dislike: %d likes %d dislikes", l, d)
	}
}

func TestEnvelopeAcceptsDislike(t *testing.T) {
	for _, typ := range []string{"dislike", "undislike"} {
		e := &Envelope{Type: typ, Target: "ab" + string(make([]byte, 0)) + "cd" + hexPad(60), TS: 1}
		signEnvelope(testKey(), e)
		if err := e.Verify(); err != nil {
			t.Errorf("%s rejected: %v", typ, err)
		}
		e.Body = "not allowed"
		e.UID = e.computeUID()
		if e.Verify() == nil {
			t.Errorf("%s with a body accepted", typ)
		}
	}
}

func hexKey(k ed25519.PrivateKey) string { return hexEncode(k.Public().(ed25519.PublicKey)) }

func hexPad(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = 'a'
	}
	return string(b)
}
func hexEncode(b []byte) string { return hex.EncodeToString(b) }
