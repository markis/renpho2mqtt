// Package ble provides the Bluetooth Low Energy hardware access layer.
//
// It wraps a BLE stack (BlueZ on Linux, CoreBluetooth on macOS) and exposes a
// small interface for discovering Renpho/QN-family scales and exchanging data
// with them over their vendor GATT profile. It is intentionally free of
// protocol knowledge: framing, the weighing handshake, and decoding live in
// the decoder package.
package ble

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"tinygo.org/x/bluetooth"
)

// Vendor GATT profiles exposed by Renpho-family scales.
const (
	// QingNiu (QN) hardware, preferred layout.
	QNServiceUUID    = "0000fff0-0000-1000-8000-00805f9b34fb"
	QNNotifyCharUUID = "0000fff1-0000-1000-8000-00805f9b34fb"
	QNWriteCharUUID  = "0000fff2-0000-1000-8000-00805f9b34fb"

	// QingNiu (QN) hardware, alternate layout used by some rebadges.
	QNAltServiceUUID    = "0000ffe0-0000-1000-8000-00805f9b34fb"
	QNAltNotifyCharUUID = "0000ffe1-0000-1000-8000-00805f9b34fb"
	QNAltIndCharUUID    = "0000ffe2-0000-1000-8000-00805f9b34fb"
	QNAltWriteCharUUID  = "0000ffe3-0000-1000-8000-00805f9b34fb"
	QNAltTimeCharUUID   = "0000ffe4-0000-1000-8000-00805f9b34fb"

	// LeFu hardware (Renpho 0x55AA protocol).
	LeFuServiceUUID    = "00001a10-0000-1000-8000-00805f9b34fb"
	LeFuNotifyCharUUID = "00002a10-0000-1000-8000-00805f9b34fb"
	LeFuWriteCharUUID  = "00002a11-0000-1000-8000-00805f9b34fb"

	// Standard services for battery and device information.
	BatteryServiceUUID    = "0000180f-0000-1000-8000-00805f9b34fb"
	BatteryLevelCharUUID  = "00002a19-0000-1000-8000-00805f9b34fb"
	DeviceInfoServiceUUID = "0000180a-0000-1000-8000-00805f9b34fb"
	FirmwareCharUUID      = "00002a26-0000-1000-8000-00805f9b34fb"
	ModelCharUUID         = "00002a24-0000-1000-8000-00805f9b34fb"
	ManufacturerCharUUID  = "00002a29-0000-1000-8000-00805f9b34fb"
)

// Resolved protocol profile names reported by Device.Profile.
const (
	ProfileQN   = "QN"
	ProfileLeFu = "LEFU"
)

// ManufacturerCompanyLeFu is the Bluetooth SIG company identifier used by
// LeFu hardware in its manufacturer data.
const ManufacturerCompanyLeFu = 0x1A10

// scanChanSize bounds the advertisement channel; dropped advertisements
// reappear on the next advertising interval.
const scanChanSize = 32

// scanStartGrace distinguishes a blocking scan backend (macOS CoreBluetooth,
// where adapter.Scan blocks until StopScan) from a non-blocking one (Linux
// BlueZ, where it returns immediately).
const scanStartGrace = 500 * time.Millisecond

// Static errors for the BLE layer.
var (
	ErrAdapterUnavailable     = errors.New("bluetooth adapter unavailable")
	ErrDeviceNotFound         = errors.New("device with matching service not found")
	ErrCharacteristicNotFound = errors.New("characteristic not found")
	ErrScanAlreadyRunning     = errors.New("scan already in progress")
	ErrWriteIncomplete        = errors.New("short write to BLE device")
	ErrNoWriteCharacteristic  = errors.New("device has no write characteristic")
)

// Advertisement represents a discovered Renpho-family BLE device.
type Advertisement struct {
	// Address is the platform device address. On Linux this is a
	// XX:XX:XX:XX:XX:XX MAC; on macOS it is an opaque UUID.
	Address string
	// Name is the advertised local name (for example "QN-Scale").
	Name string
	// RSSI is the received signal strength in dBm.
	RSSI int16
	// Services lists the advertised service UUIDs, lowercase.
	Services []string
	// ModelID is the LeFu advertisement model identifier, when present.
	ModelID uint16
	// HasModelID reports whether ModelID was decoded from manufacturer data.
	HasModelID bool
	// Raw carries the platform-specific scan result needed to connect. Only
	// the concrete Manager understands its contents.
	Raw any
}

