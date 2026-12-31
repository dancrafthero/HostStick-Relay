// Command relay runs the HostStick relay server.
//
// Usage:
//
//	relay -control 0.0.0.0:64002 -public-host relay.example.com \
//	      -ports 64005-64200 -state /var/lib/hoststick-relay/state.json \
//	      -tls-cert /etc/hoststick-relay/tls/cert.pem -tls-key /etc/hoststick-relay/tls/key.pem \
//	      -claim ABCD-EFGH -claim IJKL-MNOP
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"hoststick/relay/internal/relayserver"
)

type multiFlag []string

// Version is the relay build version. Set at build time with
// -ldflags "-X main.Version=1.0.0".
var Version = "dev"

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

func parseRange(s string) ([2]int, error) {
	parts := strings.SplitN(s, "-", 2)
	if len(parts) != 2 {
		return [2]int{}, fmt.Errorf("range must be lo-hi")
	}
	lo, e1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	hi, e2 := strconv.Atoi(strings.TrimSpace(parts[1]))
	if e1 != nil || e2 != nil || lo <= 0 || hi < lo || hi > 65535 {
		return [2]int{}, fmt.Errorf("bad range %q", s)
	}
	return [2]int{lo, hi}, nil
}

func main() {
	var claims multiFlag
	control := flag.String("control", "0.0.0.0:64002", "control listen address host:port")
	publicHost := flag.String("public-host", "", "advertised host/IP players connect to")
	ports := flag.String("ports", "64005-64200", "fallback public port range lo-hi")
	state := flag.String("state", "state.json", "state file path")
	tlsCert := flag.String("tls-cert", "", "TLS certificate PEM (enables TLS)")
	tlsKey := flag.String("tls-key", "", "TLS private key PEM")
	logReq := flag.Bool("log-requests", false, "log each player connection")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Var(&claims, "claim", "one-time claim code (repeatable)")
	flag.Parse()

	if *showVersion {
		fmt.Println(Version)
		return
	}

	rng, err := parseRange(*ports)
	if err != nil {
		log.Fatalf("relay: %v", err)
	}
	if *publicHost == "" {
		fmt.Fprintln(os.Stderr, "warning: -public-host is empty; players will be told an empty address")
	}

	logger := log.New(os.Stderr, "relay ", log.LstdFlags)
	logger.Printf("HostStick relay %s starting", Version)
	srv, err := relayserver.New(relayserver.Config{
		ControlAddr: *control,
		PublicHost:  *publicHost,
		PortRange:   rng,
		StateFile:   *state,
		TLSCert:     *tlsCert,
		TLSKey:      *tlsKey,
		ClaimCodes:  claims,
		LogRequests: *logReq,
	}, logger)
	if err != nil {
		log.Fatalf("relay: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if len(claims) == 0 {
		logger.Printf("no -claim codes configured; new boxes cannot register until you add one")
	}
	if err := srv.Run(ctx); err != nil {
		log.Fatalf("relay: %v", err)
	}
	logger.Printf("relay stopped")
}
