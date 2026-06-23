package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"github.com/google/uuid"
	"github.com/Ernovation/ble-agent/internal/protocol"
	log "github.com/sirupsen/logrus"
)

const agentVersion = "1.0.0"

// Config holds the full agent configuration, typically loaded from YAML.
type Config struct {
	AgentID   string     `yaml:"agent_id"`   // Defaults to hostname if empty.
	Adapter   string     `yaml:"adapter"`    // BlueZ adapter, e.g. "hci0".
	MQTT      MQTTConfig `yaml:"mqtt"`
	// SharedSecret is the HMAC-SHA256 pre-shared key (hex or plain text).
	SharedSecret string `yaml:"shared_secret"`
	// HeartbeatSec is the interval between status heartbeats. Default: 30.
	HeartbeatSec int `yaml:"heartbeat_sec"`
	LogLevel     string `yaml:"log_level"`
}

// Agent is the top-level object that wires the BLE manager and the MQTT
// client together.
type Agent struct {
	cfg     Config
	id      string
	secret  []byte
	ble     *BLEManager
	mqtt    *mqttClient
	startTS time.Time
}

// New creates a new Agent from the given configuration but does not start it.
func New(cfg Config) (*Agent, error) {
	id := cfg.AgentID
	if id == "" {
		hostname, err := os.Hostname()
		if err != nil {
			return nil, fmt.Errorf("hostname: %w", err)
		}
		id = hostname
	}
	return &Agent{
		cfg:    cfg,
		id:     id,
		secret: []byte(cfg.SharedSecret),
	}, nil
}

// Run starts the agent and blocks until ctx is cancelled.
func (a *Agent) Run(ctx context.Context) error {
	a.startTS = time.Now()

	// ── BLE ──────────────────────────────────────────────────────────────────
	ble, err := NewBLEManager(a.cfg.Adapter, a.handleBLEEvent)
	if err != nil {
		return fmt.Errorf("ble init: %w", err)
	}
	a.ble = ble
	defer a.ble.Close()

	// ── Build LWT ─────────────────────────────────────────────────────────────
	lwtEnv, err := a.buildStatusEnvelope(false)
	if err != nil {
		return fmt.Errorf("build LWT: %w", err)
	}
	if err := protocol.Sign(lwtEnv, a.secret); err != nil {
		return fmt.Errorf("sign LWT: %w", err)
	}
	lwtBytes, err := json.Marshal(lwtEnv)
	if err != nil {
		return fmt.Errorf("marshal LWT: %w", err)
	}

	// ── MQTT ──────────────────────────────────────────────────────────────────
	mqttCl, err := newMQTTClient(a.cfg.MQTT, a.id, a.secret, lwtBytes, a.handleCommand)
	if err != nil {
		return fmt.Errorf("mqtt init: %w", err)
	}
	a.mqtt = mqttCl
	defer a.mqtt.Disconnect()

	// Publish initial online status.
	if err := a.publishStatus(true); err != nil {
		log.WithError(err).Warn("initial status publish failed")
	}

	// ── Heartbeat ─────────────────────────────────────────────────────────────
	heartbeat := a.cfg.HeartbeatSec
	if heartbeat == 0 {
		heartbeat = 30
	}
	ticker := time.NewTicker(time.Duration(heartbeat) * time.Second)
	defer ticker.Stop()

	log.WithFields(log.Fields{
		"agent_id": a.id,
		"adapter":  a.cfg.Adapter,
		"broker":   fmt.Sprintf("%s:%d", a.cfg.MQTT.BrokerHost, a.cfg.MQTT.BrokerPort),
	}).Info("agent started")

	for {
		select {
		case <-ctx.Done():
			// Publish offline status before clean shutdown.
			a.publishStatus(false) //nolint:errcheck
			return nil
		case <-ticker.C:
			if err := a.publishStatus(true); err != nil {
				log.WithError(err).Warn("heartbeat publish failed")
			}
		}
	}
}

// ─── Command handling ─────────────────────────────────────────────────────────

// handleCommand is the paho message handler for inbound commands.
func (a *Agent) handleCommand(_ mqtt.Client, msg mqtt.Message) {
	var env protocol.Envelope
	if err := json.Unmarshal(msg.Payload(), &env); err != nil {
		log.WithError(err).Error("cmd: unmarshal")
		return
	}
	if err := protocol.Verify(&env, a.secret); err != nil {
		log.WithError(err).Warn("cmd: signature verification failed")
		return
	}

	log.WithFields(log.Fields{
		"type":     env.Type,
		"id":       env.ID,
		"agent_id": env.AgentID,
	}).Debug("cmd received")

	ctx := context.Background()

	switch env.Type {
	case protocol.MsgCmdScan:
		a.handleScan(ctx, &env)
	case protocol.MsgCmdConnect:
		a.handleConnect(ctx, &env)
	case protocol.MsgCmdDisconnect:
		a.handleDisconnect(&env)
	case protocol.MsgCmdDiscover:
		a.handleDiscover(&env)
	case protocol.MsgCmdRead:
		a.handleRead(&env)
	case protocol.MsgCmdWrite:
		a.handleWrite(&env)
	case protocol.MsgCmdNotify:
		a.handleNotify(ctx, &env)
	case protocol.MsgCmdPing:
		a.handlePing(&env)
	default:
		log.WithField("type", env.Type).Warn("cmd: unknown message type")
	}
}