// Device represents a connected scale.
type Device interface {
	// SubscribeNotifications enables notifications on every notification or
	// indication characteristic of the resolved profile and delivers received
	// frames to fn. fn must not block.
	SubscribeNotifications(fn func([]byte)) error
	// Write sends data to the profile's write characteristic with an
	// acknowledged write request.
	Write(data []byte) error
	// WriteWithoutResponse sends data without acknowledgment.
	WriteWithoutResponse(data []byte) error
	// ReadCharacteristic reads one standard characteristic (for example the
	// battery level). It returns an empty slice when unavailable.
	ReadCharacteristic(serviceUUID, charUUID string) ([]byte, error)
	// Profile reports the resolved GATT profile: ProfileQN or ProfileLeFu.
	Profile() string
	// Disconnect terminates the BLE connection.
	Disconnect() error
}

// ScanOptions controls which advertisements are reported.
type ScanOptions struct {
	// NamePrefixes match the advertised local name case-insensitively.
	NamePrefixes []string
	// Addresses match explicit device addresses case-insensitively. They let
	// a scale with an unrecognizable advertised name be found without
	// accepting every advertisement in range.
	Addresses []string
	// AcceptUnnamed accepts every advertisement. Use it when a scale does not
	// advertise a recognizable name or service and its address is configured
	// explicitly.
	AcceptUnnamed bool
}

// DeviceSource provides access to BLE devices. Both startup and recovery
// funnel through it, and tests inject fakes.
type DeviceSource interface {
	// Scan starts scanning and delivers matched advertisements on the
	// returned channel. Scanning stops when ctx is canceled; the channel is
	// closed afterwards.
	Scan(ctx context.Context) (<-chan Advertisement, error)
	// Connect establishes a GATT connection to the advertised device, bounded
	// by ctx.
	Connect(ctx context.Context, adv Advertisement) (Device, error)
}

// Manager implements DeviceSource using the tinygo bluetooth stack.
type Manager struct {
	adapter *bluetooth.Adapter
	logger  *slog.Logger
	options ScanOptions

	mu       sync.Mutex
	scanning bool
}

// compile-time check that Manager implements DeviceSource.
var _ DeviceSource = (*Manager)(nil)

// NewManager enables the default Bluetooth adapter and returns a manager.
func NewManager(logger *slog.Logger, options ScanOptions) (*Manager, error) {
	if logger == nil {
		logger = slog.Default()
	}
	adapter := bluetooth.DefaultAdapter
	if err := adapter.Enable(); err != nil {
		return nil, errors.Join(ErrAdapterUnavailable, err)
	}
	return &Manager{adapter: adapter, logger: logger, options: options}, nil
}

// Scan starts a BLE scan and returns a channel of matching advertisements.
func (m *Manager) Scan(ctx context.Context) (<-chan Advertisement, error) {
	m.mu.Lock()
	if m.scanning {
		m.mu.Unlock()
		return nil, ErrScanAlreadyRunning
	}
	m.scanning = true
	m.mu.Unlock()

	results := make(chan Advertisement, scanChanSize)
	scanReturn := make(chan error, 1)

	// Buffered writes: the scanner must never block on a slow consumer.
	go func() {
		scanReturn <- m.adapter.Scan(func(_ *bluetooth.Adapter, res bluetooth.ScanResult) {
			if ctx.Err() != nil {
				return
			}
			adv, ok := m.matchAdvertisement(res)
			if !ok {
				return
			}
			select {
			case results <- adv:
			default:
			}
		})
	}()

	nonBlocking := false
	select {
	case err := <-scanReturn:
		if err != nil {
			m.mu.Lock()
			m.scanning = false
			m.mu.Unlock()
			return nil, fmt.Errorf("failed to start scan: %w", err)
		}
		nonBlocking = true
	case <-time.After(scanStartGrace):
		// Blocking platform (macOS): the scan runs inside adapter.Scan.
	}

	go func() {
		<-ctx.Done()
		if err := m.adapter.StopScan(); err != nil {
			m.logger.Warn("Failed to stop scan", "error", err)
		}
		if !nonBlocking {
			if err := <-scanReturn; err != nil {
				m.logger.Warn("Scan ended with error", "error", err)
			}
		}
		close(results)
		m.mu.Lock()
		m.scanning = false
		m.mu.Unlock()
	}()

	return results, nil
}

