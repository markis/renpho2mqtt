// Package controller manages the application lifecycle and coordinates all
// components.
package controller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"renpho2mqtt/internal/ble"
	"renpho2mqtt/internal/config"
	"renpho2mqtt/internal/decoder"
	"renpho2mqtt/internal/discovery"
	"renpho2mqtt/internal/mqtt"
	"renpho2mqtt/pkg/version"
)

// Static errors.
var (
	ErrDeviceNotFound = errors.New("device not found in configuration")
)

// Controller manages the application lifecycle and coordinates all components.
type Controller struct {
	config     *config.Config
	mqttClient mqtt.Client
	decoder    *decoder.Decoder

	cancel context.CancelFunc

	// Protocol tracking: discovery is only published once the device's
	// protocol is known, and later republishes reuse it.
	protocolMu     sync.RWMutex
	knownProtocols map[string]string

	healthCheckFile string

	logger *slog.Logger
}

// New creates a new controller instance.
func New(cfg *config.Config, logger *slog.Logger) (*Controller, error) {
	if logger == nil {
		logger = slog.Default()
	}

	source, err := newDeviceSource(cfg, logger)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize Bluetooth: %w", err)
	}

	controller := &Controller{
		config:          cfg,
		knownProtocols:  make(map[string]string),
		healthCheckFile: os.Getenv("HEALTHCHECK_FILE"),
		logger:          logger,
	}

	mqttConfig := mqtt.ClientConfig{
		Host:        cfg.MQTT.Host,
		Port:        cfg.MQTT.Port,
		Username:    cfg.MQTT.User,
		Password:    cfg.MQTT.Password,
		ClientID:    fmt.Sprintf("renpho2mqtt-%d", time.Now().Unix()),
		TLSEnabled:  cfg.MQTT.TLS.Enabled,
		TLSInsecure: cfg.MQTT.TLS.Insecure,
		TLSCA:       cfg.MQTT.TLS.CA,
		TLSCert:     cfg.MQTT.TLS.Cert,
		TLSKey:      cfg.MQTT.TLS.Keyfile,
		WillTopic:   discovery.GenerateStatusTopic(cfg.MQTT.BaseTopic),
		WillPayload: "offline",
		WillQoS:     1,
		WillRetain:  true,
	}

	controller.mqttClient, err = mqtt.NewClient(&mqttConfig, logger)
	if err != nil {
		return nil, fmt.Errorf("failed to create MQTT client: %w", err)
	}

	controller.decoder = decoder.NewDecoder(cfg, source, logger)
	controller.decoder.SetOnDeviceAcquired(func() {
		if err := controller.writeHealthCheck(); err != nil {
			logger.Warn("Failed to write health check after device acquisition", "error", err)
		}
	})

	return controller, nil
}

// newDeviceSource creates the BLE manager with scan filters derived from the
// configuration. Explicit device addresses are matched by address so a scale
// with an unrecognizable advertised name is still found.
func newDeviceSource(cfg *config.Config, logger *slog.Logger) (ble.DeviceSource, error) {
	addresses := make([]string, 0, len(cfg.Devices))
	for i := range cfg.Devices {
		if cfg.Devices[i].Address != "" {
			addresses = append(addresses, cfg.Devices[i].Address)
		}
	}
	manager, err := ble.NewManager(logger, ble.ScanOptions{
		NamePrefixes:  cfg.BLE.NamePrefixes,
		Addresses:     addresses,
		AcceptUnnamed: cfg.BLE.AcceptUnnamed,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to start the BLE manager: %w", err)
	}
	return manager, nil
}

// Run starts the main application.
func (c *Controller) Run() error {
	c.logger.Info("Starting renpho2mqtt", "version", version.Version)

	ctx, cancel := context.WithCancel(context.Background())
	c.cancel = cancel

	c.setupSignalHandling(ctx)
	c.setupMQTTHandlers()

	if err := c.mqttClient.Connect(); err != nil {
		return fmt.Errorf("failed to connect to MQTT: %w", err)
	}

	if err := c.mqttClient.Subscribe(c.config.MQTT.HomeAssistant.StatusTopic, 1, c.handleHAStatus); err != nil {
		c.logger.Warn("Failed to subscribe to HA status topic",
			"topic", c.config.MQTT.HomeAssistant.StatusTopic, "error", err)
	}

	statusTopic := discovery.GenerateStatusTopic(c.config.MQTT.BaseTopic)
	if err := c.mqttClient.Publish(statusTopic, "online", 1, true); err != nil {
		c.logger.Warn("Failed to publish online status", "error", err)
	}

	if err := c.writeHealthCheck(); err != nil {
		c.logger.Warn("Failed to write initial health check", "error", err)
	}

	return c.mainLoop(ctx)
}

// Shutdown performs graceful shutdown.
func (c *Controller) Shutdown() {
	c.logger.Info("Shutting down renpho2mqtt...")

	if c.cancel != nil {
		c.cancel()
	}

	statusTopic := discovery.GenerateStatusTopic(c.config.MQTT.BaseTopic)
	if c.mqttClient != nil && c.mqttClient.IsConnected() {
		if err := c.mqttClient.Publish(statusTopic, "offline", 1, true); err != nil {
			c.logger.Debug("Failed to publish offline status", "error", err)
		}
	}

	if c.decoder != nil {
		if err := c.decoder.Stop(); err != nil {
			c.logger.Debug("Error stopping decoder", "error", err)
		}
	}

	if c.mqttClient != nil {
		c.mqttClient.Disconnect()
	}

	c.logger.Info("Shutdown complete")
}

// setupSignalHandling sets up signal handlers for graceful shutdown.
func (c *Controller) setupSignalHandling(ctx context.Context) {
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		defer signal.Stop(sigChan)
		select {
		case sig := <-sigChan:
			c.logger.Info("Received signal", "signal", sig)
			c.Shutdown()
		case <-ctx.Done():
			return
		}
	}()
}

