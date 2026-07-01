package protocol

// Package protocol defines all MQTT message types, topic conventions and
// helper functions shared by the BLE agent and the central controller.

import (
	"encoding/json"
	"fmt"
	"time"
)

// MessageType identifies the kind of message in an Envelope.
type MessageType string

const (
	// ─── Commands (Controller → Agent) ──────────────────────────────────────

	// MsgCmdScan starts or stops a BLE scan on the agent.
	MsgCmdScan MessageType = "cmd.scan"
	// MsgCmdConnect requests the agent to connect to a peripheral.
	MsgCmdConnect MessageType = "cmd.connect"
	// MsgCmdDisconnect requests the agent to disconnect from a peripheral.
	MsgCmdDisconnect MessageType = "cmd.disconnect"
	// MsgCmdDiscover triggers GATT service/characteristic discovery.
	MsgCmdDiscover MessageType = "cmd.discover"
	// MsgCmdRead reads the value of a GATT characteristic.
	MsgCmdRead MessageType = "cmd.read"
	// MsgCmdWrite writes a value to a GATT characteristic.
	MsgCmdWrite MessageType = "cmd.write"
	// MsgCmdNotify subscribes or unsubscribes to characteristic notifications.
	MsgCmdNotify MessageType = "cmd.notify"
	// MsgCmdPing is a keepalive request; the agent replies with MsgEvtPong.
	MsgCmdPing MessageType = "cmd.ping"

	// ─── Events (Agent → Controller) ────────────────────────────────────────

	// MsgEvtStatus is the agent heartbeat and LWT offline notice.
	MsgEvtStatus MessageType = "evt.status"
	// MsgEvtScanResult reports one discovered BLE device.
	MsgEvtScanResult MessageType = "evt.scan_result"
	// MsgEvtConnected reports a successful connection to a peripheral.
	MsgEvtConnected MessageType = "evt.connected"
	// MsgEvtDisconnected reports that a peripheral has disconnected.
	MsgEvtDisconnected MessageType = "evt.disconnected"
	// MsgEvtDiscoverResult carries GATT service/characteristic discovery results.
	MsgEvtDiscoverResult MessageType = "evt.discover_result"
	// MsgEvtReadResult carries the result of a MsgCmdRead.
	MsgEvtReadResult MessageType = "evt.read_result"
	// MsgEvtWriteResult carries the result of a MsgCmdWrite.
	MsgEvtWriteResult MessageType = "evt.write_result"
	// MsgEvtNotifyData carries a value pushed by a subscribed characteristic.
	MsgEvtNotifyData MessageType = "evt.notify_data"
	// MsgEvtPong is the reply to a MsgCmdPing.
	MsgEvtPong MessageType = "evt.pong"
	// MsgEvtError reports an unrecoverable error on the agent.
	MsgEvtError MessageType = "evt.error"
)

// ─── MQTT Topic helpers ──────────────────────────────────────────────────────

// TopicCmd returns the command topic for a specific agent.
// The agent subscribes; the controller publishes.
func TopicCmd(agentID string) string { return fmt.Sprintf("ble/%s/cmd", agentID) }

// TopicEvent returns the event topic for a specific agent.
// The agent publishes; the controller subscribes.
func TopicEvent(agentID string) string { return fmt.Sprintf("ble/%s/event", agentID) }

// TopicStatus returns the retained heartbeat/LWT topic for a specific agent.
func TopicStatus(agentID string) string { return fmt.Sprintf("ble/%s/status", agentID) }

// TopicBroadcast is a topic all agents subscribe to; used for broadcast commands.
const TopicBroadcast = "ble/broadcast/cmd"

// TopicAllEvents is the MQTT wildcard the controller subscribes to in order to
// receive events from every agent.
const TopicAllEvents = "ble/+/event"

// TopicAllStatus is the MQTT wildcard for monitoring every agent's status.
const TopicAllStatus = "ble/+/status"

// ─── Envelope ────────────────────────────────────────────────────────────────

