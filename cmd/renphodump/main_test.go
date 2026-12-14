package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"renpho2mqtt/internal/ble"
)

// Addresses used by the scan-selection tests.
const (
	testAddressA = "AA:BB:CC:DD:EE:01"
	testAddressB = "AA:BB:CC:DD:EE:02"
	testAddress  = "AA:BB:CC:DD:EE:FF"
)

// withSettleDelay shortens the settle window for the duration of a test.
func withSettleDelay(t *testing.T, delay time.Duration) {
	t.Helper()
	previous := scanSettleDelay
	scanSettleDelay = delay
	t.Cleanup(func() { scanSettleDelay = previous })
}

// feed returns a channel preloaded with advertisements, then closed.
func feed(advs ...ble.Advertisement) <-chan ble.Advertisement {
	ch := make(chan ble.Advertisement, len(advs))
	for _, adv := range advs {
		ch <- adv
	}
	close(ch)
	return ch
}

func TestChooseDeviceByAddress(t *testing.T) {
	t.Run("matches case-insensitively", func(t *testing.T) {
		ch := feed(
			ble.Advertisement{Address: testAddressA, Name: "other"},
			ble.Advertisement{Address: strings.ToLower(testAddress), Name: "QN-Scale", RSSI: -60},
		)

		got, err := chooseDevice(context.Background(), ch, testAddress, time.Second, false)
		if err != nil {
			t.Fatalf("chooseDevice error = %v, want nil", err)
		}
		if got.Name != "QN-Scale" {
			t.Errorf("name = %q, want QN-Scale", got.Name)
		}
	})

	t.Run("reports a device that never appears", func(t *testing.T) {
		ch := feed(ble.Advertisement{Address: testAddressA})

		_, err := chooseDevice(context.Background(), ch, testAddress, 5*time.Second, false)
		if err == nil {
			t.Fatal("chooseDevice error = nil, want a not-seen error")
		}
		for _, want := range []string{testAddress, "5s", "-scan"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not mention %q", err, want)
			}
		}
	})

	t.Run("returns immediately without settling", func(t *testing.T) {
		withSettleDelay(t, time.Hour)

		ch := make(chan ble.Advertisement, 1)
		ch <- ble.Advertisement{Address: testAddress}

		done := make(chan error, 1)
		go func() {
			_, err := chooseDevice(context.Background(), ch, testAddress, time.Hour, false)
			done <- err
		}()

		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("chooseDevice error = %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("address match waited for the scan window instead of returning")
		}
	})
}

func TestChooseDeviceAutoSettles(t *testing.T) {
	withSettleDelay(t, 50*time.Millisecond)

	ch := feed(
		ble.Advertisement{Address: testAddressA, RSSI: -80},
		ble.Advertisement{Address: testAddressB, RSSI: -40},
		ble.Advertisement{Address: strings.ToLower(testAddressA), RSSI: -50}, // stronger repeat
	)

	got, err := chooseDevice(context.Background(), ch, "", 30*time.Second, false)
	if err != nil {
		t.Fatalf("chooseDevice error = %v, want nil", err)
	}
	if got.Address != testAddressB {
		t.Errorf("address = %q, want the strongest device AA:BB:CC:DD:EE:02", got.Address)
	}
}

func TestChooseDeviceStopsAfterFirstSighting(t *testing.T) {
	withSettleDelay(t, 50*time.Millisecond)

	ch := make(chan ble.Advertisement, 1)
	ch <- ble.Advertisement{Address: testAddress, RSSI: -70}

	start := time.Now()
	got, err := chooseDevice(context.Background(), ch, "", time.Minute, false)
	if err != nil {
		t.Fatalf("chooseDevice error = %v, want nil", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("auto-scan waited %s, want it to stop after the settle window", elapsed)
	}
	if got.Address != testAddress {
		t.Errorf("address = %q, want AA:BB:CC:DD:EE:FF", got.Address)
	}
}

func TestChooseDeviceNoDevices(t *testing.T) {
	withSettleDelay(t, 50*time.Millisecond)

	_, err := chooseDevice(context.Background(), feed(), "", 10*time.Second, false)
	if err == nil {
		t.Fatal("chooseDevice error = nil, want a no-devices error")
	}
	if !strings.Contains(err.Error(), "-all") {
		t.Errorf("error %q should suggest -all", err)
	}

	_, err = chooseDevice(context.Background(), feed(), "", 10*time.Second, true)
	if err == nil {
		t.Fatal("chooseDevice error = nil, want a no-devices error")
	}
	if strings.Contains(err.Error(), "-all") {
		t.Errorf("error %q should not suggest -all when it is already set", err)
	}
}

func TestChooseDeviceCanceled(t *testing.T) {
	withSettleDelay(t, time.Hour)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := chooseDevice(ctx, make(chan ble.Advertisement), "", time.Minute, false)
	if !errors.Is(err, errScanCanceled) {
		t.Errorf("error = %v, want errScanCanceled", err)
	}
}

func TestBestCandidate(t *testing.T) {
	tests := []struct {
		name       string
		candidates []ble.Advertisement
		want       string
	}{
		{
			name:       "single",
			candidates: []ble.Advertisement{{Address: "a", RSSI: -90}},
			want:       "a",
		},
		{
			name:       "strongest wins",
			candidates: []ble.Advertisement{{Address: "a", RSSI: -90}, {Address: "b", RSSI: -30}},
			want:       "b",
		},
		{
			name:       "first wins a tie",
			candidates: []ble.Advertisement{{Address: "a", RSSI: -60}, {Address: "b", RSSI: -60}},
			want:       "a",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := bestCandidate(test.candidates); got.Address != test.want {
				t.Errorf("address = %q, want %q", got.Address, test.want)
			}
		})
	}
}
