package ursus

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// fakeSuperBadger is a minimal stand-in for super-badger's own HTTP API
// (see server/api/api.go upstream), just the three routes Client uses.
type fakeSuperBadger struct {
	stations  []station
	nextID    uint
	providers providersResponse
	// promptEvents is returned verbatim from every /prompt call -- tests
	// set this to whatever shape they want to exercise.
	promptEvents []promptEvent
}

func (f *fakeSuperBadger) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/stations":
			json.NewEncoder(w).Encode(f.stations)
		case r.Method == http.MethodPost && r.URL.Path == "/stations":
			f.nextID++
			var body struct{ Name string }
			json.NewDecoder(r.Body).Decode(&body)
			st := station{ID: f.nextID, Name: body.Name}
			f.stations = append(f.stations, st)
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(st)
		case r.Method == http.MethodGet && r.URL.Path == "/providers":
			json.NewEncoder(w).Encode(f.providers)
		case r.Method == http.MethodPost && r.URL.Path == "/stations/2/prompt" || r.Method == http.MethodPost && r.URL.Path == "/stations/1/prompt":
			json.NewEncoder(w).Encode(promptResponse{Events: f.promptEvents})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func newTestClient(t *testing.T, f *fakeSuperBadger) *Client {
	t.Helper()
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	return New(srv.URL, "test-token", "gear-box-voice")
}

// Regression test for a real bug: super-badger's "part"/"text" events
// appear for BOTH the user's echoed-back prompt and the assistant's reply
// (see opencode.FromMessages upstream) -- only the "msg" event's Role
// says which is which. An earlier version of Ask concatenated every
// "part"/"text" event regardless of role, so it returned the user's own
// prompt back as the "answer".
func TestAskOnlyUsesAssistantTextParts(t *testing.T) {
	f := &fakeSuperBadger{
		stations:  []station{{ID: 1, Name: "gear-box-voice"}},
		providers: providersResponse{Providers: []provider{{ID: "llama.cpp", Models: map[string]modelRef{"ursus-local": {ID: "ursus-local"}}}}},
		promptEvents: []promptEvent{
			{Type: "msg", Role: "user"},
			{Type: "part", Kind: "text", Text: "the user's own echoed prompt"},
			{Type: "msg", Role: "assistant"},
			{Type: "part", Kind: "text", Text: "the real answer"},
			{Type: "part", Kind: "step"}, // no Text -- would be a no-op even unfiltered
			{Type: "msg", Role: "assistant"},
		},
	}
	c := newTestClient(t, f)

	answer, err := c.Ask(context.Background(), "question")
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if answer != "the real answer" {
		t.Fatalf("expected the assistant's reply only, got %q", answer)
	}
}

// Multiple assistant "part"/"text" events (e.g. a reply streamed/stored as
// more than one part) should be concatenated in order, not just the last
// one kept.
func TestAskConcatenatesMultipleAssistantTextParts(t *testing.T) {
	f := &fakeSuperBadger{
		stations:  []station{{ID: 1, Name: "gear-box-voice"}},
		providers: providersResponse{Providers: []provider{{ID: "llama.cpp", Models: map[string]modelRef{"ursus-local": {ID: "ursus-local"}}}}},
		promptEvents: []promptEvent{
			{Type: "msg", Role: "assistant"},
			{Type: "part", Kind: "text", Text: "two "},
			{Type: "part", Kind: "text", Text: "plus two "},
			{Type: "part", Kind: "text", Text: "is four"},
			{Type: "msg", Role: "assistant"},
		},
	}
	c := newTestClient(t, f)

	answer, err := c.Ask(context.Background(), "what is two plus two")
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if answer != "two plus two is four" {
		t.Fatalf("expected concatenated parts, got %q", answer)
	}
}

func TestAskCreatesStationOnFirstUse(t *testing.T) {
	f := &fakeSuperBadger{
		stations:  nil,
		providers: providersResponse{Providers: []provider{{ID: "llama.cpp", Models: map[string]modelRef{"ursus-local": {ID: "ursus-local"}}}}},
		promptEvents: []promptEvent{
			{Type: "msg", Role: "assistant"},
			{Type: "part", Kind: "text", Text: "hi"},
			{Type: "msg", Role: "assistant"},
		},
	}
	c := newTestClient(t, f)

	if _, err := c.Ask(context.Background(), "hello"); err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if len(f.stations) != 1 || f.stations[0].Name != "gear-box-voice" {
		t.Fatalf("expected a station named %q to be created, got %+v", "gear-box-voice", f.stations)
	}
}

func TestAskReusesExistingStationByName(t *testing.T) {
	f := &fakeSuperBadger{
		stations: []station{{ID: 1, Name: "gear-box-voice"}},
		promptEvents: []promptEvent{
			{Type: "msg", Role: "assistant"},
			{Type: "part", Kind: "text", Text: "hi"},
			{Type: "msg", Role: "assistant"},
		},
	}
	c := newTestClient(t, f)

	if _, err := c.Ask(context.Background(), "hello"); err != nil {
		t.Fatalf("Ask: %v", err)
	}
	// Only the one pre-existing station -- no second (create) call.
	if len(f.stations) != 1 {
		t.Fatalf("expected the existing station to be reused, not recreated, got %+v", f.stations)
	}
}

func TestAskErrorsWhenNoAssistantTextReply(t *testing.T) {
	f := &fakeSuperBadger{
		stations: []station{{ID: 1, Name: "gear-box-voice"}},
		promptEvents: []promptEvent{
			{Type: "msg", Role: "assistant"},
			{Type: "part", Kind: "tool"},
			{Type: "msg", Role: "assistant"},
		},
	}
	c := newTestClient(t, f)

	if _, err := c.Ask(context.Background(), "hello"); err == nil {
		t.Fatal("expected an error when the assistant gave no text reply")
	}
}
