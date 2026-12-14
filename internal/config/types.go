package config

import "time"

// Config represents the complete application configuration.
type Config struct {
	General GeneralConfig  `json:"general" yaml:"general"`
	BLE     BLEConfig      `json:"ble"     yaml:"ble"`
	MQTT    MQTTConfig     `json:"mqtt"    yaml:"mqtt"`
	Devices []DeviceConfig `json:"devices" yaml:"devices"`
}

// GeneralConfig holds general application settings.
type GeneralConfig struct {
	Verbosity          string `json:"verbosity"             yaml:"verbosity"             default:"info"`
	HealthCheckEnabled bool   `json:"health_check_enabled"  yaml:"health_check_enabled"  default:"true"`
	// HealthCheckIntervalSeconds is how often the liveness heartbeat file is
	// refreshed. A scale only reports occasionally, so the heartbeat tracks
	// the bridge process, not measurement activity.
	HealthCheckIntervalSeconds int `json:"health_check_interval_seconds" yaml:"health_check_interval_seconds" default:"30"`
}

// BLEConfig holds Bluetooth adapter and discovery configuration.
type BLEConfig struct {
	// Adapter is the Bluetooth adapter to use (e.g. hci0), empty for the default adapter.
	Adapter string `json:"adapter" yaml:"adapter" default:""`
	// ScanTimeoutSeconds bounds a scan attempt used by the diagnostic tool.
	ScanTimeoutSeconds int `json:"scan_timeout_seconds" yaml:"scan_timeout_seconds" default:"30"`
	// ConnectTimeoutSeconds bounds each connection attempt.
	ConnectTimeoutSeconds int `json:"connect_timeout_seconds" yaml:"connect_timeout_seconds" default:"30"`
	// DeviceRetrySeconds caps the reconnect backoff for a lost device.
	DeviceRetrySeconds int `json:"device_retry_seconds" yaml:"device_retry_seconds" default:"5"`
	// AcceptUnnamed accepts every advertisement during a scan. Use it when a
	// scale advertises no recognizable name or service.
	AcceptUnnamed bool `json:"accept_unnamed" yaml:"accept_unnamed" default:"false"`
	// NamePrefixes are advertised local names treated as Renpho/QN scales.
	// Matching is case-insensitive. Devices that advertise a known QN or
	// LeFu service UUID are also accepted.
	NamePrefixes []string `json:"name_prefixes" yaml:"name_prefixes"`
}

// DeviceRetryInterval returns the reconnect backoff cap as a duration.
func (b BLEConfig) DeviceRetryInterval() time.Duration {
	if b.DeviceRetrySeconds < 1 {
		return time.Duration(DefaultDeviceRetrySeconds) * time.Second
	}
	return time.Duration(b.DeviceRetrySeconds) * time.Second
}

// ScanTimeout returns the scan attempt timeout as a duration.
func (b BLEConfig) ScanTimeout() time.Duration {
	if b.ScanTimeoutSeconds < 1 {
		return time.Duration(DefaultScanTimeoutSeconds) * time.Second
	}
	return time.Duration(b.ScanTimeoutSeconds) * time.Second
}

// ConnectTimeout returns the connection attempt timeout as a duration.
func (b BLEConfig) ConnectTimeout() time.Duration {
	if b.ConnectTimeoutSeconds < 1 {
		return time.Duration(DefaultConnectTimeoutSeconds) * time.Second
	}
	return time.Duration(b.ConnectTimeoutSeconds) * time.Second
}

// TLSConfig holds TLS/SSL configuration for MQTT connections.
type TLSConfig struct {
	Enabled  bool   `json:"enabled"  yaml:"enabled"  default:"false"`
	Insecure bool   `json:"insecure" yaml:"insecure" default:"false"`
	CA       string `json:"ca"       yaml:"ca"       default:""`
	Cert     string `json:"cert"     yaml:"cert"     default:""`
	Keyfile  string `json:"keyfile"  yaml:"keyfile"  default:""`
}

// HomeAssistantConfig holds Home Assistant integration settings.
type HomeAssistantConfig struct {
	Enabled         bool   `json:"enabled"          yaml:"enabled"          default:"true"`
	DiscoveryPrefix string `json:"discovery_prefix" yaml:"discovery_prefix" default:"homeassistant"`
	StatusTopic     string `json:"status_topic"     yaml:"status_topic"     default:"homeassistant/status"`
}