// setupMQTTHandlers configures MQTT event handlers.
func (c *Controller) setupMQTTHandlers() {
	c.mqttClient.SetOnConnectHandler(func() {
		// A broker disconnect fires the last will, publishing a retained
		// "offline" that marks every entity unavailable. Every (re)connect
		// must re-assert availability first.
		statusTopic := discovery.GenerateStatusTopic(c.config.MQTT.BaseTopic)
		if err := c.mqttClient.Publish(statusTopic, "online", 1, true); err != nil {
			c.logger.Warn("Failed to re-assert online status", "error", err)
		} else {
			c.logger.Info("MQTT connected; availability re-asserted")
		}

		c.publishDiscovery()
	})

	c.mqttClient.SetOnConnectionLostHandler(func(err error) {
		c.logger.Warn("MQTT connection lost", "error", err)
	})
}

// mainLoop runs the main application loop.
func (c *Controller) mainLoop(ctx context.Context) error {
	ticker := time.NewTicker(c.healthCheckInterval())
	defer ticker.Stop()

	if err := c.ensureDecoderRunning(ctx); err != nil {
		c.logger.Error("Failed to start decoder", "error", err)
		return err
	}

	for {
		msgChan, errChan, doneChan := c.decoder.Channels()

		select {
		case <-ctx.Done():
			return nil
		case msg := <-msgChan:
			c.handleMessage(msg)
		case err := <-errChan:
			c.handleDecoderError(ctx, err)
		case <-doneChan:
			c.handleDecoderStopped(ctx)
		case <-ticker.C:
			if err := c.writeHealthCheck(); err != nil {
				c.logger.Warn("Failed to write health check", "error", err)
			}
			if !c.decoder.IsRunning() {
				if err := c.ensureDecoderRunning(ctx); err != nil {
					c.logger.Error("Failed to ensure decoder running", "error", err)
				}
			}
		}
	}
}

// handleMessage processes an incoming device state update.
func (c *Controller) handleMessage(msg *decoder.Message) {
	if msg == nil {
		return
	}

	if err := c.writeHealthCheck(); err != nil {
		c.logger.Warn("Failed to write health check", "error", err)
	}

	c.logger.Info("Received measurement",
		"device", msg.Config.Name,
		"address", msg.DeviceID,
		"weight_kg", msg.State["weight_kg"])

	if err := c.processMessage(msg); err != nil {
		c.logger.Error("Failed to process device update", "error", err)
	}
}

// handleDecoderError handles fatal errors from the decoder and attempts recovery.
func (c *Controller) handleDecoderError(ctx context.Context, err error) {
	c.logger.Error("Decoder error", "error", err)

	if stopErr := c.decoder.Stop(); stopErr != nil {
		c.logger.Debug("Error stopping decoder", "error", stopErr)
	}

	if restartErr := c.ensureDecoderRunning(ctx); restartErr != nil {
		c.logger.Error("Failed to restart decoder", "error", restartErr)
	}
}

// handleDecoderStopped handles unexpected decoder stops and attempts restart.
func (c *Controller) handleDecoderStopped(ctx context.Context) {
	c.logger.Warn("Decoder stopped unexpectedly, restarting...")
	if err := c.ensureDecoderRunning(ctx); err != nil {
		c.logger.Error("Failed to restart decoder", "error", err)
	}
}

// ensureDecoderRunning starts the decoder if it is not running.
func (c *Controller) ensureDecoderRunning(ctx context.Context) error {
	if c.decoder.IsRunning() {
		return nil
	}
	c.logger.Info("Starting decoder with direct BLE access...")
	if err := c.decoder.Start(ctx); err != nil {
		return fmt.Errorf("failed to start decoder: %w", err)
	}
	return nil
}

