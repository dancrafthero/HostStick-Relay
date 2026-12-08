// Command agent runs the HostStick tunnel agent on a host.
//
// It can be driven from a JSON config file (written by the panel) and/or flags:
//
//	agent -config /path/agent.json
//	agent -relay 1.2.3.4:64002 -claim ABCD-EFGH -tunnels minecraft=64005,panel=64001 -tls
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"hoststick/relay/internal/agent"
)

type fileConfig struct {
	RelayHost   string         `json:"relay_host"`
	RelayPort   int            `json:"relay_port"`
	TLS         bool           `json:"tls"`
	TLSCA       string         `json:"tls_ca"`
	Insecure    bool           `json:"insecure"`
	ClaimCode   string         `json:"claim_code"`
	KeyFile     string         `json:"key_file"`
	ControlAddr string         `json:"control_addr"`
	BoxID       string         `json:"box_id"`
	Tunnels     []agent.Tunnel `json:"tunnels"`
}

func parseTunnels(s string) ([]agent.Tunnel, error) {
	var out []agent.Tunnel
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			return nil, fmt.Errorf("tunnel must be name=port (got %q)", part)
		}
		port, err := strconv.Atoi(strings.TrimSpace(kv[1]))
		if err != nil {
			return nil, fmt.Errorf("bad port in %q", part)
		}
		out = append(out, agent.Tunnel{Name: strings.TrimSpace(kv[0]), LocalPort: port})
	}
	return out, nil
}

func main() {
	cfgPath := flag.String("config", "", "JSON config file")
	relay := flag.String("relay", "", "relay host:port")
	tlsOn := flag.Bool("tls", false, "use TLS for the tunnel")
	tlsCA := flag.String("tls-ca", "", "CA certificate PEM to pin")
	insecure := flag.Bool("insecure", false, "skip TLS verification (dev only)")
	key := flag.String("key", "", "identity key file")
	claim := flag.String("claim", "", "one-time claim code")
	control := flag.String("control", "", "loopback control API address")
	tunnels := flag.String("tunnels", "", "name=port[,name=port]")
	flag.Parse()

	fc := fileConfig{}
	if *cfgPath != "" {
		data, err := os.ReadFile(*cfgPath)
		if err != nil {
			log.Fatalf("agent: read config: %v", err)
		}
		if err := json.Unmarshal(data, &fc); err != nil {
			log.Fatalf("agent: parse config: %v", err)
		}
	}

	cfg := agent.Config{
		TLS:         fc.TLS,
		TLSCA:       fc.TLSCA,
		Insecure:    fc.Insecure,
		ClaimCode:   fc.ClaimCode,
		KeyFile:     fc.KeyFile,
		ControlAddr: fc.ControlAddr,
		BoxID:       fc.BoxID,
		Tunnels:     fc.Tunnels,
		ConfigPath:  *cfgPath,
	}
	if fc.RelayHost != "" {
		cfg.RelayAddr = fc.RelayHost + ":" + strconv.Itoa(fc.RelayPort)
	}

	// Explicit flags override the file.
	set := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if set["relay"] {
		cfg.RelayAddr = *relay
	}
	if set["tls"] {
		cfg.TLS = *tlsOn
	}
	if set["tls-ca"] {
		cfg.TLSCA = *tlsCA
	}
	if set["insecure"] {
		cfg.Insecure = *insecure
	}
	if set["key"] {
		cfg.KeyFile = *key
	}
	if set["claim"] {
		cfg.ClaimCode = *claim
	}
	if set["control"] {
		cfg.ControlAddr = *control
	}
	if set["tunnels"] {
		t, err := parseTunnels(*tunnels)
		if err != nil {
			log.Fatalf("agent: %v", err)
		}
		cfg.Tunnels = t
	}

	if cfg.RelayAddr == "" {
		log.Fatalf("agent: relay address is required (-relay or config relay_host/relay_port)")
	}
	if len(cfg.Tunnels) == 0 {
		log.Fatalf("agent: at least one tunnel is required (-tunnels or config)")
	}

	logger := log.New(os.Stderr, "agent ", log.LstdFlags)
	a, err := agent.New(cfg, logger)
	if err != nil {
		log.Fatalf("agent: %v", err)
	}
	logger.Printf("box id %s", a.BoxID())

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := a.Run(ctx); err != nil {
		log.Fatalf("agent: %v", err)
	}
}
