#!/usr/bin/env bash
#
# HostStick relay installer (Linux, systemd).
#
# Installs the relay server onto an always-on Linux machine (home server,
# Raspberry Pi, VPS) so HostStick hosts can tunnel out to it. Run as root:
#
#   sudo bash install-linux.sh --public-host relay.example.com
#
# Options:
#   --public-host HOST   Address players will use (IP or DDNS name). Required
#                        unless it can be auto-detected.
#   --control-port N     Control/tunnel port (default 64002).
#   --ports LO-HI        Fallback public port range (default 64005-64200).
#   --claim CODE         One-time claim code (default: generated).
#   --no-tls             Disable TLS on the tunnel (not recommended).
#   --binary PATH        Relay binary to install (default: bundled bin/).
#   --show               Re-print the setup summary (incl. claim code) and exit.
#   --uninstall          Remove the service, user and config.
#
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

SERVICE_NAME="hoststick-relay"
SERVICE_USER="hoststick-relay"
ETC_DIR="/etc/hoststick-relay"
LIB_DIR="/var/lib/hoststick-relay"
BIN_PATH="/usr/local/bin/hoststick-relay"
SETUP_HELPER="/usr/local/bin/hoststick-relay-setup"
UNIT="/etc/systemd/system/${SERVICE_NAME}.service"

CONTROL_PORT="64002"
PORT_RANGE="64005-64200"
PUBLIC_HOST=""
CLAIM_CODE=""
USE_TLS=1
RELAY_BIN=""
SHOW=0

log()  { printf '\033[1;32m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m!!\033[0m %s\n' "$*" >&2; }
die()  { printf '\033[1;31mxx\033[0m %s\n' "$*" >&2; exit 1; }

# The setup summary. Printed at the end of an install, and re-printable later
# with `--show` or the installed `hoststick-relay-setup` command.
print_setup_summary() {
    cat <<EOF

============================================================================
 HostStick relay setup

   Control/tunnel port : ${CONTROL_PORT}
   Public game ports   : ${PORT_RANGE}
   Public host         : ${PUBLIC_HOST}
   Claim code          : ${CLAIM_CODE}

 Next steps
   1. On your router, forward TCP ${CONTROL_PORT} AND TCP ${PORT_RANGE}
      to this machine. (Or place it in the DMZ.)
   2. Recommended: set up DDNS so your players use a stable name instead of
      your home IP.
   3. In HostStick, open Relay -> Set up online networking and enter:
        Relay address : ${PUBLIC_HOST}
        Relay port    : ${CONTROL_PORT}
        Claim code    : ${CLAIM_CODE}
   4. Manage the service with:  systemctl status|restart ${SERVICE_NAME}

   Re-print this any time:  sudo hoststick-relay-setup

 Config: ${ETC_DIR}/relay.env    State: ${LIB_DIR}/state.json
============================================================================
EOF
}

while [ $# -gt 0 ]; do
    case "$1" in
        --public-host) PUBLIC_HOST="${2:-}"; shift 2 ;;
        --control-port) CONTROL_PORT="${2:-}"; shift 2 ;;
        --ports) PORT_RANGE="${2:-}"; shift 2 ;;
        --claim) CLAIM_CODE="${2:-}"; shift 2 ;;
        --binary) RELAY_BIN="${2:-}"; shift 2 ;;
        --no-tls) USE_TLS=0; shift ;;
        --show) SHOW=1; shift ;;
        --uninstall) UNINSTALL=1; shift ;;
        *) die "Unknown option: $1" ;;
    esac
done

if [ "$(id -u)" != "0" ]; then
    die "Run as root:  sudo bash install-linux.sh ..."
fi

# ---------------------------------------------------------------- show only
if [ "${SHOW:-0}" = "1" ]; then
    [ -r "${ETC_DIR}/relay.env" ] || die "Relay is not installed (no ${ETC_DIR}/relay.env)."
    # Read the saved keys explicitly rather than sourcing the file: RELAY_ARGS
    # has spaces and would not parse as a shell assignment.
    _env_get() { sed -n "s/^$1=//p" "${ETC_DIR}/relay.env" | head -n1; }
    CONTROL_PORT="$(_env_get CONTROL_PORT)"; CONTROL_PORT="${CONTROL_PORT:-64002}"
    PUBLIC_HOST="$(_env_get PUBLIC_HOST)"
    PORT_RANGE="$(_env_get PORT_RANGE)"; PORT_RANGE="${PORT_RANGE:-64005-64200}"
    CLAIM_CODE="$(_env_get CLAIM_CODE)"
    print_setup_summary
    exit 0
fi