// matchAdvertisement reports whether a scan result is a likely Renpho-family
// scale, returning the normalized advertisement.
func (m *Manager) matchAdvertisement(res bluetooth.ScanResult) (Advertisement, bool) {
	name := res.LocalName()
	services := make([]string, 0, len(res.ServiceUUIDs()))
	knownService := false
	for _, uuid := range res.ServiceUUIDs() {
		service := strings.ToLower(uuid.String())
		services = append(services, service)
		if isVendorService(service) {
			knownService = true
		}
	}

	nameMatch := matchesAnyPrefix(name, m.options.NamePrefixes)
	addressMatch := matchesAnyAddress(res.Address.String(), m.options.Addresses)
	leFuManufacturer := false
	modelID, hasModelID := leFuModelFromManufacturerData(res.ManufacturerData())
	if hasModelID {
		leFuManufacturer = true
	}

	if !nameMatch && !addressMatch && !knownService && !leFuManufacturer && !m.options.AcceptUnnamed {
		return Advertisement{}, false
	}

	return Advertisement{
		Address:    res.Address.String(),
		Name:       name,
		RSSI:       res.RSSI,
		Services:   services,
		ModelID:    modelID,
		HasModelID: hasModelID,
		Raw:        res,
	}, true
}

// leFuModelFromManufacturerData extracts the LeFu model identifier from
// Renpho manufacturer data. The 0x55AA advertisement carries the constant
// 00 04 prefix followed by the model id; the six bytes after that echo the
// MAC address.
func leFuModelFromManufacturerData(data []bluetooth.ManufacturerDataElement) (uint16, bool) {
	for _, element := range data {
		if element.CompanyID != ManufacturerCompanyLeFu {
			continue
		}
		payload := element.Data
		if len(payload) < 4 || payload[0] != 0x00 || payload[1] != 0x04 {
			continue
		}
		return uint16(payload[2])<<8 | uint16(payload[3]), true
	}
	return 0, false
}

// isVendorService reports whether a UUID is one of the vendor scale services.
func isVendorService(service string) bool {
	switch service {
	case QNServiceUUID, QNAltServiceUUID, LeFuServiceUUID:
		return true
	default:
		return false
	}
}

// matchesAnyPrefix reports a case-insensitive prefix match against any of the
// configured names.
func matchesAnyPrefix(name string, prefixes []string) bool {
	if name == "" {
		return false
	}
	lower := strings.ToLower(name)
	for _, prefix := range prefixes {
		if prefix != "" && strings.HasPrefix(lower, strings.ToLower(prefix)) {
			return true
		}
	}
	return false
}

// matchesAnyAddress reports a case-insensitive address match. macOS exposes
// opaque lowercase UUIDs where Linux exposes uppercase MACs.
func matchesAnyAddress(address string, candidates []string) bool {
	for _, candidate := range candidates {
		if candidate != "" && strings.EqualFold(candidate, address) {
			return true
		}
	}
	return false
}

// Connect establishes a GATT connection and resolves the device's vendor
// profile.
func (m *Manager) Connect(ctx context.Context, adv Advertisement) (Device, error) {
	res, ok := adv.Raw.(bluetooth.ScanResult)
	if !ok {
		return nil, fmt.Errorf("%w: advertisement is not from this manager", ErrDeviceNotFound)
	}

	type connectResult struct {
		device bluetooth.Device
		err    error
	}
	resultCh := make(chan connectResult, 1)

	go func() {
		device, err := m.adapter.Connect(res.Address, bluetooth.ConnectionParams{})
		resultCh <- connectResult{device, err}
	}()

	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("connect canceled: %w", ctx.Err())
	case result := <-resultCh:
		if result.err != nil {
			return nil, fmt.Errorf("failed to connect to %s: %w", adv.Address, result.err)
		}
		return newScaleDevice(result.device, m.logger)
	}
}

