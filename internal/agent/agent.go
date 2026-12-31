// Package agent implements the HostStick tunnel agent: it runs on the host
// (from the USB drive), connects *outbound* to the relay, authenticates with
// the box's Ed25519 identity, and forwards player connections from the relay's
// allocated public ports to the local game servers.
package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"hoststick/relay/internal/proto"
)

// Tunnel maps a name to a local TCP port and, optionally, the public port the
// relay should publish it on (0 = let the relay choose). HostStick uses
// port-preserving allocation (panel 64001, game servers 64005+).
type Tunnel struct {
	Name       string `json:"name"`
	LocalPort  int    `json:"local_port"`
	PublicPort int    `json:"public_port,omitempty"`
	Transport  string `json:"transport,omitempty"`
}

// Config configures the agent.
type Config struct {
	RelayAddr   string   // host:port of the relay control endpoint
	TLS         bool     // use TLS for the tunnel
	TLSCA       string   // path to a PEM CA to pin (optional)
	Insecure    bool     // skip verification (dev / self-signed only)
	BoxID       string   // optional override; otherwise persisted/derived
	KeyFile     string   // Ed25519 private-key file (created if missing)
	ClaimCode   string   // one-time code for first registration
	Tunnels     []Tunnel // tunnels to publish
	ControlAddr string   // loopback control API, e.g. 127.0.0.1:64000
	Version     string
	ConfigPath  string // JSON config file this agent watches for tunnel changes
}

// TunnelStatus is per-tunnel live info.
type TunnelStatus struct {
	Name        string `json:"name"`
	LocalPort   int    `json:"local_port"`
	PublicPort  int    `json:"public_port"`
	ActiveConns int64  `json:"active_conns"`
	BytesIn     int64  `json:"bytes_in"`
	BytesOut    int64  `json:"bytes_out"`
}

// Status is the agent's live state.
type Status struct {
	Connected  bool           `json:"connected"`
	BoxID      string         `json:"box_id"`
	Relay      string         `json:"relay"`
	PublicHost string         `json:"public_host"`
	Tunnels    []TunnelStatus `json:"tunnels"`
	LastError  string         `json:"last_error,omitempty"`
	StartedAt  time.Time      `json:"started_at"`
	Reconnects int            `json:"reconnects"`
}

// Agent is the tunnel agent.
type Agent struct {
	cfg   Config
	log   *log.Logger
	priv  ed25519.PrivateKey
	pub   ed25519.PublicKey
	boxID string

	cfgPath string
	cfgMod  time.Time
	cfgSize int64

	tunMu     sync.RWMutex
	tunnels   []Tunnel
	localPort map[string]int

	mu          sync.Mutex
	status      Status
	publicPorts map[string]int

	statsMu sync.Mutex
	stats   map[string]*tunnelStats

	connMu sync.Mutex
	conn   *proto.Conn
	gen    int

	streamMu sync.Mutex
	streams  map[uint32]*astream
	nextID   uint32
}

type tunnelStats struct {
	bytesIn  int64
	bytesOut int64
}

type astream struct {
	id    uint32
	name  string
	local net.Conn
}

// New loads/creates the identity and prepares the agent.
func New(cfg Config, logger *log.Logger) (*Agent, error) {
	if logger == nil {
		logger = log.Default()
	}
	if cfg.KeyFile == "" {
		cfg.KeyFile = "identity.key"
	}
	if cfg.ControlAddr == "" {
		cfg.ControlAddr = "127.0.0.1:64000"
	}
	a := &Agent{
		cfg:         cfg,
		log:         logger,
		localPort:   map[string]int{},
		stats:       map[string]*tunnelStats{},
		streams:     map[uint32]*astream{},
		publicPorts: map[string]int{},
	}
	for _, t := range cfg.Tunnels {
		a.localPort[t.Name] = t.LocalPort
		a.stats[t.Name] = &tunnelStats{}
	}
	a.tunnels = append([]Tunnel(nil), cfg.Tunnels...)
	if err := a.loadIdentity(); err != nil {
		return nil, err
	}
	a.cfgPath = cfg.ConfigPath
	a.status = Status{
		BoxID:     a.boxID,
		Relay:     cfg.RelayAddr,
		StartedAt: time.Now(),
		Tunnels:   a.tunnelStatus(),
	}
	return a, nil
}

// BoxID returns this box's identifier.
func (a *Agent) BoxID() string { return a.boxID }