// MQTTConfig holds MQTT broker configuration.
type MQTTConfig struct {
	Host          string              `json:"host"          yaml:"host"          default:""`
	Port          int                 `json:"port"          yaml:"port"          default:"1883"`
	User          string              `json:"user"          yaml:"user"          default:""`
	Password      string              `json:"password"      yaml:"password"      default:""`
	TLS           TLSConfig           `json:"tls"           yaml:"tls"`
	BaseTopic     string              `json:"base_topic"    yaml:"base_topic"    default:"renpho"`
	HomeAssistant HomeAssistantConfig `json:"homeassistant" yaml:"homeassistant"`
}

// DeviceConfig represents a single Renpho scale configuration. The bridge is
// weight-only: it does not derive body composition.
type DeviceConfig struct {
	// Address is the device address (XX:XX:XX:XX:XX:XX). When empty the
	// first discovered Renpho scale is used.
	Address string `json:"address" yaml:"address" default:""`
	// Name is the display name for Home Assistant.
	Name string `json:"name" yaml:"name" default:"Renpho Scale"`
	// Protocol pins the wire protocol: "auto" (detect from the GATT
	// profile), "qn" (QingNiu) or "lefu" (Renpho 0x55AA).
	Protocol string `json:"protocol" yaml:"protocol" default:"auto"`
	// TareKG is the weight of the empty tank/scale assembly, subtracted from
	// each reading to report net contents. 0 disables the derived values.
	TareKG float64 `json:"tare_kg" yaml:"tare_kg" default:"0"`
	// SaltCapacityKG is the weight of salt in a full tank, used to compute
	// the remaining percentage. 0 disables salt percentage and the low
	// salt binary sensor.
	SaltCapacityKG float64 `json:"salt_capacity_kg" yaml:"salt_capacity_kg" default:"0"`
	// LowSaltPercent is the percentage at or below which the low-salt binary
	// sensor turns on. Only used when SaltCapacityKG is set.
	LowSaltPercent float64 `json:"low_salt_percent" yaml:"low_salt_percent" default:"300"`
	// CooldownSeconds is the idle time after a session before reconnecting.
	// It prevents a tight reconnect loop while the scale is still awake.
	CooldownSeconds int `json:"cooldown_seconds" yaml:"cooldown_seconds" default:"300"`
	// MeasurementTimeoutSeconds bounds how long one session waits for a
	// stable weigh-in after the handshake completes.
	MeasurementTimeoutSeconds int `json:"measurement_timeout_seconds" yaml:"measurement_timeout_seconds" default:"60"`
	// PublishLive publishes changing weight frames in addition to the final
	// stable measurement.
	PublishLive bool `json:"publish_live" yaml:"publish_live" default:"false"`
	// Icon is the Home Assistant icon for the weight entity.
	Icon string `json:"icon" yaml:"icon" default:"mdi:scale-bathroom"`
	// ExpireAfter marks Home Assistant entities unavailable after this many
	// seconds without a state update (0 disables).
	ExpireAfter int `json:"expire_after" yaml:"expire_after" default:"0"`
	// ForceUpdate always publishes state updates even when unchanged.
	ForceUpdate bool `json:"force_update" yaml:"force_update" default:"false"`
}

// MeasurementTimeout returns the per-session stable-weight wait as a duration.
func (d DeviceConfig) MeasurementTimeout() time.Duration {
	if d.MeasurementTimeoutSeconds < 1 {
		return time.Duration(DefaultMeasurementTimeoutSeconds) * time.Second
	}
	return time.Duration(d.MeasurementTimeoutSeconds) * time.Second
}

// Cooldown returns the post-session reconnect delay as a duration.
func (d DeviceConfig) Cooldown() time.Duration {
	if d.CooldownSeconds < 0 {
		return 0
	}
	return time.Duration(d.CooldownSeconds) * time.Second
}

// HasSaltCalibration reports whether the device is calibrated for salt level.
func (d DeviceConfig) HasSaltCalibration() bool {
	return d.SaltCapacityKG > 0
}

// FindDeviceByAddress finds a device configuration by its address.
func (c *Config) FindDeviceByAddress(address string) (*DeviceConfig, bool) {
	for i := range c.Devices {
		if c.Devices[i].Address == address {
			return &c.Devices[i], true
		}
	}
	return nil, false
}
