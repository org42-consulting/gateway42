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

After install, gateway42 is available at **http://localhost:7042**.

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
| Port | `7042` (HTTP) |

The service is configured with `KeepAlive: SuccessfulExit = false` — it restarts automatically on crash but stops cleanly when you use `launchctl stop`.

### Upgrading from port 7000

The default port used to be `7000`, which macOS's AirPlay Receiver also uses. `install.sh` keeps existing settings, so an installed gateway stays on `7000` until you change it:

```bash
plutil -replace EnvironmentVariables.PORT -string 7042 ~/Library/LaunchAgents/com.gateway42.service.plist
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

See the main [README.md](README.md#configuration) for all available variables, including `ADMIN_PASSWORD`, and others.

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

**View raw launchd exit reason:**
```bash
launchctl list com.gateway42.service
# "LastExitStatus" non-zero = crashed or failed to start; check the log file
```
