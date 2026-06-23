# BLE Agent System

A distributed Bluetooth Low Energy monitoring and control system.  
Multiple `ble-agent` daemons run on OpenWrt routers or Linux hosts; a central
`ble-controller` orchestrates them over MQTT with TLS and HMAC-signed messages.

---

## Features

- **Scan** — continuous BLE advertisement scanning with RSSI reporting, filtering
  by device name, address, RSSI threshold, or service UUID.
- **Connect / Disconnect** — manage connections to BLE peripherals.
- **Discover** — enumerate GATT services and characteristics.
- **Read / Write** — read and write GATT characteristic values.
- **Notify** — subscribe to or unsubscribe from characteristic notifications.
- **Security** — TLS transport + per-message HMAC-SHA256 authentication.
- **OpenWrt ready** — pure-Go binary, cross-compiles to MIPS and ARM.
- **Resilient** — automatic MQTT reconnection, LWT offline detection.

---

## Repository Layout

```
ble-agent/
├── cmd/
│   ├── agent/          # Agent daemon entry point
│   └── controller/     # Controller CLI entry point
├── internal/
│   ├── protocol/       # Shared message types, topics, HMAC signing
│   ├── agent/          # BLE manager (BlueZ), MQTT client, agent logic
│   └── controller/     # Controller logic, MQTT client
├── configs/
│   ├── agent.yaml      # Agent configuration template
│   └── controller.yaml # Controller configuration template
├── scripts/
│   └── gen-certs.sh    # TLS certificate generator
├── docs/
│   └── protocol.md     # Full protocol specification
└── go.mod
```

---

## Quick Start

### Prerequisites

**MQTT Broker** — Mosquitto with TLS and ACLs is recommended:

```sh
# Debian/Ubuntu
sudo apt install mosquitto mosquitto-clients

# OpenWrt
opkg install mosquitto-ssl
```

**Go 1.21+** for building.

**BlueZ** on every agent host:

```sh
# Debian/Ubuntu
sudo apt install bluez

# OpenWrt
opkg install bluez-libs bluez-utils dbus
```

---

### 1  Generate TLS Certificates

```sh
# Creates certs/ with CA, broker, and per-entity certificates
./scripts/gen-certs.sh certs router-01 router-02 controller-01
```

Distribute:
- `certs/ca.crt` + `certs/broker.{crt,key}` → MQTT broker.
- `certs/ca.crt` + `certs/router-01.{crt,key}` → `router-01`.
- `certs/ca.crt` + `certs/controller-01.{crt,key}` → controller host.

---

### 2  Configure the Broker (Mosquitto)

```conf
# /etc/mosquitto/mosquitto.conf
listener 8883
cafile   /etc/mosquitto/certs/ca.crt
certfile /etc/mosquitto/certs/broker.crt
keyfile  /etc/mosquitto/certs/broker.key
require_certificate true
use_identity_as_username true
acl_file /etc/mosquitto/acl
```

```text
# /etc/mosquitto/acl  (use_identity_as_username maps CN to username)
user router-01
topic write ble/router-01/event
topic write ble/router-01/status
topic read  ble/router-01/cmd
topic read  ble/broadcast/cmd

user controller-01
topic write ble/+/cmd
topic write ble/broadcast/cmd
topic read  ble/+/event
topic read  ble/+/status
```

---

### 3  Configure the Agent

```sh
cp configs/agent.yaml /etc/ble-agent/agent.yaml
# Edit agent.yaml:
#   broker_host, broker_port, ca_file, cert_file, key_file, shared_secret
```

Generate the shared secret:

```sh
openssl rand -hex 32
```

Put the **same** value in both `agent.yaml` and `controller.yaml`.

---

### 4  Build

```sh
# Native (amd64 Linux / controller host)
go build -o bin/ble-agent    ./cmd/agent
go build -o bin/ble-controller ./cmd/controller

# Cross-compile for OpenWrt MIPS (e.g. Atheros AR9xxx)
GOOS=linux GOARCH=mipsle GOMIPS=softfloat \
  go build -o bin/ble-agent-mipsle ./cmd/agent

# Cross-compile for OpenWrt ARM (e.g. MT7621)
GOOS=linux GOARCH=arm GOARM=7 \
  go build -o bin/ble-agent-arm ./cmd/agent
```

