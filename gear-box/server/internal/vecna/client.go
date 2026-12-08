// Package vecna is a client for vecna's own device-control API (see
// VECNA.md) -- the Shelly-plug control plane, not ursus or opencode. vecna
// runs in the same k3s cluster as gear-box, reachable in-cluster with no
// auth at all (the only auth in front of it is BasicAuth on its public
// Traefik IngressRoute, which doesn't apply to a pod-to-pod call).
package vecna

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Device mirrors the fields of vecna's own models.Device this client
// needs -- name (for matching a spoken command) and current power state.
type Device struct {
	ID             uint   `json:"id"`
	Name           string `json:"name"`
	LastPowerState string `json:"lastPowerState"`
}

type Client struct {
	BaseURL string
	http    *http.Client
}

func New(baseURL string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		http:    &http.Client{Timeout: 10 * time.Second},
	}
}

// ListDevices returns every device vecna knows about.
func (c *Client) ListDevices(ctx context.Context) ([]Device, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/api/devices", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("list devices: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("vecna returned status %d", resp.StatusCode)
	}
	var devices []Device
	if err := json.NewDecoder(resp.Body).Decode(&devices); err != nil {
		return nil, fmt.Errorf("decode devices: %w", err)
	}
	return devices, nil
}

// SetPower turns one device on or off.
func (c *Client) SetPower(ctx context.Context, id uint, on bool) (Device, error) {
	body, _ := json.Marshal(map[string]bool{"on": on})
	url := fmt.Sprintf("%s/api/devices/%d/power", c.BaseURL, id)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return Device{}, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return Device{}, fmt.Errorf("set power: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Device{}, fmt.Errorf("vecna returned status %d", resp.StatusCode)
	}
	var device Device
	if err := json.NewDecoder(resp.Body).Decode(&device); err != nil {
		return Device{}, fmt.Errorf("decode device: %w", err)
	}
	return device, nil
}
