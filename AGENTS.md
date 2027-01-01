# AGENTS.md - Developer Guide

## Project overview

`renpho2mqtt` bridges Renpho BLE scales to MQTT with Home Assistant
auto-discovery. It is built for a scale used as a weight sensor (for example
under a water-softener brine tank), so it is weight-only: no body composition,
no user profiles with body-fat math, no impedance requirement.

It follows the structure of `../csible2mqtt`: one BLE scan, a supervisor per
device, retained MQTT state, and Home Assistant device discovery.

## Commands

```sh
make build          # bridge and renphodump binaries
make build-linux    # amd64 + arm64 Linux binaries, as CI builds them
make test           # go test ./...
make test-coverage  # coverage report
make fmt            # gofmt -w .
make lint           # golangci-lint (version pinned in .config/mise.toml)
make run            # run with config.example.yaml
make dump           # scan for scales through the shared decoder
go test -race ./... # preferred before committing
```

## Continuous integration

`.github/workflows/check.yml` runs on `main` pushes and pull requests: the
`.config/hk.pkl` steps (golangci-lint with the strict `.golangci.yml`, `go vet`,
`go test -race`; run `hk check --all` locally) via the shared markis/.github
hk-check workflow, and `make build-linux` with the binaries uploaded as artifacts.
`tag.yml` tags `main`, `docker.yml` publishes the multi-arch image to ghcr with
cosign signing. Renovate (central markis/renovate runner) handles dependency bumps.
Keep the lint config strict: CI is the gate, and new code must pass it.

## Architecture

- `internal/config` - YAML/JSON loading, defaults, validation, Supervisor MQTT
  lookup.
- `internal/ble` - BLE hardware access. Resolves one of three GATT profiles:
  QN `FFF0` (notify `FFF1`, write `FFF2`), QN alternate `FFE0` (notify
  `FFE1`/`FFE2`, write `FFE3`/`FFE4`), LeFu `1A10` (notify `2A10`, write
  `2A11`). Also parses the LeFu advertisement model id from company data
  `0x1A10` (`00 04` prefix, model id big-endian at bytes 2-3).
- `internal/decoder` - Protocol framing and sessions, plus per-device
  supervision. `frames.go` holds pure parsers/builders; `session.go` holds the
  handshakes; `decoder.go` holds the scan fan-out and supervisor.
- `internal/mqtt` - Paho client with TLS, reconnect, bounded operations.
- `internal/discovery` - HA device discovery payloads and topics.
- `internal/controller` - Lifecycle, signals, MQTT wiring, heartbeat.
- `cmd/renpho2mqtt` - bridge entrypoint.
- `cmd/renphodump` - diagnostic tool (`-scan`, `-all`, `-gatt`, `-address`,
  `-protocol`, `-verbose`). Scans stop shortly after the first match, and a
  signal during the scan exits cleanly instead of connecting.

## Protocol notes

### QN (QingNiu)

Frame: `[opcode][length][vendor]...[checksum]`. `length` counts the whole frame
including the checksum. Checksum is `sum(frame[:len-1]) & 0xFF`. Frames may be
coalesced, so the framer validates length and checksum and resyncs.

Handshake, all replies echoed with the device's vendor byte (default `0xFF`):

1. Scale sends `0x12` (unit request) → reply `13 09 vendor 01 10 00 00 00 ck`
   (unit byte 1 = kg).
2. Scale sends `0x14` (measurement init) → reply
   `20 08 vendor <unix-946656000 as uint32 LE> ck`.
3. Scale sends `0x21` (profile request, Renpho vendor only) → reply the
   weight-only guest profile `a0 0d 02 fe ff ee 01 00 00 00 00 02 ck`
   (algorithm 0 disables body fat, so no impedance pass).
4. Scale streams `0x10` measurements:
   - basic `10 0b` (11 bytes): weight BE at 3:5 /100 kg, status at 5
     (`0x00` settling, `0x11` committed, `0x01` final), impedance at 6:8.
   - extended `10 0e`/`10 0f`: status at 4, weight BE at 5:7, impedance 7:9.
5. After the final frame the bridge writes `1f 05 vendor 10 ck`.

### LeFu (0x55AA)

Frame: `55 AA command length(2, BE) payload checksum`, total `6+length`,
checksum `sum(all before) & 0xFF`. Extended frames may arrive behind a 3-byte
fragment header (`0xAD`/`0xAE`/`0xAF`).

- `0x14` measurement: status at 0, weight BE at 1:5 /100 kg, resistance 5:7.
  Low nibble 1 = final, 0 = settling.
- `0x18` extended measurement: status at 0, weight BE at 3:7, resistance 7:9.
- Extended models (`0x0030`, `0x0031`) get a guest profile (`0x96`, trailer
  `0x06`) that disables the impedance pass. Basic models stream on their own.

## Conventions

- Static errors at package level; wrap with `fmt.Errorf("...: %w", err)`.
- `log/slog` structured logging; pass loggers through constructors.
- Every exported identifier has a doc comment starting with its name.
- Tests use table-driven cases where useful and fakes for BLE; hardware is
  always behind `ble.DeviceSource`/`ble.Device`.
- Keep protocol parsers pure and unit-tested; sessions take a connected device
  and an emit callback so they can be tested without a radio.
- After changes: `make fmt`, `go vet ./...`, `go test -race ./...`.

## License

AGPL-3.0-or-later (see `LICENSE`). This is network-facing software, so section
13 obligations apply to modified versions that serve network users; do not
relicense the project or add dependencies whose terms conflict with the AGPL.

## Behaviour to preserve

- Weight-only: never introduce body-fat math or profiles that enable the
  impedance pass.
- Polling loop: connect → handshake → final reading → disconnect → cooldown.
  Failed sessions use exponential backoff capped by `ble.device_retry_seconds`.
- Home Assistant discovery is published only after the protocol is known, so
  entity sets are never speculative.
- MQTT state and attributes are retained; `online` is re-asserted on reconnect
  because the retained last will publishes `offline`.
