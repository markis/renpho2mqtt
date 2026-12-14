// Command renphodump is a diagnostic tool for Renpho scales. It scans for
// devices, prints their GATT profiles, and runs a live decode session without
// MQTT, which makes it the fastest way to confirm which protocol a unit uses.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"renpho2mqtt/internal/ble"
	"renpho2mqtt/internal/config"
	"renpho2mqtt/internal/decoder"
	"renpho2mqtt/pkg/version"
)

// errScanCanceled reports that a signal interrupted the scan, so the caller
// should exit without trying to connect.
var errScanCanceled = errors.New("scan canceled")

func main() {
	var (
		scanTimeout = flag.Duration("scan", 10*time.Second, "Longest time to scan for devices")
		address     = flag.String("address", "", "Device address to wait for (scans up to -scan)")
		scanAll     = flag.Bool("all", false, "List every BLE device, not only Renpho-family scales")
		gattOnly    = flag.Bool("gatt", false, "Print the GATT profile and exit without decoding")
		protocol    = flag.String("protocol", "auto", "Protocol override: auto, qn, or lefu")
		measureTime = flag.Duration("timeout", 90*time.Second, "How long to wait for a measurement")
		verbose     = flag.Bool("verbose", false, "Log every raw frame at debug level")
		showVersion = flag.Bool("version", false, "Show version and exit")
	)
	flag.Parse()

	if *showVersion {
		_, _ = os.Stdout.WriteString(version.BuildInfo() + "\n")
		os.Exit(0)
	}

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(logger)

	// An address search must not be filtered out by name prefixes, and -all
	// widens the scan to every advertising device.
	options := ble.ScanOptions{AcceptUnnamed: *scanAll || *address != ""}
	manager, err := ble.NewManager(logger, options)
	if err != nil {
		fatalf("Bluetooth unavailable: %v", err)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	adv, err := findDevice(ctx, manager, *address, *scanTimeout, *scanAll)
	if err != nil {
		if errors.Is(err, errScanCanceled) {
			fmt.Println("\nScan canceled.")
			os.Exit(130)
		}
		fatalf("%v", err)
	}

	fmt.Printf("device: %s  name: %q  rssi: %d dBm\n", adv.Address, adv.Name, adv.RSSI)
	if adv.HasModelID {
		fmt.Printf("model id: 0x%04X\n", adv.ModelID)
	}
	if len(adv.Services) > 0 {
		fmt.Printf("advertised services: %s\n", strings.Join(adv.Services, ", "))
	}

	device, err := connect(ctx, manager, adv)
	if err != nil {
		if ctx.Err() != nil {
			fmt.Println("\nConnect canceled.")
			os.Exit(130)
		}
		fatalf("Connect failed: %v", err)
	}
	defer func() {
		if err := device.Disconnect(); err != nil {
			logger.Debug("Disconnect failed", "error", err)
		}
	}()

	fmt.Printf("GATT profile: %s\n", device.Profile())

	if *gattOnly {
		return
	}

	cfg := config.NewDeviceConfig()
	cfg.Address = adv.Address
	cfg.MeasurementTimeoutSeconds = int(measureTime.Seconds())
	switch strings.ToLower(*protocol) {
	case config.ProtocolQN, config.ProtocolLeFu:
		cfg.Protocol = strings.ToLower(*protocol)
	default:
		cfg.Protocol = config.ProtocolAuto
	}

	if *address == "" && adv.Address != "" {
		fmt.Printf("\nTip: pin this device with address: %q\n\n", adv.Address)
	}

	sessionCtx, sessionCancel := context.WithTimeout(ctx, *measureTime)
	defer sessionCancel()

	count := 0
	emit := func(measurement decoder.Measurement) {
		count++
		record := map[string]any{
			"weight_kg":      measurement.WeightKG,
			"impedance_ohms": measurement.ImpedanceOhms,
			"stable":         measurement.Stable,
			"final":          measurement.Final,
		}
		if measurement.Battery > 0 {
			record["battery"] = measurement.Battery
		}
		line, err := json.Marshal(record)
		if err != nil {
			logger.Warn("Failed to encode measurement", "error", err)
			return
		}
		fmt.Println(string(line))
	}

	if err := decoder.Sniff(sessionCtx, device, adv, cfg, logger, emit); err != nil {
		switch {
		case ctx.Err() != nil:
			fmt.Println("\nSession canceled.")
			return
		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
			logger.Info("Session finished without a final reading", "waited", measureTime.String())
		default:
			logger.Error("Session ended with an error", "error", err)
		}
	}

	if count == 0 {
		fmt.Println("\nNo measurements received. Step on the scale (or load the tank),")
		fmt.Println("then retry; force the decoder with -protocol qn or -protocol lefu.")
	}
}

// scanSettleDelay is how long an address-less scan keeps listening after the
// first matching device appears. A short second look catches a stronger
// repeat advertisement without making the operator sit through the whole
// -scan window. Tests shorten it.
var scanSettleDelay = 2 * time.Second

// findDevice scans for a matching device, or waits for a pinned address to
// appear. It returns errScanCanceled when the scan is interrupted by a signal
// so callers can exit cleanly instead of attempting a doomed connection.
func findDevice(
	ctx context.Context,
	manager *ble.Manager,
	address string,
	timeout time.Duration,
	scanAll bool,
) (ble.Advertisement, error) {
	if address != "" {
		fmt.Printf("Scanning for %s (up to %s)...\n", address, timeout)
	} else {
		fmt.Printf("Scanning for BLE scales (up to %s)...\n", timeout)
	}

	scanCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	advCh, err := manager.Scan(scanCtx)
	if err != nil {
		if ctx.Err() != nil {
			return ble.Advertisement{}, errScanCanceled
		}
		return ble.Advertisement{}, fmt.Errorf("scan failed: %w", err)
	}

	return chooseDevice(ctx, advCh, address, timeout, scanAll)
}

// chooseDevice picks a device from scan results. Stopping the radio is the
// caller's job: every early return here lets the deferred cancel fire.
func chooseDevice(
	ctx context.Context,
	advCh <-chan ble.Advertisement,
	address string,
	timeout time.Duration,
	scanAll bool,
) (ble.Advertisement, error) {
	if address != "" {
		for {
			select {
			case <-ctx.Done():
				return ble.Advertisement{}, errScanCanceled
			case adv, ok := <-advCh:
				if !ok {
					return ble.Advertisement{}, fmt.Errorf(
						"device %s not seen within %s; wake the scale and retry with a longer -scan",
						address, timeout)
				}
				if strings.EqualFold(adv.Address, address) {
					return adv, nil
				}
			}
		}
	}

	noDeviceErr := func() error {
		if scanAll {
			return fmt.Errorf("no BLE devices found within %s", timeout)
		}
		return fmt.Errorf("no Renpho-family scales found within %s (try -all)", timeout)
	}

	index := make(map[string]int) // lowercase address -> position in candidates
	var candidates []ble.Advertisement
	var settle <-chan time.Time

	for {
		select {
		case <-ctx.Done():
			return ble.Advertisement{}, errScanCanceled
		case adv, ok := <-advCh:
			if !ok {
				// The scan window closed before the settle timer fired.
				if len(candidates) == 0 {
					return ble.Advertisement{}, noDeviceErr()
				}
				return bestCandidate(candidates), nil
			}
			if position, seen := index[strings.ToLower(adv.Address)]; seen {
				if adv.RSSI > candidates[position].RSSI {
					candidates[position] = adv
				}
				continue
			}
			index[strings.ToLower(adv.Address)] = len(candidates)
			candidates = append(candidates, adv)
			fmt.Printf("  %s  rssi=%d  name=%q  services=%v\n",
				adv.Address, adv.RSSI, adv.Name, adv.Services)
			if settle == nil {
				settle = time.After(scanSettleDelay)
			}
		case <-settle:
			return bestCandidate(candidates), nil
		}
	}
}

// bestCandidate returns the strongest advertisement, keeping the first
// sighting on a tie.
func bestCandidate(candidates []ble.Advertisement) ble.Advertisement {
	best := candidates[0]
	for _, candidate := range candidates[1:] {
		if candidate.RSSI > best.RSSI {
			best = candidate
		}
	}
	return best
}

// connect opens a GATT connection with a fixed timeout.
func connect(ctx context.Context, manager *ble.Manager, adv ble.Advertisement) (ble.Device, error) {
	connectCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return manager.Connect(connectCtx, adv)
}

// fatalf prints an error and exits.
func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
