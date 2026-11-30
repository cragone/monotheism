package main

import (
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds node settings, all from the environment.
//
//	PUBLIC_URL               https://spam.example.com (required to federate)
//	FEDERATION               on|off (default: on iff PUBLIC_URL is set)
//	OWNER_PUBKEY             single-user node: only this key may claim a profile
//	BLOCKED_HOSTS            comma-separated hosts we never talk to or accept from
//	ALLOW_PRIVATE_FEDERATION dev only: allow http + private/loopback peers
//	BLOCKED_PUBKEYS          comma-separated hex public keys refused everywhere
//	TRUSTED_PROXY            1 when behind a proxy that sets CF-Connecting-IP /
//	                         X-Forwarded-For; otherwise those headers are ignored
//	FED_POLL_SECONDS         how often to pull followed remote users (default 60)
type Config struct {
	PublicURL    string
	Host         string // host[:port] of PUBLIC_URL, "" if unset
	Federation   bool
	OwnerPubkey  string
	Blocked      map[string]bool
	BlockedKeys  map[string]bool
	TrustProxy   bool
	AllowPrivate bool
	PollEvery    time.Duration
}

func loadConfig() Config {
	c := Config{Blocked: map[string]bool{}, BlockedKeys: map[string]bool{}, PollEvery: 60 * time.Second}
	if u, err := url.Parse(env("PUBLIC_URL", "")); err == nil && u.Host != "" {
		c.PublicURL, c.Host = strings.TrimRight(u.String(), "/"), strings.ToLower(u.Host)
	}
	c.Federation = c.Host != "" && env("FEDERATION", "on") != "off"
	c.OwnerPubkey = strings.ToLower(os.Getenv("OWNER_PUBKEY"))
	for _, h := range strings.Split(os.Getenv("BLOCKED_HOSTS"), ",") {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			c.Blocked[h] = true
		}
	}
	for _, k := range strings.Split(os.Getenv("BLOCKED_PUBKEYS"), ",") {
		if k = strings.ToLower(strings.TrimSpace(k)); k != "" {
			c.BlockedKeys[k] = true
		}
	}
	c.TrustProxy = os.Getenv("TRUSTED_PROXY") == "1"
	c.AllowPrivate = os.Getenv("ALLOW_PRIVATE_FEDERATION") == "1"
	if n, err := strconv.Atoi(os.Getenv("FED_POLL_SECONDS")); err == nil && n > 0 {
		c.PollEvery = time.Duration(n) * time.Second
	}
	return c
}
