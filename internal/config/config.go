// Package config handles loading and validating the application configuration.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/creasty/defaults"
	"gopkg.in/yaml.v3"
)

// Static errors for better error handling.
var (
	ErrConfigNotFound      = errors.New("configuration file not found")
	ErrUnsupportedFormat   = errors.New("unsupported configuration file format")
	ErrNoDevicesConfigured = errors.New("at least one device must be configured")
	ErrMQTTHostRequired    = errors.New("MQTT host must be specified")
	ErrInvalidVerbosity    = errors.New("invalid verbosity level")
	ErrDeviceAddressEmpty  = errors.New("device address cannot be empty when multiple devices are configured")
	ErrInvalidDeviceAddr   = errors.New("invalid device address")
	ErrDeviceNameEmpty     = errors.New("device name cannot be empty")
	ErrInvalidProtocol     = errors.New("invalid device protocol")
	ErrInvalidTare         = errors.New("device tare_kg must not be negative")
	ErrInvalidCapacity     = errors.New("device salt_capacity_kg must not be negative")
	ErrInvalidLowSalt      = errors.New("device low_salt_percent must be between 0 and 100")
	ErrInvalidDeviceRetry  = errors.New("ble.device_retry_seconds must be at least 1")
	ErrDuplicateDeviceAddr = errors.New("duplicate device address")
	ErrFileRead            = errors.New("unable to read configuration file")
	ErrJSONFormat          = errors.New("invalid JSON format")
	ErrYAMLFormat          = errors.New("invalid YAML format")
)

// SearchPaths defines the order in which configuration files are searched.
var SearchPaths = []string{
	"/data/options.json",
	"/data/options.yaml",
	"/data/options.yml",
	"/etc/renpho2mqtt.yaml",
}

// LoadConfig loads configuration from the first found config file or from the specified path.
func LoadConfig(configPath string) (*Config, error) {
	var err error

	if configPath == "" {
		for _, path := range SearchPaths {
			if fileExists(path) {
				configPath = path
				break
			}
		}
		if configPath == "" {
			return nil, fmt.Errorf("%w in search paths: %v", ErrConfigNotFound, SearchPaths)
		}
	}

	if !fileExists(configPath) {
		return nil, fmt.Errorf("%w: %s", ErrConfigNotFound, configPath)
	}

	config, err := loadConfigFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("failed to load configuration file %s: %w", configPath, err)
	}

	config = applyDefaults(config)

	if config.MQTT.Host == "" {
		config, err = configureMQTTFromSupervisor(config)
		if err != nil {
			return nil, err
		}
	}

	config = normalizeDevices(config)

	if err := validateConfig(config); err != nil {
		return nil, fmt.Errorf("configuration validation failed: %w", err)
	}

	return config, nil
}

// configureMQTTFromSupervisor retrieves MQTT configuration from the Home Assistant Supervisor.
func configureMQTTFromSupervisor(config *Config) (*Config, error) {
	supervisorMQTT, err := GetMQTTFromSupervisor()
	if err != nil && !errors.Is(err, ErrSupervisorNoToken) {
		return nil, fmt.Errorf("failed to get MQTT config from supervisor: %w", err)
	}
	if supervisorMQTT != nil {
		config.MQTT = *supervisorMQTT
		if config.MQTT.BaseTopic == "" {
			config.MQTT.BaseTopic = DefaultBaseTopic
		}
		if config.MQTT.HomeAssistant.StatusTopic == "" {
			config.MQTT.HomeAssistant.StatusTopic = DefaultStatusTopic
		}
		if config.MQTT.HomeAssistant.DiscoveryPrefix == "" {
			config.MQTT.HomeAssistant.DiscoveryPrefix = DefaultDiscoveryPrefix
		}
	}
	return config, nil
}

func loadConfigFile(configPath string) (*Config, error) {
	cleanPath := filepath.Clean(configPath)

	data, err := os.ReadFile(cleanPath)
	if err != nil {
		return nil, errors.Join(ErrFileRead, err)
	}

	config := &Config{}
	if defaultsErr := defaults.Set(config); defaultsErr != nil {
		return nil, fmt.Errorf("failed to set default values: %w", defaultsErr)
	}

	ext := strings.ToLower(filepath.Ext(configPath))
	switch ext {
	case ".json", ".js":
		if err := json.Unmarshal(data, config); err != nil {
			return nil, errors.Join(ErrJSONFormat, err)
		}
	case ".yaml", ".yml":
		if err := yaml.Unmarshal(data, config); err != nil {
			return nil, errors.Join(ErrYAMLFormat, err)
		}
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedFormat, ext)
	}

	return config, nil
}

