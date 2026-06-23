# BLE Agent MQTT Protocol Specification

Version: **1.0**  
Transport: MQTT 3.1.1  
Serialisation: JSON (UTF-8)  
Security: TLS 1.2+ transport · HMAC-SHA256 message signing

---

## 1  Architecture

```
  ┌─────────────────────────────────────────────┐
  │             Central Controller               │
  │  ble-controller — subscribes to all agents   │
  └───────────────────┬─────────────────────────┘
                      │ MQTT over TLS (port 8883)
              ┌───────┴────────┐
              │  MQTT Broker   │
              └───────┬────────┘
        ┌─────────────┼─────────────┐
        │             │             │
  ┌─────┴─────┐ ┌─────┴─────┐ ┌─────┴─────┐
  │ ble-agent │ │ ble-agent │ │ ble-agent │
  │ router-01 │ │ router-02 │ │ router-03 │
  │ (OpenWrt) │ │  (Linux)  │ │ (OpenWrt) │
  └─────┬─────┘ └─────┬─────┘ └─────┬─────┘
        │             │             │
      BLE           BLE           BLE
```

Each agent:
- Subscribes to `ble/<agent_id>/cmd` (agent-specific commands).
- Subscribes to `ble/broadcast/cmd` (broadcast commands from controller).
- Publishes to `ble/<agent_id>/event` (operation results, scan data, notifications).
- Publishes to `ble/<agent_id>/status` with **retain=true** (heartbeat / LWT).

---

## 2  MQTT Topics

| Topic | Direction | QoS | Retain | Description |
|-------|-----------|-----|--------|-------------|
| `ble/<id>/cmd` | Controller → Agent | 1 | No | Agent-specific command |
| `ble/broadcast/cmd` | Controller → All agents | 1 | No | Broadcast command |
| `ble/<id>/event` | Agent → Controller | 1 | No | Operation result / event |
| `ble/<id>/status` | Agent → Controller | 1 | **Yes** | Heartbeat / LWT |

The controller subscribes to:
- `ble/+/event` — all agent events.
- `ble/+/status` — all agent statuses.

**`<id>`** is the agent's unique identifier (hostname or configured value).

---

## 3  Envelope

Every message — command or event — is wrapped in an `Envelope`:

```json
{
  "id":        "550e8400-e29b-41d4-a716-446655440000",
  "timestamp": "2024-01-15T12:00:00.123456789Z",
  "agent_id":  "router-01",
  "type":      "cmd.scan",
  "correl_id": "",
  "payload":   { ...type-specific body... },
  "hmac":      "a3f2...b1c9"
}
```

| Field | Type | Description |
|-------|------|-------------|
| `id` | UUID v4 | Unique message identifier. |
| `timestamp` | RFC3339Nano UTC | Creation time; used for replay protection. |
| `agent_id` | string | Source or target agent ID. |
| `type` | string | Message type (see §4 and §5). |
| `correl_id` | string? | Correlates a response to its originating command. |
| `payload` | object | Type-specific payload (see §4 and §5). |
| `hmac` | hex string | HMAC-SHA256 authentication tag (see §6). |

---

## 4  Commands (Controller → Agent)

### 4.1  `cmd.scan`

Start or stop a BLE scan on the agent.

```json
{
  "action":             "start",
  "duration":           60,
  "report_interval_ms": 1000,
  "filter": {
    "name_prefix":   "Sensor",
    "addresses":     ["AA:BB:CC:DD:EE:FF"],
    "min_rssi":      -80,
    "service_uuids": ["0000180f-0000-1000-8000-00805f9b34fb"]
  }
}
```

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `action` | `"start"` \| `"stop"` | — | **Required.** |
| `duration` | int (seconds) | 0 (∞) | Auto-stop after N seconds. |
| `report_interval_ms` | int | 0 (every adv.) | Throttle duplicate reports. |
| `filter.name_prefix` | string | — | Device name prefix filter. |
| `filter.addresses` | []string | — | Whitelist of MAC addresses. |
| `filter.min_rssi` | int16 | — | Drop devices below this RSSI. |
| `filter.service_uuids` | []string | — | Whitelist service UUIDs. |

Results are streamed as `evt.scan_result` events until the scan stops.

---

### 4.2  `cmd.connect`

Connect to a BLE peripheral.

```json
{
  "address":    "AA:BB:CC:DD:EE:FF",
  "addr_type":  "public",
  "timeout_sec": 15
}
```

| Field | Default | Description |
|-------|---------|-------------|
| `address` | — | **Required.** Device MAC address. |
| `addr_type` | `"public"` | `"public"` or `"random"`. |
| `timeout_sec` | 15 | Connection timeout in seconds. |

Reply: `evt.connected` or `evt.error`.

---

### 4.3  `cmd.disconnect`

Disconnect from a connected peripheral.

```json
{ "address": "AA:BB:CC:DD:EE:FF" }
```

