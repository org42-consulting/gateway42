# macOS Service Setup for Gateway42

Gateway42 can run as a persistent macOS LaunchAgent that starts automatically at login and restarts on crash.

It starts when the user who installed it logs in, not when the Mac boots. After a reboot the gateway is down until that user logs in.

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

After install, gateway42 is available at **http://localhost:4200**.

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
| Port | `4200` (HTTP) |

The service is configured with `KeepAlive: SuccessfulExit = false` — it restarts automatically on crash but stops cleanly when you use `launchctl stop`.

### Upgrading from port 7000

The default port used to be `7000`, which macOS's AirPlay Receiver also uses. `install.sh` keeps existing settings, so an installed gateway stays on `7000` until you change it:

```bash
plutil -replace EnvironmentVariables.PORT -string 4200 ~/Library/LaunchAgents/com.gateway42.service.plist
./install.sh
```

Then change the port in every client's base URL.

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

The installed service answers HTTPS and plain HTTP on the gateway's port out of the box, with a
certificate from the box's own certificate authority. Devices trust it once via
`http://<this-mac>:<port>/trust`; an organisation can install its own certificate in
Settings → HTTPS instead.

See **[HTTPS_SETUP.md](HTTPS_SETUP.md)** for the details.

---

## Troubleshooting

**Service fails to load:**
```bash
plutil -lint ~/Library/LaunchAgents/com.gateway42.service.plist
```

**The log repeats `bind: address already in use`:**

Another program has the gateway's port, so the gateway exits and launchd starts it again every 10 seconds. The `Gateway42 listening` line just before the error is written before the port is opened, so it does not mean the gateway is up. Find the program (with `sudo`, because it may belong to another user):

```bash
sudo lsof -nP -iTCP:4200 -sTCP:LISTEN
```

Stop that program, or give the gateway another `PORT` (see [Configuration](#configuration)). Once the port is free, the gateway comes up by itself within about 10 seconds.

**Port 7000 answers `403 Forbidden` with `Server: AirTunes`:**

That is macOS's AirPlay Receiver, not the gateway. [Move the gateway off port 7000](#upgrading-from-port-7000). Turning AirPlay Receiver off (System Settings → General → AirDrop & Handoff) only works if you do it in every account that is logged in, because the setting is per user and the port is shared by the whole Mac.

**Binary blocked by Gatekeeper (extended attribute `@` on binary):**
```bash
xattr -d com.apple.quarantine /usr/local/bin/gateway42
```
`install.sh` does this automatically, but if you copied the binary manually you may need to run it yourself.

**View raw launchd exit reason:**
```bash
launchctl list com.gateway42.service
# "LastExitStatus" non-zero = crashed or failed to start; check the log file
```