// scaleDevice is a connected scale. The GATT profile is resolved once at
// connect time and the characteristics are reused for the connection.
type scaleDevice struct {
	device     bluetooth.Device
	readChars  []bluetooth.DeviceCharacteristic
	writeChar  *bluetooth.DeviceCharacteristic
	profile    string
	logger     *slog.Logger
	disconnect sync.Once
}

// compile-time check that scaleDevice implements Device.
var _ Device = (*scaleDevice)(nil)

// profileSpec pairs a service with its notification/indication and write
// characteristics.
type profileSpec struct {
	name       string
	service    string
	readChars  []string
	writeChars []string
}

// profiles lists the GATT profiles Renpho-family scales expose, in priority
// order.
var profiles = []profileSpec{
	{
		name:       ProfileQN,
		service:    QNServiceUUID,
		readChars:  []string{QNNotifyCharUUID},
		writeChars: []string{QNWriteCharUUID},
	},
	{
		name:       ProfileQN,
		service:    QNAltServiceUUID,
		readChars:  []string{QNAltNotifyCharUUID, QNAltIndCharUUID},
		writeChars: []string{QNAltWriteCharUUID, QNAltTimeCharUUID},
	},
	{
		name:       ProfileLeFu,
		service:    LeFuServiceUUID,
		readChars:  []string{LeFuNotifyCharUUID},
		writeChars: []string{LeFuWriteCharUUID},
	},
}

// newScaleDevice resolves the device's GATT profile and returns a usable
// device. The first profile with a resolvable notification characteristic
// wins; the write characteristic is optional so notify-only scales still work.
func newScaleDevice(device bluetooth.Device, logger *slog.Logger) (*scaleDevice, error) {
	var lastErr error
	for _, spec := range profiles {
		result, err := resolveProfile(device, spec, logger)
		if err != nil {
			lastErr = err
			continue
		}
		if result != nil {
			return result, nil
		}
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, ErrDeviceNotFound
}

// resolveProfile resolves one GATT profile. It returns nil (without error)
// when the device does not expose the profile's service.
func resolveProfile(device bluetooth.Device, spec profileSpec, logger *slog.Logger) (*scaleDevice, error) {
	serviceUUID, err := bluetooth.ParseUUID(spec.service)
	if err != nil {
		return nil, fmt.Errorf("invalid %s service UUID: %w", spec.name, err)
	}

	services, err := device.DiscoverServices([]bluetooth.UUID{serviceUUID})
	if err != nil {
		if errors.Is(err, bluetooth.ErrServiceNotFound) {
			return nil, nil //nolint:nilnil // miss means "try the next profile"
		}
		return nil, fmt.Errorf("failed to discover %s services: %w", spec.name, err)
	}
	if len(services) == 0 {
		return nil, nil //nolint:nilnil // miss means "try the next profile"
	}

	// Discover every characteristic once and select by UUID. Requesting a
	// fixed list fails outright when an optional characteristic (such as the
	// alternate layout's dedicated time characteristic) is absent.
	chars, err := services[0].DiscoverCharacteristics(nil)
	if err != nil {
		return nil, fmt.Errorf("failed to discover %s characteristics: %w", spec.name, err)
	}
	byUUID := make(map[string]bluetooth.DeviceCharacteristic, len(chars))
	for _, char := range chars {
		byUUID[char.UUID().String()] = char
	}

	readChars := make([]bluetooth.DeviceCharacteristic, 0, len(spec.readChars))
	for _, uuid := range spec.readChars {
		if char, ok := byUUID[uuid]; ok {
			readChars = append(readChars, char)
		}
	}
	if len(readChars) == 0 {
		return nil, nil //nolint:nilnil // profile incomplete; try the next
	}

	deviceProfile := &scaleDevice{
		device:    device,
		readChars: readChars,
		profile:   spec.name,
		logger:    logger,
	}

	// The write characteristic is optional: the LeFu basic flavor is
	// notify-only, and some QN firmware exposes notifications but no writes.
	// The first available write characteristic in priority order is used.
	for _, uuid := range spec.writeChars {
		char, ok := byUUID[uuid]
		if !ok {
			continue
		}
		deviceProfile.writeChar = &char
		break
	}

	return deviceProfile, nil
}

// SubscribeNotifications enables notifications on every profile read
// characteristic. Alternate-layout devices may expose an indication
// characteristic that cannot be enabled; at least one must succeed.
func (d *scaleDevice) SubscribeNotifications(fn func([]byte)) error {
	var firstErr error
	enabled := 0
	for _, char := range d.readChars {
		if err := char.EnableNotifications(fn); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("failed to enable notifications on %s: %w", char.UUID().String(), err)
			}
			continue
		}
		enabled++
	}
	if enabled == 0 {
		if firstErr != nil {
			return firstErr
		}
		return ErrCharacteristicNotFound
	}
	return nil
}

