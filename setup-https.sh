#!/bin/bash
# setup-https.sh — serve the installed gateway42 over HTTPS on the local network
# Usage:
#   ./setup-https.sh       — run after ./install.sh; safe to run again (renews)
#
# See HTTPS_SETUP.md for trusting the certificate on other devices.

set -euo pipefail

LABEL="com.gateway42.service"
HTTPS_PORT=8443
DATA_DIR="${HOME}/.gateway42"
TLS_DIR="${DATA_DIR}/tls"
PLIST_PATH="${HOME}/Library/LaunchAgents/${LABEL}.plist"
DOMAIN="gui/$(id -u)"

# ── helpers ────────────────────────────────────────────────────────────────────
info()  { echo "  [info]  $*"; }
ok()    { echo "  [ok]    $*"; }
err()   { echo "  [error] $*" >&2; exit 1; }
warn()  { echo "  [warn]  $*"; }

service_loaded() {
    launchctl print "${DOMAIN}/${LABEL}" &>/dev/null
}

stop_service() {
    launchctl bootout "${DOMAIN}/${LABEL}" 2>/dev/null || true
    # bootout returns before launchd finishes tearing the job down; a
    # bootstrap issued too early fails with "5: Input/output error".
    for _ in {1..20}; do
        service_loaded || return 0
        sleep 0.5
    done
    warn "Service still registered after 10s; bootstrap may fail"
}

set_env() {
    plutil -replace "EnvironmentVariables.$1" -string "$2" "${PLIST_PATH}"
}

# ── checks ────────────────────────────────────────────────────────────────────
[[ ${EUID} -ne 0 ]] || err "Run without sudo: the service belongs to your user."
[[ -f "${PLIST_PATH}" ]] || err "gateway42 is not installed. Run ./install.sh first."
plutil -lint -s "${PLIST_PATH}" || err "${PLIST_PATH} is not valid."

# ── certificate ───────────────────────────────────────────────────────────────
if ! command -v mkcert &>/dev/null; then
    command -v brew &>/dev/null || err "Homebrew is needed to install mkcert: https://brew.sh"
    info "Installing mkcert..."
    brew install mkcert
fi

info "Trusting the local certificate authority (macOS may ask for your password)..."
mkcert -install || err "mkcert could not set up its certificate authority."

HOST="$(scutil --get LocalHostName).local"
IFACE="$(route -n get default 2>/dev/null | awk '/interface:/{print $2}' || true)"
LAN_IP=""
if [[ -n "${IFACE}" ]]; then
    LAN_IP="$(ipconfig getifaddr "${IFACE}" 2>/dev/null || true)"
fi
[[ -n "${LAN_IP}" ]] || warn "No LAN address found; the certificate covers ${HOST} only."

# Everything written from here on is private to this user.
umask 077
mkdir -p "${TLS_DIR}"
# shellcheck disable=SC2086  # an empty LAN_IP must disappear from the list
mkcert -cert-file "${TLS_DIR}/cert.pem" -key-file "${TLS_DIR}/key.pem" \
    "${HOST}" ${LAN_IP} localhost 127.0.0.1
chmod 600 "${TLS_DIR}/key.pem"
# The root certificate only. Its key stays where mkcert keeps it.
cp -f "$(mkcert -CAROOT)/rootCA.pem" "${TLS_DIR}/rootCA.pem"
ok "Certificate written to ${TLS_DIR}"

# ── service ───────────────────────────────────────────────────────────────────
if ! plutil -extract EnvironmentVariables xml1 -o /dev/null "${PLIST_PATH}" &>/dev/null; then
    plutil -insert EnvironmentVariables -json '{}' "${PLIST_PATH}"
fi
set_env PORT "${HTTPS_PORT}"
set_env TLS_CERT "${TLS_DIR}/cert.pem"
set_env TLS_KEY "${TLS_DIR}/key.pem"
ok "Settings updated: ${PLIST_PATH}"

if service_loaded; then
    info "Restarting service..."
    stop_service
fi
launchctl bootstrap "${DOMAIN}" "${PLIST_PATH}" \
    || err "Failed to load service. Check the plist with: plutil -lint ${PLIST_PATH}"

# ── verify ────────────────────────────────────────────────────────────────────
URL="https://${HOST}:${HTTPS_PORT}"
LOG_FILE_SET="$(plutil -extract EnvironmentVariables.LOG_FILE raw -o - "${PLIST_PATH}" 2>/dev/null \
    || echo "${HOME}/Library/Logs/gateway42/gateway.log")"

curl -fsS -o /dev/null --noproxy '*' --cacert "${TLS_DIR}/rootCA.pem" \
    --retry 10 --retry-delay 1 --retry-connrefused "${URL}/health" \
    || err "The gateway is set to HTTPS but ${URL}/health does not answer. See ${LOG_FILE_SET}"
ok "HTTPS is working"

echo ""
echo "────────────────────────────────────────"
echo " API base URL:  ${URL}/v1"
echo " Admin panel:   ${URL}"
echo " Install this root certificate on your other devices:"
echo "   ${TLS_DIR}/rootCA.pem"
echo " (see HTTPS_SETUP.md; never share rootCA-key.pem)"
echo ""
echo " If other devices cannot connect, allow gateway42 under"
echo " System Settings > Network > Firewall > Options."
echo "────────────────────────────────────────"
