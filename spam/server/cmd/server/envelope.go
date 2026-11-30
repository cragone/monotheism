package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"
)

// A signed Envelope is the unit of content in spam: a post, like, follow,
// delete, or profile, signed by the author's Ed25519 key in the browser. The
// uid is sha256 of the canonical bytes, so it is a global, node-independent
// id, and the signature (over the uid) lets any node verify authorship.
//
// Canonical bytes: fields joined by "\n"; string fields are hex(utf8) so
// there is no escaping ambiguity between Go and JS; author is already hex.
//
//	"spam/v1" type author target body username display_name bio home seq ts
const envVersion = "spam/v1"

type Envelope struct {
	Type        string `json:"type"`
	Author      string `json:"author"`
	Target      string `json:"target,omitempty"` // post: parent uid; like/delete: post uid; follow: pubkey
	Body        string `json:"body,omitempty"`
	Username    string `json:"username,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	Bio         string `json:"bio,omitempty"`
	Home        string `json:"home,omitempty"`
	Seq         int64  `json:"seq,omitempty"`
	TS          int64  `json:"ts"`
	UID         string `json:"uid"`
	Sig         string `json:"sig"`
}

func hx(s string) string { return hex.EncodeToString([]byte(s)) }

func (e *Envelope) canonical() []byte {
	return []byte(strings.Join([]string{
		envVersion, hx(e.Type), e.Author, hx(e.Target), hx(e.Body), hx(e.Username),
		hx(e.DisplayName), hx(e.Bio), hx(e.Home),
		strconv.FormatInt(e.Seq, 10), strconv.FormatInt(e.TS, 10),
	}, "\n"))
}

func (e *Envelope) computeUID() string {
	h := sha256.Sum256(e.canonical())
	return hex.EncodeToString(h[:])
}

// signEnvelope fills uid and sig (used by tests; the real signer is the browser).
func signEnvelope(priv ed25519.PrivateKey, e *Envelope) {
	e.Author = hex.EncodeToString(priv.Public().(ed25519.PublicKey))
	e.UID = e.computeUID()
	e.Sig = hex.EncodeToString(ed25519.Sign(priv, []byte(e.UID)))
}

var errEnv = errors.New("invalid envelope")

func isHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// Verify checks structure, field limits, uid and signature.
func (e *Envelope) Verify() error {
	if !isHex(e.Author, 64) || !isHex(e.UID, 64) || !isHex(e.Sig, 128) {
		return errEnv
	}
	if e.TS <= 0 {
		return errEnv
	}
	switch e.Type {
	case "post":
		n := utf8.RuneCountInString(e.Body)
		if n < 1 || n > 500 || (e.Target != "" && !isHex(e.Target, 64)) {
			return errEnv
		}
	case "like", "unlike", "dislike", "undislike", "delete":
		if !isHex(e.Target, 64) || e.Body != "" {
			return errEnv
		}
	case "follow", "unfollow":
		if !isHex(e.Target, 64) || e.Target == e.Author || e.Body != "" {
			return errEnv
		}
	case "profile":
		if e.Seq <= 0 || e.Home == "" || len(e.Home) > 255 ||
			utf8.RuneCountInString(e.DisplayName) < 1 || utf8.RuneCountInString(e.DisplayName) > 40 || utf8.RuneCountInString(e.Bio) > 160 || !usernameRe.MatchString(e.Username) {
			return errEnv
		}
	default:
		return errEnv
	}
	if e.Type != "post" && e.Type != "profile" && e.Body != "" {
		return errEnv
	}
	if e.computeUID() != e.UID {
		return errEnv
	}
	pub, _ := hex.DecodeString(e.Author)
	sig, _ := hex.DecodeString(e.Sig)
	if !ed25519.Verify(pub, []byte(e.UID), sig) {
		return errEnv
	}
	return nil
}