func (a *Agent) loadIdentity() error {
	if data, err := os.ReadFile(a.cfg.KeyFile); err == nil {
		raw, derr := base64.StdEncoding.DecodeString(string(data))
		if derr == nil && (len(raw) == ed25519.PrivateKeySize || len(raw) == ed25519.SeedSize) {
			if len(raw) == ed25519.SeedSize {
				a.priv = ed25519.NewKeyFromSeed(raw)
			} else {
				a.priv = ed25519.PrivateKey(raw)
			}
			a.pub = a.priv.Public().(ed25519.PublicKey)
			a.boxID = deriveBoxID(a.pub)
			return nil
		}
	}
	// Generate a new identity.
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	a.priv, a.pub = priv, pub
	a.boxID = deriveBoxID(pub)
	if err := os.MkdirAll(filepath.Dir(a.cfg.KeyFile), 0o700); err != nil && filepath.Dir(a.cfg.KeyFile) != "." {
		return err
	}
	enc := base64.StdEncoding.EncodeToString(priv.Seed())
	if err := os.WriteFile(a.cfg.KeyFile, []byte(enc+"\n"), 0o600); err != nil {
		return err
	}
	a.log.Printf("generated new box identity %s", a.boxID)
	return nil
}

func deriveBoxID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	enc := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:6])
	return "SB-" + enc
}

// Run connects, serves, and reconnects until ctx is cancelled.
func (a *Agent) Run(ctx context.Context) error {
	go a.serveControl(ctx)
	go a.watchConfig(ctx)

	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return nil
		}
		err := a.session(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			a.setError(err.Error())
			a.log.Printf("relay session ended: %v (retry in %s)", err, backoff)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
		a.mu.Lock()
		a.status.Reconnects++
		a.mu.Unlock()
	}
}

func (a *Agent) dialRelay() (net.Conn, error) {
	if !a.cfg.TLS {
		return net.DialTimeout("tcp", a.cfg.RelayAddr, 15*time.Second)
	}
	host, _, _ := net.SplitHostPort(a.cfg.RelayAddr)
	cfg := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	if a.cfg.Insecure {
		cfg.InsecureSkipVerify = true
	} else if a.cfg.TLSCA != "" {
		pem, err := os.ReadFile(a.cfg.TLSCA)
		if err != nil {
			return nil, err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("no certificates found in %s", a.cfg.TLSCA)
		}
		cfg.RootCAs = pool
	}
	d := &net.Dialer{Timeout: 15 * time.Second}
	return tls.DialWithDialer(d, "tcp", a.cfg.RelayAddr, cfg)
}

func (a *Agent) session(ctx context.Context) error {
	nc, err := a.dialRelay()
	if err != nil {
		return err
	}
	conn := proto.NewConn(nc)
	nc.SetDeadline(time.Now().Add(20 * time.Second))

	tuns := a.tunnelList()
	reqs := make([]proto.TunnelRequest, 0, len(tuns))
	for _, t := range tuns {
		reqs = append(reqs, proto.TunnelRequest{Name: t.Name, Port: t.PublicPort, Transport: t.Transport})
	}
	hello := proto.Hello{
		Protocol:  proto.ProtocolVersion,
		BoxID:     a.boxID,
		Pubkey:    base64.StdEncoding.EncodeToString(a.pub),
		ClaimCode: a.cfg.ClaimCode,
		Tunnels:   reqs,
		Version:   a.cfg.Version,
	}
	if err := conn.SendJSON(proto.THello, hello); err != nil {
		conn.Close()
		return err
	}
	f, err := conn.ReadFrame()
	if err != nil || f.Type != proto.TChallenge {
		conn.Close()
		return fmt.Errorf("expected challenge")
	}
	var ch proto.Challenge
	if json.Unmarshal(f.Payload, &ch) != nil {
		conn.Close()
		return fmt.Errorf("bad challenge")
	}
	sig := ed25519.Sign(a.priv, proto.AuthMessage(a.boxID, ch.Nonce))
	if err := conn.SendJSON(proto.TAuth, proto.Auth{Signature: base64.StdEncoding.EncodeToString(sig)}); err != nil {
		conn.Close()
		return err
	}
	f, err = conn.ReadFrame()
	if err != nil {
		conn.Close()
		return err
	}
	if f.Type == proto.TError {
		var em proto.ErrorMsg
		_ = json.Unmarshal(f.Payload, &em)
		conn.Close()
		return fmt.Errorf("relay: %s", em.Error)
	}
	if f.Type != proto.TReady {
		conn.Close()
		return fmt.Errorf("unexpected handshake reply")
	}
	var ready proto.Ready
	if json.Unmarshal(f.Payload, &ready) != nil {
		conn.Close()
		return fmt.Errorf("bad ready message")
	}
	nc.SetDeadline(time.Time{})

	a.connMu.Lock()
	a.conn = conn
	a.gen++
	myGen := a.gen
	a.connMu.Unlock()

	a.mu.Lock()
	a.status.Connected = true
	a.status.PublicHost = ready.PublicHost
	a.status.LastError = ""
	a.publicPorts = map[string]int{}
	for _, t := range ready.Tunnels {
		a.publicPorts[t.Name] = t.PublicPort
	}
	a.mu.Unlock()
	a.log.Printf("connected to relay %s as %s (%d tunnel(s))", a.cfg.RelayAddr, a.boxID, len(ready.Tunnels))

	defer func() {
		conn.Close()
		a.closeAllStreams()
		a.connMu.Lock()
		if a.gen == myGen {
			a.conn = nil
		}
		a.connMu.Unlock()
		a.mu.Lock()
		a.status.Connected = false
		a.mu.Unlock()
	}()

	return a.dispatch(conn)
}

