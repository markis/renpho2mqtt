package decoder

import (
	"context"
	"sync"
	"testing"
	"time"

	"renpho2mqtt/internal/ble"
	"renpho2mqtt/internal/config"
)

// fakeDevice implements ble.Device for session tests.
type fakeDevice struct {
	profile string

	mu      sync.Mutex
	notify  func([]byte)
	writes  [][]byte
	battery []byte
}

func (f *fakeDevice) SubscribeNotifications(fn func([]byte)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notify = fn
	return nil
}

func (f *fakeDevice) Write(data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = append(f.writes, append([]byte(nil), data...))
	return nil
}

func (f *fakeDevice) WriteWithoutResponse(data []byte) error {
	return f.Write(data)
}

func (f *fakeDevice) ReadCharacteristic(_, _ string) ([]byte, error) {
	return f.battery, nil
}

func (f *fakeDevice) Profile() string { return f.profile }

func (f *fakeDevice) Disconnect() error { return nil }

// subscribed reports whether notifications have been enabled.
func (f *fakeDevice) subscribed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.notify != nil
}

// send delivers a notification through the registered callback.
func (f *fakeDevice) send(t *testing.T, frame []byte) {
	t.Helper()
	f.mu.Lock()
	notify := f.notify
	f.mu.Unlock()
	if notify == nil {
		t.Fatal("notifications were not subscribed before send")
	}
	notify(frame)
}

// writeCount returns the number of writes recorded so far.
func (f *fakeDevice) writeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.writes)
}

// lastWrite returns a copy of the most recent write.
func (f *fakeDevice) lastWrite() []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.writes) == 0 {
		return nil
	}
	return f.writes[len(f.writes)-1]
}

// waitFor polls cond until it is true or the deadline passes.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met before deadline")
}

func TestRunQNSessionHandshake(t *testing.T) {
	t.Parallel()

	device := &fakeDevice{profile: ble.ProfileQN, battery: []byte{87}}
	deviceCfg := config.NewDeviceConfig()
	deviceCfg.MeasurementTimeoutSeconds = 5

	measurements := make(chan Measurement, 8)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		_, err := runQNSession(ctx, sessionOptions{
			device: device,
			config: deviceCfg,
			adv:    ble.Advertisement{Address: "AA:BB:CC:DD:EE:FF"},
			logger: testLogger(),
			emit:   func(m Measurement) { measurements <- m },
			now:    time.Now,
		})
		done <- err
	}()

	waitFor(t, device.subscribed)

	// The scale asks for units, then time, then a profile, then streams.
	device.send(t, qnFrame(0x12, 0x00, 0xFF, 0x01))
	waitFor(t, func() bool { return device.writeCount() == 1 })

	device.send(t, qnFrame(0x14, 0x04, 0xFF, 0x00))
	waitFor(t, func() bool { return device.writeCount() == 2 })

	device.send(t, qnFrame(0x21, 0x05, 0xFF, 0x01, 0x00))
	waitFor(t, func() bool { return device.writeCount() == 3 })

	if got := device.lastWrite(); got[0] != 0xA0 {
		t.Errorf("third write opcode = %#x, want 0xa0 (weight-only profile)", got[0])
	}

	device.send(t, qnFrame(0x10, 0x0B, 0xFF, 0x1A, 0x2B, 0x01, 0x00, 0x00, 0x00, 0x00))

	select {
	case measurement := <-measurements:
		if measurement.WeightKG != 66.99 {
			t.Errorf("weight = %v, want 66.99", measurement.WeightKG)
		}
		if measurement.Battery != 87 {
			t.Errorf("battery = %d, want 87", measurement.Battery)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no measurement delivered")
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("session error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("session did not finish after the final measurement")
	}

	if got := device.lastWrite(); got[0] != 0x1F {
		t.Errorf("final write opcode = %#x, want 0x1f (end measurement)", got[0])
	}
}

func TestRunLeFuSessionWritesGuestProfile(t *testing.T) {
	t.Parallel()

	device := &fakeDevice{profile: ble.ProfileLeFu}
	deviceCfg := config.NewDeviceConfig()
	deviceCfg.MeasurementTimeoutSeconds = 5

	measurements := make(chan Measurement, 8)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		_, err := runLeFuSession(ctx, sessionOptions{
			device: device,
			config: deviceCfg,
			adv: ble.Advertisement{
				Address:    "AA:BB:CC:DD:EE:FF",
				ModelID:    leFuModelExtended,
				HasModelID: true,
			},
			logger: testLogger(),
			emit:   func(m Measurement) { measurements <- m },
			now:    time.Now,
		})
		done <- err
	}()

	waitFor(t, func() bool { return device.writeCount() == 1 })
	if got := device.lastWrite(); got[2] != leFuCmdGuestProfile {
		t.Errorf("first write command = %#x, want 0x96", got[2])
	}

	device.send(t, leFuFrame(leFuCmdMeasurement, 0x01, 0x00, 0x00, 0x13, 0x88, 0x00, 0x00))

	select {
	case measurement := <-measurements:
		if measurement.WeightKG != 50.0 {
			t.Errorf("weight = %v, want 50", measurement.WeightKG)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no measurement delivered")
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("session error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("session did not finish after the final measurement")
	}
}

func TestRunLeFuSessionBasicWritesNothing(t *testing.T) {
	t.Parallel()

	device := &fakeDevice{profile: ble.ProfileLeFu}
	deviceCfg := config.NewDeviceConfig()
	deviceCfg.MeasurementTimeoutSeconds = 5

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		_, err := runLeFuSession(ctx, sessionOptions{
			device: device,
			config: deviceCfg,
			adv:    ble.Advertisement{Address: "AA:BB:CC:DD:EE:FF", ModelID: 0x0003, HasModelID: true},
			logger: testLogger(),
			emit:   func(Measurement) {},
			now:    time.Now,
		})
		done <- err
	}()

	waitFor(t, device.subscribed)

	device.send(t, leFuFrame(leFuCmdMeasurement, 0x01, 0x00, 0x00, 0x13, 0x88, 0x00, 0x00))

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("session error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("session did not finish")
	}

	if device.writeCount() != 0 {
		t.Errorf("basic flavor wrote %d frames, want 0", device.writeCount())
	}
}
