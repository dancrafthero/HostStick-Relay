# HostStick Relay

HostStick's online-networking server. A **HostStick** host (running from a USB
stick) connects **outbound** to a relay; the relay allocates a public TCP port
per game server and forwards player connections down the tunnel. No port
forwarding is needed on the host's home network, and the host's IP stays hidden.

This repository contains **both halves of the tunnel**:
- the **relay server** (the public, always-on side — this is what you self-host), and
- the **tunnel agent** (runs on the HostStick host; it is also shipped prebuilt
  inside the main [HostStick](https://github.com/dancrafthero/HostStick) app).

They share one Go module and the wire protocol in `internal/proto`, so keeping
them together keeps the protocol in sync.

---

## Two ways to run it

- **Self-hosted (free):** run the relay on your own always-on Linux box (home
  server, Raspberry Pi, small VPS). Players connect to that machine; you own the
  traffic. This is the only supported way today.
- **Official (managed):** a hosted HostStick relay — planned, not available yet.

---

## Quick start (self-host, Linux)

```bash
sudo bash install-linux.sh --public-host relay.example.com
```

`--public-host` is the address players will connect to (your VPS IP or a DDNS
name). The installer:

- installs a **`hoststick-relay`** systemd service,
- generates a self-signed **TLS certificate** for the tunnel,
- opens the firewall (if `ufw` is active), and
- prints a one-time **claim code**.

Then, in the HostStick panel: **Relay → Set up online networking**, enter the
relay address, port (`64002`) and the claim code.

For router/port-forwarding, DDNS and troubleshooting, see
[RELAY-GUIDE.md](RELAY-GUIDE.md).

---

## Layout

```
go.mod                    Go module (relay + agent, standard library only)
cmd/relay/                relay server entry point
cmd/agent/                tunnel agent entry point (client side)
internal/proto/           wire protocol (framing + handshake)
internal/relayserver/     relay implementation
internal/agent/           agent implementation
install-linux.sh          self-host installer (systemd)
bin/                      prebuilt relay binaries
RELAY-GUIDE.md            self-hosting walkthrough
```

---

## Build from source

Requires **Go 1.24+**. (Or just use the prebuilt binaries in `bin/`.)

```bash
GOOS=linux   GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o bin/hoststick-relay-linux-amd64 ./cmd/relay
GOOS=linux   GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o bin/hoststick-agent-linux-amd64 ./cmd/agent
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o bin/hoststick-relay-windows-amd64.exe ./cmd/relay
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o bin/hoststick-agent-windows-amd64.exe ./cmd/agent
```

---

## How it works

- On first run, the **agent** generates an **Ed25519 identity**
  (`runtime/relay/identity.key` on the host) and connects out to the relay.
- Registration uses a one-time **claim code**; afterwards the agent authenticates
  with a signed challenge — **no shared secret crosses the wire**.
- The relay authenticates the box, allocates a public port per tunnel, and
  forwards raw bytes. It does **not** inspect or log game traffic (the optional
  `-log-requests` flag logs connection *metadata* only).
- One relay link per box; the relay maps each box's tunnels to its own ports,
  and the tunnel is TLS-encrypted with a pinned certificate.

---

## License

MIT — see [LICENSE](LICENSE).
