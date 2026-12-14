package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// writeConfig writes YAML to a temporary file and returns its path.
func writeConfig(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("failed to write config: %v", err)
	}
	return path
}

func TestLoadConfigAppliesDefaults(t *testing.T) {
	t.Parallel()

	path := writeConfig(t, `
mqtt:
  host: localhost
devices:
  - address: "AA:BB:CC:DD:EE:FF"
`)

	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}

	device := cfg.Devices[0]
	if device.Name != DefaultDeviceName {
		t.Errorf("name = %q, want %q", device.Name, DefaultDeviceName)
	}
	if device.Protocol != ProtocolAuto {
		t.Errorf("protocol = %q, want %q", device.Protocol, ProtocolAuto)
	}
	if device.CooldownSeconds != DefaultCooldownSeconds {
		t.Errorf("cooldown = %d, want %d", device.CooldownSeconds, DefaultCooldownSeconds)
	}
	if device.MeasurementTimeoutSeconds != DefaultMeasurementTimeoutSeconds {
		t.Errorf("measurement timeout = %d, want %d", device.MeasurementTimeoutSeconds, DefaultMeasurementTimeoutSeconds)
	}
	if device.LowSaltPercent != DefaultLowSaltPercent {
		t.Errorf("low salt percent = %v, want %v", device.LowSaltPercent, DefaultLowSaltPercent)
	}
	if device.Icon != DefaultIcon {
		t.Errorf("icon = %q, want %q", device.Icon, DefaultIcon)
	}
	if cfg.MQTT.Port != 1883 {
		t.Errorf("MQTT port = %d, want 1883", cfg.MQTT.Port)
	}
	if cfg.MQTT.BaseTopic != DefaultBaseTopic {
		t.Errorf("base topic = %q, want %q", cfg.MQTT.BaseTopic, DefaultBaseTopic)
	}
	if len(cfg.BLE.NamePrefixes) == 0 {
		t.Error("name prefixes must be restored when omitted")
	}
}

func TestLoadConfigSaltCalibration(t *testing.T) {
	t.Parallel()

	path := writeConfig(t, `
mqtt:
  host: localhost
devices:
  - address: "AA:BB:CC:DD:EE:FF"
    name: Brine Tank
    tare_kg: 18.5
    salt_capacity_kg: 40
    low_salt_percent: 25
`)

	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}

	device := cfg.Devices[0]
	if device.TareKG != 18.5 {
		t.Errorf("tare = %v, want 18.5", device.TareKG)
	}
	if !device.HasSaltCalibration() {
		t.Error("salt calibration should be enabled")
	}
	if device.LowSaltPercent != 25 {
		t.Errorf("low salt percent = %v, want 25", device.LowSaltPercent)
	}
}

func TestLoadConfigValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		yaml    string
		wantErr error
	}{
		{
			name:    "no devices",
			yaml:    "mqtt:\n  host: localhost\n",
			wantErr: ErrNoDevicesConfigured,
		},
		{
			name:    "missing mqtt host",
			yaml:    "devices:\n  - address: \"AA:BB:CC:DD:EE:FF\"\n",
			wantErr: ErrMQTTHostRequired,
		},
		{
			name: "invalid protocol",
			yaml: `
mqtt:
  host: localhost
devices:
  - address: "AA:BB:CC:DD:EE:FF"
    protocol: zigbee
`,
			wantErr: ErrInvalidProtocol,
		},
		{
			name: "negative tare",
			yaml: `
mqtt:
  host: localhost
devices:
  - address: "AA:BB:CC:DD:EE:FF"
    tare_kg: -1
`,
			wantErr: ErrInvalidTare,
		},
		{
			name: "invalid low salt percent",
			yaml: `
mqtt:
  host: localhost
devices:
  - address: "AA:BB:CC:DD:EE:FF"
    low_salt_percent: 120
`,
			wantErr: ErrInvalidLowSalt,
		},
		{
			name: "duplicate address",
			yaml: `
mqtt:
  host: localhost
devices:
  - address: "AA:BB:CC:DD:EE:FF"
  - address: "AA:BB:CC:DD:EE:FF"
`,
			wantErr: ErrDuplicateDeviceAddr,
		},
		{
			name: "invalid address",
			yaml: `
mqtt:
  host: localhost
devices:
  - address: "not-a-mac"
`,
			wantErr: ErrInvalidDeviceAddr,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			path := writeConfig(t, test.yaml)
			_, err := LoadConfig(path)
			if !errors.Is(err, test.wantErr) {
				t.Errorf("error = %v, want %v", err, test.wantErr)
			}
		})
	}
}

func TestLoadConfigUnsupportedFormat(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("x = 1"), 0o600); err != nil {
		t.Fatalf("failed to write config: %v", err)
	}

	if _, err := LoadConfig(path); !errors.Is(err, ErrUnsupportedFormat) {
		t.Errorf("error = %v, want %v", err, ErrUnsupportedFormat)
	}
}

func TestNormalizeAddress(t *testing.T) {
	t.Parallel()

	got := NormalizeAddress("  aa:bb:cc:dd:ee:ff ")
	if got != "AA:BB:CC:DD:EE:FF" {
		t.Errorf("NormalizeAddress() = %q", got)
	}
}
