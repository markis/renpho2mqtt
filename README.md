# renpho2mqtt

A Bluetooth Low Energy to MQTT bridge for Renpho scales, built for Home
Assistant. It reads the weight resting on the scale and publishes it with MQTT
auto-discovery. Optional tare and capacity calibration turn the raw weight into
salt weight and salt level, so the same bridge can monitor a water-softener
brine tank.

The design mirrors [csible2mqtt](https://github.com/markis/csible2mqtt): one
long-lived BLE scan, one supervisor per device, a reconnect loop that survives
adapter and broker outages, retained MQTT state, and Home Assistant discovery.

## Supported devices

| Hardware | GATT service | Protocol |
| --- | --- | --- |
| Renpho Elis 1 and QN-family scales (Renpho, FITINDEX, Sencor, ...) | `FFF0` notify `FFF1`, write `FFF2` (some rebadges advertise `FFE0`) | `qn` |
| Renpho Elis 1C and newer LeFu hardware | `1A10` notify `2A10`, write `2A11` | `lefu` |

The protocol is chosen from the GATT profile after connecting. Set
`protocol: qn` or `protocol: lefu` on a device to override detection.

Weight-only operation is deliberate:

- The QN bridge replies to the scale's user-profile request with an algorithm-0
  guest profile, which tells the scale not to compute body fat. The scale then
  reports weight immediately instead of waiting for a bioimpedance pass.
- The LeFu bridge sends a guest profile with the impedance pass disabled on the
  extended flavor.
- The bridge never derives body composition and never needs the user to stand
  barefoot on the scale.

## Home Assistant entities

Each scale becomes its own Home Assistant device.

Always published:

- **Weight** (`weight_kg`) — total weight on the scale, in kg
- **Battery** — battery level, when the scale exposes it
- **Signal Strength** — RSSI of the advertisement that led to the reading
- **Last Seen** — timestamp of the latest reading

With `tare_kg` set (or salt calibration enabled):

- **Salt Weight** (`salt_kg`) — weight minus tare

With `salt_capacity_kg` set:

- **Salt Level** (`salt_percent`) — remaining salt as a percentage of capacity
- **Salt Low** (`low_salt`) — binary sensor, on at or below `low_salt_percent`

The weight sensor carries the decoded frame as JSON attributes. State and
attributes are retained, so values survive a Home Assistant restart.

## Quick start

Build both binaries:

```sh
make build
```

Copy `config.example.yaml` to `config.yaml`, set the MQTT broker, and run:

```sh
./renpho2mqtt -config config.yaml
```

Configuration is searched in this order when `-config` is omitted:

1. `/data/options.json` (Home Assistant add-on)
2. `/data/options.yaml`
3. `/data/options.yml`
4. `/etc/renpho2mqtt.yaml`

When no MQTT host is configured and `SUPERVISOR_TOKEN` is set, the MQTT
credentials are fetched from the Home Assistant Supervisor API, so the add-on
needs no broker configuration.

### Docker

A ready-to-run pair lives in `deploy/`: `compose.yml` and `config.yml`. Copy
both to the bridge host, edit the broker and scale address, then:

```sh
docker compose up -d
docker compose logs -f
```

The two details that matter:

```yaml
services:
  renpho2mqtt:
    image: ghcr.io/markis/renpho2mqtt:latest
    restart: unless-stopped
    # A UID that exists in the host's /etc/passwd: the system D-Bus daemon
    # refuses connections it cannot map, and the image runs as distroless
    # uid 65532 by default.
    user: "1000:1000"
    network_mode: host
    volumes:
      - /var/run/dbus:/var/run/dbus
      - ./config.yml:/etc/renpho2mqtt.yaml:ro
    environment:
      HEALTHCHECK_FILE: /tmp/healthcheck
```

`network_mode: host` is what lets the container reach the host's Bluetooth
adapter over D-Bus and resolve local broker names. `privileged: true` is not
needed. On some hosts the bus lives at `/run/dbus` instead of `/var/run/dbus`;
mount whichever exists. The BlueZ daemon must be running on the host, and the
adapter must be powered on (`bluetoothctl power on`, `rfkill unblock bluetooth`).

On some hosts the bus lives at `/run/dbus` instead of `/var/run/dbus`; mount
whichever exists. The BlueZ daemon must be running on the host.

### Home Assistant add-on

The `addon/` directory is a Home Assistant add-on. Add this repository to the
add-on store, install **Renpho BLE to MQTT**, and fill in the device list. The
add-on requests the MQTT service from the Supervisor automatically.

## Calibration

The scale reports the total weight on its deck. For a brine tank sitting on the
scale:

1. Put the empty tank assembly on the scale (no salt) and take a reading.
2. Set `tare_kg` to that reading.
3. Add a full load of salt and take another reading.
4. Set `salt_capacity_kg` to the difference: `full - tare`.

Example: an empty tank reads 18.5 kg and a full tank reads 58.5 kg, so
`tare_kg: 18.5` and `salt_capacity_kg: 40`. A reading of 38.5 kg then reports
`20 kg` of salt and `50%`.

Set `low_salt_percent` (default 20) to control when the **Salt Low** sensor
turns on. Set both calibration values to 0 to publish raw weight only.

## How often it reads

A Renpho scale sleeps until it is used. The bridge polls it: connect, run the
handshake, wait for a settled reading, publish, disconnect, then wait
`cooldown_seconds` (default 300) before the next poll. A loaded scale answers
within a few seconds; an idle scale is given `measurement_timeout_seconds`
(default 60) and then retried after the cooldown.

This keeps the radio duty cycle low enough for battery-powered hardware.
Lower the cooldown for faster updates, or raise it to extend battery life.

If `publish_live` is enabled, every settling frame is published in addition to
the final reading, which makes the Home Assistant graph update while the
weight settles.

## Configuration

```yaml
general:
  verbosity: info                    # none, error, warning, info, debug
  health_check_enabled: true
  health_check_interval_seconds: 30

ble:
  adapter: ""
  scan_timeout_seconds: 30           # diagnostic scan bound
  connect_timeout_seconds: 30
  device_retry_seconds: 5            # reconnect backoff cap
  accept_unnamed: false              # match every advertisement
  name_prefixes:                     # matched case-insensitively
    - QN-Scale
    - Renpho

mqtt:
  host: localhost
  port: 1883
  user: ""
  password: ""
  base_topic: renpho
  tls:
    enabled: false
    insecure: false
    ca: ""
    cert: ""
    keyfile: ""
  homeassistant:
    enabled: true
    discovery_prefix: homeassistant
    status_topic: homeassistant/status

devices:
  - address: ""                      # pin the MAC/UUID to avoid ambiguity
    name: Brine Tank Scale
    protocol: auto                   # auto, qn, or lefu
    tare_kg: 0
    salt_capacity_kg: 0
    low_salt_percent: 20
    cooldown_seconds: 300
    measurement_timeout_seconds: 60
    publish_live: false
    icon: mdi:scale-bathroom
    expire_after: 0                  # seconds until entities go unavailable
    force_update: false
```

An empty `address` selects the first discovered Renpho-family scale. Pinning
the address is recommended once it is known. On macOS the address is an opaque
CoreBluetooth UUID rather than a MAC, so pin whatever `renphodump` prints.

## Diagnostics

`renphodump` exercises the same protocol code without MQTT:

```sh
# List nearby Renpho-family scales
./renphodump -scan 15s

# List every BLE device in range
./renphodump -scan 15s -all

# Print the resolved GATT profile and exit
./renphodump -address AA:BB:CC:DD:EE:FF -gatt

# Decode a live reading (step on the scale or load the tank)
./renphodump -address AA:BB:CC:DD:EE:FF -timeout 90s

# Log every raw frame
./renphodump -address AA:BB:CC:DD:EE:FF -verbose
```

Each measurement prints as one JSON object. `-protocol qn` or `-protocol lefu`
forces a decoder if detection picks the wrong one.

Scanning stops about two seconds after the first match, so `-scan` is an upper
bound rather than a fixed wait; a pinned `-address` still has to be seen by that
scan. Ctrl-C during a scan exits without attempting a connection.

## Troubleshooting

**No devices found.** Confirm `bluetoothctl` sees the scale, and that the
process can reach D-Bus (`host_dbus` in Home Assistant, socket mount in
Docker). Battery-powered scales advertise only when awake; step on the scale,
then scan.

**Connected but no measurements.** The QN scale will not start without the
time-sync reply; the LeFu extended flavor will not start without a guest
profile. Both are handled automatically, so a missing reading usually means a
protocol mismatch. Run `renphodump -gatt` and try `-protocol qn`/`-protocol lefu`.

**Weight is about 10× too high or low.** Some QN firmware reports tenths of a
kilogram instead of hundredths. Open an issue with the `renphodump -verbose`
capture.

**Entities are unavailable after a broker restart.** The bridge publishes
`offline` as a retained last will and re-asserts `online` on every reconnect;
if the broker never reconnects, check its logs. Entities also go unavailable
after `expire_after` seconds without a reading when that is configured.

## Development

```sh
make test       # go test ./...
make build      # bridge and dump binaries
make build-linux  # amd64 + arm64 Linux binaries (what CI builds)
make dump       # scan for scales through the decoder
make fmt        # gofmt
make lint       # golangci-lint (version pinned in .config/mise.toml)
```

Continuous integration (`.github/workflows`):

- `check.yml` runs on every push to `main` and every PR: the `.config/hk.pkl`
  steps (`golangci-lint` with the strict `.golangci.yml`, `go vet`, `go test
  -race`) via the shared markis/.github hk-check workflow, with versions pinned
  in `.config/mise.toml`, plus a cross-compile of both binaries for Linux amd64 and
  arm64, uploaded as the `linux-binaries` artifact.
- `tag.yml` bumps a `v*` tag on every `main` push; `docker.yml` then builds the
  Containerfile for amd64/arm64, pushes it to
  `ghcr.io/markis/renpho2mqtt`, and signs it with cosign. Pull requests build
  the image without pushing.
- `dependabot.yml` groups Go module, action, and base-image updates weekly;
  `dependabot-automerge.yml` arms squash auto-merge for minor/patch bumps once
  the required checks pass.

`make lint` and CI run the same linter build, so a clean local run means a
green lint job.

Protocol references:

- QN frame layout and handshake: `PavelDemyanov/qn-scale`, `oliexdev/openScale`
- QN/LeFu session flow and frame tables:
  [ronnnnnnnnnnnnn/renpho-escs20m](https://github.com/ronnnnnnnnnnnnn/renpho-escs20m)
- GATT services and advertisement model IDs: same project, plus
  `KristianP26/ble-scale-sync`

## License

Copyright (C) 2026 Markis Taylor

Licensed under the GNU Affero General Public License v3.0 or later
(AGPL-3.0-or-later). The full text is in [LICENSE](LICENSE).

Because this is network-facing software, section 13 of the AGPL applies: if you
run a modified version and let others interact with it over a network, you must
offer them the Corresponding Source of your version. Running the unmodified
program does not trigger that obligation.
