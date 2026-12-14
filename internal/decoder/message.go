package decoder

import "renpho2mqtt/internal/config"

// Device protocols supported by the decoder.
const (
	// ProtocolQN is the QingNiu (QN) protocol used by Renpho scales over the
	// FFF0 (or FFE0 rebadge) GATT service.
	ProtocolQN = "qn"
	// ProtocolLeFu is the Renpho/LeFu 0x55AA protocol used over the 0x1A10
	// GATT service by newer hardware such as the Elis 1C.
	ProtocolLeFu = "lefu"
)

// Measurement is one decoded reading from a scale.
type Measurement struct {
	// WeightKG is the total weight currently resting on the scale.
	WeightKG float64
	// ImpedanceOhms is the bioimpedance resistance. It is zero on a
	// weight-only read, on settling frames, and under a tank.
	ImpedanceOhms int
	// Stable reports whether the scale considers the weight settled.
	Stable bool
	// Final reports the committed measurement that ends the session.
	Final bool
	// Battery is the battery level in percent, or 0 when unavailable.
	Battery int
}

// Message carries a decoded device state update to the controller.
type Message struct {
	// DeviceID is the resolved device address.
	DeviceID string
	// Protocol identifies the device protocol: ProtocolQN or ProtocolLeFu.
	Protocol string
	// RSSI is the received signal strength in dBm from the advertisement
	// that led to this connection.
	RSSI int16
	// Config is the configuration of the device that produced the message.
	Config *config.DeviceConfig
	// State holds the entity values keyed by entity object ID.
	State map[string]any
	// Attributes holds the full decoded device state.
	Attributes map[string]any
}
