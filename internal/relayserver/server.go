// Package relayserver implements the HostStick relay: it accepts outbound
// tunnel-agent connections, authenticates each box with an Ed25519
// challenge/response, allocates a public TCP port per declared tunnel, and
// byte-forwards player connections to the owning agent. It never parses game
// traffic.
package relayserver

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"hoststick/relay/internal/proto"
)

// Config configures the relay.
type Config struct {
	ControlAddr string   // e.g. "0.0.0.0:64002"
	PublicHost  string   // advertised address players use (IP or DDNS name)
	PortRange   [2]int   // inclusive fallback port range, e.g. {64005, 64200}
	StateFile   string   // persisted registrations + allocations
	TLSCert     string   // if both set, the control listener uses TLS
	TLSKey      string
	ClaimCodes  []string // one-time codes for first registration
	LogRequests bool
}

// BoxRecord is a registered box.
type BoxRecord struct {
	Pubkey string `json:"pubkey"`
	Name   string `json:"name,omitempty"`
}

// State is persisted to StateFile.
type State struct {
	Boxes  map[string]BoxRecord `json:"boxes"`
	Ports  map[string]int       `json:"ports"`  // "box_id/tunnel" -> public port
	Claims map[string]string    `json:"claims"` // claim code -> "" (unused) or box_id (used)
}

// Server is the relay.
type Server struct {
	cfg Config
	log *log.Logger

	mu        sync.Mutex
	state     State
	listeners map[int]*publicListener
	usedPorts map[int]bool
}

// New creates a relay, loading persisted state.
func New(cfg Config, logger *log.Logger) (*Server, error) {
	if logger == nil {
		logger = log.Default()
	}
	if cfg.PortRange[0] == 0 {
		cfg.PortRange = [2]int{64005, 64200}
	}
	if cfg.StateFile == "" {
		cfg.StateFile = "state.json"
	}

	s := &Server{
		cfg:       cfg,
		log:       logger,
		listeners: map[int]*publicListener{},
		usedPorts: map[int]bool{},
		state: State{
			Boxes:  map[string]BoxRecord{},
			Ports:  map[string]int{},
			Claims: map[string]string{},
		},
	}

	if data, err := os.ReadFile(cfg.StateFile); err == nil {
		_ = json.Unmarshal(data, &s.state)
	}
	if s.state.Boxes == nil {
		s.state.Boxes = map[string]BoxRecord{}
	}
	if s.state.Ports == nil {
		s.state.Ports = map[string]int{}
	}
	if s.state.Claims == nil {
		s.state.Claims = map[string]string{}
	}
	// Seed configured claim codes as unused.
	for _, code := range cfg.ClaimCodes {
		code = strings.TrimSpace(code)
		if code == "" {
			continue
		}
		if _, ok := s.state.Claims[code]; !ok {
			s.state.Claims[code] = ""
		}
	}
	// Mark persisted allocations as used.
	for _, p := range s.state.Ports {
		s.usedPorts[p] = true
	}
	if err := s.saveStateLocked(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Server) saveStateLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.cfg.StateFile), 0o755); err != nil && filepath.Dir(s.cfg.StateFile) != "." {
		return err
	}
	data, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.cfg.StateFile + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.cfg.StateFile)
}

// Run serves until ctx is cancelled.
func (s *Server) Run(ctx context.Context) error {
	var ln net.Listener
	var err error
	if s.cfg.TLSCert != "" && s.cfg.TLSKey != "" {
		cert, cerr := tls.LoadX509KeyPair(s.cfg.TLSCert, s.cfg.TLSKey)
		if cerr != nil {
			return fmt.Errorf("load TLS keypair: %w", cerr)
		}
		ln, err = tls.Listen("tcp", s.cfg.ControlAddr, &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS12,
		})
	} else {
		ln, err = net.Listen("tcp", s.cfg.ControlAddr)
	}
	if err != nil {
		return err
	}
	s.log.Printf("relay control listening on %s (public host %s, ports %d-%d)",
		ln.Addr(), s.cfg.PublicHost, s.cfg.PortRange[0], s.cfg.PortRange[1])

	go func() { <-ctx.Done(); ln.Close() }()
	for {
		nc, aerr := ln.Accept()
		if aerr != nil {
			return nil
		}
		go s.handleConn(nc)
	}
}

func randToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func (s *Server) handleConn(nc net.Conn) {
	conn := proto.NewConn(nc)
	defer conn.Close()
	nc.SetDeadline(time.Now().Add(20 * time.Second))

	f, err := conn.ReadFrame()
	if err != nil || f.Type != proto.THello {
		return
	}
	var hello proto.Hello
	if json.Unmarshal(f.Payload, &hello) != nil || hello.BoxID == "" {
		return
	}

	nonce := randToken(24)
	if err := conn.SendJSON(proto.TChallenge, proto.Challenge{Nonce: nonce}); err != nil {
		return
	}
	af, err := conn.ReadFrame()
	if err != nil || af.Type != proto.TAuth {
		return
	}
	var auth proto.Auth
	if json.Unmarshal(af.Payload, &auth) != nil {
		return
	}
	if err := s.authenticate(hello, auth, nonce); err != nil {
		s.log.Printf("auth rejected for box %q: %v", hello.BoxID, err)
		_ = conn.SendJSON(proto.TError, proto.ErrorMsg{Error: err.Error()})
		return
	}

	tunnels, err := s.allocate(hello.BoxID, hello.Tunnels)
	if err != nil {
		_ = conn.SendJSON(proto.TError, proto.ErrorMsg{Error: err.Error()})
		return
	}

	ac := &agentConn{
		boxID:   hello.BoxID,
		conn:    conn,
		log:     s.log,
		streams: map[uint32]*stream{},
	}
	for _, t := range tunnels {
		s.attach(ac, t)
	}
	defer s.detach(ac)

	if err := conn.SendJSON(proto.TReady, proto.Ready{
		BoxID:      hello.BoxID,
		PublicHost: s.cfg.PublicHost,
		Tunnels:    tunnels,
	}); err != nil {
		return
	}
	nc.SetDeadline(time.Time{})
	s.log.Printf("box %s connected (%d tunnel(s))", hello.BoxID, len(tunnels))

	go ac.pinger()
	ac.dispatch()
	s.log.Printf("box %s disconnected", hello.BoxID)
}

// authenticate verifies the agent's signature, registering a box the first time
// it presents a valid one-time claim code.
func (s *Server) authenticate(hello proto.Hello, auth proto.Auth, nonce string) error {
	if hello.Protocol != proto.ProtocolVersion {
		return fmt.Errorf("unsupported protocol %d", hello.Protocol)
	}
	sig, err := base64.StdEncoding.DecodeString(auth.Signature)
	if err != nil {
		return fmt.Errorf("bad signature encoding")
	}
	msg := proto.AuthMessage(hello.BoxID, nonce)

	s.mu.Lock()
	rec, known := s.state.Boxes[hello.BoxID]
	s.mu.Unlock()

	if known {
		pub, err := base64.StdEncoding.DecodeString(rec.Pubkey)
		if err != nil || len(pub) != ed25519.PublicKeySize {
			return fmt.Errorf("stored key corrupt")
		}
		if !ed25519.Verify(ed25519.PublicKey(pub), msg, sig) {
			return fmt.Errorf("signature mismatch")
		}
		return nil
	}

	// First registration requires a valid, unused claim code.
	code := strings.TrimSpace(hello.ClaimCode)
	if code == "" {
		return fmt.Errorf("unknown box and no claim code")
	}
	pub, err := base64.StdEncoding.DecodeString(hello.Pubkey)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return fmt.Errorf("missing or bad public key")
	}
	if !ed25519.Verify(ed25519.PublicKey(pub), msg, sig) {
		return fmt.Errorf("signature mismatch")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	usedBy, ok := s.state.Claims[code]
	if !ok {
		return fmt.Errorf("invalid claim code")
	}
	if usedBy != "" {
		return fmt.Errorf("claim code already used")
	}
	s.state.Claims[code] = hello.BoxID
	s.state.Boxes[hello.BoxID] = BoxRecord{Pubkey: hello.Pubkey}
	if err := s.saveStateLocked(); err != nil {
		return err
	}
	s.log.Printf("registered new box %s via claim code", hello.BoxID)
	return nil
}

