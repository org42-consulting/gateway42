# HTTPS on the local network

Gateway42. serves HTTPS itself, with a certificate from a private certificate authority
created on the gateway Mac by [mkcert](https://github.com/FiloSottile/mkcert). Clients use:

```
https://<LocalHostName>.local:8443/v1
```

Nothing here depends on public DNS or a public certificate, and nothing has to be reachable
from the internet.

## Setup

On the Mac that runs the gateway (Homebrew is needed to install mkcert):

```bash
./install.sh        # build and install the service
./setup-https.sh    # certificate, HTTPS on port 8443, health check
```

macOS may ask for your password. The script ends by printing the base URL and the path of the
root certificate. `scutil --get LocalHostName` shows the name it uses.

The gateway now answers **only** HTTPS: change any client that still uses
`http://…:7000`.

## Trust the certificate on other devices

Copy `~/.gateway42/tls/rootCA.pem` from the gateway Mac to each device, once.

| Device | Steps |
|---|---|
| macOS | Open the file to add it to Keychain Access, open the certificate and set **Trust → Always Trust**. |
| iOS / iPadOS | AirDrop or mail the file, install the profile in **Settings**, then switch it on under **General → About → Certificate Trust Settings**. |
| Windows | In an administrator prompt: `certutil -addstore -f ROOT rootCA.pem` |
| Linux (Debian, Ubuntu) | `sudo cp rootCA.pem /usr/local/share/ca-certificates/gateway42.crt && sudo update-ca-certificates` |

Firefox keeps its own list: import the file under **Settings → Certificates**. Most Android
apps ignore certificates that a user installs.

## Point client programs at it

Some runtimes ignore the system's trusted certificates.

```bash
export NODE_EXTRA_CA_CERTS=/path/to/rootCA.pem   # Node.js
export SSL_CERT_FILE=/path/to/rootCA.pem         # Python (OpenAI and Anthropic SDKs)
export REQUESTS_CA_BUNDLE=/path/to/rootCA.pem    # Python requests
curl --cacert /path/to/rootCA.pem https://<LocalHostName>.local:8443/health
```

The two Python variables replace the default certificate list for that process, so a program
that also calls public HTTPS sites needs a bundle containing both.

## Renewal

Certificates last a little over two years. Run `./setup-https.sh` again to issue a new one;
devices that already trust the root need no change. Check the expiry date with:

```bash
openssl x509 -in ~/.gateway42/tls/cert.pem -noout -enddate
```

## Troubleshooting

- **Works on the Mac but not from other devices:** allow gateway42 under **System Settings →
  Network → Firewall → Options**. macOS may ask again after the gateway is rebuilt.
- **A `.local` name does not resolve** (common inside containers): use the Mac's IP address,
  `https://<ip>:8443`. The certificate covers the address the Mac had when the script ran, so
  run it again if that changed.
- **The gateway does not answer:** `tail -50 ~/Library/Logs/gateway42/gateway.log`

## Safety

- `rootCA-key.pem`, in the directory `mkcert -CAROOT` prints, must never leave the gateway
  Mac. Whoever holds it can impersonate any website to a device that trusts your root.
- Do not forward port 8443 on your router. The gateway is meant for the local network only.

## Going back to HTTP

In `~/Library/LaunchAgents/com.gateway42.service.plist`, remove `TLS_CERT` and `TLS_KEY` and set
`PORT`, then reload:

```bash
launchctl bootout gui/$(id -u)/com.gateway42.service
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.gateway42.service.plist
```
