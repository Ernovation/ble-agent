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

# OpenWrt (requires D-Bus and BlueZ daemon)
opkg update
opkg install bluez-libs bluez-utils bluez-daemon dbus

# Enable D-Bus on OpenWrt
/etc/init.d/dbus enable
/etc/init.d/dbus start
```

---

### 1  Generate TLS Certificates

```sh
# Basic usage (creates certs/ with CA, broker, and per-entity certificates)
./scripts/gen-certs.sh certs router-01 router-02 controller-01

# If connecting to broker via IP address, include it in the certificate:
BROKER_IPS="192.168.20.5" ./scripts/gen-certs.sh certs router-01 router-02 controller-01

# Multiple IPs (e.g., for different network interfaces):
BROKER_IPS="192.168.20.5,10.0.0.5" ./scripts/gen-certs.sh certs router-01 router-02
```

**Important:** If agents connect to the broker via IP address (e.g., `192.168.20.5`), you **must** include that IP in `BROKER_IPS`. Otherwise, you'll get:
```
tls: failed to verify certificate: x509: cannot validate certificate for 192.168.20.5 
because it doesn't contain any IP SANs
```

Distribute:
- `certs/ca.crt` + `certs/broker.{crt,key}` → MQTT broker.
- `certs/ca.crt` + `certs/router-01.{crt,key}` → `router-01`.
- `certs/ca.crt` + `certs/controller-01.{crt,key}` → controller host.

**Alternative:** Use a hostname instead of IP in `broker_host` in `agent.yaml`, and ensure DNS resolution works.

**Verify broker certificate:**

```sh
# Check that the broker certificate contains the IP address
openssl x509 -in certs/broker.crt -noout -text | grep -A 3 "Subject Alternative Name"

# Should show:
#   DNS:mqtt-broker, DNS:localhost, IP Address:127.0.0.1, IP Address:192.168.20.5
```

If regenerating certificates, **you must**:
1. Copy the new `broker.{crt,key}` to the broker
2. **Restart the broker** (e.g., `systemctl restart mosquitto` or `/etc/init.d/mosquitto restart`)
3. Copy the new `ca.crt` to **all agents** (the CA serial changes)
4. Restart all agents

---

### 2  Configure the Broker (Mosquitto)

**Option A: Certificate-only authentication (recommended for production)**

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

All clients must present a valid certificate. The CN becomes the username for ACL checks.

**Option B: Mixed authentication (certificates OR username/password)**

```conf
# /etc/mosquitto/mosquitto.conf
listener 8883
cafile   /etc/mosquitto/certs/ca.crt
certfile /etc/mosquitto/certs/broker.crt
keyfile  /etc/mosquitto/certs/broker.key
require_certificate false
use_identity_as_username true
password_file /etc/mosquitto/passwd
acl_file /etc/mosquitto/acl
```

Clients can authenticate with:
- **Certificates**: Leave `username`/`password` empty in config. CN used as username.
- **Username/password**: Set `username`/`password` in config (must exist in `passwd` file).

Create password file:
```sh
mosquitto_passwd -c /etc/mosquitto/passwd test-user
# Enter password when prompted
```

**ACL Configuration:**

```text
# /etc/mosquitto/acl  (use_identity_as_username maps CN to username)

# Certificate-based users (CN from certificate)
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

# Username/password users (if using Option B)
user test-user
topic read ble/+/event
topic read ble/+/status
```

**Note:** For production deployments with OpenWrt routers, certificate-only authentication (Option A) is recommended for security and simplicity. Use Option B only if you need to support mixed clients (e.g., testing tools, legacy systems).

---

### 3  Configure the Agent

```sh
cp configs/agent.yaml /etc/ble-agent/agent.yaml
# Edit agent.yaml:
#   agent_id - must match certificate CN (e.g., "router-01")
#   broker_host, broker_port
#   ca_file, cert_file, key_file paths
#   shared_secret (same value in all agents and controller)
#   username, password - LEAVE EMPTY for certificate auth
```

**Important:** When using certificate-based authentication (recommended), leave `username` and `password` empty in the MQTT section. The broker uses the certificate's Common Name (CN) as the username.

If using username/password authentication (Option B above):
```yaml
mqtt:
  username: "router-01"
  password: "your-password-here"
  # Still provide certificates for TLS encryption (but not for authentication)
  use_tls: true
  ca_file: "/etc/ble-agent/certs/ca.crt"
  cert_file: ""  # Can be empty
  key_file: ""   # Can be empty