// Envelope is the outer wrapper for every protocol message.  It is serialised
// to JSON and published to an MQTT topic.
//
// Security note: the HMAC field (omitempty) is excluded from the payload that
// is signed – see security.go for details.
type Envelope struct {
	// ID is a unique message identifier (UUID v4).
	ID string `json:"id"`
	// Timestamp records when the message was created (RFC3339Nano, UTC).
	Timestamp time.Time `json:"timestamp"`
	// AgentID identifies the originating or target agent.
	AgentID string `json:"agent_id"`
	// Type is the message type; drives payload decoding.
	Type MessageType `json:"type"`
	// CorrelID correlates a response Envelope to the originating command.
	CorrelID string `json:"correl_id,omitempty"`
	// Payload contains the type-specific message body encoded as raw JSON.
	Payload json.RawMessage `json:"payload"`
	// HMAC is the hex-encoded HMAC-SHA256 over all other fields; omitted when
	// computing the signature itself.
	HMAC string `json:"hmac,omitempty"`
}

// ─── Command payloads ────────────────────────────────────────────────────────

// ScanCmd starts or stops a BLE scan.
type ScanCmd struct {
	// Action is "start" or "stop".
	Action string `json:"action"`
	// Duration is the scan duration in seconds; 0 means scan until explicitly stopped.
	Duration int `json:"duration,omitempty"`
	// Filter restricts which devices are reported.
	Filter *ScanFilter `json:"filter,omitempty"`
	// ReportIntervalMs is the minimum milliseconds between successive reports for
	// the same device address.  0 means every advertisement is forwarded.
	ReportIntervalMs int `json:"report_interval_ms,omitempty"`
}

// ScanFilter narrows the set of devices reported during a scan.
type ScanFilter struct {
	// NamePrefix reports only devices whose name starts with this value.
	NamePrefix string `json:"name_prefix,omitempty"`
	// Addresses reports only devices with one of these MAC addresses
	// (uppercase, colon-separated, e.g. "AA:BB:CC:DD:EE:FF").
	Addresses []string `json:"addresses,omitempty"`
	// MinRSSI drops devices whose RSSI is below this threshold (e.g. -80).
	MinRSSI int16 `json:"min_rssi,omitempty"`
	// ServiceUUIDs reports only devices advertising one of these service UUIDs.
	ServiceUUIDs []string `json:"service_uuids,omitempty"`
}

// ConnectCmd connects to a BLE peripheral.
type ConnectCmd struct {
	// Address is the device MAC address (e.g. "AA:BB:CC:DD:EE:FF").
	Address string `json:"address"`
	// AddrType is "public" or "random"; defaults to "public".
	AddrType string `json:"addr_type,omitempty"`
	// TimeoutSec is the connection timeout in seconds; defaults to 15.
	TimeoutSec int `json:"timeout_sec,omitempty"`
}

// DisconnectCmd disconnects from a connected peripheral.
type DisconnectCmd struct {
	Address string `json:"address"`
}

// DiscoverCmd triggers GATT service/characteristic discovery on a connected device.
type DiscoverCmd struct {
	Address string `json:"address"`
}

// ReadCmd reads the value of a GATT characteristic.
type ReadCmd struct {
	Address     string `json:"address"`
	ServiceUUID string `json:"service_uuid"`
	CharUUID    string `json:"char_uuid"`
}

// WriteCmd writes a value to a GATT characteristic.
type WriteCmd struct {
	Address     string `json:"address"`
	ServiceUUID string `json:"service_uuid"`
	CharUUID    string `json:"char_uuid"`
	// Value is base64-encoded when marshalled to JSON.
	Value []byte `json:"value"`
	// WithResponse requests write-with-response (ATT Write Request).
	// False (default) sends write-without-response (ATT Write Command).
	WithResponse bool `json:"with_response,omitempty"`
}

// NotifyCmd subscribes to or unsubscribes from characteristic notifications.
type NotifyCmd struct {
	Address     string `json:"address"`
	ServiceUUID string `json:"service_uuid"`
	CharUUID    string `json:"char_uuid"`
	// Action is "subscribe" or "unsubscribe".
	Action string `json:"action"`
}

