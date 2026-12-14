// Package decoder implements the Renpho scale protocols and the per-device
// supervision that keeps readings flowing.
//
// The Decoder owns one supervisor goroutine per configured device. Each
// supervisor waits for the device's advertisement (through a shared scan
// fan-out), connects, runs a protocol session, publishes the reading, and
// reconnects after a cooldown. Decoded state updates reach the controller
// through Channels.
package decoder

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"renpho2mqtt/internal/ble"
	"renpho2mqtt/internal/config"
)

// Decoder errors.
var (
	ErrDecoderRunning   = errors.New("decoder is already running")
	ErrNoDeviceSource   = errors.New("decoder has no device source")
	ErrScanFanOutClosed = errors.New("scan fan-out closed")
)

// Reconnect and buffering constants.
const (
	reconnectDelayStart = 500 * time.Millisecond
	reconnectDelayMax   = 5 * time.Second
	scanRestartBackoff  = time.Second
	sessionSettleDelay  = 2 * time.Second
	msgChanSize         = 32
	advChanSize         = 8
)

// Decoder supervises the BLE connections for all configured devices and
// decodes scale frames into state updates.
type Decoder struct {
	config *config.Config
	logger *slog.Logger
	source ble.DeviceSource

	msgChan  chan *Message
	errChan  chan error
	doneChan chan struct{}

	onDeviceAcquired func()

	cancel context.CancelFunc
	wg     sync.WaitGroup

	// mu guards the running flag, the scan fan-out subscribers, and the
	// address claims that stop two configurations sharing one device.
	mu          sync.Mutex
	running     bool
	subscribers map[chan ble.Advertisement]struct{}
	claims      map[string]string
}

// NewDecoder creates a decoder for the given configuration. The device
// source (BLE hardware access) is injected, enabling tests with fakes.
func NewDecoder(cfg *config.Config, source ble.DeviceSource, logger *slog.Logger) *Decoder {
	if logger == nil {
		logger = slog.Default()
	}
	return &Decoder{
		config:      cfg,
		logger:      logger,
		source:      source,
		msgChan:     make(chan *Message, msgChanSize),
		errChan:     make(chan error, 1),
		doneChan:    make(chan struct{}),
		subscribers: make(map[chan ble.Advertisement]struct{}),
		claims:      make(map[string]string),
	}
}

// SetOnDeviceAcquired registers a callback invoked after every successful
// device (re-)acquisition.
func (d *Decoder) SetOnDeviceAcquired(fn func()) {
	d.onDeviceAcquired = fn
}

// Channels returns the decoder output channels: decoded messages, fatal
// errors, and the closed-on-stop signal.
func (d *Decoder) Channels() (<-chan *Message, <-chan error, <-chan struct{}) {
	return d.msgChan, d.errChan, d.doneChan
}

// IsRunning reports whether the decoder is currently running.
func (d *Decoder) IsRunning() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.running
}

// Start starts scanning and the per-device supervisors. It fails when the
// decoder is already running or has no device source.
func (d *Decoder) Start(ctx context.Context) error {
	d.mu.Lock()
	if d.running {
		d.mu.Unlock()
		return ErrDecoderRunning
	}
	if d.source == nil {
		d.mu.Unlock()
		return ErrNoDeviceSource
	}
	d.running = true
	d.claims = make(map[string]string)
	d.doneChan = make(chan struct{})

	runCtx, cancel := context.WithCancel(ctx)
	d.cancel = cancel
	deviceCount := len(d.config.Devices)
	d.mu.Unlock()

	d.wg.Add(1)
	go d.runScanLoop(runCtx)

	for i := range d.config.Devices {
		deviceCfg := &d.config.Devices[i]
		d.wg.Add(1)
		go d.runSupervisor(runCtx, deviceCfg)
	}

	d.logger.Info("Decoder started", "devices", deviceCount)
	return nil
}

