package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"github.com/google/uuid"
	"github.com/Ernovation/ble-agent/internal/protocol"
	log "github.com/sirupsen/logrus"
)

// Config holds the full controller configuration.
type Config struct {
	ControllerID string     `yaml:"controller_id"`
	MQTT         MQTTConfig `yaml:"mqtt"`
	SharedSecret string     `yaml:"shared_secret"`
	LogLevel     string     `yaml:"log_level"`
}

// AgentInfo tracks the last known state of a remote agent.
type AgentInfo struct {
	ID          string
	Online      bool
	Hostname    string
	Adapter     string
	Version     string
	Connections []string
	LastSeen    time.Time
	Uptime      int64
}

// EventHandler is called for every verified event received from any agent.
// msgType matches one of the protocol.MsgEvt* constants.
type EventHandler func(agentID string, msgType protocol.MessageType, correlID string, payload json.RawMessage)

// Controller manages the MQTT connection and tracks all connected agents.
type Controller struct {
	cfg     Config
	secret  []byte
	mqtt    *mqttClient

	agentsMu sync.RWMutex
	agents   map[string]*AgentInfo // agentID -> info

	// eventHandlers are called for every inbound agent event.
	handlersMu   sync.RWMutex
	eventHandlers []EventHandler

	// pendingReplies allows SendCommand callers to await a specific correlID reply.
	replyMu      sync.Mutex
	pendingReplies map[string]chan *protocol.Envelope // correlID -> reply channel
}

// New creates a Controller but does not connect.
func New(cfg Config) *Controller {
	return &Controller{
		cfg:            cfg,
		secret:         []byte(cfg.SharedSecret),
		agents:         make(map[string]*AgentInfo),
		pendingReplies: make(map[string]chan *protocol.Envelope),
	}
}

// AddEventHandler registers a callback that is invoked for every inbound agent
// event.  Handlers are called synchronously in the receive goroutine; keep them
// fast or dispatch to another goroutine.
func (c *Controller) AddEventHandler(h EventHandler) {
	c.handlersMu.Lock()
	c.eventHandlers = append(c.eventHandlers, h)
	c.handlersMu.Unlock()
}

// Start connects to the broker and begins processing messages.
func (c *Controller) Start() error {
	mc, err := newMQTTClient(c.cfg.MQTT, c.cfg.ControllerID, c.secret, c.onEvent, c.onStatus)
	if err != nil {
		return err
	}
	c.mqtt = mc
	return nil
}

// Stop disconnects from the broker.
func (c *Controller) Stop() {
	if c.mqtt != nil {
		c.mqtt.Disconnect()
	}
}

// Agents returns a snapshot of all known agents.
func (c *Controller) Agents() []AgentInfo {
	c.agentsMu.RLock()
	defer c.agentsMu.RUnlock()
	out := make([]AgentInfo, 0, len(c.agents))
	for _, a := range c.agents {
		out = append(out, *a)
	}
	return out
}

// ─── Command helpers ──────────────────────────────────────────────────────────

// Scan sends a scan command to the named agent.
func (c *Controller) Scan(agentID string, cmd protocol.ScanCmd) (string, error) {
	return c.send(agentID, protocol.MsgCmdScan, cmd)
}

// Connect sends a connect command to the named agent.
func (c *Controller) Connect(agentID string, cmd protocol.ConnectCmd) (string, error) {
	return c.send(agentID, protocol.MsgCmdConnect, cmd)
}

// Disconnect sends a disconnect command to the named agent.
func (c *Controller) Disconnect(agentID string, cmd protocol.DisconnectCmd) (string, error) {
	return c.send(agentID, protocol.MsgCmdDisconnect, cmd)
}

// Discover sends a discover command to the named agent.
func (c *Controller) Discover(agentID string, cmd protocol.DiscoverCmd) (string, error) {
	return c.send(agentID, protocol.MsgCmdDiscover, cmd)
}

// Read sends a read command to the named agent.
func (c *Controller) Read(agentID string, cmd protocol.ReadCmd) (string, error) {
	return c.send(agentID, protocol.MsgCmdRead, cmd)
}

// Write sends a write command to the named agent.
func (c *Controller) Write(agentID string, cmd protocol.WriteCmd) (string, error) {
	return c.send(agentID, protocol.MsgCmdWrite, cmd)
}

// Notify subscribes or unsubscribes a characteristic on the named agent.
func (c *Controller) Notify(agentID string, cmd protocol.NotifyCmd) (string, error) {
	return c.send(agentID, protocol.MsgCmdNotify, cmd)
}

// Ping sends a ping to the named agent and returns the correlation ID.
func (c *Controller) Ping(agentID string) (string, error) {
	return c.send(agentID, protocol.MsgCmdPing, protocol.PingCmd{Nonce: uuid.New().String()})
}

