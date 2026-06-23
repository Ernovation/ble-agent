package controller

// Package controller implements the central MQTT controller that manages
// one or more BLE agents running on remote hosts.

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"github.com/Ernovation/ble-agent/internal/protocol"
	log "github.com/sirupsen/logrus"
)

// MQTTConfig mirrors the agent's MQTT configuration structure.
type MQTTConfig struct {
	BrokerHost string `yaml:"broker_host"`
	BrokerPort int    `yaml:"broker_port"`
	UseTLS     bool   `yaml:"use_tls"`
	CAFile     string `yaml:"ca_file"`
	CertFile   string `yaml:"cert_file"`
	KeyFile    string `yaml:"key_file"`
	Username   string `yaml:"username"`
	Password   string `yaml:"password"`
	KeepAlive  int    `yaml:"keep_alive"`
}

// mqttClient wraps a paho client with controller-specific helpers.
type mqttClient struct {
	client mqtt.Client
	secret []byte
}

// newMQTTClient creates and connects the controller's MQTT client, then
// subscribes to all agent event and status topics.
func newMQTTClient(
	cfg MQTTConfig,
	controllerID string,
	secret []byte,
	onEvent mqtt.MessageHandler,
	onStatus mqtt.MessageHandler,
) (*mqttClient, error) {
	scheme := "tcp"
	if cfg.UseTLS {
		scheme = "tls"
	}
	brokerURL := fmt.Sprintf("%s://%s:%d", scheme, cfg.BrokerHost, cfg.BrokerPort)

	opts := mqtt.NewClientOptions()
	opts.AddBroker(brokerURL)
	opts.SetClientID("ble-controller-" + controllerID)
	opts.SetCleanSession(false)
	opts.SetAutoReconnect(true)
	opts.SetMaxReconnectInterval(30 * time.Second)

	keepAlive := time.Duration(cfg.KeepAlive) * time.Second
	if keepAlive == 0 {
		keepAlive = 30 * time.Second
	}
	opts.SetKeepAlive(keepAlive)

	if cfg.Username != "" {
		opts.SetUsername(cfg.Username)
		opts.SetPassword(cfg.Password)
	}

	if cfg.UseTLS {
		tlsCfg, err := buildTLSConfig(cfg.CAFile, cfg.CertFile, cfg.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("tls: %w", err)
		}
		opts.SetTLSConfig(tlsCfg)
	}

	opts.SetConnectionLostHandler(func(_ mqtt.Client, err error) {
		log.WithError(err).Warn("mqtt: connection lost")
	})
	opts.SetOnConnectHandler(func(c mqtt.Client) {
		log.WithField("broker", brokerURL).Info("mqtt: connected")
		subscribeAll(c, onEvent, onStatus)
	})

	client := mqtt.NewClient(opts)
	token := client.Connect()
	if !token.WaitTimeout(15 * time.Second) {
		return nil, fmt.Errorf("mqtt connect: timeout")
	}
	if token.Error() != nil {
		return nil, fmt.Errorf("mqtt connect: %w", token.Error())
	}

	return &mqttClient{client: client, secret: secret}, nil
}

// subscribeAll subscribes to wildcard event and status topics.
func subscribeAll(c mqtt.Client, onEvent, onStatus mqtt.MessageHandler) {
	topics := map[string]byte{
		protocol.TopicAllEvents: 1,
		protocol.TopicAllStatus: 1,
	}
	token := c.SubscribeMultiple(topics, func(c mqtt.Client, m mqtt.Message) {
		// Route by topic suffix.
		topic := m.Topic()
		// ble/<id>/event or ble/<id>/status
		if len(topic) >= 7 {
			suffix := topic[len(topic)-6:]
			if suffix == "/event" {
				onEvent(c, m)
				return
			}
		}
		onStatus(c, m)
	})
	if token.WaitTimeout(10*time.Second) && token.Error() != nil {
		log.WithError(token.Error()).Error("mqtt: subscribe failed")
	}
}

// SendCommand signs and publishes a command Envelope to a specific agent.
func (m *mqttClient) SendCommand(agentID string, env *protocol.Envelope) error {
	if err := protocol.Sign(env, m.secret); err != nil {
		return fmt.Errorf("sign: %w", err)
	}
	data, err := marshalEnvelope(env)
	if err != nil {
		return err
	}
	token := m.client.Publish(protocol.TopicCmd(agentID), 1, false, data)
	token.Wait()
	return token.Error()
}

// Broadcast signs and publishes a command Envelope to all agents.
func (m *mqttClient) Broadcast(env *protocol.Envelope) error {
	if err := protocol.Sign(env, m.secret); err != nil {
		return fmt.Errorf("sign: %w", err)
	}
	data, err := marshalEnvelope(env)
	if err != nil {
		return err
	}
	token := m.client.Publish(protocol.TopicBroadcast, 1, false, data)
	token.Wait()
	return token.Error()
}

// Disconnect gracefully closes the connection.
func (m *mqttClient) Disconnect() {
	m.client.Disconnect(500)
}

func buildTLSConfig(caFile, certFile, keyFile string) (*tls.Config, error) {
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if caFile != "" {
		caPEM, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("read CA: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(caPEM) {
			return nil, fmt.Errorf("no valid CA certificates in %s", caFile)
		}
		tlsCfg.RootCAs = pool
	}
	if certFile != "" && keyFile != "" {
		cert, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			return nil, fmt.Errorf("load client cert: %w", err)
		}
		tlsCfg.Certificates = []tls.Certificate{cert}
	}
	return tlsCfg, nil
}
