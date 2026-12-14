package main

import (
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"renpho2mqtt/internal/config"
	"renpho2mqtt/internal/controller"
	"renpho2mqtt/pkg/version"
)

func main() {
	var (
		configPath     = flag.String("config", "", "Path to configuration file")
		showVersion    = flag.Bool("version", false, "Show version and exit")
		showHelp       = flag.Bool("help", false, "Show help and exit")
		runHealthcheck = flag.Bool("healthcheck", false, "Check the heartbeat file freshness and exit")
	)
	flag.Parse()

	// Container health check: the shell-free runtime image invokes the
	// binary directly.
	if *runHealthcheck {
		os.Exit(healthcheck(os.Getenv("HEALTHCHECK_FILE"), time.Now()))
	}

	if *showVersion {
		_, _ = os.Stdout.WriteString(version.BuildInfo() + "\n")
		os.Exit(0)
	}

	if *showHelp {
		showUsage()
		os.Exit(0)
	}

	cfg, err := config.LoadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to load configuration: %v\n", err)
		os.Exit(1)
	}

	logger := setupLogger(cfg.General.Verbosity)

	logger.Info("Starting application", "version", version.Version)
	logger.Debug("Configuration loaded",
		"devices", len(cfg.Devices),
		"mqtt_host", cfg.MQTT.Host,
		"adapter", cfg.BLE.Adapter)

	ctrl, err := controller.New(cfg, logger)
	if err != nil {
		logger.Error("Failed to create controller", "error", err)
		os.Exit(1)
	}

	if err := ctrl.Run(); err != nil {
		logger.Error("Application error", "error", err)
		os.Exit(1)
	}
}

// healthcheckMaxAge bounds the heartbeat file age for the container health
// check. The heartbeat is refreshed every 30 seconds, so five minutes means
// the process is wedged rather than merely between readings.
const healthcheckMaxAge = 5 * time.Minute

// healthcheck reports container health from the heartbeat file's freshness.
// An empty path disables the check.
func healthcheck(path string, now time.Time) int {
	if path == "" {
		_, _ = os.Stdout.WriteString("healthcheck disabled (HEALTHCHECK_FILE not set)\n")
		return 0
	}

	info, err := os.Stat(filepath.Clean(path)) //nolint:gosec // operator-provided env var, cleaned before use
	if err != nil {
		_, _ = os.Stdout.WriteString("healthcheck file not found\n")
		return 1
	}

	age := now.Sub(info.ModTime())
	if age > healthcheckMaxAge {
		fmt.Fprintf(os.Stdout, "may be stalled (last update: %s ago)\n", age.Round(time.Second))
		return 1
	}

	fmt.Fprintf(os.Stdout, "healthy (last update: %s ago)\n", age.Round(time.Second))
	return 0
}

// setupLogger configures the logger based on verbosity level.
func setupLogger(verbosity string) *slog.Logger {
	var level slog.Level
	var output io.Writer = os.Stdout

	switch strings.ToLower(verbosity) {
	case "none":
		output = io.Discard
		level = slog.LevelDebug
	case "error", "critical":
		level = slog.LevelError
	case "warning":
		level = slog.LevelWarn
	case "info":
		level = slog.LevelInfo
	case "debug":
		level = slog.LevelDebug
	default:
		level = slog.LevelInfo
	}

	opts := &slog.HandlerOptions{Level: level}
	return slog.New(slog.NewTextHandler(output, opts))
}

// showUsage displays usage information.
func showUsage() {
	usage := version.BuildInfo() + `
Renpho BLE scale to MQTT bridge for Home Assistant

Usage: renpho2mqtt [OPTIONS]

Options:
  -config string    Path to configuration file
  -version          Show version information and exit
  -help             Show this help message and exit
  -healthcheck      Check the heartbeat file freshness and exit

Configuration file search order:
  1. /data/options.json (Home Assistant add-on)
  2. /data/options.yaml
  3. /data/options.yml
  4. /etc/renpho2mqtt.yaml
  5. Path specified by -config flag

For more information, visit: https://github.com/markis/renpho2mqtt
`
	_, _ = os.Stdout.WriteString(usage)
}
