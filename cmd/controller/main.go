package main

// Command ble-controller is the central controller daemon.
//
// It connects to the MQTT broker, subscribes to all agent event and status
// topics, and provides an interactive command-line interface for issuing
// BLE commands to specific agents.
//
// Usage:
//
//	ble-controller [flags]
//	ble-controller [flags] monitor
//
// Interactive commands (when no subcommand is given):
//
//	agents
//	  List all known agents and their current status.
//
//	scan <agent> start [--duration=60] [--rssi=-80] [--name=prefix]
//	scan <agent> stop
//	  Start or stop a BLE scan on the named agent.
//
//	scan * start [--duration=60]
//	  Broadcast a scan-start to ALL agents.
//
//	connect    <agent> <address>
//	disconnect <agent> <address>
//	discover   <agent> <address>
//	  Manage connections to BLE peripherals.
//
//	read  <agent> <address> <service-uuid> <char-uuid>
//	write <agent> <address> <service-uuid> <char-uuid> <hex-value>
//	  Read or write a GATT characteristic value.
//
//	notify <agent> <address> <service-uuid> <char-uuid> subscribe
//	notify <agent> <address> <service-uuid> <char-uuid> unsubscribe
//	  Subscribe to or unsubscribe from characteristic notifications.
//
//	ping <agent>
//	  Check round-trip connectivity to an agent.
//
//	help   — show this help
//	quit   — exit

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Ernovation/ble-agent/internal/controller"
	"github.com/Ernovation/ble-agent/internal/protocol"
	log "github.com/sirupsen/logrus"
	"gopkg.in/yaml.v3"
)

func main() {
	cfgPath := flag.String("config", "configs/controller.yaml", "path to controller configuration file")
	monitorOnly := flag.Bool("monitor", false, "just print events; do not start interactive CLI")
	flag.Parse()

	cfg, err := loadConfig(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error loading config: %v\n", err)
		os.Exit(1)
	}

	setupLogging(cfg.LogLevel)

	ctrl := controller.New(*cfg)
	ctrl.AddEventHandler(printEvent)

	if err := ctrl.Start(); err != nil {
		log.WithError(err).Fatal("controller start")
	}
	defer ctrl.Stop()

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	log.WithFields(log.Fields{
		"broker": fmt.Sprintf("%s:%d", cfg.MQTT.BrokerHost, cfg.MQTT.BrokerPort),
	}).Info("controller started — listening for agent events")

	if *monitorOnly {
		<-ctx.Done()
		return
	}

	runCLI(ctx, ctrl)
}

// ─── Interactive CLI ──────────────────────────────────────────────────────────

func runCLI(ctx context.Context, ctrl *controller.Controller) {
	fmt.Println(`BLE Controller — type "help" for commands.`)
	scanner := bufio.NewScanner(os.Stdin)

	for {
		fmt.Print("> ")
		if !scanner.Scan() {
			break
		}
		select {
		case <-ctx.Done():
			return
		default:
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		parts := strings.Fields(line)
		if err := dispatch(ctx, ctrl, parts); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
		}
	}
}

