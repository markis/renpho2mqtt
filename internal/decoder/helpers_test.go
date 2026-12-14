package decoder

import (
	"io"
	"log/slog"
	"testing"

	"renpho2mqtt/internal/config"
)

// configForSalt returns a device configuration with salt calibration.
func configForSalt(t *testing.T, tare, capacity, low float64) *config.DeviceConfig {
	t.Helper()
	deviceCfg := config.NewDeviceConfig()
	deviceCfg.TareKG = tare
	deviceCfg.SaltCapacityKG = capacity
	deviceCfg.LowSaltPercent = low
	return deviceCfg
}

// testLogger returns a logger that discards output.
func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