// healthCheckInterval returns how often the liveness file is refreshed.
func (c *Controller) healthCheckInterval() time.Duration {
	if c.config.General.HealthCheckIntervalSeconds < 1 {
		return 30 * time.Second
	}
	return time.Duration(c.config.General.HealthCheckIntervalSeconds) * time.Second
}

// writeHealthCheck touches the health check file to update its modification
// time. It is a no-op when health checks are disabled or no file is set.
func (c *Controller) writeHealthCheck() error {
	if !c.config.General.HealthCheckEnabled || c.healthCheckFile == "" {
		return nil
	}

	filePath := filepath.Clean(c.healthCheckFile)
	now := time.Now()

	err := os.Chtimes(filePath, now, now)
	if err == nil {
		return nil
	}

	if !os.IsNotExist(err) {
		return fmt.Errorf("failed to update health check file: %w", err)
	}

	// filePath comes from operator configuration, not from untrusted input.
	file, err := os.Create(filePath)
	if err != nil {
		return fmt.Errorf("failed to create health check file: %w", err)
	}
	if closeErr := file.Close(); closeErr != nil {
		return fmt.Errorf("failed to close health check file: %w", closeErr)
	}
	return nil
}

// processMessage publishes a single device state update from the decoder.
func (c *Controller) processMessage(msg *decoder.Message) error {
	if msg.Config == nil {
		return fmt.Errorf("%w: %s", ErrDeviceNotFound, msg.DeviceID)
	}

	statePayload := mqtt.StatePayload{
		Values:   msg.State,
		LastSeen: time.Now().Format(time.RFC3339),
	}

	stateTopic := discovery.GenerateStateTopic(c.config.MQTT.BaseTopic, msg.DeviceID)
	if err := c.mqttClient.Publish(stateTopic, statePayload.TopLevel(), 1, true); err != nil {
		return fmt.Errorf("failed to publish state: %w", err)
	}

	attributesTopic := discovery.GenerateAttributesTopic(c.config.MQTT.BaseTopic, msg.DeviceID)
	if err := c.mqttClient.Publish(attributesTopic, msg.Attributes, 1, true); err != nil {
		return fmt.Errorf("failed to publish attributes: %w", err)
	}

	c.rememberDeviceProtocol(msg.DeviceID, msg.Protocol)
	c.publishDeviceDiscovery(msg.DeviceID, msg.Config)

	return nil
}

// publishDiscovery publishes Home Assistant discovery messages for all
// configured devices whose protocol is known. Publishing before the protocol
// is known would announce entities the device may not support.
func (c *Controller) publishDiscovery() {
	if !c.config.MQTT.HomeAssistant.Enabled {
		return
	}

	c.logger.Info("Publishing Home Assistant discovery messages")

	for i := range c.config.Devices {
		device := &c.config.Devices[i]
		if device.Address == "" {
			continue
		}
		if _, ok := c.deviceProtocol(device.Address); !ok {
			continue
		}
		c.publishDeviceDiscovery(device.Address, device)
	}
}

// deviceProtocol returns the protocol reported by the device at the given
// address, if it has reported yet.
func (c *Controller) deviceProtocol(address string) (string, bool) {
	c.protocolMu.RLock()
	defer c.protocolMu.RUnlock()
	protocol, ok := c.knownProtocols[address]
	return protocol, ok
}

// rememberDeviceProtocol records the protocol a device reported.
func (c *Controller) rememberDeviceProtocol(address, protocol string) {
	c.protocolMu.Lock()
	defer c.protocolMu.Unlock()
	c.knownProtocols[address] = protocol
}

// publishDeviceDiscovery publishes the discovery payload for one device.
func (c *Controller) publishDeviceDiscovery(address string, device *config.DeviceConfig) {
	if !c.config.MQTT.HomeAssistant.Enabled {
		return
	}

	deviceConfig := *device
	deviceConfig.Address = address
	payload := discovery.GenerateDiscoveryPayload(c.config.MQTT.BaseTopic, &deviceConfig)
	topic := discovery.GenerateDiscoveryTopic(c.config.MQTT.HomeAssistant.DiscoveryPrefix, address)

	if err := c.mqttClient.Publish(topic, payload, 1, true); err != nil {
		c.logger.Warn("Failed to publish discovery for device", "address", address, "error", err)
		return
	}

	c.logger.Debug("Published discovery for device", "address", address, "topic", topic)
}

// handleHAStatus handles Home Assistant status messages.
func (c *Controller) handleHAStatus(_ string, payload []byte) {
	c.logger.Debug("Home Assistant status received", "payload", string(payload))
	c.publishDiscovery()
}
