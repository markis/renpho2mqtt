// Package discovery generates Home Assistant MQTT auto-discovery payloads and
// topics for Renpho scales.
package discovery

import (
	"fmt"
	"strings"

	"renpho2mqtt/internal/config"
	"renpho2mqtt/internal/mqtt"
	"renpho2mqtt/pkg/version"
)

// SanitizeDeviceID converts a device address into a topic-safe identifier.
// For example "AA:BB:CC:DD:EE:FF" becomes "aa_bb_cc_dd_ee_ff". CoreBluetooth
// UUIDs pass through with their dashes replaced as well.
func SanitizeDeviceID(address string) string {
	replacer := strings.NewReplacer(":", "_", "-", "_")
	return replacer.Replace(strings.ToLower(address))
}

// Platform names and units used in Home Assistant discovery components.
const (
	platformSensor        = "sensor"
	platformBinarySensor  = "binary_sensor"
	stateClassMeasurement = "measurement"
	deviceClassWeight     = "weight"
	deviceClassBattery    = "battery"
	deviceClassSignal     = "signal_strength"
	deviceClassTimestamp  = "timestamp"
	unitKilogram          = "kg"
	unitPercent           = "%"
	unitDBm               = "dBm"
	iconWeight            = "mdi:scale-bathroom"
	iconSalt              = "mdi:shaker"
	iconSaltLevel         = "mdi:water-percent"
	iconAlert             = "mdi:alert"
	iconBattery           = "mdi:battery"
	iconSignal            = "mdi:signal"
)

// entity describes a single Home Assistant entity exposed for a device.
type entity struct {
	ObjectID    string
	Name        string
	Platform    string
	DeviceClass string
	StateClass  string
	Unit        string
	Icon        string
	// DisplayPrecision suggests the number of rendered decimals.
	DisplayPrecision int
	// PayloadOn and PayloadOff are set for binary sensors.
	PayloadOn  string
	PayloadOff string
}

// weightEntity reports the total weight resting on the scale.
var weightEntity = entity{
	ObjectID:         "weight_kg",
	Name:             "Weight",
	Platform:         platformSensor,
	DeviceClass:      deviceClassWeight,
	StateClass:       stateClassMeasurement,
	Unit:             unitKilogram,
	Icon:             iconWeight,
	DisplayPrecision: 2,
}

// saltWeightEntity reports the weight on the scale minus the configured tare
// (the empty tank and scale assembly).
var saltWeightEntity = entity{
	ObjectID:         "salt_kg",
	Name:             "Salt Weight",
	Platform:         platformSensor,
	DeviceClass:      deviceClassWeight,
	StateClass:       stateClassMeasurement,
	Unit:             unitKilogram,
	Icon:             iconSalt,
	DisplayPrecision: 2,
}

// saltPercentEntity reports the remaining salt as a percentage of a full tank.
var saltPercentEntity = entity{
	ObjectID:         "salt_percent",
	Name:             "Salt Level",
	Platform:         platformSensor,
	StateClass:       stateClassMeasurement,
	Unit:             unitPercent,
	Icon:             iconSaltLevel,
	DisplayPrecision: 0,
}

// lowSaltEntity turns on when the remaining salt reaches the configured low
// threshold, for automations and dashboard alerts.
var lowSaltEntity = entity{
	ObjectID:   "low_salt",
	Name:       "Salt Low",
	Platform:   platformBinarySensor,
	Icon:       iconAlert,
	PayloadOn:  "ON",
	PayloadOff: "OFF",
}

// supportEntities are published for every scale.
var supportEntities = []entity{
	{
		ObjectID: "battery", Name: "Battery", Platform: platformSensor,
		DeviceClass: deviceClassBattery, StateClass: stateClassMeasurement,
		Unit: unitPercent, Icon: iconBattery,
	},
	{
		ObjectID: "rssi", Name: "Signal Strength", Platform: platformSensor,
		DeviceClass: deviceClassSignal, StateClass: stateClassMeasurement,
		Unit: unitDBm, Icon: iconSignal,
	},
}

// entitiesForDevice returns the entity set matching a device's calibration.
func entitiesForDevice(device *config.DeviceConfig) []entity {
	entities := make([]entity, 0, 6)
	entities = append(entities, weightEntity)
	if device.TareKG > 0 || device.HasSaltCalibration() {
		entities = append(entities, saltWeightEntity)
	}
	if device.HasSaltCalibration() {
		entities = append(entities, saltPercentEntity, lowSaltEntity)
	}
	entities = append(entities, supportEntities...)
	return entities
}