// Stop cancels all sessions and waits for them to wind down.
func (d *Decoder) Stop() error {
	d.mu.Lock()
	if !d.running {
		d.mu.Unlock()
		return nil
	}
	cancel := d.cancel
	doneChan := d.doneChan
	d.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	d.wg.Wait()

	d.mu.Lock()
	d.running = false
	d.mu.Unlock()

	close(doneChan)
	d.logger.Info("Decoder stopped")
	return nil
}

// runScanLoop keeps a BLE scan running for the lifetime of the decoder and
// fans out matching advertisements to the device supervisors.
func (d *Decoder) runScanLoop(ctx context.Context) {
	defer d.wg.Done()

	for ctx.Err() == nil {
		advCh, err := d.source.Scan(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			d.logger.Error("Scan failed; retrying", "error", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(scanRestartBackoff):
			}
			continue
		}

		for adv := range advCh {
			if ctx.Err() != nil {
				return
			}
			d.fanOut(adv)
		}

		if ctx.Err() != nil {
			return
		}
		d.logger.Warn("Scan ended unexpectedly; restarting")
		select {
		case <-ctx.Done():
			return
		case <-time.After(scanRestartBackoff):
		}
	}
}

// fanOut delivers an advertisement to all supervisors. Slow supervisors drop
// advertisements; they reappear on the next advertising interval.
func (d *Decoder) fanOut(adv ble.Advertisement) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for ch := range d.subscribers {
		select {
		case ch <- adv:
		default:
		}
	}
}

// subscribe registers an advertisement channel with the scan fan-out.
func (d *Decoder) subscribe() (chan ble.Advertisement, func()) {
	ch := make(chan ble.Advertisement, advChanSize)
	d.mu.Lock()
	d.subscribers[ch] = struct{}{}
	d.mu.Unlock()
	return ch, func() {
		d.mu.Lock()
		delete(d.subscribers, ch)
		d.mu.Unlock()
	}
}

// claim marks a device address as owned by a configuration.
func (d *Decoder) claim(adv ble.Advertisement, deviceCfg *config.DeviceConfig) bool {
	d.mu.Lock()
	defer d.mu.Unlock()

	for i := range d.config.Devices {
		cfg := &d.config.Devices[i]
		if cfg.Address != "" && strings.EqualFold(cfg.Address, adv.Address) && cfg != deviceCfg {
			return false
		}
	}

	if owner, claimed := d.claims[adv.Address]; claimed {
		return owner == deviceKey(deviceCfg)
	}

	d.claims[adv.Address] = deviceKey(deviceCfg)
	return true
}

// releaseClaim drops a claim on a device address when owned by the
// configuration.
func (d *Decoder) releaseClaim(address string, deviceCfg *config.DeviceConfig) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.claims[address] == deviceKey(deviceCfg) {
		delete(d.claims, address)
	}
}

// deviceKey returns a stable key for a device configuration.
func deviceKey(deviceCfg *config.DeviceConfig) string {
	if deviceCfg.Address != "" {
		return "addr:" + deviceCfg.Address
	}
	return "name:" + deviceCfg.Name
}

// runSupervisor keeps a device measured: wait for its advertisement, run a
// session, then reconnect after the cooldown. Failed attempts back off.
func (d *Decoder) runSupervisor(ctx context.Context, deviceCfg *config.DeviceConfig) {
	defer d.wg.Done()

	logger := d.logger.With("device", deviceCfg.Name)
	address := deviceCfg.Address
	delay := time.Duration(0)

	for ctx.Err() == nil {
		if !waitOrDone(ctx, delay) {
			return
		}
		delay = 0

		adv, err := d.waitForAdvertisement(ctx, deviceCfg, address)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			logger.Error("Failed to acquire advertisement", "error", err)
			delay = nextReconnectDelay(delay, d.config.BLE.DeviceRetryInterval())
			continue
		}
		if address == "" {
			address = adv.Address
			logger.Info("Resolved device address", "address", address)
		}

		device, err := d.connectDevice(ctx, adv)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			logger.Error("Failed to connect to device", "address", adv.Address, "error", err)
			d.releaseClaim(adv.Address, deviceCfg)
			delay = nextReconnectDelay(delay, d.config.BLE.DeviceRetryInterval())
			continue
		}

		if d.onDeviceAcquired != nil {
			d.onDeviceAcquired()
		}

		protocol := sessionProtocol(device, deviceCfg)
		logger.Info("Device acquired", "address", adv.Address, "profile", device.Profile(), "protocol", protocol)

		measured, sessionErr := d.runSession(ctx, device, adv, deviceCfg, protocol, logger, func(measurement Measurement) {
			d.emitMeasurement(deviceCfg, adv, protocol, measurement)
		})

		if err := device.Disconnect(); err != nil {
			logger.Debug("Failed to disconnect device after session", "address", adv.Address, "error", err)
		}
		d.releaseClaim(adv.Address, deviceCfg)
		if ctx.Err() != nil {
			return
		}

		delay = d.nextDelay(logger, deviceCfg, measured, sessionErr, delay)
	}
}

