package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"syscall"
	"time"
)

var hostRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:\d{1,5})?$`)

var cgnat = func() *net.IPNet { _, n, _ := net.ParseCIDR("100.64.0.0/10"); return n }()

func isPrivateIP(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() || ip.IsMulticast() || cgnat.Contains(ip)
}

// newFedClient is the only HTTP client used to reach other nodes. The dialer's
// Control hook sees the *resolved* address of every connection (including
// redirects), so DNS rebinding can't smuggle us onto a private IP.
func newFedClient(allowPrivate bool) *http.Client {
	d := &net.Dialer{Timeout: 5 * time.Second, Control: func(network, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		if ip := net.ParseIP(host); ip == nil || (!allowPrivate && isPrivateIP(ip)) {
			return errors.New("blocked address")
		}
		return nil
	}}
	return &http.Client{
		Timeout:   8 * time.Second,
		Transport: &http.Transport{DialContext: d.DialContext, MaxIdleConnsPerHost: 2, ResponseHeaderTimeout: 6 * time.Second},
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			return nil
		},
	}
}

func (s *Server) validPeer(host string) error {
	host = strings.ToLower(host)
	if !hostRe.MatchString(host) || len(host) > 255 {
		return fmt.Errorf("bad host %q", host)
	}
	if s.cfg.Blocked[host] {
		return fmt.Errorf("host %s is blocked", host)
	}
	if host == s.cfg.Host {
		return errors.New("that's this node")
	}
	return nil
}

func (s *Server) peerURL(host, path string) string {
	scheme := "https"
	if s.cfg.AllowPrivate {
		scheme = "http"
	}
	return scheme + "://" + host + path
}

const maxFedBody = 2 << 20

func (s *Server) fedDo(ctx context.Context, method, host, path string, in, out any) error {
	if err := s.validPeer(host); err != nil {
		return err
	}
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = strings.NewReader(string(b))
	}
	req, err := http.NewRequestWithContext(ctx, method, s.peerURL(host, path), body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "spam-node/1")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.fed.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxFedBody+1))
	if err != nil || len(data) > maxFedBody {
		return errors.New("bad or oversized response")
	}
	if resp.StatusCode/100 != 2 {
		return &httpStatusErr{resp.StatusCode}
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

type httpStatusErr struct{ code int }

func (e *httpStatusErr) Error() string { return fmt.Sprintf("peer returned %d", e.code) }