func (a *Agent) handleScan(ctx context.Context, env *protocol.Envelope) {
	var cmd protocol.ScanCmd
	if err := json.Unmarshal(env.Payload, &cmd); err != nil {
		log.WithError(err).Error("scan cmd: unmarshal payload")
		return
	}
	switch cmd.Action {
	case "stop":
		a.ble.StopScan()
	case "start":
		dur := time.Duration(cmd.Duration) * time.Second
		ri := time.Duration(cmd.ReportIntervalMs) * time.Millisecond
		if err := a.ble.StartScan(ctx, env.ID, cmd.Filter, dur, ri); err != nil {
			a.publishError(env.ID, 10, fmt.Sprintf("start scan: %v", err))
		}
	default:
		log.WithField("action", cmd.Action).Warn("scan cmd: unknown action")
	}
}

func (a *Agent) handleConnect(ctx context.Context, env *protocol.Envelope) {
	var cmd protocol.ConnectCmd
	if err := json.Unmarshal(env.Payload, &cmd); err != nil {
		log.WithError(err).Error("connect cmd: unmarshal")
		return
	}
	a.ble.Connect(ctx, env.ID, cmd.Address, cmd.TimeoutSec)
}

func (a *Agent) handleDisconnect(env *protocol.Envelope) {
	var cmd protocol.DisconnectCmd
	if err := json.Unmarshal(env.Payload, &cmd); err != nil {
		log.WithError(err).Error("disconnect cmd: unmarshal")
		return
	}
	a.ble.Disconnect(env.ID, cmd.Address)
}

func (a *Agent) handleDiscover(env *protocol.Envelope) {
	var cmd protocol.DiscoverCmd
	if err := json.Unmarshal(env.Payload, &cmd); err != nil {
		log.WithError(err).Error("discover cmd: unmarshal")
		return
	}
	a.ble.Discover(env.ID, cmd.Address)
}

func (a *Agent) handleRead(env *protocol.Envelope) {
	var cmd protocol.ReadCmd
	if err := json.Unmarshal(env.Payload, &cmd); err != nil {
		log.WithError(err).Error("read cmd: unmarshal")
		return
	}
	a.ble.Read(env.ID, cmd.Address, cmd.ServiceUUID, cmd.CharUUID)
}

func (a *Agent) handleWrite(env *protocol.Envelope) {
	var cmd protocol.WriteCmd
	if err := json.Unmarshal(env.Payload, &cmd); err != nil {
		log.WithError(err).Error("write cmd: unmarshal")
		return
	}
	a.ble.Write(env.ID, cmd.Address, cmd.ServiceUUID, cmd.CharUUID, cmd.Value, cmd.WithResponse)
}

func (a *Agent) handleNotify(ctx context.Context, env *protocol.Envelope) {
	var cmd protocol.NotifyCmd
	if err := json.Unmarshal(env.Payload, &cmd); err != nil {
		log.WithError(err).Error("notify cmd: unmarshal")
		return
	}
	switch cmd.Action {
	case "subscribe":
		a.ble.Subscribe(ctx, env.ID, cmd.Address, cmd.ServiceUUID, cmd.CharUUID)
	case "unsubscribe":
		a.ble.Unsubscribe(cmd.Address, cmd.ServiceUUID, cmd.CharUUID)
	default:
		log.WithField("action", cmd.Action).Warn("notify cmd: unknown action")
	}
}

func (a *Agent) handlePing(env *protocol.Envelope) {
	var cmd protocol.PingCmd
	if err := json.Unmarshal(env.Payload, &cmd); err != nil {
		log.WithError(err).Error("ping cmd: unmarshal")
		return
	}
	a.publishEvent(protocol.MsgEvtPong, env.ID, protocol.PongEvt{Nonce: cmd.Nonce})
}

// ─── BLE event forwarding ─────────────────────────────────────────────────────

// handleBLEEvent is called by BLEManager and forwards events to the controller.
func (a *Agent) handleBLEEvent(ev BLEEvent) {
	a.publishEvent(protocol.MessageType(ev.Type), ev.CorrelID, ev.Payload)
}

// ─── Publish helpers ──────────────────────────────────────────────────────────

func (a *Agent) publishEvent(msgType protocol.MessageType, correlID string, payload interface{}) {
	env, err := a.buildEnvelope(msgType, correlID, payload)
	if err != nil {
		log.WithError(err).Error("publishEvent: build")
		return
	}
	if err := a.mqtt.Publish(env); err != nil {
		log.WithError(err).Error("publishEvent: mqtt")
	}
}

func (a *Agent) publishError(correlID string, code int, msg string) {
	a.publishEvent(protocol.MsgEvtError, correlID, protocol.ErrorEvt{Code: code, Message: msg})
}

func (a *Agent) publishStatus(online bool) error {
	env, err := a.buildStatusEnvelope(online)
	if err != nil {
		return err
	}
	return a.mqtt.PublishStatus(env)
}

func (a *Agent) buildStatusEnvelope(online bool) (*protocol.Envelope, error) {
	hostname, _ := os.Hostname()
	status := protocol.StatusEvt{
		Online:   online,
		Version:  agentVersion,
		Hostname: hostname,
		Adapter:  a.cfg.Adapter,
		Capabilities: []string{
			"scan", "connect", "disconnect", "discover",
			"read", "write", "notify",
		},
		UptimeSec: int64(time.Since(a.startTS).Seconds()),
	}
	if a.ble != nil {
		status.Connections = a.ble.ConnectedDevices()
	}
	return a.buildEnvelope(protocol.MsgEvtStatus, "", status)
}

func (a *Agent) buildEnvelope(msgType protocol.MessageType, correlID string, payload interface{}) (*protocol.Envelope, error) {
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal payload: %w", err)
	}
	return &protocol.Envelope{
		ID:        uuid.New().String(),
		Timestamp: time.Now().UTC(),
		AgentID:   a.id,
		Type:      msgType,
		CorrelID:  correlID,
		Payload:   payloadBytes,
	}, nil
}