func dispatch(ctx context.Context, ctrl *controller.Controller, parts []string) error {
	if len(parts) == 0 {
		return nil
	}
	switch parts[0] {
	case "agents":
		listAgents(ctrl)

	case "scan":
		return cmdScan(ctx, ctrl, parts[1:])

	case "connect":
		return cmdSimple(ctx, ctrl, parts, 3, func(agent, args []string) (string, error) {
			return ctrl.Connect(agent[0], protocol.ConnectCmd{Address: args[0]})
		})

	case "disconnect":
		return cmdSimple(ctx, ctrl, parts, 3, func(agent, args []string) (string, error) {
			return ctrl.Disconnect(agent[0], protocol.DisconnectCmd{Address: args[0]})
		})

	case "discover":
		return cmdSimple(ctx, ctrl, parts, 3, func(agent, args []string) (string, error) {
			return ctrl.Discover(agent[0], protocol.DiscoverCmd{Address: args[0]})
		})

	case "read":
		// read <agent> <address> <svc-uuid> <char-uuid>
		if len(parts) < 5 {
			return fmt.Errorf("usage: read <agent> <address> <service-uuid> <char-uuid>")
		}
		correlID, err := ctrl.Read(parts[1], protocol.ReadCmd{
			Address:     parts[2],
			ServiceUUID: parts[3],
			CharUUID:    parts[4],
		})
		if err != nil {
			return err
		}
		return awaitAndPrint(ctx, ctrl, correlID)

	case "write":
		// write <agent> <address> <svc-uuid> <char-uuid> <hex>
		if len(parts) < 6 {
			return fmt.Errorf("usage: write <agent> <address> <service-uuid> <char-uuid> <hex-value>")
		}
		value, err := hexDecode(parts[5])
		if err != nil {
			return fmt.Errorf("hex value: %w", err)
		}
		correlID, err := ctrl.Write(parts[1], protocol.WriteCmd{
			Address:     parts[2],
			ServiceUUID: parts[3],
			CharUUID:    parts[4],
			Value:       value,
		})
		if err != nil {
			return err
		}
		return awaitAndPrint(ctx, ctrl, correlID)

	case "notify":
		// notify <agent> <address> <svc-uuid> <char-uuid> subscribe|unsubscribe
		if len(parts) < 6 {
			return fmt.Errorf("usage: notify <agent> <address> <service-uuid> <char-uuid> subscribe|unsubscribe")
		}
		_, err := ctrl.Notify(parts[1], protocol.NotifyCmd{
			Address:     parts[2],
			ServiceUUID: parts[3],
			CharUUID:    parts[4],
			Action:      parts[5],
		})
		return err

	case "ping":
		if len(parts) < 2 {
			return fmt.Errorf("usage: ping <agent>")
		}
		correlID, err := ctrl.Ping(parts[1])
		if err != nil {
			return err
		}
		return awaitAndPrint(ctx, ctrl, correlID)

	case "help", "?":
		printHelp()

	case "quit", "exit", "q":
		fmt.Println("Bye.")
		os.Exit(0)

	default:
		fmt.Printf("Unknown command %q — type \"help\"\n", parts[0])
	}
	return nil
}

func cmdScan(ctx context.Context, ctrl *controller.Controller, args []string) error {
	// scan <agent|*> start|stop [flags]
	if len(args) < 2 {
		return fmt.Errorf("usage: scan <agent|*> start|stop [--duration=N] [--rssi=N] [--name=prefix]")
	}
	agentID := args[0]
	action := args[1]

	var (
		duration int
		minRSSI  int16
		name     string
	)
	for _, a := range args[2:] {
		switch {
		case strings.HasPrefix(a, "--duration="):
			v, _ := strconv.Atoi(strings.TrimPrefix(a, "--duration="))
			duration = v
		case strings.HasPrefix(a, "--rssi="):
			v, _ := strconv.Atoi(strings.TrimPrefix(a, "--rssi="))
			minRSSI = int16(v)
		case strings.HasPrefix(a, "--name="):
			name = strings.TrimPrefix(a, "--name=")
		}
	}

	cmd := protocol.ScanCmd{Action: action, Duration: duration}
	if minRSSI != 0 || name != "" {
		cmd.Filter = &protocol.ScanFilter{MinRSSI: minRSSI, NamePrefix: name}
	}

	var (
		correlID string
		err      error
	)
	if agentID == "*" {
		correlID, err = ctrl.BroadcastScan(cmd)
	} else {
		correlID, err = ctrl.Scan(agentID, cmd)
	}
	if err != nil {
		return err
	}
	fmt.Printf("scan command sent (id=%s)\n", correlID)
	return nil
}

// cmdSimple is a helper for single-argument commands (connect, disconnect, discover).
func cmdSimple(
	ctx context.Context,
	ctrl *controller.Controller,
	parts []string,
	minParts int,
	fn func(agent, args []string) (string, error),
) error {
	if len(parts) < minParts {
		return fmt.Errorf("too few arguments")
	}
	correlID, err := fn(parts[1:2], parts[2:])
	if err != nil {
		return err
	}
	return awaitAndPrint(ctx, ctrl, correlID)
}