```

Generate the shared secret:

```sh
openssl rand -hex 32
```

Put the **same** value in both `agent.yaml` and `controller.yaml`.

---

### 4  Build

**Prerequisites:** Go 1.21 or later

```sh
# Clone the repository
git clone https://github.com/Ernovation/ble-agent.git
cd ble-agent

# Download dependencies
go mod download

# Build both binaries (native)
go build -o bin/ble-agent ./cmd/agent
go build -o bin/ble-controller ./cmd/controller

# Verify binaries
./bin/ble-agent -h
./bin/ble-controller -h
```

**Cross-compile for OpenWrt:**

```sh
# MIPS (e.g. Atheros AR9xxx routers)
GOOS=linux GOARCH=mipsle GOMIPS=softfloat \
  go build -o bin/ble-agent-mipsle ./cmd/agent

# ARM (e.g. Netgear R7800, MT7621, Raspberry Pi)
GOOS=linux GOARCH=arm GOARM=7 \
  go build -o bin/ble-agent-arm ./cmd/agent

# ARM64 (e.g. Raspberry Pi 4)
GOOS=linux GOARCH=arm64 \
  go build -o bin/ble-agent-arm64 ./cmd/agent
```

**Troubleshooting:**

If you get `go.work` related errors, disable workspace mode:
```sh
GOWORK=off go build -o bin/ble-agent ./cmd/agent
GOWORK=off go build -o bin/ble-controller ./cmd/controller
```

Or create a `.gitignore`d `go.work` file in this directory:
```sh
go work init
go work use .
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

**Troubleshooting on OpenWrt:**

**BlueZ Warnings (Harmless):**

If you see warnings like:
```
WARN MapToStruct: invalid field detected *adapter.Adapter1Properties.Manufacturer
WARN MapToStruct: invalid field detected *adapter.Adapter1Properties.PowerState
```

These are harmless. They indicate the go-bluetooth library expects certain fields that your BlueZ version doesn't provide. The agent will function normally.

---

If you see: `error="ble init: ... org.bluez was not provided by any .service files"`

This means BlueZ daemon is not running. Fix:

```sh
# 1. Install required packages
opkg update
opkg install bluez-libs bluez-utils bluez-daemon dbus

# 2. Enable and start D-Bus
/etc/init.d/dbus enable
/etc/init.d/dbus start

# 3. Start bluetoothd manually or via init script
bluetoothd &

# 4. Verify BlueZ is accessible
dbus-send --system --print-reply --dest=org.bluez / org.freedesktop.DBus.Introspectable.Introspect

# 5. Check Bluetooth adapter
hciconfig hci0 up
hciconfig
```

For persistent bluetoothd on boot, create `/etc/init.d/bluetoothd`:

```sh
#!/bin/sh /etc/rc.common
START=60
STOP=40
USE_PROCD=1

start_service() {
    procd_open_instance
    procd_set_param command /usr/libexec/bluetooth/bluetoothd -n
    procd_set_param respawn
    procd_close_instance
}
```

Then:
```sh
chmod +x /etc/init.d/bluetoothd
/etc/init.d/bluetoothd enable
/etc/init.d/bluetoothd start
```

---

If you see: `D-Bus setup failed: Connection ":1.4" is not allowed to own the service "org.bluez" due to security policies`

This is a D-Bus permission issue. The agent needs access to the BlueZ service. Fix by creating a D-Bus policy file:

Create `/etc/dbus-1/system.d/bluetooth.conf`:

```xml
<!DOCTYPE busconfig PUBLIC "-//freedesktop//DTD D-BUS Bus Configuration 1.0//EN"
 "http://www.freedesktop.org/standards/dbus/1.0/busconfig.dtd">
<busconfig>
  <policy user="root">
    <allow own="org.bluez"/>
    <allow send_destination="org.bluez"/>
    <allow send_interface="org.bluez.Agent1"/>
    <allow send_interface="org.bluez.Adapter1"/>
    <allow send_interface="org.bluez.Device1"/>
    <allow send_interface="org.bluez.GattService1"/>
    <allow send_interface="org.bluez.GattCharacteristic1"/>
    <allow send_interface="org.bluez.GattDescriptor1"/>
    <allow send_interface="org.freedesktop.DBus.Properties"/>
    <allow send_interface="org.freedesktop.DBus.ObjectManager"/>
  </policy>

  <policy context="default">
    <deny send_destination="org.bluez"/>
  </policy>
</busconfig>
```

