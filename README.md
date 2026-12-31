# HostStick Relay

HostStick's online-networking server. A **HostStick** host (running from a USB
stick) connects **outbound** to a relay; the relay allocates a public TCP port
per game server and forwards player connections down the tunnel. No port
forwarding is needed on the host's home network, and the host's IP stays hidden.

This repository is the **self-hosted relay**: the public, always-on side that you
run yourself. The other half, the **tunnel agent**, runs on the HostStick host
and ships prebuilt inside the main
[HostStick](https://github.com/dancrafthero/HostStick) app. Both share one Go
module and the wire protocol in `internal/proto`, so the protocol stays in sync.

---

## Requirements

- An always-on **Linux machine** (a home server, Raspberry Pi, or a small VPS).
- **Root or sudo** on that machine, to install the systemd service.
- A **public IP address** (or a DDNS hostname) and the ability to **forward TCP
  ports** on your router:
  - `64002`, the control port (the agent and the panel connect here).
  - `64005-64200`, the range the public game ports fall in. In practice the
    panel uses `64001` and each game server keeps its own port (`64005`,
    `64006`, and so on), so forward those too.
- No Go toolchain is needed; the installer uses a prebuilt binary.

---

## Set it up

On the relay machine:

```bash
sudo apt-get update && sudo apt-get install -y git curl
git clone https://github.com/dancrafthero/HostStick-Relay.git
cd HostStick-Relay

# Already cloned this before? Pull first instead of using the stale copy:
# the installer and this guide change together, so an old checkout can miss
# commands documented here.
git pull --ff-only

sudo bash install-linux.sh
```

The installer detects your public IP (or asks for it), installs the
`hoststick-relay` service, generates the tunnel's TLS certificate, opens the
firewall if `ufw` is active, and prints a one-time **claim code**. Note it down.

Lost the summary or the claim code? You can print it again at any time with
`sudo hoststick-relay-setup` (it needs root, since the relay config is
root-only).

Then forward TCP `64002` and `64005-64200` to that machine on your router, and in
the HostStick panel open **Relay**, then **Set up online networking**, and enter
the relay address, port `64002`, and the claim code.

A full walkthrough, plus fixes for common problems, is in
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
bin/                      prebuilt relay + agent binaries (Linux, Windows, macOS)
RELAY-GUIDE.md            self-hosting walkthrough
```

---

## How it works

- On first run, the **agent** generates an **Ed25519 identity**
  (`runtime/relay/identity.key` on the host) and connects out to the relay.
- Registration uses a one-time **claim code**; afterwards the agent
  authenticates with a signed challenge, and no shared secret crosses the wire.
- The relay authenticates the box, allocates a public port per tunnel, and
  forwards raw bytes. It does not inspect or log game traffic (the optional
  `-log-requests` flag logs connection metadata only).
- One relay link per box; the relay maps each box's tunnels to its own ports, and
  the tunnel is TLS-encrypted with a pinned certificate.

---

## License

MIT, see [LICENSE](LICENSE).
