package config

import "github.com/creasty/defaults"

// Defaults used when a value is missing or invalid on a hand-built config.
const (
	DefaultDeviceRetrySeconds         = 5
	DefaultScanTimeoutSeconds         = 30
	DefaultConnectTimeoutSeconds      = 30
	DefaultMeasurementTimeoutSeconds  = 60
	DefaultCooldownSeconds            = 300
	DefaultHealthCheckIntervalSeconds = 30
	DefaultBaseTopic                  = "renpho"
	DefaultDiscoveryPrefix            = "homeassistant"
	DefaultStatusTopic                = "homeassistant/status"
	DefaultDeviceName                 = "Renpho Scale"
	DefaultIcon                       = "mdi:scale-bathroom"
	DefaultLowSaltPercent             = 20
)

// Protocol names accepted by the device configuration.
const (
	ProtocolAuto = "auto"
	ProtocolQN   = "qn"
	ProtocolLeFu = "lefu"
)

// DefaultNamePrefixes are the advertised local names of Renpho/QN-family
// scales. QN hardware commonly advertises "QN-Scale" or "Renpho-Scale";
// LeFu hardware exposes its vendor service but may advertise any name.
var DefaultNamePrefixes = []string{
	"QN-Scale",
	"QN Scale",
	"Renpho",
	"Elis",
	"FITINDEX",
	"Sencor",
	"Libra",
	"Kamtron",
}

// DefaultConfig returns a configuration with default values.
func DefaultConfig() *Config {
	config := &Config{
		Devices: make([]DeviceConfig, 0),
	}

	if err := defaults.Set(config); err != nil {
		config.General.Verbosity = "info"
		config.General.HealthCheckEnabled = true
		config.General.HealthCheckIntervalSeconds = DefaultHealthCheckIntervalSeconds
		config.BLE.ScanTimeoutSeconds = DefaultScanTimeoutSeconds
		config.BLE.ConnectTimeoutSeconds = DefaultConnectTimeoutSeconds
		config.BLE.DeviceRetrySeconds = DefaultDeviceRetrySeconds
		config.MQTT.Port = 1883
		config.MQTT.BaseTopic = DefaultBaseTopic
		config.MQTT.HomeAssistant.Enabled = true
		config.MQTT.HomeAssistant.DiscoveryPrefix = DefaultDiscoveryPrefix
		config.MQTT.HomeAssistant.StatusTopic = DefaultStatusTopic
	}

	config.BLE.NamePrefixes = append([]string(nil), DefaultNamePrefixes...)
	return config
}

// ValidVerbosityLevels returns the list of valid verbosity levels.
func ValidVerbosityLevels() []string {
	return []string{"none", "error", "warning", "info", "debug"}
}

// ValidProtocols returns the list of valid protocol settings.
func ValidProtocols() []string {
	return []string{ProtocolAuto, ProtocolQN, ProtocolLeFu}
}

// NewDeviceConfig returns a new DeviceConfig with default values applied.
func NewDeviceConfig() *DeviceConfig {
	device := &DeviceConfig{}
	if err := defaults.Set(device); err != nil {
		device.Name = DefaultDeviceName
		device.Protocol = ProtocolAuto
		device.CooldownSeconds = DefaultCooldownSeconds
		device.MeasurementTimeoutSeconds = DefaultMeasurementTimeoutSeconds
		device.LowSaltPercent = DefaultLowSaltPercent
		device.Icon = DefaultIcon
	}
	return device
}