func (a *Agent) dispatch(conn *proto.Conn) error {
	for {
		f, err := conn.ReadFrame()
		if err != nil {
			return err
		}
		switch f.Type {
		case proto.TOpen:
			go a.openStream(conn, f.StreamID, string(f.Payload))
		case proto.TReady:
			// Reply to a live tunnel-set update: refresh the published ports.
			var ready proto.Ready
			if json.Unmarshal(f.Payload, &ready) == nil {
				a.mu.Lock()
				a.publicPorts = map[string]int{}
				for _, t := range ready.Tunnels {
					a.publicPorts[t.Name] = t.PublicPort
				}
				a.mu.Unlock()
			}
		case proto.TData:
			a.streamMu.Lock()
			st := a.streams[f.StreamID]
			a.streamMu.Unlock()
			if st != nil {
				if _, werr := st.local.Write(f.Payload); werr != nil {
					_ = conn.Send(proto.TRst, f.StreamID, nil)
					a.removeStream(f.StreamID)
				}
			}
		case proto.TClose:
			a.removeStream(f.StreamID)
		case proto.TRst:
			a.removeStream(f.StreamID)
		case proto.TPing:
			_ = conn.Send(proto.TPong, 0, nil)
		case proto.TError:
			var em proto.ErrorMsg
			_ = json.Unmarshal(f.Payload, &em)
			return fmt.Errorf("relay error: %s", em.Error)
		}
	}
}

func (a *Agent) openStream(conn *proto.Conn, id uint32, payload string) {
	var req proto.OpenReq
	_ = json.Unmarshal([]byte(payload), &req)
	name := req.Name
	if name == "" {
		name = payload // a plain tunnel name (older relay)
	}
	a.tunMu.RLock()
	localPort, ok := a.localPort[name]
	a.tunMu.RUnlock()
	if !ok {
		_ = conn.Send(proto.TOpenErr, id, []byte("unknown tunnel "+name))
		return
	}
	var local net.Conn
	var err error
	if req.UDP {
		// UDP: a connected socket to the local port. One datagram per frame.
		local, err = net.Dial("udp", "127.0.0.1:"+strconv.Itoa(localPort))
	} else {
		local, err = net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(localPort), 10*time.Second)
	}
	if err != nil {
		_ = conn.Send(proto.TOpenErr, id, []byte(err.Error()))
		return
	}
	a.streamMu.Lock()
	a.streams[id] = &astream{id: id, name: name, local: local}
	a.streamMu.Unlock()

	st := a.statsFor(name)

	if err := conn.Send(proto.TOpenOK, id, nil); err != nil {
		a.removeStream(id)
		return
	}

	go func() {
		buf := make([]byte, proto.MaxPayload)
		for {
			n, rerr := local.Read(buf)
			if n > 0 {
				atomic.AddInt64(&st.bytesIn, int64(n))
				if conn.Send(proto.TData, id, buf[:n]) != nil {
					break
				}
			}
			if rerr != nil {
				break
			}
		}
		_ = conn.Send(proto.TClose, id, nil)
		a.removeStream(id)
	}()
}

func (a *Agent) removeStream(id uint32) {
	a.streamMu.Lock()
	st := a.streams[id]
	delete(a.streams, id)
	a.streamMu.Unlock()
	if st != nil {
		_ = st.local.Close()
	}
}

func (a *Agent) closeAllStreams() {
	a.streamMu.Lock()
	all := a.streams
	a.streams = map[uint32]*astream{}
	a.streamMu.Unlock()
	for _, st := range all {
		_ = st.local.Close()
	}
}

func (a *Agent) statsFor(name string) *tunnelStats {
	a.statsMu.Lock()
	defer a.statsMu.Unlock()
	st := a.stats[name]
	if st == nil {
		st = &tunnelStats{}
		a.stats[name] = st
	}
	return st
}

