// Package ursus is a client for super-badger's own control-plane API (see
// URSUS.md) -- a thin wrapper around opencode, not opencode itself -- used
// to run one question through a dedicated, persistent chat session (a
// "station") and get back the model's final answer text.
package ursus

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Client talks to one super-badger server over its Bearer-token-gated API.
type Client struct {
	BaseURL     string
	APIToken    string
	StationName string
	http        *http.Client

	mu        sync.Mutex
	stationID uint
}

func New(baseURL, apiToken, stationName string) *Client {
	return &Client{
		BaseURL:     strings.TrimRight(baseURL, "/"),
		APIToken:    apiToken,
		StationName: stationName,
		// /stations/:id/prompt blocks until the agent finishes its whole
		// turn (session create -> prompt -> wait -> fetch messages,
		// upstream) -- on a local 7B model this can take a while,
		// especially if it reaches for a tool, so this needs real
		// headroom rather than a typical API-call timeout.
		http: &http.Client{Timeout: 90 * time.Second},
	}
}

// promptEvent is the subset of super-badger's translated opencode events
// (see its opencode.Event) this client reads: the assistant's rendered
// text parts. Everything else (tool calls, step/usage accounting, status)
// is ignored -- a voice reply is just the concatenation of these, in
// order, the same thing a human would see as the chat bubble.
//
// Role only ever appears on "msg" events, not on the "part" events that
// carry the actual text (see opencode.FromMessages upstream) -- a "part"
// inherits whichever message's "msg" event most recently preceded it in
// the stream, including the user's own echoed-back prompt, so Role can't
// be read off the part event itself.
type promptEvent struct {
	Type string `json:"type"`
	Role string `json:"role"`
	Kind string `json:"kind"`
	Text string `json:"text"`
}

type promptResponse struct {
	Events []promptEvent `json:"events"`
}

type station struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

type modelRef struct {
	ID string `json:"id"`
}

type provider struct {
	ID     string              `json:"id"`
	Models map[string]modelRef `json:"models"`
}

type providersResponse struct {
	Providers []provider `json:"providers"`
}

// Ask runs question through this client's dedicated station (finding or
// creating it on first use) and returns the agent's final reply: its
// "text" parts concatenated, in order, trimmed.
func (c *Client) Ask(ctx context.Context, question string) (string, error) {
	id, err := c.ensureStation(ctx)
	if err != nil {
		return "", fmt.Errorf("ursus station: %w", err)
	}

	answer, err := c.prompt(ctx, id, question)
	if err == nil {
		return answer, nil
	}
	if !errNotFound(err) {
		return "", err
	}
	// The station was deleted out from under us (by hand, on ursus
	// itself) -- forget the cached ID and recreate it once.
	id, err = c.createStation(ctx)
	if err != nil {
		return "", fmt.Errorf("ursus station: %w", err)
	}
	return c.prompt(ctx, id, question)
}

type notFoundError struct{ msg string }

func (e *notFoundError) Error() string { return e.msg }
func errNotFound(err error) bool {
	_, ok := err.(*notFoundError)
	return ok
}

func (c *Client) prompt(ctx context.Context, stationID uint, question string) (string, error) {
	// Nudged to be TTS-and-smart-speaker friendly: this model is opencode's
	// general "build" agent (full tool/shell access, see station.go's
	// Create), not a plain chat endpoint, so without steering it will
	// happily answer in markdown, code fences, or multi-paragraph prose --
	// none of which plays nicely read aloud through sound_machine, and
	// piper.MaxTextChars (200) would just reject anything long anyway.
	text := "You are a voice assistant answering through a smart speaker. " +
		"Reply in one or two short, natural spoken sentences, under 200 " +
		"characters total -- no markdown, code, or lists -- and only use " +
		"tools if the question truly requires it.\n\nQuestion: " + question

	body, _ := json.Marshal(map[string]string{"text": text})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		fmt.Sprintf("%s/stations/%d/prompt", c.BaseURL, stationID), bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	c.authorize(req)

	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("prompt station: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		c.mu.Lock()
		c.stationID = 0
		c.mu.Unlock()
		return "", &notFoundError{msg: fmt.Sprintf("station %d not found", stationID)}
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("ursus returned status %d", resp.StatusCode)
	}

	var out promptResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("decode prompt response: %w", err)
	}

	var answer strings.Builder
	role := ""
	for _, e := range out.Events {
		if e.Type == "msg" {
			role = e.Role
			continue
		}
		if role == "assistant" && e.Type == "part" && e.Kind == "text" {
			answer.WriteString(e.Text)
		}
	}
	reply := strings.TrimSpace(answer.String())
	if reply == "" {
		return "", fmt.Errorf("ursus gave no text reply")
	}
	return reply, nil
}

func (c *Client) authorize(req *http.Request) {
	if c.APIToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIToken)
	}
}

// ensureStation returns this client's station ID, finding an existing one
// by name or creating it on first use. Cached after that -- stations are
// effectively permanent, so there's no need to re-list on every question.
func (c *Client) ensureStation(ctx context.Context) (uint, error) {
	c.mu.Lock()
	id := c.stationID
	c.mu.Unlock()
	if id != 0 {
		return id, nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/stations", nil)
	if err != nil {
		return 0, err
	}
	c.authorize(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("list stations: %w", err)
	}
	var stations []station
	err = json.NewDecoder(resp.Body).Decode(&stations)
	resp.Body.Close()
	if err != nil {
		return 0, fmt.Errorf("decode stations: %w", err)
	}
	for _, s := range stations {
		if s.Name == c.StationName {
			c.mu.Lock()
			c.stationID = s.ID
			c.mu.Unlock()
			return s.ID, nil
		}
	}

	return c.createStation(ctx)
}

func (c *Client) createStation(ctx context.Context) (uint, error) {
	providerID, modelID, err := c.firstProviderModel(ctx)
	if err != nil {
		return 0, err
	}

	body, _ := json.Marshal(map[string]string{
		"name":        c.StationName,
		"provider_id": providerID,
		"model_id":    modelID,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/stations", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	c.authorize(req)

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("create station: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return 0, fmt.Errorf("create station: status %d", resp.StatusCode)
	}

	var st station
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return 0, fmt.Errorf("decode created station: %w", err)
	}
	c.mu.Lock()
	c.stationID = st.ID
	c.mu.Unlock()
	return st.ID, nil
}

// firstProviderModel picks ursus's first configured provider/model rather
// than hardcoding "llama.cpp"/"ursus-local" -- there's only ever one in
// practice (a single local llama.cpp instance, see URSUS.md) -- so gear-box
// doesn't need a code change if that ever does.
func (c *Client) firstProviderModel(ctx context.Context) (string, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/providers", nil)
	if err != nil {
		return "", "", err
	}
	c.authorize(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("list providers: %w", err)
	}
	defer resp.Body.Close()

	var out providersResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", "", fmt.Errorf("decode providers: %w", err)
	}
	for _, p := range out.Providers {
		for modelID := range p.Models {
			return p.ID, modelID, nil
		}
	}
	return "", "", fmt.Errorf("no providers configured on ursus")
}
