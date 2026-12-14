package discovery

import (
	"testing"

	"renpho2mqtt/internal/config"
)

// deviceWithSalt returns a device configuration with the given calibration.
func deviceWithSalt(tare, capacity float64) *config.DeviceConfig {
	device := config.NewDeviceConfig()
	device.Address = "AA:BB:CC:DD:EE:FF"
	device.Name = "Brine Tank"
	device.TareKG = tare
	device.SaltCapacityKG = capacity
	return device
}

func TestSanitizeDeviceID(t *testing.T) {
	t.Parallel()

	if got := SanitizeDeviceID("AA:BB:CC:DD:EE:FF"); got != "aa_bb_cc_dd_ee_ff" {
		t.Errorf("SanitizeDeviceID() = %q", got)
	}
	if got := SanitizeDeviceID("1A2B3C4D-0000-1111-2222-333344445555"); got != "1a2b3c4d_0000_1111_2222_333344445555" {
		t.Errorf("SanitizeDeviceID(UUID) = %q", got)
	}
}

func TestGenerateDiscoveryPayloadWeightOnly(t *testing.T) {
	t.Parallel()

	payload := GenerateDiscoveryPayload("renpho", deviceWithSalt(0, 0))

	for _, objectID := range []string{"weight_kg", "battery", "rssi", "lastseen"} {
		if _, ok := payload.Components["aa_bb_cc_dd_ee_ff_"+objectID]; !ok {
			t.Errorf("missing component %q", objectID)
		}
	}
	for _, objectID := range []string{"salt_kg", "salt_percent", "low_salt"} {
		if _, ok := payload.Components["aa_bb_cc_dd_ee_ff_"+objectID]; ok {
			t.Errorf("salt component %q must not be discovered without calibration", objectID)
		}
	}

	weight := payload.Components["aa_bb_cc_dd_ee_ff_weight_kg"]
	if weight.DeviceClass != "weight" {
		t.Errorf("weight device class = %q", weight.DeviceClass)
	}
	if weight.UnitOfMeasurement != "kg" {
		t.Errorf("weight unit = %q", weight.UnitOfMeasurement)
	}
	if weight.JSONAttributesTopic != "renpho/aa_bb_cc_dd_ee_ff/attributes" {
		t.Errorf("attributes topic = %q", weight.JSONAttributesTopic)
	}
	if payload.Device.Manufacturer != "Renpho" {
		t.Errorf("manufacturer = %q", payload.Device.Manufacturer)
	}
}

func TestGenerateDiscoveryPayloadSaltCalibration(t *testing.T) {
	t.Parallel()

	payload := GenerateDiscoveryPayload("renpho", deviceWithSalt(18.5, 40))

	saltPercent, ok := payload.Components["aa_bb_cc_dd_ee_ff_salt_percent"]
	if !ok {
		t.Fatal("missing salt_percent component")
	}
	if saltPercent.UnitOfMeasurement != "%" {
		t.Errorf("salt percent unit = %q", saltPercent.UnitOfMeasurement)
	}

	lowSalt, ok := payload.Components["aa_bb_cc_dd_ee_ff_low_salt"]
	if !ok {
		t.Fatal("missing low_salt component")
	}
	if lowSalt.Platform != "binary_sensor" {
		t.Errorf("low salt platform = %q", lowSalt.Platform)
	}
	if lowSalt.PayloadOn != "ON" || lowSalt.PayloadOff != "OFF" {
		t.Errorf("low salt payloads = %q/%q", lowSalt.PayloadOn, lowSalt.PayloadOff)
	}
}

func TestGenerateDiscoveryPayloadTareOnly(t *testing.T) {
	t.Parallel()

	payload := GenerateDiscoveryPayload("renpho", deviceWithSalt(18.5, 0))

	if _, ok := payload.Components["aa_bb_cc_dd_ee_ff_salt_kg"]; !ok {
		t.Error("salt_kg should be discovered when a tare is configured")
	}
	for _, objectID := range []string{"salt_percent", "low_salt"} {
		if _, ok := payload.Components["aa_bb_cc_dd_ee_ff_"+objectID]; ok {
			t.Errorf("%q must not be discovered without a capacity", objectID)
		}
	}
}

func TestGenerateTopics(t *testing.T) {
	t.Parallel()

	if got := GenerateStateTopic("renpho", "AA:BB:CC:DD:EE:FF"); got != "renpho/aa_bb_cc_dd_ee_ff/state" {
		t.Errorf("state topic = %q", got)
	}
	if got := GenerateDiscoveryTopic("homeassistant", "AA:BB:CC:DD:EE:FF"); got != "homeassistant/device/aa_bb_cc_dd_ee_ff/config" {
		t.Errorf("discovery topic = %q", got)
	}
	if got := GenerateStatusTopic("renpho"); got != "renpho/status" {
		t.Errorf("status topic = %q", got)
	}
}