// BroadcastScan sends a scan command to ALL agents.
func (c *Controller) BroadcastScan(cmd protocol.ScanCmd) (string, error) {
	return c.broadcast(protocol.MsgCmdScan, cmd)
}

// WaitReply blocks until a reply with the given correlID arrives or the
// context expires.  Call before sending the command to avoid a race.
func (c *Controller) WaitReply(ctx context.Context, correlID string) (*protocol.Envelope, error) {
	ch := make(chan *protocol.Envelope, 1)
	c.replyMu.Lock()
	c.pendingReplies[correlID] = ch
	c.replyMu.Unlock()
	defer func() {
		c.replyMu.Lock()
		delete(c.pendingReplies, correlID)
		c.replyMu.Unlock()
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case env := <-ch:
		return env, nil
	}
}

// ─── Internal ─────────────────────────────────────────────────────────────────

func (c *Controller) send(agentID string, msgType protocol.MessageType, payload interface{}) (string, error) {
	env, err := c.buildEnvelope(agentID, msgType, payload)
	if err != nil {
		return "", err
	}
	return env.ID, c.mqtt.SendCommand(agentID, env)
}

func (c *Controller) broadcast(msgType protocol.MessageType, payload interface{}) (string, error) {
	env, err := c.buildEnvelope("*", msgType, payload)
	if err != nil {
		return "", err
	}
	return env.ID, c.mqtt.Broadcast(env)
}

func (c *Controller) buildEnvelope(agentID string, msgType protocol.MessageType, payload interface{}) (*protocol.Envelope, error) {
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal payload: %w", err)
	}
	return &protocol.Envelope{
		ID:        uuid.New().String(),
		Timestamp: time.Now().UTC(),
		AgentID:   agentID,
		Type:      msgType,
		Payload:   payloadBytes,
	}, nil
}

// onEvent handles inbound agent events from the ble/+/event wildcard.
func (c *Controller) onEvent(_ mqtt.Client, msg mqtt.Message) {
	var env protocol.Envelope
	if err := json.Unmarshal(msg.Payload(), &env); err != nil {
		log.WithError(err).Error("event: unmarshal")
		return
	}
	if err := protocol.Verify(&env, c.secret); err != nil {
		log.WithFields(log.Fields{
			"topic": msg.Topic(),
			"err":   err,
		}).Warn("event: signature invalid")
		return
	}

	// Dispatch pending reply waiters.
	if env.CorrelID != "" {
		c.replyMu.Lock()
		ch, ok := c.pendingReplies[env.CorrelID]
		c.replyMu.Unlock()
		if ok {
			select {
			case ch <- &env:
			default:
			}
		}
	}

	// Notify all registered handlers.
	c.handlersMu.RLock()
	handlers := c.eventHandlers
	c.handlersMu.RUnlock()
	for _, h := range handlers {
		h(env.AgentID, env.Type, env.CorrelID, env.Payload)
	}
}

// onStatus handles inbound agent status / LWT messages from ble/+/status.
func (c *Controller) onStatus(_ mqtt.Client, msg mqtt.Message) {
	var env protocol.Envelope
	if err := json.Unmarshal(msg.Payload(), &env); err != nil {
		log.WithError(err).Error("status: unmarshal")
		return
	}
	if err := protocol.Verify(&env, c.secret); err != nil {
		log.WithField("topic", msg.Topic()).Warn("status: signature invalid")
		return
	}
	var status protocol.StatusEvt
	if err := json.Unmarshal(env.Payload, &status); err != nil {
		log.WithError(err).Error("status: unmarshal payload")
		return
	}

	// Extract agent ID from topic (ble/<id>/status).
	agentID := agentIDFromTopic(msg.Topic())
	if agentID == "" {
		agentID = env.AgentID
	}

	c.agentsMu.Lock()
	info, ok := c.agents[agentID]
	if !ok {
		info = &AgentInfo{ID: agentID}
		c.agents[agentID] = info
	}
	info.Online = status.Online
	info.Hostname = status.Hostname
	info.Adapter = status.Adapter
	info.Version = status.Version
	info.Connections = status.Connections
	info.Uptime = status.UptimeSec
	info.LastSeen = time.Now()
	c.agentsMu.Unlock()

	log.WithFields(log.Fields{
		"agent":    agentID,
		"online":   status.Online,
		"hostname": status.Hostname,
	}).Info("agent status updated")
}

// agentIDFromTopic extracts the agent ID from a topic like "ble/<id>/status".
func agentIDFromTopic(topic string) string {
	parts := strings.Split(topic, "/")
	if len(parts) == 3 && parts[0] == "ble" {
		return parts[1]
	}
	return ""
}
