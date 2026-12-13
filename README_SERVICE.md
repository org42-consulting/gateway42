# macOS Service Setup for Gateway42

Gateway42 can run as a persistent macOS LaunchAgent that starts automatically at login and restarts on crash.

## Install

```bash
./install.sh
```

That's it. The script handles everything:

- Builds the binary from the current source (`go build`, so Go must be installed)
- Installs it to `/usr/local/bin/gateway42`
- Creates data directories: `~/.gateway42/db/` and `~/Library/Logs/gateway42/`
- Writes a LaunchAgent plist to `~/Library/LaunchAgents/com.gateway42.service.plist`, or keeps the one that is there
- Loads and starts the service

After install, gateway42 is available at **http://localhost:7000**.

To update, pull the new source and run `./install.sh` again. Your settings in the plist are kept. To go back to the default settings, delete the plist before running it.

## Service Management

```bash
# Check status (PID and last exit code)
launchctl list com.gateway42.service

# Follow live logs
tail -f ~/Library/Logs/gateway42/gateway.log

# Stop the service
launchctl stop com.gateway42.service

# Start the service
launchctl start com.gateway42.service

# Restart
launchctl stop com.gateway42.service && launchctl start com.gateway42.service
```

## Uninstall

```bash
./install.sh uninstall
```

Removes the binary (`/usr/local/bin/gateway42`) and the plist, including any settings you added to it. Data is preserved at `~/.gateway42/` and `~/Library/Logs/gateway42/`.

To also remove data:

```bash
rm -rf ~/.gateway42 ~/Library/Logs/gateway42
```

## Service Details

| Item | Path |
| ---- | ---- |
| Binary | `/usr/local/bin/gateway42` |
| Plist | `~/Library/LaunchAgents/com.gateway42.service.plist` |
| Database | `~/.gateway42/db/gateway.db` |
| Logs | `~/Library/Logs/gateway42/gateway.log` |
| Port | `7000` (HTTP) |

The service is configured with `KeepAlive: SuccessfulExit = false` — it restarts automatically on crash but stops cleanly when you use `launchctl stop`.

## Configuration

Environment variables are set inside the plist under `EnvironmentVariables`. Edit the plist to change them:

```bash
nano ~/Library/LaunchAgents/com.gateway42.service.plist
```

Then reload:

```bash
launchctl bootout gui/$(id -u) ~/Library/LaunchAgents/com.gateway42.service.plist
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.gateway42.service.plist
```

See the main [README.md](README.md#configuration) for all available variables, including `ADMIN_PASSWORD`, `TLS_CERT`/`TLS_KEY` for HTTPS, and others.

## HTTPS

The installed service answers HTTPS and plain HTTP on port 7000 out of the box, with a
certificate from the box's own certificate authority. Devices trust it once via
`http://<this-mac>:7000/trust`; an organisation can install its own certificate in
Settings → HTTPS instead.

This Mac is a device too: its browser warns on `https://localhost:7000` until it trusts the box
CA. Open `http://localhost:7000/trust`, or run:

```bash
security add-trusted-cert -r trustRoot -k ~/Library/Keychains/login.keychain-db ~/.gateway42/tls/box-ca.pem
```

An older install that set `TLS_CERT`/`TLS_KEY` in the plist keeps that certificate after an
upgrade. To move it to the box certificate, see
[Moving an existing install](HTTPS_SETUP.md#moving-an-existing-install-to-the-box-certificate).

See **[HTTPS_SETUP.md](HTTPS_SETUP.md)** for the details.

---

## Troubleshooting

**Service fails to load:**
```bash
plutil -lint ~/Library/LaunchAgents/com.gateway42.service.plist
```

**Binary blocked by Gatekeeper (extended attribute `@` on binary):**
```bash
xattr -d com.apple.quarantine /usr/local/bin/gateway42
```
`install.sh` does this automatically, but if you copied the binary manually you may need to run it yourself.

**Browser or app warns about the certificate:**
The device does not trust the box CA yet, or uses a name the certificate does not cover. See
[When a device warns about the certificate](HTTPS_SETUP.md#when-a-device-warns-about-the-certificate).

**View raw launchd exit reason:**
```bash
launchctl list com.gateway42.service
# "LastExitStatus" non-zero = crashed or failed to start; check the log file
```