Then reload D-Bus:

```sh
/etc/init.d/dbus restart
# Restart bluetoothd if running
killall bluetoothd
bluetoothd &
```

**Note:** If running the agent as a non-root user, change `<policy user="root">` to match that user, or add the user to the `bluetooth` group and update the policy accordingly.

---

If you see: `tls: failed to verify certificate: x509: cannot validate certificate for 192.168.20.5 because it doesn't contain any IP SANs`

**Checklist:**

1. **Verify broker certificate has the IP:**
   ```sh
   # On your development machine
   openssl x509 -in certs/broker.crt -noout -text | grep -A 3 "Subject Alternative Name"
   # Should show: IP Address:192.168.20.5
   ```

2. **Ensure broker is using the new certificate:**
   ```sh
   # On the broker host, check it has the updated broker.crt
   openssl x509 -in /etc/mosquitto/certs/broker.crt -noout -text | grep -A 3 "Subject Alternative Name"
   
   # Restart broker
   systemctl restart mosquitto  # or /etc/init.d/mosquitto restart
   ```

3. **Ensure agent has the matching ca.crt:**
   ```sh
   # On the router, the ca.crt must match the one that signed the broker cert
   # Copy the updated ca.crt from your development machine:
   scp certs/ca.crt root@router:/etc/ble-agent/certs/
   ```

4. **Verify agent configuration uses correct broker IP:**
   ```sh
   # On router, check /etc/ble-agent/agent.yaml
   grep broker_host /etc/ble-agent/agent.yaml
   # Should match the IP in BROKER_IPS when generating certs
   ```

5. **Test MQTT connection manually:**
   ```sh
   # On router (if mosquitto-clients installed)
   mosquitto_sub -h 192.168.20.5 -p 8883 \
     --cafile /etc/ble-agent/certs/ca.crt \
     --cert /etc/ble-agent/certs/router-01.crt \
     --key /etc/ble-agent/certs/router-01.key \
     -t 'ble/#' -v
   ```

---

If you see: `error="mqtt init: mqtt connect: bad user name or password"`

This error occurs when the broker rejects authentication. With certificate-based auth (`require_certificate true` + `use_identity_as_username true`), check:

1. **Remove username/password from agent config:**
   ```yaml
   # In agent.yaml or controller.yaml:
   mqtt:
     username: ""   # Leave empty or remove
     password: ""   # Leave empty or remove
   ```

2. **Verify certificate CN matches agent_id:**
   ```sh
   # Check certificate CN
   openssl x509 -in /etc/ble-agent/certs/router-01.crt -noout -subject
   # Should show: subject=CN=router-01, O=PowerView, OU=BLE
   
   # Check agent_id in config
   grep agent_id /etc/ble-agent/agent.yaml
   # Should match: agent_id: "router-01" (or empty to use hostname)
   ```

3. **Verify ACL file has matching user entry:**
   ```sh
   # On broker, check /etc/mosquitto/acl
   grep "user router-01" /etc/mosquitto/acl
   # Should have entries for router-01
   ```

4. **Check broker logs:**
   ```sh
   # On broker
   tail -f /var/log/mosquitto/mosquitto.log
   # Look for authentication errors showing which username was attempted
   ```

The broker uses the certificate's CN as the username. If your certificate CN is `router-01`, your ACL must have `user router-01`, and your agent config should either have `agent_id: "router-01"` or leave it empty if the hostname is `router-01`.

---

If you see: `"start scan: start discovery: Operation already in progress"`

This error occurs when BlueZ discovery is already running. The agent automatically attempts to stop any ongoing discovery on startup and before each scan, but if the error persists:

**Quick fix on the router:**

```sh
# Method 1: Power cycle the adapter via bluetoothctl (if available)
echo -e "power off\npower on\nquit" | bluetoothctl

# Method 2: Restart bluetoothd
killall bluetoothd
sleep 1
bluetoothd &
hciconfig hci0 up

# Then restart the agent
```

**Check for other processes:**

```sh
# See if another process is using the adapter
ps | grep -E 'bluetoothctl|hcitool|gatttool'

# Check adapter state
hciconfig hci0
# If it shows "UP RUNNING ISCAN PSCAN", discovery might be stuck

# Reset the adapter
hciconfig hci0 down
hciconfig hci0 up
```

The agent code has been updated to automatically stop discovery on initialization and before starting each scan, so updating to the latest version should prevent this issue.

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