// waitOrDone sleeps for delay, reporting false when the context ends first. A
// zero delay returns immediately.
func waitOrDone(ctx context.Context, delay time.Duration) bool {
	if delay <= 0 {
		return ctx.Err() == nil
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(delay):
		return true
	}
}

// nextDelay decides how long to wait after a session ends: backoff after a
// failed session, the cooldown after a reading, and the cooldown (or a short
// settle when disabled) after a session that produced no reading.
func (d *Decoder) nextDelay(
	logger *slog.Logger,
	deviceCfg *config.DeviceConfig,
	measured bool,
	sessionErr error,
	delay time.Duration,
) time.Duration {
	switch {
	case sessionErr != nil && !errors.Is(sessionErr, context.Canceled):
		logger.Warn("BLE session ended with an error; reconnecting", "error", sessionErr)
		return nextReconnectDelay(delay, d.config.BLE.DeviceRetryInterval())
	case measured:
		logger.Info("Measurement published; cooling down", "cooldown", deviceCfg.Cooldown())
		return deviceCfg.Cooldown()
	default:
		// A clean session without a reading means nobody was on the scale.
		// Wait out the cooldown rather than hammering the link.
		logger.Debug("Session ended without a reading; cooling down", "cooldown", deviceCfg.Cooldown())
		if cooldown := deviceCfg.Cooldown(); cooldown > 0 {
			return cooldown
		}
		return sessionSettleDelay
	}
}

// runSession runs the protocol session matching the device's GATT profile.
func (d *Decoder) runSession(
	ctx context.Context,
	device ble.Device,
	adv ble.Advertisement,
	deviceCfg *config.DeviceConfig,
	protocol string,
	logger *slog.Logger,
	emit func(Measurement),
) (bool, error) {
	opts := sessionOptions{
		device: device,
		config: deviceCfg,
		adv:    adv,
		logger: logger,
		emit:   emit,
		now:    time.Now,
	}

	if protocol == ProtocolLeFu {
		return runLeFuSession(ctx, opts)
	}
	return runQNSession(ctx, opts)
}

// Sniff runs one protocol session against an already connected device and
// delivers every measurement to emit. It backs the diagnostic tool.
func Sniff(
	ctx context.Context,
	device ble.Device,
	adv ble.Advertisement,
	deviceCfg *config.DeviceConfig,
	logger *slog.Logger,
	emit func(Measurement),
) error {
	if logger == nil {
		logger = slog.Default()
	}
	d := &Decoder{logger: logger}
	_, err := d.runSession(ctx, device, adv, deviceCfg, sessionProtocol(device, deviceCfg), logger, emit)
	return err
}

// sessionProtocol resolves the protocol a connected device speaks. The
// configuration can pin the protocol; otherwise the GATT profile decides.
func sessionProtocol(device ble.Device, deviceCfg *config.DeviceConfig) string {
	switch deviceCfg.Protocol {
	case config.ProtocolQN:
		return ProtocolQN
	case config.ProtocolLeFu:
		return ProtocolLeFu
	}
	if device.Profile() == ble.ProfileLeFu {
		return ProtocolLeFu
	}
	return ProtocolQN
}