Reply: `evt.disconnected` or `evt.error`.

---

### 4.4  `cmd.discover`

Enumerate GATT services and characteristics on a connected device.

```json
{ "address": "AA:BB:CC:DD:EE:FF" }
```

Reply: `evt.discover_result`.

---

### 4.5  `cmd.read`

Read the value of a GATT characteristic.

```json
{
  "address":      "AA:BB:CC:DD:EE:FF",
  "service_uuid": "0000180f-0000-1000-8000-00805f9b34fb",
  "char_uuid":    "00002a19-0000-1000-8000-00805f9b34fb"
}
```

Reply: `evt.read_result`.

---

### 4.6  `cmd.write`

Write a value to a GATT characteristic.

```json
{
  "address":      "AA:BB:CC:DD:EE:FF",
  "service_uuid": "0000180f-0000-1000-8000-00805f9b34fb",
  "char_uuid":    "00002a19-0000-1000-8000-00805f9b34fb",
  "value":        "AQ==",
  "with_response": false
}
```

`value` is **base64-encoded** binary data.  
`with_response`: `true` = ATT Write Request (acknowledged); `false` = ATT Write Command.

Reply: `evt.write_result`.

---

### 4.7  `cmd.notify`

Subscribe to or unsubscribe from characteristic notifications.

```json
{
  "address":      "AA:BB:CC:DD:EE:FF",
  "service_uuid": "0000180f-0000-1000-8000-00805f9b34fb",
  "char_uuid":    "00002a19-0000-1000-8000-00805f9b34fb",
  "action":       "subscribe"
}
```

`action`: `"subscribe"` or `"unsubscribe"`.

Notifications are pushed as `evt.notify_data` events until unsubscribed or the device disconnects.

---

### 4.8  `cmd.ping`

Keepalive / round-trip check.

```json
{ "nonce": "random-string" }
```

Reply: `evt.pong` with the same `nonce`.

---

## 5  Events (Agent → Controller)

### 5.1  `evt.status`

Published as a retained heartbeat and as the MQTT Last Will and Testament.  
LWT payload has `"online": false`.

```json
{
  "online":       true,
  "version":      "1.0.0",
  "hostname":     "router-01",
  "adapter":      "hci0",
  "capabilities": ["scan","connect","disconnect","discover","read","write","notify"],
  "connections":  ["AA:BB:CC:DD:EE:FF"],
  "uptime_sec":   3600
}
```

---

### 5.2  `evt.scan_result`

One event per discovered device per report interval.

```json
{
  "address":     "AA:BB:CC:DD:EE:FF",
  "addr_type":   "public",
  "name":        "MySensor",
  "rssi":        -65,
  "tx_power":    4,
  "connectable": true,
  "service_uuids":     ["0000180f-0000-1000-8000-00805f9b34fb"],
  "manufacturer_data": { "76": "0215..." },
  "service_data":      { "0000fd6f-...": "ab12..." }
}
```

`manufacturer_data` keys are **decimal company IDs**; values are hex.  
`service_data` keys are service UUIDs; values are hex.

---

### 5.3  `evt.connected`

```json
{ "address": "AA:BB:CC:DD:EE:FF" }
```

---

### 5.4  `evt.disconnected`

```json
{
  "address": "AA:BB:CC:DD:EE:FF",
  "reason":  "remote"
}
```

`reason`: `"requested"` (local), `"remote"`, or a BlueZ error string.

---

### 5.5  `evt.discover_result`

```json
{
  "address": "AA:BB:CC:DD:EE:FF",
  "services": [
    {
      "uuid":    "0000180f-0000-1000-8000-00805f9b34fb",
      "primary": true,
      "characteristics": [
        {
          "uuid":       "00002a19-0000-1000-8000-00805f9b34fb",
          "properties": ["read", "notify"],
          "descriptors": [
            { "uuid": "00002902-0000-1000-8000-00805f9b34fb" }
          ]
        }
      ]
    }
  ]
}
```

---

### 5.6  `evt.read_result`

```json
{
  "address":      "AA:BB:CC:DD:EE:FF",
  "service_uuid": "0000180f-0000-1000-8000-00805f9b34fb",
  "char_uuid":    "00002a19-0000-1000-8000-00805f9b34fb",
  "value":        "NQ=="
}
```

`value` is base64-encoded.  An `"error"` field replaces `"value"` on failure.

---

### 5.7  `evt.write_result`

```json
{
  "address":      "AA:BB:CC:DD:EE:FF",
  "service_uuid": "0000180f-0000-1000-8000-00805f9b34fb",
  "char_uuid":    "00002a19-0000-1000-8000-00805f9b34fb"
}
```

An `"error"` field is present on failure.

---

### 5.8  `evt.notify_data`

Pushed for every notification received from a subscribed characteristic.

