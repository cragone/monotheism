package handlers

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/cragone/lorena-teaches-brazilian/gear-box/server/internal/esp32"
)

// minSafeVolume/maxSafeVolume keep this app's control surface well inside
// the firmware's own hard 0.0-1.0 bounds. The old ambient-noise-generator
// feature browned out the I2S amp at high volume (see GEAR-BOX.md); that
// feature is gone, but there's no reason for a volume slider to ever probe
// either edge of the device's accepted range.
const (
	minSafeVolume = 0.05
	maxSafeVolume = 0.80
)

// VolumeController is the subset of esp32.Client the handlers need, defined
// here so tests can supply a mock instead of hitting the real device.
type VolumeController interface {
	GetVolume(ctx context.Context) (esp32.VolumeStatus, error)
	SetVolume(ctx context.Context, level float64) (esp32.VolumeStatus, error)
}

type VolumeHandlers struct {
	esp32 VolumeController
}

func NewVolumeHandlers(ctl VolumeController) *VolumeHandlers {
	return &VolumeHandlers{esp32: ctl}
}

func (h *VolumeHandlers) GetVolume(c *gin.Context) {
	status, err := h.esp32.GetVolume(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "failed to reach sound machine"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"volume": status.Volume})
}

type setVolumeRequest struct {
	Level *float64 `json:"level" binding:"required"`
}

func (h *VolumeHandlers) SetVolume(c *gin.Context) {
	var req setVolumeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	if *req.Level < minSafeVolume || *req.Level > maxSafeVolume {
		c.JSON(http.StatusBadRequest, gin.H{"error": "level out of range"})
		return
	}

	status, err := h.esp32.SetVolume(c.Request.Context(), *req.Level)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "failed to reach sound machine"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"volume": status.Volume})
}