// Write sends data to the write characteristic with an acknowledged write.
func (d *scaleDevice) Write(data []byte) error {
	if d.writeChar == nil {
		return ErrNoWriteCharacteristic
	}
	n, err := d.writeChar.Write(data)
	if err != nil {
		return fmt.Errorf("failed to write to device: %w", err)
	}
	if n != len(data) {
		return fmt.Errorf("%w: wrote %d of %d bytes", ErrWriteIncomplete, n, len(data))
	}
	return nil
}

// WriteWithoutResponse sends data to the write characteristic without an
// acknowledgment.
func (d *scaleDevice) WriteWithoutResponse(data []byte) error {
	if d.writeChar == nil {
		return ErrNoWriteCharacteristic
	}
	n, err := d.writeChar.WriteWithoutResponse(data)
	if err != nil {
		return fmt.Errorf("failed to write to device: %w", err)
	}
	if n != len(data) {
		return fmt.Errorf("%w: wrote %d of %d bytes", ErrWriteIncomplete, n, len(data))
	}
	return nil
}

// ReadCharacteristic reads one standard characteristic. A missing service or
// characteristic returns an empty slice and no error so optional metadata
// never fails a session.
func (d *scaleDevice) ReadCharacteristic(serviceUUID, charUUID string) ([]byte, error) {
	service, err := bluetooth.ParseUUID(serviceUUID)
	if err != nil {
		return nil, fmt.Errorf("invalid service UUID: %w", err)
	}
	char, err := bluetooth.ParseUUID(charUUID)
	if err != nil {
		return nil, fmt.Errorf("invalid characteristic UUID: %w", err)
	}

	services, err := d.device.DiscoverServices([]bluetooth.UUID{service})
	if err != nil {
		if errors.Is(err, bluetooth.ErrServiceNotFound) {
			return nil, nil //nolint:nilnil // optional service absent
		}
		return nil, fmt.Errorf("failed to discover service: %w", err)
	}
	if len(services) == 0 {
		return nil, nil //nolint:nilnil // optional service absent
	}

	chars, err := services[0].DiscoverCharacteristics([]bluetooth.UUID{char})
	if err != nil {
		if errors.Is(err, bluetooth.ErrCharacteristicNotFound) {
			return nil, nil //nolint:nilnil // optional characteristic absent
		}
		return nil, fmt.Errorf("failed to discover characteristic: %w", err)
	}
	if len(chars) == 0 {
		return nil, nil //nolint:nilnil // optional characteristic absent
	}

	buf := make([]byte, 64)
	n, readErr := chars[0].Read(buf)
	if readErr != nil {
		return nil, fmt.Errorf("failed to read characteristic: %w", readErr)
	}
	return buf[:n], nil
}

// Profile reports the resolved GATT profile.
func (d *scaleDevice) Profile() string { return d.profile }

// Disconnect disables notifications and terminates the connection. Disabling
// first avoids BlueZ retaining stale D-Bus signal matches across reconnects.
func (d *scaleDevice) Disconnect() error {
	var result error
	d.disconnect.Do(func() {
		for _, char := range d.readChars {
			if err := char.EnableNotifications(nil); err != nil {
				d.logger.Debug("Failed to disable notifications during disconnect",
					"characteristic", char.UUID().String(), "error", err)
			}
		}
		if err := d.device.Disconnect(); err != nil {
			result = fmt.Errorf("failed to disconnect device: %w", err)
		}
	})
	return result
}