---

### 5  Run the Agent

```sh
# On each router/host
./ble-agent -config /etc/ble-agent/agent.yaml
```

OpenWrt init script example (`/etc/init.d/ble-agent`):

```sh
#!/bin/sh /etc/rc.common
START=99; STOP=10; USE_PROCD=1
start_service() {
    procd_open_instance
    procd_set_param command /usr/sbin/ble-agent -config /etc/ble-agent/agent.yaml
    procd_set_param respawn
    procd_close_instance
}
```

---

### 6  Run the Controller

```sh
# Interactive CLI
./ble-controller -config configs/controller.yaml

# Monitor-only mode (print events, no CLI)
./ble-controller -config configs/controller.yaml -monitor
```

---

## Controller CLI Reference

```
> agents
  List all known agents and their status.

> scan router-01 start --duration=60 --rssi=-75 --name=Sensor
  Start scanning on router-01 for 60 s.

> scan * start --duration=30
  Broadcast scan start to all agents.

> scan router-01 stop

> connect    router-01 AA:BB:CC:DD:EE:FF
> disconnect router-01 AA:BB:CC:DD:EE:FF
> discover   router-01 AA:BB:CC:DD:EE:FF

> read  router-01 AA:BB:CC:DD:EE:FF 0000180f-0000-1000-8000-00805f9b34fb 00002a19-0000-1000-8000-00805f9b34fb
> write router-01 AA:BB:CC:DD:EE:FF 0000180f-... 00002a19-... 01

> notify router-01 AA:BB:CC:DD:EE:FF <svc-uuid> <char-uuid> subscribe
> notify router-01 AA:BB:CC:DD:EE:FF <svc-uuid> <char-uuid> unsubscribe

> ping router-01
> help
> quit
```

---

## Protocol Summary

See [docs/protocol.md](docs/protocol.md) for the full specification.

| Message | Topic | Description |
|---------|-------|-------------|
| `cmd.scan` | `ble/<id>/cmd` | Start/stop BLE scan |
| `cmd.connect` | `ble/<id>/cmd` | Connect to peripheral |
| `cmd.disconnect` | `ble/<id>/cmd` | Disconnect |
| `cmd.discover` | `ble/<id>/cmd` | Discover GATT services |
| `cmd.read` | `ble/<id>/cmd` | Read characteristic |
| `cmd.write` | `ble/<id>/cmd` | Write characteristic |
| `cmd.notify` | `ble/<id>/cmd` | Subscribe/unsubscribe notifications |
| `cmd.ping` | `ble/<id>/cmd` | Keepalive |
| `evt.status` | `ble/<id>/status` | Heartbeat / LWT |
| `evt.scan_result` | `ble/<id>/event` | Discovered device + RSSI |
| `evt.connected` | `ble/<id>/event` | Connection established |
| `evt.disconnected` | `ble/<id>/event` | Disconnection |
| `evt.discover_result` | `ble/<id>/event` | GATT hierarchy |
| `evt.read_result` | `ble/<id>/event` | Characteristic value |
| `evt.write_result` | `ble/<id>/event` | Write confirmation |
| `evt.notify_data` | `ble/<id>/event` | Notification value |
| `evt.pong` | `ble/<id>/event` | Ping reply |
| `evt.error` | `ble/<id>/event` | Error report |

---

## Dependencies

| Package | Purpose |
|---------|---------|
| `github.com/muka/go-bluetooth` | BlueZ D-Bus BLE API |
| `github.com/eclipse/paho.mqtt.golang` | MQTT client |
| `github.com/google/uuid` | UUID v4 generation |
| `github.com/sirupsen/logrus` | Structured logging |
| `gopkg.in/yaml.v3` | YAML configuration |
| `github.com/godbus/dbus/v5` | D-Bus (pure Go, transitive) |

---

## License

MIT
