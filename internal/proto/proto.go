// Package proto is the wire protocol shared by the HostStick tunnel agent and
// the relay server. It is dependency-free (stdlib only).
//
// A connection carries a single handshake, then an unlimited number of
// multiplexed byte streams:
//
//	frame = type(1) | streamID(4, big endian) | length(4, big endian) | payload
//
// Handshake (control, streamID 0):
//
//	agent -> relay  HELLO      {"protocol":1,"box_id":..,"pubkey":..,"claim_code":..,"tunnels":[names]}
//	relay -> agent  CHALLENGE  {"nonce": <base64>}
//	agent -> relay  AUTH       {"signature": <base64 of ed25519(box_id|nonce)>}
//	relay -> agent  READY      {"box_id":..,"public_host":..,"tunnels":[{"name":..,"public_port":..}]}
//	              | ERROR      {"error": "..."}
//
// While connected the agent may (re)declare its tunnel set (a server added or
// removed on the host) without dropping the connection:
//
//	agent -> relay  TUNNELS    {"tunnels":[{"name":..,"port":..}]}
//	relay -> agent  READY      {...}   (the re-allocated tunnel set)
//
// Streams (one per accepted player connection):
//
//	relay -> agent  OPEN      payload = tunnel name   (streamID = new stream)
//	agent -> relay  OPEN_OK   (or OPEN_ERR payload = reason)
//	both            DATA      payload = bytes
//	both            CLOSE     half-close (EOF) for that stream
//	both            RST       abort that stream
//	both            PING/PONG keepalive
package proto

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync"
)

// ProtocolVersion is bumped on incompatible wire changes.
const ProtocolVersion = 1

// MaxPayload caps a single frame payload (larger reads are split by the writer).
const MaxPayload = 64 * 1024

// Frame types.
const (
	THello     byte = 0x01
	TChallenge byte = 0x02
	TAuth      byte = 0x03
	TReady     byte = 0x04
	TError     byte = 0x05
	TOpen      byte = 0x06
	TOpenOK    byte = 0x07
	TOpenErr   byte = 0x08
	TData      byte = 0x09
	TClose     byte = 0x0A
	TRst       byte = 0x0B
	TPing      byte = 0x0C
	TPong      byte = 0x0D
	TTunnels   byte = 0x0E
)

// Frame is one protocol message.
type Frame struct {
	Type     byte
	StreamID uint32
	Payload  []byte
}

// Conn wraps a net.Conn with a mutex so multiple goroutines can write frames
// without interleaving.
type Conn struct {
	nc  net.Conn
	wmu sync.Mutex
}

// NewConn wraps nc.
func NewConn(nc net.Conn) *Conn { return &Conn{nc: nc} }

// Net returns the underlying connection.
func (c *Conn) Net() net.Conn { return c.nc }

// Send writes one frame atomically.
func (c *Conn) Send(typ byte, streamID uint32, payload []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return WriteFrame(c.nc, Frame{Type: typ, StreamID: streamID, Payload: payload})
}

// SendJSON marshals v and sends it as a frame.
func (c *Conn) SendJSON(typ byte, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.Send(typ, 0, b)
}

// ReadFrame reads a single frame.
func (c *Conn) ReadFrame() (Frame, error) { return ReadFrame(c.nc) }

// Close closes the connection.
func (c *Conn) Close() error { return c.nc.Close() }

// WriteFrame writes a frame to w.
func WriteFrame(w io.Writer, f Frame) error {
	if len(f.Payload) > MaxPayload {
		return errors.New("proto: payload too large")
	}
	var hdr [9]byte
	hdr[0] = f.Type
	binary.BigEndian.PutUint32(hdr[1:5], f.StreamID)
	binary.BigEndian.PutUint32(hdr[5:9], uint32(len(f.Payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(f.Payload) > 0 {
		if _, err := w.Write(f.Payload); err != nil {
			return err
		}
	}
	return nil
}

// ReadFrame reads a frame from r.
func ReadFrame(r io.Reader) (Frame, error) {
	var hdr [9]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return Frame{}, err
	}
	length := binary.BigEndian.Uint32(hdr[5:9])
	if length > MaxPayload {
		return Frame{}, errors.New("proto: frame too large")
	}
	f := Frame{Type: hdr[0], StreamID: binary.BigEndian.Uint32(hdr[1:5])}
	if length > 0 {
		f.Payload = make([]byte, length)
		if _, err := io.ReadFull(r, f.Payload); err != nil {
			return Frame{}, err
		}
	}
	return f, nil
}

// --- handshake messages ---

// TunnelRequest asks the relay to publish a tunnel on a specific public port.
// Port 0 means "let the relay choose" (fallback range). HostStick uses
// port-preserving allocation so the panel stays on 64001 and each game server
// keeps its own port (64005+), matching the local scheme.
type TunnelRequest struct {
	Name      string `json:"name"`
	Port      int    `json:"port,omitempty"`
	Transport string `json:"transport,omitempty"` // "" or "tcp", "udp", "both"
}

// Hello is the agent's opening message.
type Hello struct {
	Protocol  int             `json:"protocol"`
	BoxID     string          `json:"box_id"`
	Pubkey    string          `json:"pubkey,omitempty"`
	ClaimCode string          `json:"claim_code,omitempty"`
	Tunnels   []TunnelRequest `json:"tunnels"`
	Version   string          `json:"version,omitempty"`
}

// Challenge carries a fresh nonce the agent must sign.
type Challenge struct {
	Nonce string `json:"nonce"`
}

// Auth carries the agent's signature over the challenge.
type Auth struct {
	Signature string `json:"signature"`
}

// TunnelsMsg is sent by the agent on a live connection to (re)declare its
// tunnel set, so a tunnel added or removed on the host is published or
// withdrawn without dropping the relay connection.
type TunnelsMsg struct {
	Tunnels []TunnelRequest `json:"tunnels"`
}

// Tunnel is one allocated public endpoint.
type Tunnel struct {
	Name       string `json:"name"`
	PublicPort int    `json:"public_port"`
	Transport  string `json:"transport,omitempty"`
}

// Ready is the relay's success reply.
type Ready struct {
	BoxID      string   `json:"box_id"`
	PublicHost string   `json:"public_host"`
	Tunnels    []Tunnel `json:"tunnels"`
}

// ErrorMsg is the relay's failure reply.
type ErrorMsg struct {
	Error string `json:"error"`
}

// OpenReq is the payload of an OPEN frame. A TCP tunnel sends just the tunnel
// name; a UDP tunnel sends JSON so the agent uses UDP and knows which client
// datagram stream this is.
type OpenReq struct {
	Name   string `json:"name"`
	UDP    bool   `json:"udp,omitempty"`
	Client string `json:"client,omitempty"`
}

// AuthMessage is the exact byte string the agent signs (and the relay verifies).
func AuthMessage(boxID, nonce string) []byte {
	return []byte("hoststick-relay-auth/v1|" + boxID + "|" + nonce)
}