```json
{
  "address":      "AA:BB:CC:DD:EE:FF",
  "service_uuid": "0000180f-0000-1000-8000-00805f9b34fb",
  "char_uuid":    "00002a19-0000-1000-8000-00805f9b34fb",
  "value":        "NQ=="
}
```

---

### 5.9  `evt.pong`

```json
{ "nonce": "same-nonce-as-ping" }
```

---

### 5.10  `evt.error`

Reported when a command fails at the agent side.

```json
{
  "code":    2,
  "message": "connect AA:BB:CC:DD:EE:FF: connection refused"
}
```

Error codes:

| Code | Meaning |
|------|---------|
| 1 | Device not found |
| 2 | Connection failed |
| 3 | Disconnect failed |
| 4 | Discovery failed |
| 5 | Notify setup failed |
| 10 | Scan start failed |

---

## 6  Security

### 6.1  Transport Security (TLS)

All MQTT traffic MUST use TLS 1.2 or higher (port 8883).  
Mutual TLS (mTLS) is strongly recommended:

- A private CA signs certificates for the broker, each agent and the controller.
- The agent's certificate CN should equal its `agent_id` so the broker can enforce
  topic-based authorisation with an ACL plugin.

Use `scripts/gen-certs.sh` to generate the CA and entity certificates.

### 6.2  Message Authentication (HMAC-SHA256)

In addition to TLS, every Envelope carries an HMAC-SHA256 over its contents.  
This provides **message-level authentication and integrity** independent of the
transport layer — preventing a compromised broker from injecting forged commands.

**Signing procedure:**

1. Set `hmac = ""` (field is omitted from JSON because of `omitempty`).
2. Serialise the Envelope to canonical JSON (Go's `encoding/json` marshals struct
   fields in declaration order, making the output deterministic).
3. Compute `HMAC-SHA256(key, json_bytes)`.
4. Hex-encode the result and store it in `hmac`.

**Verification procedure:**

1. Save the received `hmac` value.
2. Set `hmac = ""` and serialise.
3. Recompute HMAC and compare using a **constant-time** comparison.
4. Reject if signatures differ.
5. Reject if `|now − timestamp| > 5 minutes` (replay protection).

The pre-shared key is configured as `shared_secret` in both agent and controller
YAML.  Use a 256-bit random value: `openssl rand -hex 32`.

### 6.3  MQTT ACLs (Broker Side)

Configure the broker (e.g. Mosquitto) to enforce topic permissions:

```
# agent may only publish to its own event and status topics
topic write ble/%c/event
topic write ble/%c/status

# agent may only subscribe to its own cmd topic and broadcast
topic read ble/%c/cmd
topic read ble/broadcast/cmd

# controller may publish to any agent cmd and broadcast
topic write ble/+/cmd
topic write ble/broadcast/cmd

# controller may subscribe to all events and statuses
topic read ble/+/event
topic read ble/+/status
```

`%c` is the MQTT client ID, which should match the agent ID.

---

## 7  Correlation Flow

Commands and their matching reply events are linked via `correl_id`:

```
Controller                                  Agent

Envelope {                                  
  id:       "cmd-uuid"                      
  type:     "cmd.read"                      
  payload:  { address, svc, char }          
} ────────────────────────────────────────►

                                            Envelope {
                                              id:        "evt-uuid"
                                              correl_id: "cmd-uuid"   ← links back
                                              type:      "evt.read_result"
                                              payload:   { value }
                                            } ◄────────────────────────────────────
```

Fire-and-forget commands (scan start/stop, notify subscribe/unsubscribe) do not
produce a synchronous acknowledgement.  The controller should observe the stream
of scan_result or notify_data events to confirm the operation is running.

---

## 8  QoS and Reliability

| Message class | QoS | Rationale |
|---------------|-----|-----------|
| Commands | 1 | Guaranteed delivery; idempotent on retry. |
| Connect/read/write results | 1 | Must not be lost. |
| Scan results | 1 | Best-effort acceptable; QoS 0 acceptable for very high-frequency scans. |
| Notify data | 1 | Agent should use QoS 1; controller can tolerate duplicates. |
| Status / LWT | 1, retained | Must survive broker restart. |

---

## 9  Cross-Compilation for OpenWrt

The agent is a pure Go binary (no CGO) except for BlueZ DBus access which is
handled entirely through the pure-Go `github.com/godbus/dbus/v5` library.

```bash
# For MIPS little-endian (e.g. Atheros AR9xxx, MT7620)
GOOS=linux GOARCH=mipsle GOMIPS=softfloat go build -o ble-agent-mipsle ./cmd/agent

# For ARMv7 (e.g. MT7621, IPQ40xx)
GOOS=linux GOARCH=arm GOARM=7 go build -o ble-agent-arm ./cmd/agent

# For x86_64 Linux
go build -o ble-agent ./cmd/agent
```

**OpenWrt prerequisites:**

```sh
opkg update
opkg install bluez-libs bluez-utils dbus
```
