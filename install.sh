#!/bin/bash
# install.sh — Install gateway42 as a macOS LaunchAgent service
# Usage:
#   ./install.sh           — build and install / update (keeps existing settings)
#   ./install.sh uninstall — stop and remove the service

set -euo pipefail

LABEL="com.gateway42.service"
BINARY_NAME="gateway42"
INSTALL_DIR="/usr/local/bin"
BINARY_SRC="$(cd "$(dirname "$0")" && pwd)/${BINARY_NAME}"
BINARY_DEST="${INSTALL_DIR}/${BINARY_NAME}"
DATA_DIR="${HOME}/.gateway42"
DB_DIR="${DATA_DIR}/db"
LOG_DIR="${HOME}/Library/Logs/gateway42"
PLIST_DIR="${HOME}/Library/LaunchAgents"
PLIST_PATH="${PLIST_DIR}/${LABEL}.plist"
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

# plist_env NAME DEFAULT — an environment variable from the installed plist
plist_env() {
    plutil -extract "EnvironmentVariables.$1" raw -o - "${PLIST_PATH}" 2>/dev/null || echo "$2"
}

# ── uninstall ─────────────────────────────────────────────────────────────────
if [[ "${1:-}" == "uninstall" ]]; then
    echo "Uninstalling gateway42 service..."
    if service_loaded; then
        info "Stopping and unloading service..."
        stop_service
        ok "Service stopped"
    else
        warn "Service was not loaded"
    fi
    [[ -f "${PLIST_PATH}" ]]   && rm "${PLIST_PATH}"   && ok "Removed ${PLIST_PATH}"
    [[ -f "${BINARY_DEST}" ]]  && rm "${BINARY_DEST}"  && ok "Removed ${BINARY_DEST}"
    echo ""
    echo "Uninstall complete. Data directory preserved at: ${DATA_DIR}"
    echo "To also remove data:  rm -rf ${DATA_DIR} ${LOG_DIR}"
    exit 0
fi

# ── install ───────────────────────────────────────────────────────────────────
echo "Installing gateway42..."
echo ""

# An existing plist is kept, so it has to be usable. Checked first, while the
# old service is still running.
if [[ -f "${PLIST_PATH}" ]]; then
    plutil -lint -s "${PLIST_PATH}" \
        || err "${PLIST_PATH} is not valid. Fix it, or delete it to start from the defaults."
fi

# 1. Build the binary. Always, so that a leftover build is never installed in
#    place of the current source. A failure here leaves the running service alone.
command -v go &>/dev/null || err "Go is not installed. Install Go first: https://go.dev/dl/"
info "Building ${BINARY_NAME}..."
(cd "$(dirname "$0")" && go build -o "${BINARY_NAME}" .) \
    || err "Build failed. Check Go errors above."
ok "Build succeeded"

# 2. Copy binary to /usr/local/bin (may require sudo)
if [[ -w "${INSTALL_DIR}" ]]; then
    cp "${BINARY_SRC}" "${BINARY_DEST}"
else
    info "Installing to ${INSTALL_DIR} requires sudo..."
    sudo cp "${BINARY_SRC}" "${BINARY_DEST}"
    sudo chmod 755 "${BINARY_DEST}"
fi

# Remove quarantine attribute if present (set by macOS on downloaded/copied binaries)
xattr -d com.apple.quarantine "${BINARY_DEST}" 2>/dev/null || true
ok "Binary installed at ${BINARY_DEST}"

# 3. Create data directories
mkdir -p "${DB_DIR}" "${LOG_DIR}" "${PLIST_DIR}"
ok "Data directories ready"

# 4. Stop existing service if running
if service_loaded; then
    info "Stopping existing service..."
    stop_service
fi

# 5. Write plist (absolute paths — launchd does not expand ~ or $HOME). Only
#    when there is none: it holds the user's settings, such as TLS_CERT.
if [[ -f "${PLIST_PATH}" ]]; then
    ok "Existing settings kept: ${PLIST_PATH}"
else
cat > "${PLIST_PATH}" << PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>${LABEL}</string>

    <key>ProgramArguments</key>
    <array>
        <string>${BINARY_DEST}</string>
    </array>

    <key>EnvironmentVariables</key>
    <dict>
        <key>GW42_DB_PATH</key>
        <string>${DB_DIR}/gateway.db</string>
        <key>LOG_FILE</key>
        <string>${LOG_DIR}/gateway.log</string>
        <key>PORT</key>
        <string>7000</string>
        <key>LOG_LEVEL</key>
        <string>INFO</string>
    </dict>

    <key>WorkingDirectory</key>
    <string>${DATA_DIR}</string>

    <key>StandardOutPath</key>
    <string>${LOG_DIR}/gateway.log</string>

    <key>StandardErrorPath</key>
    <string>${LOG_DIR}/gateway.log</string>

    <key>RunAtLoad</key>
    <true/>

    <!-- Restart automatically if the process exits unexpectedly -->
    <key>KeepAlive</key>
    <dict>
        <key>SuccessfulExit</key>
        <false/>
    </dict>

    <!-- Throttle rapid restart loops (seconds) -->
    <key>ThrottleInterval</key>
    <integer>10</integer>
</dict>
</plist>
PLIST

ok "Plist written to ${PLIST_PATH}"
fi

PORT_SET="$(plist_env PORT 7000)"
LOG_SET="$(plist_env LOG_FILE "${LOG_DIR}/gateway.log")"
# HTTPS is on unless the plist switches it off; plain HTTP answers on the
# same port either way.
SCHEME=https
[[ "$(plist_env GW42_TLS on)" == "off" ]] && SCHEME=http
info "  DB    → $(plist_env GW42_DB_PATH "${DB_DIR}/gateway.db")"
info "  Logs  → ${LOG_SET}"

# 6. Load the service
launchctl bootstrap "${DOMAIN}" "${PLIST_PATH}" \
    || err "Failed to load service. Check the plist with: plutil -lint ${PLIST_PATH}"

ok "Service loaded"
echo ""
echo "────────────────────────────────────────"
echo " gateway42 is running on port ${PORT_SET}"
echo " Admin panel: ${SCHEME}://localhost:${PORT_SET}"
echo ""
echo " Manage the service:"
echo "   Status:  launchctl print ${DOMAIN}/${LABEL}"
echo "   Logs:    tail -f ${LOG_SET}"
echo "   Restart: launchctl kickstart -k ${DOMAIN}/${LABEL}"
echo "   Stop:    launchctl bootout ${DOMAIN}/${LABEL}"
echo "   Start:   launchctl bootstrap ${DOMAIN} ${PLIST_PATH}"
echo "   Remove:  ./install.sh uninstall"
echo "────────────────────────────────────────"