// awaitAndPrint waits up to 10 s for a reply and pretty-prints it.
func awaitAndPrint(ctx context.Context, ctrl *controller.Controller, correlID string) error {
	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	env, err := ctrl.WaitReply(waitCtx, correlID)
	if err != nil {
		return fmt.Errorf("no reply (correlID=%s): %w", correlID, err)
	}
	printEnvelope(env)
	return nil
}

// ─── Event printer ────────────────────────────────────────────────────────────

func printEvent(agentID string, msgType protocol.MessageType, correlID string, payload json.RawMessage) {
	ts := time.Now().Format("15:04:05.000")
	pretty, _ := json.MarshalIndent(json.RawMessage(payload), "  ", "  ")
	fmt.Printf("[%s] agent=%-20s type=%-28s correl=%s\n  %s\n",
		ts, agentID, msgType, correlID, pretty)
}

func printEnvelope(env *protocol.Envelope) {
	pretty, _ := json.MarshalIndent(json.RawMessage(env.Payload), "  ", "  ")
	fmt.Printf("reply from %s (type=%s):\n  %s\n", env.AgentID, env.Type, pretty)
}

// ─── Utility ──────────────────────────────────────────────────────────────────

func listAgents(ctrl *controller.Controller) {
	agents := ctrl.Agents()
	if len(agents) == 0 {
		fmt.Println("no agents known yet")
		return
	}
	fmt.Printf("%-20s %-8s %-20s %-8s %s\n", "AGENT ID", "ONLINE", "HOSTNAME", "ADAPTER", "LAST SEEN")
	for _, a := range agents {
		online := "offline"
		if a.Online {
			online = "online"
		}
		fmt.Printf("%-20s %-8s %-20s %-8s %s\n",
			a.ID, online, a.Hostname, a.Adapter, a.LastSeen.Format("15:04:05"))
	}
}

func hexDecode(s string) ([]byte, error) {
	s = strings.TrimPrefix(s, "0x")
	s = strings.ReplaceAll(s, ":", "")
	if len(s)%2 != 0 {
		s = "0" + s
	}
	var out []byte
	for i := 0; i < len(s); i += 2 {
		b, err := strconv.ParseUint(s[i:i+2], 16, 8)
		if err != nil {
			return nil, err
		}
		out = append(out, byte(b))
	}
	return out, nil
}

func printHelp() {
	fmt.Print(`
Commands:
  agents                                   List known agents and status.
  scan <agent|*> start [--duration=N]      Start BLE scan (* = all agents).
                        [--rssi=N]         Minimum RSSI filter.
                        [--name=prefix]    Device name prefix filter.
  scan <agent> stop                        Stop an active scan.
  connect    <agent> <address>             Connect to a peripheral.
  disconnect <agent> <address>             Disconnect from a peripheral.
  discover   <agent> <address>             Discover GATT services.
  read       <agent> <address> <svc> <chr> Read a characteristic value.
  write      <agent> <address> <svc> <chr> <hex>
                                           Write a characteristic value.
  notify <agent> <address> <svc> <chr> subscribe|unsubscribe
                                           Manage characteristic notifications.
  ping  <agent>                            Ping an agent.
  help                                     Show this help.
  quit                                     Exit.
`)
}

// ─── Config loading ───────────────────────────────────────────────────────────

func loadConfig(path string) (*controller.Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()
	var cfg controller.Config
	if err := yaml.NewDecoder(f).Decode(&cfg); err != nil {
		return nil, fmt.Errorf("decode %s: %w", path, err)
	}
	return &cfg, nil
}

func setupLogging(level string) {
	log.SetFormatter(&log.TextFormatter{FullTimestamp: true})
	lvl, err := log.ParseLevel(level)
	if err != nil {
		lvl = log.InfoLevel
	}
	log.SetLevel(lvl)
}
