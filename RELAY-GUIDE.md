# HostStick relay: self-host guide

This guide walks you through running your own relay on an always-on Linux
machine (a home server, a Raspberry Pi, or a small VPS). Players then reach your
HostStick through that machine, with no port forwarding on the HostStick host
and its home IP kept hidden. Work through the steps in order, and use the fix
toolkit at the bottom if something goes wrong.

## 1. Check the machine

You need an always-on Linux machine you control (Debian/Ubuntu or Raspberry Pi
OS is ideal), with root or sudo access. It also needs a public IP address and the
ability to forward ports on the router in front of it. A DDNS hostname is
recommended, so players get a stable name (for example `mcbob.ddns.net`) instead
of a changing IP. The relay is tiny, so around 100 MB of RAM is plenty. To
confirm the basics, run `uname -s` (it should print Linux) and `id -u` (it prints
0 if you are already root; otherwise prefix the later commands with `sudo`).

## 2. Download and install

Install the two tools you need, grab the repository, and run the installer. The
installer sets up a `hoststick-relay` systemd service, generates the tunnel's
TLS certificate, opens the firewall if `ufw` is running, and prints a one-time
claim code.

```bash
sudo apt-get update && sudo apt-get install -y git curl
git clone https://github.com/dancrafthero/HostStick-Relay.git
cd HostStick-Relay
sudo bash install-linux.sh
```

When it asks, give the address players will use (your public IP or your DDNS
name). Write the claim code down; you only enter it once.

## 3. Forward the ports

On the router in front of the relay machine, forward these TCP ports to it: the
control port `64002`, and the game range `64005-64200`. Ports are preserved, so
the panel is `64001` and each server keeps its own port (`64005`, `64006`, and so
on). If that machine is the only public host on your network you can put it in
the router's DMZ instead, but that is less safe. The installer has already opened
these in `ufw` if it is active; if not, open them yourself:

```bash
sudo ufw allow 64002/tcp
sudo ufw allow 64001:64200/tcp
```

## 4. Optionally give it a name

Instead of handing out your raw home IP, create a free DDNS hostname (DuckDNS,
No-IP, Cloudflare, or your registrar) and point it at your public IP. Use that
name as the relay address wherever this guide says "public IP". The relay itself
does not depend on DDNS; the name only changes what players type.

## 5. Link your HostStick

In the HostStick panel, open **Relay**, then **Set up online networking**. Enter
the relay address (your DDNS name or public IP), the port `64002`, and the claim
code from step 2. Leave **Encrypt the tunnel** on, choose a **remote admin
password** (this is what protects the panel when it is opened over the internet),
and press **Connect**. The Relay page then shows the live status, your box ID,
and each server's public address (for example `your.ddns.net:64005`).

## 6. Tell players where to connect

For a game, players use the public address shown for that server, for example
`your.ddns.net:64005` (each server keeps its own port). For the panel, open
`http://your.ddns.net:<panel-port>` and enter the admin password. On the same
Wi-Fi nothing needs the relay: use `http://<host-ip>:64001` for the panel and
`<host-ip>:64005` for the game, with no password.

## 7. Keep it safe

An online relay puts your game servers on the internet, so prefer a **player
whitelist** on your Minecraft servers. Choose a strong **admin password**: it
gates internet access to the panel. The tunnel is authenticated with the box's
Ed25519 identity and encrypted with TLS, and the relay only forwards bytes; it
never inspects game traffic. A relay only serves the boxes registered to it, so
to revoke a box, remove its entry from `/var/lib/hoststick-relay/state.json` and
restart the service.

## Fix toolkit

If something does not work, these are the usual causes.

**Lost the claim code or the setup summary.** Re-print both any time with
`sudo hoststick-relay-setup`.

**The panel says Offline, or the agent stopped.** Check the relay service with
`systemctl status hoststick-relay` on the relay machine, and the agent log at
`runtime/relay/agent.log` on the HostStick host.

**It never connects, or times out.** The control port is not reachable. Recheck
the router forward for `64002` and the firewall.

**The log says "invalid claim code".** The code was already used or mistyped.
Re-run the installer to mint a new one, or remove the entry from
`/var/lib/hoststick-relay/state.json`.

**Players cannot join.** The game range is not forwarded, or that particular
server is not running.

**The wrong address is shown.** `--public-host` is wrong. Re-run the installer,
or edit `/etc/hoststick-relay/relay.env` and run
`systemctl restart hoststick-relay`.

**Certificate or hostname mismatch.** With tunnel TLS on, the agent pins the
relay's certificate. Re-run the installer, or use `--no-tls` only on a trusted
LAN.

**Installer options.** `--public-host HOST` sets the address players use;
`--control-port N` changes the tunnel port (default `64002`); `--ports LO-HI`
changes the game range (default `64005-64200`); `--claim CODE` sets your own
claim code; `--no-tls` disables tunnel TLS (not recommended); `--uninstall`
removes the service, user and config.

Logs: the relay with `journalctl -u hoststick-relay -f`, and the agent at
`runtime/relay/agent.log`.
