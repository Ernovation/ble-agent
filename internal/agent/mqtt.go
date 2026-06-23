package agent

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

// MQTTConfig holds all parameters required to connect to the broker.
type MQTTConfig struct {
	BrokerHost string `yaml:"broker_host"`
	BrokerPort int    `yaml:"broker_port"`
	// UseTLS enables TLS on the connection (default port 8883).
	UseTLS bool `yaml:"use_tls"`
	// CAFile is the path to the CA certificate used to verify the broker.
	CAFile string `yaml:"ca_file"`
	// CertFile and KeyFile are the agent's client certificate and key.
	CertFile string `yaml:"cert_file"`
	KeyFile  string `yaml:"key_file"`
	// Username / Password are optional credentials (in addition to TLS).
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	// KeepAlive is the MQTT keep-alive interval in seconds.
	KeepAlive int `yaml:"keep_alive"`
}

// mqttClient wraps a paho MQTT client with agent-specific helpers.
type mqttClient struct {
	client  mqtt.Client
	agentID string
	secret  []byte
}

// newMQTTClient creates and connects a new MQTT client for the agent.
// lwtPayload is the raw JSON that the broker will publish to the status topic
// if the agent connection drops unexpectedly.
func newMQTTClient(cfg MQTTConfig, agentID string, secret []byte, lwtPayload []byte, onCmd mqtt.MessageHandler) (*mqttClient, error) {
	scheme := "tcp"
	if cfg.UseTLS {
		scheme = "tls"
	}
	brokerURL := fmt.Sprintf("%s://%s:%d", scheme, cfg.BrokerHost, cfg.BrokerPort)

	opts := mqtt.NewClientOptions()
	opts.AddBroker(brokerURL)
	opts.SetClientID("ble-agent-" + agentID)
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
			return nil, fmt.Errorf("tls config: %w", err)
		}
		opts.SetTLSConfig(tlsCfg)
	}

	// Last Will and Testament: broker publishes this when the agent drops.
	opts.SetWill(protocol.TopicStatus(agentID), string(lwtPayload), 1, true)

	opts.SetConnectionLostHandler(func(_ mqtt.Client, err error) {
		log.WithError(err).Warn("mqtt: connection lost")
	})
	opts.SetReconnectingHandler(func(_ mqtt.Client, _ *mqtt.ClientOptions) {
		log.Info("mqtt: reconnecting…")
	})
	opts.SetOnConnectHandler(func(c mqtt.Client) {
		log.WithField("broker", brokerURL).Info("mqtt: connected")
		// Re-subscribe after reconnect (persistent session may not restore subs
		// if the broker was restarted).
		resubscribe(c, agentID, onCmd)
	})

	client := mqtt.NewClient(opts)
	token := client.Connect()
	if token.WaitTimeout(15*time.Second) && token.Error() != nil {
		return nil, fmt.Errorf("mqtt connect: %w", token.Error())
	}
	if !token.WaitTimeout(15 * time.Second) {
		return nil, fmt.Errorf("mqtt connect: timeout")
	}

	return &mqttClient{client: client, agentID: agentID, secret: secret}, nil
}

// resubscribe subscribes (or re-subscribes) to the command topics.
func resubscribe(c mqtt.Client, agentID string, handler mqtt.MessageHandler) {
	topics := map[string]byte{
		protocol.TopicCmd(agentID): 1,
		protocol.TopicBroadcast:    1,
	}
	token := c.SubscribeMultiple(topics, handler)
	if token.WaitTimeout(10*time.Second) && token.Error() != nil {
		log.WithError(token.Error()).Error("mqtt: subscribe failed")
	}
}

// Publish signs and sends an Envelope to the agent's event topic.
func (m *mqttClient) Publish(env *protocol.Envelope) error {
	if err := protocol.Sign(env, m.secret); err != nil {
		return fmt.Errorf("sign: %w", err)
	}
	data, err := marshalEnvelope(env)
	if err != nil {
		return err
	}
	token := m.client.Publish(protocol.TopicEvent(m.agentID), 1, false, data)
	token.Wait()
	return token.Error()
}

// PublishStatus publishes the agent status to the retained status topic.
func (m *mqttClient) PublishStatus(env *protocol.Envelope) error {
	if err := protocol.Sign(env, m.secret); err != nil {
		return fmt.Errorf("sign: %w", err)
	}
	data, err := marshalEnvelope(env)
	if err != nil {
		return err
	}
	token := m.client.Publish(protocol.TopicStatus(m.agentID), 1, true, data)
	token.Wait()
	return token.Error()
}

// Disconnect gracefully disconnects from the broker.
func (m *mqttClient) Disconnect() {
	m.client.Disconnect(500)
}

// buildTLSConfig constructs a *tls.Config from PEM file paths.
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