// waitForAdvertisement subscribes to the scan fan-out and waits for a
// matching, unclaimed advertisement. An empty address matches the first
// discovered Renpho-family scale; a resolved address pins later attempts.
func (d *Decoder) waitForAdvertisement(
	ctx context.Context,
	deviceCfg *config.DeviceConfig,
	address string,
) (ble.Advertisement, error) {
	advCh, unsubscribe := d.subscribe()
	defer unsubscribe()

	for {
		select {
		case <-ctx.Done():
			return ble.Advertisement{}, fmt.Errorf("supervisor canceled: %w", ctx.Err())
		case adv, ok := <-advCh:
			if !ok {
				return ble.Advertisement{}, ErrScanFanOutClosed
			}
			if address != "" && !strings.EqualFold(adv.Address, address) {
				continue
			}
			if !d.claim(adv, deviceCfg) {
				continue
			}
			return adv, nil
		}
	}
}

// connectDevice connects to an advertisement with the configured timeout.
func (d *Decoder) connectDevice(ctx context.Context, adv ble.Advertisement) (ble.Device, error) {
	connectCtx, cancel := context.WithTimeout(ctx, d.config.BLE.ConnectTimeout())
	defer cancel()
	device, err := d.source.Connect(connectCtx, adv)
	if err != nil {
		return nil, fmt.Errorf("connect attempt failed: %w", err)
	}
	return device, nil
}

// emitMeasurement converts a reading into a state update and delivers it to
// the controller.
func (d *Decoder) emitMeasurement(
	deviceCfg *config.DeviceConfig,
	adv ble.Advertisement,
	protocol string,
	measurement Measurement,
) {
	state, attributes := buildState(deviceCfg, measurement)
	attributes["address"] = adv.Address
	attributes["protocol"] = protocol
	if adv.RSSI != 0 {
		state["rssi"] = adv.RSSI
		attributes["rssi"] = adv.RSSI
	}

	msg := &Message{
		DeviceID:   adv.Address,
		Protocol:   protocol,
		RSSI:       adv.RSSI,
		Config:     deviceCfg,
		State:      state,
		Attributes: attributes,
	}

	select {
	case d.msgChan <- msg:
	default:
		d.logger.Warn("Message channel full; dropping state update", "device", deviceCfg.Name, "address", adv.Address)
	}
}

// buildState derives the published entity values. The scale reports the total
// weight resting on it; salt weight and salt level subtract the configured
// tare (the empty tank assembly) from that total.
func buildState(deviceCfg *config.DeviceConfig, measurement Measurement) (map[string]any, map[string]any) {
	state := map[string]any{
		"weight_kg": measurement.WeightKG,
	}
	attributes := map[string]any{
		"weight_kg": measurement.WeightKG,
		"stable":    measurement.Stable,
	}
	if measurement.ImpedanceOhms > 0 {
		attributes["impedance_ohms"] = measurement.ImpedanceOhms
	}
	if measurement.Battery > 0 {
		state["battery"] = measurement.Battery
		attributes["battery"] = measurement.Battery
	}

	net := measurement.WeightKG - deviceCfg.TareKG
	if net < 0 {
		net = 0
	}
	if deviceCfg.TareKG > 0 || deviceCfg.HasSaltCalibration() {
		salt := round2(net)
		state["salt_kg"] = salt
		attributes["salt_kg"] = salt
	}

	if deviceCfg.HasSaltCalibration() {
		percent := net / deviceCfg.SaltCapacityKG * 100
		percent = min(max(percent, 0), 100)
		percent = round1(percent)
		state["salt_percent"] = percent
		attributes["salt_percent"] = percent
		if percent <= deviceCfg.LowSaltPercent {
			state["low_salt"] = "ON"
		} else {
			state["low_salt"] = "OFF"
		}
	}

	return state, attributes
}

// nextReconnectDelay doubles the reconnect delay, capped by maxDelay.
func nextReconnectDelay(current, maxDelay time.Duration) time.Duration {
	if maxDelay <= 0 {
		maxDelay = reconnectDelayMax
	}
	if current <= 0 {
		return reconnectDelayStart
	}
	return min(current*2, maxDelay)
}