# ---------------------------------------------------------------- uninstall
if [ "${UNINSTALL:-0}" = "1" ]; then
    log "Stopping and removing ${SERVICE_NAME}..."
    systemctl disable --now "${SERVICE_NAME}" 2>/dev/null || true
    rm -f "${UNIT}" "${BIN_PATH}" "${SETUP_HELPER}"
    systemctl daemon-reload 2>/dev/null || true
    warn "Config left in ${ETC_DIR} and state in ${LIB_DIR} (remove manually if desired)."
    exit 0
fi

# ---------------------------------------------------------------- binary
if [ -z "${RELAY_BIN}" ]; then
    for cand in \
        "${SCRIPT_DIR}/bin/hoststick-relay-linux-amd64" \
        "${SCRIPT_DIR}/hoststick-relay-linux-amd64" \
        "$(dirname "${SCRIPT_DIR}")/bin/hoststick-relay-linux-amd64"; do
        if [ -f "${cand}" ]; then RELAY_BIN="${cand}"; break; fi
    done
fi
[ -n "${RELAY_BIN}" ] && [ -f "${RELAY_BIN}" ] || die "Relay binary not found. Pass --binary PATH."
chmod +x "${RELAY_BIN}"

# ---------------------------------------------------------------- public host
if [ -z "${PUBLIC_HOST}" ]; then
    PUBLIC_HOST="$(curl -fsS --max-time 5 https://api.ipify.org 2>/dev/null || true)"
fi
if [ -z "${PUBLIC_HOST}" ]; then
    warn "Could not auto-detect a public address."
    read -rp "Enter the public IP or DDNS hostname players will use: " PUBLIC_HOST
fi
[ -n "${PUBLIC_HOST}" ] || die "A public host is required."

# ---------------------------------------------------------------- claim code
if [ -z "${CLAIM_CODE}" ]; then
    # NB: guard the pipeline so `set -o pipefail` does not trip on head's SIGPIPE.
    _gen_block() { LC_ALL=C tr -dc 'A-Z0-9' </dev/urandom | head -c 4 || true; }
    CLAIM_CODE="$(_gen_block)-$(_gen_block)"
fi

# ---------------------------------------------------------------- user/dirs
log "Creating service user and directories..."
if ! id "${SERVICE_USER}" >/dev/null 2>&1; then
    useradd --system --home "${LIB_DIR}" --shell /usr/sbin/nologin "${SERVICE_USER}"
fi
install -d -m 0750 -o "${SERVICE_USER}" -g "${SERVICE_USER}" "${ETC_DIR}" "${LIB_DIR}"

log "Installing relay binary to ${BIN_PATH}..."
install -m 0755 -o root -g root "${RELAY_BIN}" "${BIN_PATH}"

# ---------------------------------------------------------------- TLS
TLS_ARGS=""
if [ "${USE_TLS}" = "1" ]; then
    log "Generating a self-signed TLS certificate for the tunnel..."
    install -d -m 0750 -o "${SERVICE_USER}" -g "${SERVICE_USER}" "${ETC_DIR}/tls"
    if [ ! -f "${ETC_DIR}/tls/cert.pem" ]; then
        # Go ignores the legacy CN field, so build a subjectAltName list. The
        # agent may reach the relay by its public name AND/OR a local IP, so
        # include the public host plus every local non-loopback IPv4.
        if [[ "${PUBLIC_HOST}" =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
            SAN="IP:${PUBLIC_HOST}"
        else
            SAN="DNS:${PUBLIC_HOST}"
        fi
        for ip in $(hostname -I 2>/dev/null | tr ' ' '\n' | grep -E '^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$' | grep -v '^127\.'); do
            case ",${SAN}," in
                *",IP:${ip},"*) : ;;
                *) SAN="${SAN},IP:${ip}" ;;
            esac
        done
        openssl req -x509 -newkey rsa:2048 -nodes -days 3650 \
            -keyout "${ETC_DIR}/tls/key.pem" -out "${ETC_DIR}/tls/cert.pem" \
            -subj "/CN=${PUBLIC_HOST}" -addext "subjectAltName=${SAN}" \
            >/dev/null 2>&1 || true
        chown "${SERVICE_USER}:${SERVICE_USER}" "${ETC_DIR}/tls/"*.pem 2>/dev/null || true
        chmod 0640 "${ETC_DIR}/tls/"*.pem 2>/dev/null || true
    fi
    if [ -f "${ETC_DIR}/tls/cert.pem" ]; then
        TLS_ARGS=" -tls-cert ${ETC_DIR}/tls/cert.pem -tls-key ${ETC_DIR}/tls/key.pem"
    else
        warn "openssl not available; continuing without TLS."
    fi
fi

