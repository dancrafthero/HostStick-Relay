# HostStick relay — self-host guide

This guide is for a host who wants to run their **own** relay on an always-on
Linux machine (home server, Raspberry Pi, or a small VPS). Players then reach
your HostStick through that machine — no port forwarding on the HostStick
host, and its home IP stays hidden.

If you just want the easiest path, use the **official** relay instead (Network
→ *Use official HostStick connection*).

---

## 1. Requirements

- An always-on Linux machine you control (Debian/Ubuntu or Raspberry Pi OS).
- A public IP, and the ability to forward ports on the router in front of it.
- Ideally a **DDNS hostname** so players use a stable name (e.g.
  `mcbob.ddns.net`) instead of a changing IP.
- ~100 MB RAM. The relay is tiny.

## 2. Install

Copy the HostStick folder to the machine (or just `relay/` + `bin/`), then:

```bash
sudo bash relay/install-linux.sh --public-host YOUR.PUBLIC.IP
```

Useful options:

| Option | Meaning |
|--------|---------|
| `--public-host HOST` | Address players use (IP or DDNS name). |
| `--control-port N` | Tunnel/control port (default `64002`). |
| `--ports LO-HI` | Fallback public port range (default `64005-64200`). |
| `--claim CODE` | Set your own one-time claim code. |
| `--no-tls` | Disable tunnel TLS (not recommended). |
| `--uninstall` | Remove the service. |

The installer prints a **claim code**, for example `A1B2-C3D4`. Keep it — you
enter it once when linking your HostStick.

## 3. Open the ports

Forward these **TCP** ports on the router in front of the relay machine to it:

- the **control port** (`64002`), and
- the **game port range** (`64005-64200`). Ports are preserved: the panel is
  `64001` and each server keeps its own port (`64005+`, `64006`, ...).

If the machine is your only public server, putting it in the router's **DMZ**
is simpler but less safe. The installer already opens `ufw` if it is active:

```bash
sudo ufw allow 64002/tcp
sudo ufw allow 64001:64200/tcp
```

## 4. DDNS (recommended)

Instead of giving players your raw home IP, create a free DDNS hostname
(DuckDNS, No-IP, Cloudflare, your registrar) and point it at your public IP.
Use that hostname as the `--public-host` / relay address. The relay itself does
not depend on DDNS — it only changes the name players type.

## 5. Link your HostStick

1. Make sure your HostStick host can reach this machine on the control port.
2. In the HostStick panel, open **Network → Set up online networking**.
3. Enter the **relay address** (the DDNS name or IP), the **relay port**
   (`64002`), and the **claim code**. Leave *Encrypt the tunnel* on.
4. Choose a **remote admin password** (required to open the panel over the
   internet), then press **Connect**.

The Network page then shows live status, your **BOX ID**, and each server's
public address (e.g. `your.ddns.net:64005`). Tell players that address.

## 6. How players connect

- **Game (Java):** `your.ddns.net:64005` (the port shown for that server —
  each server keeps its own port).
- **Panel:** open `http://your.ddns.net:<panel-port>` in a browser; enter the
  admin password you set. LAN and the host computer stay password-free.
- **LAN / offline:** same Wi-Fi, `http://<host-ip>:64001` (panel) and
  `<host-ip>:64005` (game), no relay or password.

## 7. Security notes (please read)

- An online relay exposes your game servers to the internet. Prefer **player
  whitelists** on your Minecraft servers.
- Choose a **strong admin password**. The panel password gates internet access
  to the panel; the relay forwards raw TCP, so treat the relay host as trusted
  infrastructure.
- The tunnel is authenticated (Ed25519 identity on the USB) and TLS-encrypted.
  The relay never needs your game data keys; it only forwards bytes.
- Don't tinker with networking settings unless you understand them.
- A relay only ever routes traffic for the HostStick boxes registered to it. To
  revoke a box, remove its entry from the relay state file
  (`/var/lib/hoststick-relay/state.json`) and restart the service.

## 8. Troubleshooting

| Symptom | Check |
|---------|-------|
| Panel says *Offline*, agent stopped | `systemctl status hoststick-relay` on the relay; `runtime/relay/agent.log` on the host. |
| Never connects / times out | Control port not reachable — router forward and `ufw`. |
| "invalid claim code" in the log | The code was already used or mistyped; re-run the installer to mint a new one, or reset `state.json`. |
| Players can't join | The game port range isn't forwarded, or the specific server isn't running. |
| Wrong address shown | `--public-host` is wrong; re-run the installer or edit `/etc/hoststick-relay/relay.env` and `systemctl restart hoststick-relay`. |
| Certificate/hostname mismatch | With tunnel TLS on, the agent pins the relay's CA; re-run the installer, or use `--no-tls` only on a trusted LAN. |

Logs: relay → `journalctl -u hoststick-relay -f`; agent → `runtime/relay/agent.log`.
