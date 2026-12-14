package decoder

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"renpho2mqtt/internal/ble"
	"renpho2mqtt/internal/config"
)

// ErrSessionAborted is returned when a notification write fails during a
// session, which means the BLE link is no longer usable.
var ErrSessionAborted = errors.New("BLE session aborted")

// frameChanSize buffers notification chunks for the session loop. The BLE
// stack callback must never block, so overflow drops the chunk; the scale
// repeats the current weight on its next notification.
const frameChanSize = 64

// sessionOptions carries the connection context a protocol session needs.
type sessionOptions struct {
	device ble.Device
	config *config.DeviceConfig
	adv    ble.Advertisement
	logger *slog.Logger
	emit   func(Measurement)
	now    func() time.Time
}

// subscribeFrames enables notifications and returns the frame channel.
func subscribeFrames(device ble.Device) (<-chan []byte, error) {
	frames := make(chan []byte, frameChanSize)
	if err := device.SubscribeNotifications(func(data []byte) {
		chunk := append([]byte(nil), data...)
		select {
		case frames <- chunk:
		default:
		}
	}); err != nil {
		return nil, fmt.Errorf("failed to enable notifications: %w", err)
	}
	return frames, nil
}

// readBattery reads the standard battery level characteristic. A missing
// characteristic or a read error yields zero: battery is informational.
func readBattery(device ble.Device) int {
	data, err := device.ReadCharacteristic(ble.BatteryServiceUUID, ble.BatteryLevelCharUUID)
	if err != nil || len(data) == 0 {
		return 0
	}
	return int(data[0])
}

// runQNSession runs one QingNiu session: reply to the scale's unit, time, and
// profile requests, then decode measurements until the final frame arrives or
// the measurement timeout expires.
//
//nolint:gocyclo // the handshake is a state machine: each branch is one protocol reply
func runQNSession(ctx context.Context, opts sessionOptions) (bool, error) {
	frames, err := subscribeFrames(opts.device)
	if err != nil {
		return false, err
	}

	battery := readBattery(opts.device)
	framer := &qnFramer{}
	vendor := byte(qnVendorDefault)
	sentUnit, sentInit, sentProfile := false, false, false
	emitted := false

	timeout := time.After(opts.config.MeasurementTimeout())
	for {
		select {
		case <-ctx.Done():
			return emitted, fmt.Errorf("session canceled: %w", ctx.Err())

		case <-timeout:
			opts.logger.Debug("Measurement timeout expired without a final reading")
			return emitted, nil

		case chunk := <-frames:
			for _, frame := range framer.Feed(chunk) {
				opts.logger.Debug("QN frame", "hex", hex.EncodeToString(frame))

				if qnCarriesVendorByte(frame) {
					vendor = frame[2]
				}

				switch frame[0] {
				case qnOpUnitRequest:
					if sentUnit {
						continue
					}
					sentUnit = true
					if err := opts.device.Write(qnBuildUnitCommand(vendor)); err != nil {
						return emitted, errors.Join(ErrSessionAborted, err)
					}

				case qnOpMeasInitRequest:
					if sentInit {
						continue
					}
					sentInit = true
					command := qnBuildMeasurementInitCommand(vendor, opts.now().Unix())
					if err := opts.device.Write(command); err != nil {
						return emitted, errors.Join(ErrSessionAborted, err)
					}

				case qnOpPreMeasurement:
					// Only Renpho's extended flavor asks for a profile. A
					// short frame from another vendor is treated as basic:
					// it streams on its own.
					if sentProfile || len(frame) < qnLenExtendedPreMeasurement || frame[2] != qnVendorDefault {
						continue
					}
					sentProfile = true
					if err := opts.device.Write(qnBuildWeightOnlyProfile()); err != nil {
						return emitted, errors.Join(ErrSessionAborted, err)
					}

				case qnOpMeasurement:
					measurement, ok := qnParseMeasurement(frame)
					if !ok {
						continue
					}
					measurement.Battery = battery
					if opts.config.PublishLive || measurement.Final {
						opts.emit(measurement)
						emitted = true
					}
					if measurement.Final {
						// Best effort: a failed end command does not
						// invalidate a reading already delivered.
						if err := opts.device.Write(qnBuildEndMeasurementCommand(vendor)); err != nil {
							opts.logger.Debug("Failed to send the end-measurement command", "error", err)
						}
						return true, nil
					}
				}
			}
		}
	}
}

// qnCarriesVendorByte reports whether a frame's vendor byte is meaningful and
// safe to echo. Profile frames carry the sub-protocol byte at offset 2.
func qnCarriesVendorByte(frame []byte) bool {
	if len(frame) < 3 {
		return false
	}
	switch frame[0] {
	case qnOpMeasurement, qnOpUnitRequest, qnOpMeasInitRequest, qnOpPreMeasurement, qnOpStoredMeasurement:
		return true
	default:
		return false
	}
}

// runLeFuSession runs one 0x55AA session. The basic flavor streams
// measurements unsolicited; the extended flavor needs a guest profile before
// it starts, and that profile asks it to skip the impedance pass.
func runLeFuSession(ctx context.Context, opts sessionOptions) (bool, error) {
	frames, err := subscribeFrames(opts.device)
	if err != nil {
		return false, err
	}

	if opts.adv.HasModelID && leFuIsExtendedModel(opts.adv.ModelID) {
		if err := opts.device.Write(leFuBuildGuestProfile()); err != nil {
			return false, errors.Join(ErrSessionAborted, err)
		}
	}

	battery := readBattery(opts.device)
	framer := &leFuFramer{}
	emitted := false

	timeout := time.After(opts.config.MeasurementTimeout())
	for {
		select {
		case <-ctx.Done():
			return emitted, fmt.Errorf("session canceled: %w", ctx.Err())

		case <-timeout:
			opts.logger.Debug("Measurement timeout expired without a final reading")
			return emitted, nil

		case chunk := <-frames:
			for _, frame := range framer.Feed(leFuStripFragmentHeader(chunk)) {
				opts.logger.Debug("LeFu frame", "hex", hex.EncodeToString(frame))

				measurement, ok := leFuParseMeasurement(frame)
				if !ok {
					continue
				}
				measurement.Battery = battery
				if opts.config.PublishLive || measurement.Final {
					opts.emit(measurement)
					emitted = true
				}
				if measurement.Final {
					return true, nil
				}
			}
		}
	}
}