// ModelName describes the hardware in Home Assistant's device registry.
const ModelName = "Elis 1 Smart Scale"

// GenerateDiscoveryPayload generates a Home Assistant auto-discovery payload
// for a device.
func GenerateDiscoveryPayload(baseTopic string, device *config.DeviceConfig) mqtt.HADiscoveryPayload {
	deviceID := SanitizeDeviceID(device.Address)
	entities := entitiesForDevice(device)

	payload := mqtt.HADiscoveryPayload{
		Device: mqtt.DeviceInfo{
			Identifiers:  "renpho_" + deviceID,
			Name:         device.Name,
			Manufacturer: "Renpho",
			Model:        ModelName,
			SerialNumber: device.Address,
		},
		Origin: mqtt.OriginInfo{
			Name:      "renpho2mqtt",
			SWVersion: version.Version,
		},
		Components:        make(map[string]mqtt.Component, len(entities)+1),
		StateTopic:        GenerateStateTopic(baseTopic, device.Address),
		AvailabilityTopic: GenerateStatusTopic(baseTopic),
		QoS:               1,
	}

	for i := range entities {
		e := &entities[i]
		component := mqtt.Component{
			Platform:                  e.Platform,
			Name:                      e.Name,
			ValueTemplate:             fmt.Sprintf("{{ value_json.%s }}", e.ObjectID),
			UniqueID:                  deviceID + "_" + e.ObjectID,
			DeviceClass:               e.DeviceClass,
			StateClass:                e.StateClass,
			UnitOfMeasurement:         e.Unit,
			Icon:                      e.Icon,
			PayloadOn:                 e.PayloadOn,
			PayloadOff:                e.PayloadOff,
			SuggestedDisplayPrecision: e.DisplayPrecision,
		}
		// The configured icon customizes the headline weight sensor.
		if e.ObjectID == weightEntity.ObjectID && device.Icon != "" {
			component.Icon = device.Icon
		}
		if device.ExpireAfter > 0 {
			component.ExpireAfter = device.ExpireAfter
		}
		if device.ForceUpdate {
			component.ForceUpdate = true
		}
		payload.Components[deviceID+"_"+e.ObjectID] = component
	}

	// Last seen timestamp sensor sourced from the top-level lastseen field.
	lastSeen := mqtt.Component{
		Platform:      platformSensor,
		Name:          "Last Seen",
		DeviceClass:   deviceClassTimestamp,
		ValueTemplate: "{{ value_json.lastseen }}",
		UniqueID:      deviceID + "_lastseen",
	}
	if device.ExpireAfter > 0 {
		lastSeen.ExpireAfter = device.ExpireAfter
	}
	if device.ForceUpdate {
		lastSeen.ForceUpdate = true
	}
	payload.Components[deviceID+"_lastseen"] = lastSeen

	// The full decoded frame is exposed as attributes on the weight sensor.
	if component, ok := payload.Components[deviceID+"_"+weightEntity.ObjectID]; ok {
		component.JSONAttributesTopic = GenerateAttributesTopic(baseTopic, device.Address)
		payload.Components[deviceID+"_"+weightEntity.ObjectID] = component
	}

	return payload
}

// GenerateDiscoveryTopic generates the MQTT topic for Home Assistant discovery.
func GenerateDiscoveryTopic(haDiscoveryTopic, deviceAddress string) string {
	return fmt.Sprintf("%s/device/%s/config", haDiscoveryTopic, SanitizeDeviceID(deviceAddress))
}

// GenerateStateTopic generates the MQTT topic for device state.
func GenerateStateTopic(baseTopic, deviceAddress string) string {
	return fmt.Sprintf("%s/%s/state", baseTopic, SanitizeDeviceID(deviceAddress))
}

// GenerateAttributesTopic generates the MQTT topic for device attributes.
func GenerateAttributesTopic(baseTopic, deviceAddress string) string {
	return fmt.Sprintf("%s/%s/attributes", baseTopic, SanitizeDeviceID(deviceAddress))
}

// GenerateStatusTopic generates the MQTT topic for online/offline status.
func GenerateStatusTopic(baseTopic string) string {
	return baseTopic + "/status"
}