# ---------------------------------------------------------------- env file
# Build the whole argument list once, so the unit never has to glue variables
# together (systemd strips leading whitespace in env values, which previously
# mangled "<claim> <tls args>").
RELAY_ARGS="-control 0.0.0.0:${CONTROL_PORT} -public-host ${PUBLIC_HOST} -ports ${PORT_RANGE} -state ${LIB_DIR}/state.json -claim ${CLAIM_CODE}${TLS_ARGS}"

log "Writing ${ETC_DIR}/relay.env ..."
cat >"${ETC_DIR}/relay.env" <<EOF
# HostStick relay configuration (read by the systemd unit).
RELAY_ARGS=${RELAY_ARGS}
CONTROL_PORT=${CONTROL_PORT}
PUBLIC_HOST=${PUBLIC_HOST}
PORT_RANGE=${PORT_RANGE}
CLAIM_CODE=${CLAIM_CODE}
EOF
chown root:"${SERVICE_USER}" "${ETC_DIR}/relay.env"
chmod 0640 "${ETC_DIR}/relay.env"

# ---------------------------------------------------------------- helper command
# A tiny command to re-print the setup summary (with the claim code) later.
# It reads the root-only config, so it has to be run with sudo.
log "Installing ${SETUP_HELPER} ..."
cat >"${SETUP_HELPER}" <<'HELPER'
#!/usr/bin/env bash
# Re-print the HostStick relay setup summary, including the one-time claim code.
# The relay config is readable only by root/the service user, so run with sudo.
set -euo pipefail
if [ "$(id -u)" != "0" ]; then
    echo "Run with sudo:  sudo hoststick-relay-setup" >&2
    exit 1
fi
ENV_FILE="/etc/hoststick-relay/relay.env"
STATE_FILE="/var/lib/hoststick-relay/state.json"
if [ ! -r "$ENV_FILE" ]; then
    echo "HostStick relay is not installed (missing $ENV_FILE)." >&2
    exit 1
fi
_env_get() { sed -n "s/^$1=//p" "$ENV_FILE" | head -n1; }
CONTROL_PORT="$(_env_get CONTROL_PORT)"; CONTROL_PORT="${CONTROL_PORT:-64002}"
PORT_RANGE="$(_env_get PORT_RANGE)"; PORT_RANGE="${PORT_RANGE:-64005-64200}"
PUBLIC_HOST="$(_env_get PUBLIC_HOST)"
CLAIM_CODE="$(_env_get CLAIM_CODE)"
cat <<EOF

============================================================================
 HostStick relay setup

   Control/tunnel port : ${CONTROL_PORT}
   Public game ports   : ${PORT_RANGE}
   Public host         : ${PUBLIC_HOST}
   Claim code          : ${CLAIM_CODE}

 Next steps
   1. On your router, forward TCP ${CONTROL_PORT} AND TCP ${PORT_RANGE}
      to this machine. (Or place it in the DMZ.)
   2. Recommended: set up DDNS so your players use a stable name instead of
      your home IP.
   3. In HostStick, open Relay -> Set up online networking and enter:
        Relay address : ${PUBLIC_HOST}
        Relay port    : ${CONTROL_PORT}
        Claim code    : ${CLAIM_CODE}

 Service: systemctl status|restart hoststick-relay
 Config : ${ENV_FILE}    State : ${STATE_FILE}

 (The claim code is one-time and is spent once a HostStick has connected.)
============================================================================
EOF
HELPER
chmod 0755 "${SETUP_HELPER}"

# ---------------------------------------------------------------- systemd
log "Writing ${UNIT} ..."
cat >"${UNIT}" <<EOF
[Unit]
Description=HostStick relay server
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=${SERVICE_USER}
Group=${SERVICE_USER}
EnvironmentFile=${ETC_DIR}/relay.env
ExecStart=${BIN_PATH} ${RELAY_ARGS}
Restart=on-failure
RestartSec=3
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=full
ProtectHome=true

[Install]
WantedBy=multi-user.target
EOF

systemctl daemon-reload
systemctl enable "${SERVICE_NAME}"
systemctl restart "${SERVICE_NAME}"
sleep 1
systemctl --no-pager --full status "${SERVICE_NAME}" || true

# ---------------------------------------------------------------- firewall
if command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -q "Status: active"; then
    log "Opening firewall (ufw) for control port ${CONTROL_PORT} and games ${PORT_RANGE}..."
    ufw allow "${CONTROL_PORT}/tcp" >/dev/null 2>&1 || true
    lo="${PORT_RANGE%-*}"; hi="${PORT_RANGE#*-}"
    ufw allow "${lo}:${hi}/tcp" >/dev/null 2>&1 || true
fi

print_setup_summary