func (s *Server) allocate(boxID string, reqs []proto.TunnelRequest) ([]proto.Tunnel, error) {
	if len(reqs) == 0 {
		return nil, fmt.Errorf("no tunnels declared")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var out []proto.Tunnel
	for _, req := range reqs {
		name := strings.TrimSpace(req.Name)
		if name == "" {
			continue
		}
		key := boxID + "/" + name
		port, ok := s.state.Ports[key]
		if !ok {
			// Port-preserving: honour the requested port when it is a
			// usable, unclaimed port; otherwise fall back to the range.
			desired := req.Port
			if desired > 1023 && desired <= 65535 && !s.usedPorts[desired] {
				port = desired
			} else {
				p, err := s.freePortLocked()
				if err != nil {
					return nil, err
				}
				port = p
			}
			s.state.Ports[key] = port
		}
		s.usedPorts[port] = true
		out = append(out, proto.Tunnel{Name: name, PublicPort: port})
	}
	if err := s.saveStateLocked(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Server) freePortLocked() (int, error) {
	for p := s.cfg.PortRange[0]; p <= s.cfg.PortRange[1]; p++ {
		if s.usedPorts[p] {
			continue
		}
		return p, nil
	}
	return 0, fmt.Errorf("no free public port in range %d-%d", s.cfg.PortRange[0], s.cfg.PortRange[1])
}

func (s *Server) attach(ac *agentConn, t proto.Tunnel) {
	s.mu.Lock()
	pl := s.listeners[t.PublicPort]
	if pl == nil {
		ln, err := net.Listen("tcp", ":"+strconv.Itoa(t.PublicPort))
		if err != nil {
			s.mu.Unlock()
			s.log.Printf("cannot listen on public port %d: %v", t.PublicPort, err)
			return
		}
		pl = &publicListener{port: t.PublicPort, name: t.Name, box: ac.boxID, ln: ln, log: s.log, cfg: s.cfg}
		s.listeners[t.PublicPort] = pl
		go pl.serve()
		s.log.Printf("public listener on :%d (tunnel %q, box %s)", t.PublicPort, t.Name, ac.boxID)
	}
	pl.mu.Lock()
	pl.agent = ac
	pl.mu.Unlock()
	s.mu.Unlock()
}

func (s *Server) detach(ac *agentConn) {
	s.mu.Lock()
	for _, pl := range s.listeners {
		pl.mu.Lock()
		if pl.agent == ac {
			pl.agent = nil
		}
		pl.mu.Unlock()
	}
	s.mu.Unlock()
}

// --- public listener ---

type publicListener struct {
	port int
	name string
	box  string
	ln   net.Listener
	log  *log.Logger
	cfg  Config

	mu    sync.RWMutex
	agent *agentConn
}

func (l *publicListener) serve() {
	for {
		c, err := l.ln.Accept()
		if err != nil {
			return
		}
		l.mu.RLock()
		a := l.agent
		l.mu.RUnlock()
		if a == nil {
			_ = c.Close()
			continue
		}
		if l.cfg.LogRequests {
			l.log.Printf("public conn on :%d from %s -> box %s", l.port, c.RemoteAddr(), l.box)
		}
		a.openStream(l.name, c)
	}
}

// --- agent connection + streams ---

type agentConn struct {
	boxID string
	conn  *proto.Conn
	log   *log.Logger

	mu       sync.Mutex
	streams  map[uint32]*stream
	nextID   uint32
	lastPong time.Time
}

type stream struct {
	id     uint32
	player net.Conn
	once   sync.Once
	opened chan struct{}
	err    bool
}

func (a *agentConn) openStream(name string, player net.Conn) {
	a.mu.Lock()
	id := a.nextID
	a.nextID++
	st := &stream{id: id, player: player, opened: make(chan struct{})}
	a.streams[id] = st
	a.mu.Unlock()

	if err := a.conn.Send(proto.TOpen, id, []byte(name)); err != nil {
		_ = player.Close()
		a.removeStream(id)
		return
	}

	select {
	case <-st.opened:
	case <-time.After(10 * time.Second):
		_ = player.Close()
		_ = a.conn.Send(proto.TRst, id, nil)
		a.removeStream(id)
		return
	}
	if st.err {
		_ = player.Close()
		a.removeStream(id)
		return
	}

	// player -> agent
	go func() {
		buf := make([]byte, proto.MaxPayload)
		for {
			n, err := player.Read(buf)
			if n > 0 {
				if a.conn.Send(proto.TData, id, buf[:n]) != nil {
					break
				}
			}
			if err != nil {
				break
			}
		}
		_ = a.conn.Send(proto.TClose, id, nil)
	}()
}

func (a *agentConn) removeStream(id uint32) {
	a.mu.Lock()
	st := a.streams[id]
	delete(a.streams, id)
	a.mu.Unlock()
	if st != nil {
		_ = st.player.Close()
	}
}

func (a *agentConn) closeAll() {
	a.mu.Lock()
	all := a.streams
	a.streams = map[uint32]*stream{}
	a.mu.Unlock()
	for _, st := range all {
		_ = st.player.Close()
	}
}

func (a *agentConn) pinger() {
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for range t.C {
		if err := a.conn.Send(proto.TPing, 0, nil); err != nil {
			return
		}
	}
}

func (a *agentConn) dispatch() {
	defer a.closeAll()
	for {
		f, err := a.conn.ReadFrame()
		if err != nil {
			return
		}
		switch f.Type {
		case proto.TData:
			a.mu.Lock()
			st := a.streams[f.StreamID]
			a.mu.Unlock()
			if st != nil {
				if _, werr := st.player.Write(f.Payload); werr != nil {
					_ = a.conn.Send(proto.TRst, f.StreamID, nil)
					a.removeStream(f.StreamID)
				}
			}
		case proto.TClose:
			a.mu.Lock()
			st := a.streams[f.StreamID]
			delete(a.streams, f.StreamID)
			a.mu.Unlock()
			if st != nil {
				if tc, ok := st.player.(*net.TCPConn); ok {
					_ = tc.CloseWrite()
				} else {
					_ = st.player.Close()
				}
			}
		case proto.TRst:
			a.removeStream(f.StreamID)
		case proto.TOpenOK:
			a.signal(f.StreamID, false)
		case proto.TOpenErr:
			a.signal(f.StreamID, true)
		case proto.TPing:
			_ = a.conn.Send(proto.TPong, 0, nil)
		case proto.TPong:
			a.mu.Lock()
			a.lastPong = time.Now()
			a.mu.Unlock()
		case proto.TError:
			return
		}
	}
}

func (a *agentConn) signal(id uint32, isErr bool) {
	a.mu.Lock()
	st := a.streams[id]
	a.mu.Unlock()
	if st == nil {
		return
	}
	st.once.Do(func() {
		st.err = isErr
		close(st.opened)
	})
}
