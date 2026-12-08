package vecna

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestListDevicesParsesRealShape(t *testing.T) {
	// Exact shape confirmed against the live vecna API.
	const body = `[{"id":3,"uniqueId":"E8F60A7DED4C","name":"Great Grandmas Light","deviceType":"light","host":"192.168.1.210","supportsBrightness":false,"lastPowerState":"OFF","lastBrightness":0}]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/devices" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		w.Write([]byte(body))
	}))
	defer srv.Close()

	devices, err := New(srv.URL).ListDevices(context.Background())
	if err != nil {
		t.Fatalf("ListDevices: %v", err)
	}
	if len(devices) != 1 || devices[0].ID != 3 || devices[0].Name != "Great Grandmas Light" || devices[0].LastPowerState != "OFF" {
		t.Fatalf("unexpected devices: %+v", devices)
	}
}

func TestSetPowerSendsCorrectBodyAndPath(t *testing.T) {
	var gotPath, gotMethod string
	var gotBody map[string]bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod = r.URL.Path, r.Method
		json.NewDecoder(r.Body).Decode(&gotBody)
		json.NewEncoder(w).Encode(Device{ID: 2, Name: "Living Room Window Light", LastPowerState: "ON"})
	}))
	defer srv.Close()

	device, err := New(srv.URL).SetPower(context.Background(), 2, true)
	if err != nil {
		t.Fatalf("SetPower: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/api/devices/2/power" {
		t.Fatalf("expected POST /api/devices/2/power, got %s %s", gotMethod, gotPath)
	}
	if gotBody["on"] != true {
		t.Fatalf(`expected body {"on":true}, got %v`, gotBody)
	}
	if device.LastPowerState != "ON" {
		t.Fatalf("expected the updated device back, got %+v", device)
	}
}

func TestListDevicesErrorsOnNonOKStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	if _, err := New(srv.URL).ListDevices(context.Background()); err == nil {
		t.Fatal("expected an error on a non-200 response")
	}
}
