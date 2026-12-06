package handlers

import (
	"context"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/cragone/lorena-teaches-brazilian/gear-box/server/internal/esp32"
)

type mockVolumeController struct {
	volume  float64
	getErr  error
	setErr  error
	setCall []float64
}

func (m *mockVolumeController) GetVolume(_ context.Context) (esp32.VolumeStatus, error) {
	if m.getErr != nil {
		return esp32.VolumeStatus{}, m.getErr
	}
	return esp32.VolumeStatus{Volume: m.volume}, nil
}

func (m *mockVolumeController) SetVolume(_ context.Context, level float64) (esp32.VolumeStatus, error) {
	m.setCall = append(m.setCall, level)
	if m.setErr != nil {
		return esp32.VolumeStatus{}, m.setErr
	}
	m.volume = level
	return esp32.VolumeStatus{Volume: m.volume}, nil
}

func setupVolume(t *testing.T) (*gin.Engine, *mockVolumeController) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	ctl := &mockVolumeController{volume: 0.3}
	h := NewVolumeHandlers(ctl)

	engine := gin.New()
	api := engine.Group("/api")
	api.GET("/volume", h.GetVolume)
	api.POST("/volume", h.SetVolume)

	return engine, ctl
}

func TestGetVolumeReturnsCurrentLevel(t *testing.T) {
	engine, _ := setupVolume(t)

	rec := doRequest(engine, http.MethodGet, "/api/volume", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() == "" {
		t.Fatalf("expected a body")
	}
}

func TestSetVolumeWithinRangeSucceeds(t *testing.T) {
	engine, ctl := setupVolume(t)

	rec := doRequest(engine, http.MethodPost, "/api/volume", setVolumeRequest{Level: new(0.5)})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if len(ctl.setCall) != 1 || ctl.setCall[0] != 0.5 {
		t.Fatalf("expected one SetVolume(0.5) call, got %+v", ctl.setCall)
	}
}

func TestSetVolumeRejectsBelowSafeMinimum(t *testing.T) {
	engine, ctl := setupVolume(t)

	rec := doRequest(engine, http.MethodPost, "/api/volume", setVolumeRequest{Level: new(0.01)})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 below safe minimum, got %d: %s", rec.Code, rec.Body.String())
	}
	if len(ctl.setCall) != 0 {
		t.Fatalf("expected no SetVolume call, got %+v", ctl.setCall)
	}
}

func TestSetVolumeRejectsAboveSafeMaximum(t *testing.T) {
	engine, ctl := setupVolume(t)

	rec := doRequest(engine, http.MethodPost, "/api/volume", setVolumeRequest{Level: new(0.95)})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 above safe maximum, got %d: %s", rec.Code, rec.Body.String())
	}
	if len(ctl.setCall) != 0 {
		t.Fatalf("expected no SetVolume call, got %+v", ctl.setCall)
	}
}

func TestSetVolumeReturnsBadGatewayWhenEsp32Fails(t *testing.T) {
	engine, ctl := setupVolume(t)
	ctl.setErr = context.DeadlineExceeded

	rec := doRequest(engine, http.MethodPost, "/api/volume", setVolumeRequest{Level: new(0.5)})
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 when esp32 set fails, got %d: %s", rec.Code, rec.Body.String())
	}
}