func applyDefaults(config *Config) *Config {
	// A missing name_prefixes list in YAML overwrites the struct default with
	// nil; restore the known-good list in that case.
	if len(config.BLE.NamePrefixes) == 0 {
		config.BLE.NamePrefixes = append([]string(nil), DefaultNamePrefixes...)
	}
	for i := range config.Devices {
		device := &config.Devices[i]
		if device.Name == "" {
			device.Name = DefaultDeviceName
		}
		if device.Protocol == "" {
			device.Protocol = ProtocolAuto
		}
		if device.CooldownSeconds == 0 {
			device.CooldownSeconds = DefaultCooldownSeconds
		}
		if device.MeasurementTimeoutSeconds == 0 {
			device.MeasurementTimeoutSeconds = DefaultMeasurementTimeoutSeconds
		}
		if device.LowSaltPercent == 0 {
			device.LowSaltPercent = DefaultLowSaltPercent
		}
		if device.Icon == "" {
			device.Icon = DefaultIcon
		}
	}
	return config
}

func validateConfig(config *Config) error {
	if len(config.Devices) == 0 {
		return ErrNoDevicesConfigured
	}
	if config.MQTT.Host == "" {
		return ErrMQTTHostRequired
	}
	if !slices.Contains(ValidVerbosityLevels(), config.General.Verbosity) {
		return fmt.Errorf("%w '%s', must be one of: %v",
			ErrInvalidVerbosity, config.General.Verbosity, ValidVerbosityLevels())
	}
	if config.BLE.DeviceRetrySeconds < 1 {
		return fmt.Errorf("%w, got %d", ErrInvalidDeviceRetry, config.BLE.DeviceRetrySeconds)
	}
	if config.General.HealthCheckIntervalSeconds < 1 {
		config.General.HealthCheckIntervalSeconds = DefaultHealthCheckIntervalSeconds
	}

	seenAddresses := make(map[string]struct{}, len(config.Devices))
	for i := range config.Devices {
		if err := validateDevice(&config.Devices[i]); err != nil {
			return fmt.Errorf("device %d (%s): %w", i+1, config.Devices[i].Name, err)
		}
	}

	if len(config.Devices) > 1 {
		for i := range config.Devices {
			if config.Devices[i].Address == "" {
				return fmt.Errorf("device %d (%s): %w", i+1, config.Devices[i].Name, ErrDeviceAddressEmpty)
			}
		}
	}

	for i := range config.Devices {
		address := NormalizeAddress(config.Devices[i].Address)
		if _, exists := seenAddresses[address]; exists {
			return fmt.Errorf("%w: %s", ErrDuplicateDeviceAddr, address)
		}
		seenAddresses[address] = struct{}{}
	}

	return nil
}

func validateDevice(device *DeviceConfig) error {
	if device.Name == "" {
		return ErrDeviceNameEmpty
	}
	if device.Address != "" && !isValidAddress(device.Address) {
		return fmt.Errorf("%w '%s', expected XX:XX:XX:XX:XX:XX", ErrInvalidDeviceAddr, device.Address)
	}
	if !slices.Contains(ValidProtocols(), device.Protocol) {
		return fmt.Errorf("%w '%s', must be one of: %v", ErrInvalidProtocol, device.Protocol, ValidProtocols())
	}
	if device.TareKG < 0 {
		return fmt.Errorf("%w, got %.2f", ErrInvalidTare, device.TareKG)
	}
	if device.SaltCapacityKG < 0 {
		return fmt.Errorf("%w, got %.2f", ErrInvalidCapacity, device.SaltCapacityKG)
	}
	if device.LowSaltPercent < 0 || device.LowSaltPercent > 100 {
		return fmt.Errorf("%w, got %.1f", ErrInvalidLowSalt, device.LowSaltPercent)
	}
	return nil
}

func normalizeDevices(config *Config) *Config {
	for i := range config.Devices {
		device := &config.Devices[i]
		device.Address = NormalizeAddress(device.Address)
		device.Name = strings.TrimSpace(device.Name)
		device.Protocol = strings.ToLower(strings.TrimSpace(device.Protocol))
	}
	return config
}

// NormalizeAddress uppercases and trims a device address.
func NormalizeAddress(address string) string {
	return strings.ToUpper(strings.TrimSpace(address))
}

func isValidAddress(address string) bool {
	if len(address) != 17 {
		return false
	}
	for i, c := range address {
		if i%3 == 2 {
			if c != ':' {
				return false
			}
			continue
		}
		if !strings.ContainsRune("0123456789ABCDEF", c) {
			return false
		}
	}
	return true
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return false
	}
	return info != nil && !info.IsDir()
}
