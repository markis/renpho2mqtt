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

func main() {
	var (
		scanTimeout = flag.Duration("scan", 10*time.Second, "How long to scan for devices")
		address     = flag.String("address", "", "Device address to connect to (skip scanning)")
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

	options := ble.ScanOptions{AcceptUnnamed: *scanAll}
	manager, err := ble.NewManager(logger, options)
	if err != nil {
		fatalf("Bluetooth unavailable: %v", err)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	adv, err := findDevice(ctx, manager, *address, *scanTimeout, *scanAll)
	if err != nil {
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
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			logger.Info("Session finished without a final reading", "waited", measureTime.String())
		} else {
			logger.Error("Session ended with an error", "error", err)
		}
	}

	if count == 0 {
		fmt.Println("\nNo measurements received. Step on the scale (or load the tank),")
		fmt.Println("then retry; force the decoder with -protocol qn or -protocol lefu.")
	}
}

// findDevice scans for a matching device, or verifies a pinned address.
func findDevice(
	ctx context.Context,
	manager *ble.Manager,
	address string,
	timeout time.Duration,
	scanAll bool,
) (ble.Advertisement, error) {
	scanCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if address != "" {
		fmt.Printf("Scanning for %s (up to %s)...\n", address, timeout)
	} else {
		fmt.Println("Scanning...")
	}

	advCh, err := manager.Scan(scanCtx)
	if err != nil {
		return ble.Advertisement{}, fmt.Errorf("scan failed: %w", err)
	}

	if address != "" {
		for adv := range advCh {
			if strings.EqualFold(adv.Address, address) {
				return adv, nil
			}
		}
		return ble.Advertisement{}, fmt.Errorf(
			"device %s not seen within %s; wake the scale and retry with a longer -scan", address, timeout)
	}

	var candidates []ble.Advertisement
	for adv := range advCh {
		duplicate := false
		for _, existing := range candidates {
			if strings.EqualFold(existing.Address, adv.Address) {
				existing.RSSI = adv.RSSI
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		candidates = append(candidates, adv)
		fmt.Printf("  %s  rssi=%d  name=%q  services=%v\n", adv.Address, adv.RSSI, adv.Name, adv.Services)
	}

	if len(candidates) == 0 {
		if scanAll {
			return ble.Advertisement{}, fmt.Errorf("no BLE devices found within %s", timeout)
		}
		return ble.Advertisement{}, fmt.Errorf("no Renpho-family scales found within %s (try -all)", timeout)
	}
	return candidates[0], nil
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