func (a *Agent) tunnelStatus() []TunnelStatus {
	a.mu.Lock()
	ports := make(map[string]int, len(a.publicPorts))
	for k, v := range a.publicPorts {
		ports[k] = v
	}
	a.mu.Unlock()

	// Live connection count per tunnel, computed from the stream table so it
	// can never "climb" forever (it reflects what is open right now).
	counts := map[string]int64{}
	a.streamMu.Lock()
	for _, s := range a.streams {
		counts[s.name]++
	}
	a.streamMu.Unlock()

	tuns := a.tunnelList()
	out := make([]TunnelStatus, 0, len(tuns))
	for _, t := range tuns {
		st := a.statsFor(t.Name)
		out = append(out, TunnelStatus{
			Name:        t.Name,
			LocalPort:   t.LocalPort,
			PublicPort:  ports[t.Name],
			ActiveConns: counts[t.Name],
			BytesIn:     atomic.LoadInt64(&st.bytesIn),
			BytesOut:    atomic.LoadInt64(&st.bytesOut),
		})
	}
	return out
}

// tunnelList returns a copy of the current tunnel set.
func (a *Agent) tunnelList() []Tunnel {
	a.tunMu.RLock()
	defer a.tunMu.RUnlock()
	out := make([]Tunnel, len(a.tunnels))
	copy(out, a.tunnels)
	return out
}

// setTunnels replaces the live tunnel set (rebuilding the local-port map) so
// new tunnels can be opened and removed ones refused.
func (a *Agent) setTunnels(tunnels []Tunnel) {
	a.tunMu.Lock()
	a.tunnels = append([]Tunnel(nil), tunnels...)
	lp := make(map[string]int, len(tunnels))
	for _, t := range tunnels {
		lp[t.Name] = t.LocalPort
	}
	a.localPort = lp
	a.tunMu.Unlock()

	a.statsMu.Lock()
	for _, t := range tunnels {
		if _, ok := a.stats[t.Name]; !ok {
			a.stats[t.Name] = &tunnelStats{}
		}
	}
	a.statsMu.Unlock()
}

// watchConfig polls the agent's config file; when it changes, the tunnel set is
// re-read and pushed to the relay over the live connection, so a server added
// or removed on the host is published/withdrawn without a reconnect.
func (a *Agent) watchConfig(ctx context.Context) {
	if a.cfgPath == "" {
		return
	}
	if info, err := os.Stat(a.cfgPath); err == nil {
		a.cfgMod = info.ModTime()
		a.cfgSize = info.Size()
	}
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			info, err := os.Stat(a.cfgPath)
			if err != nil {
				continue
			}
			if info.ModTime().Equal(a.cfgMod) && info.Size() == a.cfgSize {
				continue
			}
			a.cfgMod = info.ModTime()
			a.cfgSize = info.Size()
			a.reload()
		}
	}
}

// reload re-reads the tunnel list from the config file and pushes it live.
func (a *Agent) reload() {
	if a.cfgPath == "" {
		return
	}
	data, err := os.ReadFile(a.cfgPath)
	if err != nil {
		return
	}
	var fc struct {
		Tunnels []Tunnel `json:"tunnels"`
	}
	if json.Unmarshal(data, &fc) != nil {
		return
	}
	a.setTunnels(fc.Tunnels)
	a.pushTunnels()
	a.log.Printf("tunnel set reloaded (%d tunnel(s))", len(fc.Tunnels))
}

// pushTunnels sends the current tunnel set to the relay if connected.
func (a *Agent) pushTunnels() {
	a.connMu.Lock()
	conn := a.conn
	a.connMu.Unlock()
	if conn == nil {
		return
	}
	tuns := a.tunnelList()
	reqs := make([]proto.TunnelRequest, 0, len(tuns))
	for _, t := range tuns {
		reqs = append(reqs, proto.TunnelRequest{Name: t.Name, Port: t.PublicPort, Transport: t.Transport})
	}
	if err := conn.SendJSON(proto.TTunnels, proto.TunnelsMsg{Tunnels: reqs}); err != nil {
		a.log.Printf("push tunnels: %v", err)
	}
}

func (a *Agent) setError(msg string) {
	a.mu.Lock()
	a.status.LastError = msg
	a.mu.Unlock()
}

// Status returns a snapshot.
func (a *Agent) Status() Status {
	a.mu.Lock()
	s := a.status
	a.mu.Unlock()
	s.Tunnels = a.tunnelStatus()
	return s
}

func (a *Agent) serveControl(ctx context.Context) {
	mux := http.NewServeMux()
	mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(a.Status())
	})
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/reload", func(w http.ResponseWriter, r *http.Request) {
		go a.reload()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	srv := &http.Server{Addr: a.cfg.ControlAddr, Handler: mux}
	go func() { <-ctx.Done(); _ = srv.Close() }()
	_ = srv.ListenAndServe()
}