// PingCmd is a keepalive; the agent echoes Nonce back in PongEvt.
type PingCmd struct {
	Nonce string `json:"nonce"`
}

// ─── Event payloads ──────────────────────────────────────────────────────────

// StatusEvt is published as a periodic heartbeat and as the MQTT LWT payload.
type StatusEvt struct {
	Online       bool     `json:"online"`
	Version      string   `json:"version"`
	Hostname     string   `json:"hostname"`
	Adapter      string   `json:"adapter"`
	Capabilities []string `json:"capabilities"`
	// Connections is the list of currently connected peripheral addresses.
	Connections []string `json:"connections"`
	UptimeSec   int64    `json:"uptime_sec"`
}

// ScanResultEvt reports one discovered BLE device.
type ScanResultEvt struct {
	Address     string `json:"address"`
	AddrType    string `json:"addr_type"`
	Name        string `json:"name,omitempty"`
	RSSI        int16  `json:"rssi"`
	TxPower     int16  `json:"tx_power,omitempty"`
	Connectable bool   `json:"connectable"`
	// ServiceUUIDs is the list of service UUIDs advertised by the device.
	ServiceUUIDs []string `json:"service_uuids,omitempty"`
	// ManufacturerData maps Bluetooth company IDs to hex-encoded bytes.
	ManufacturerData map[uint16]string `json:"manufacturer_data,omitempty"`
	// ServiceData maps service UUIDs to hex-encoded bytes.
	ServiceData map[string]string `json:"service_data,omitempty"`
}

// ConnectedEvt confirms a successful connection.
type ConnectedEvt struct {
	Address string `json:"address"`
}

// DisconnectedEvt reports a disconnection.
type DisconnectedEvt struct {
	Address string `json:"address"`
	// Reason is "requested" (local), "remote", or a BlueZ error string.
	Reason string `json:"reason,omitempty"`
}

// DiscoverResultEvt carries the complete GATT hierarchy for a device.
type DiscoverResultEvt struct {
	Address  string        `json:"address"`
	Services []GATTService `json:"services,omitempty"`
	Error    string        `json:"error,omitempty"`
}

// GATTService describes a single GATT service.
type GATTService struct {
	UUID            string               `json:"uuid"`
	Primary         bool                 `json:"primary"`
	Characteristics []GATTCharacteristic `json:"characteristics"`
}

// GATTCharacteristic describes a single GATT characteristic.
type GATTCharacteristic struct {
	UUID string `json:"uuid"`
	// Properties is the set of permitted operations:
	// "read", "write", "write-without-response", "notify", "indicate", etc.
	Properties  []string         `json:"properties"`
	Descriptors []GATTDescriptor `json:"descriptors,omitempty"`
}

// GATTDescriptor describes a single GATT descriptor (e.g. CCCD).
type GATTDescriptor struct {
	UUID string `json:"uuid"`
}

// ReadResultEvt carries the result of a ReadCmd.
type ReadResultEvt struct {
	Address     string `json:"address"`
	ServiceUUID string `json:"service_uuid"`
	CharUUID    string `json:"char_uuid"`
	// Value is base64-encoded.
	Value []byte `json:"value,omitempty"`
	Error string `json:"error,omitempty"`
}

// WriteResultEvt carries the result of a WriteCmd.
type WriteResultEvt struct {
	Address     string `json:"address"`
	ServiceUUID string `json:"service_uuid"`
	CharUUID    string `json:"char_uuid"`
	Error       string `json:"error,omitempty"`
}

// NotifyDataEvt carries a value pushed by a subscribed characteristic.
type NotifyDataEvt struct {
	Address     string `json:"address"`
	ServiceUUID string `json:"service_uuid"`
	CharUUID    string `json:"char_uuid"`
	// Value is base64-encoded.
	Value []byte `json:"value"`
}

// ErrorEvt reports an error on the agent side.
type ErrorEvt struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// PongEvt is the reply to a PingCmd.
type PongEvt struct {
	Nonce string `json:"nonce"`
}
