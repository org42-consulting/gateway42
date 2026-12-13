# HTTPS for a Gateway42 box

A Gateway42 box serves **HTTPS and plain HTTP on the same port** (7000 by default), on the
customer's own network, with or without an internet connection:

```
https://<box>:7000/v1     encrypted
http://<box>:7000/v1      plain, still available
```

Nothing has to be installed on the box. On first start it creates its own certificate authority
(the *box CA*) and a server certificate, and renews that certificate by itself, also when the box
gets a different address.

## Why devices have to trust the box once

Publicly trusted certificates need an internet connection: to be issued, and to be renewed at
least every 200 days (100 days from March 2027, 47 days from 2029). A box that may run offline
cannot depend on that. So the box vouches for itself, and each device trusts the box CA once.
Organisations with their own CA skip that step entirely: see
[Certificate from your organisation](#certificate-from-your-organisation).

The box CA is **name-constrained**: it can only vouch for `localhost`, names ending in `.local`,
`.lan`, `.internal` or `.home.arpa`, and private addresses (`10/8`, `172.16/12`, `192.168/16`,
`100.64/10`, `127/8`, IPv6 `fc00::/7`). Devices that trust it do not trust it for anything else,
so even a stolen CA key cannot be used to impersonate a public website.

## Trust the box on a device

Open the **trust page** on the device, over plain HTTP:

```
http://<box>:7000/trust
```

Settings → HTTPS in the dashboard shows the address and a QR code for phones. The page opens the
steps for the device it is viewed on and offers:

| Device | Download | Then |
|---|---|---|
| iPhone, iPad | Profile (`gateway42.mobileconfig`) | Settings → General → VPN & Device Management → install; then **Settings → General → About → Certificate Trust Settings → switch on Gateway42 box CA**. Apps refuse the box until that switch is on. |
| Mac | Profile | Open it, then System Settings → General → Device Management → install (asks for your password). |
| Windows | Certificate (`gateway42-ca.crt`) | Install Certificate → Local Machine → Trusted Root Certification Authorities, or `certutil -addstore -f ROOT gateway42-ca.crt`. |
| Android | Certificate | Settings → Security → Encryption & credentials → Install a certificate → CA certificate. Many apps ignore user certificates; browsers accept them. |
| Linux | Certificate (`gateway42-ca.pem`) | `sudo cp gateway42-ca.pem /usr/local/share/ca-certificates/gateway42.crt && sudo update-ca-certificates` |
| Firefox | Certificate | Settings → Privacy & Security → Certificates → Import. |

Check the **fingerprint** the device shows against the one in Settings → HTTPS before you
install.

**The box itself is a device too.** A browser on the gateway's own Mac warns on
`https://localhost:7000` until that Mac trusts the box CA as well. Use the trust page there
like on any other Mac, or trust the CA from Terminal (macOS asks for your password):

```bash
security add-trusted-cert -r trustRoot -k ~/Library/Keychains/login.keychain-db ~/.gateway42/tls/box-ca.pem
```

`http://localhost:7000` works without this step.

**Managed devices**: distribute the same profile or certificate with your MDM or Group Policy.

**Developer tools** that ignore the system store:

```bash
export NODE_EXTRA_CA_CERTS=/path/to/gateway42-ca.pem   # Node.js
export SSL_CERT_FILE=/path/to/gateway42-ca.pem         # Python (OpenAI and Anthropic SDKs)
export REQUESTS_CA_BUNDLE=/path/to/gateway42-ca.pem    # Python requests
```

## Names and addresses

The box certificate covers `localhost`, the box's mDNS name (for example `ai-box.local`) and its
private addresses, and is reissued automatically when they change. Devices keep trusting it,
because the CA stays the same.

If the network's DNS gives the box another name, add it under Settings → HTTPS → *Extra names*.
It must end in `.local`, `.lan`, `.internal` or `.home.arpa`; for other names, use a certificate
from your organisation.

## Certificate from your organisation

If the organisation runs its own certificate authority (Active Directory Certificate Services, or
any other), its managed devices already trust it, and no device needs a step.

1. Settings → HTTPS → **Create signing request**. List the names and addresses clients will use.
   The private key is created on the box and never leaves it.
2. Send the request (`gateway42.csr`) to IT. A *Web Server* template is right; RSA 3072 keys are
   accepted by every enterprise CA.
3. Paste or choose the certificate IT returns and **Install certificate**. A chain is fine, in
   any order.

A certificate and key made elsewhere can be installed the same way: paste both.

Keep the validity at **825 days or less**: Apple devices refuse longer server certificates.
Settings shows a warning otherwise. When the organisation certificate expires or stops loading,
the box falls back to its own certificate and Settings says why; *Use the box certificate
instead* switches back on purpose.

## Moving an existing install to the box certificate

An install that set `TLS_CERT` and `TLS_KEY` (for example a mkcert certificate, or one from the
old `setup-https.sh`) keeps using that certificate after an upgrade: those variables override
the dashboard. To switch to the box certificate:

1. Back up the service settings, so the switch can be undone:

   ```bash
   mkdir -p ~/.gateway42/backup
   cp -p ~/Library/LaunchAgents/com.gateway42.service.plist ~/.gateway42/backup/
   ```

2. Remove the two variables and reinstall:

   ```bash
   plutil -remove EnvironmentVariables.TLS_CERT ~/Library/LaunchAgents/com.gateway42.service.plist
   plutil -remove EnvironmentVariables.TLS_KEY  ~/Library/LaunchAgents/com.gateway42.service.plist
   ./install.sh
   ```

   The log then shows `HTTPS certificate loaded source=box` with the names and addresses the
   certificate covers.

3. **Trust the box on every device that uses HTTPS**, including the gateway's own Mac (see
   [Trust the box on a device](#trust-the-box-on-a-device)). Devices that trusted the old
   certificate do not trust the box CA yet: until they do, browsers warn and apps refuse to
   connect. Plain HTTP keeps working in the meantime.

4. **Point clients at a name the box certificate covers**: `localhost`, the box's `.local` name,
   or its private address. A name in a public domain (`gateway.example.com`) is never covered:
   the box CA is not allowed to vouch for it. Use one of the covered names instead, or keep that
   name with a [certificate from your organisation](#certificate-from-your-organisation).

To undo the switch, copy the backed-up plist back to `~/Library/LaunchAgents/` and run
`./install.sh` again.

## When a device warns about the certificate

| What you see | Cause | Fix |
|---|---|---|
| Browser warning, or *"the certificate for this server is invalid"* in an app, on every name | The device does not trust the box CA (yet), for example right after moving to the box certificate | Trust the box on that device, including the gateway's own Mac |
| Warning on one name only, other names work | That name is not in the certificate | Use a covered name, or add it under *Extra names* (`.local`, `.lan`, `.internal`, `.home.arpa` only) |
| iPhone or iPad apps refuse, Safari works | The profile is installed but full trust is off | Settings → General → About → Certificate Trust Settings → switch on Gateway42 box CA |
| Worked before, fails after **Create a new box CA** | Devices trust the old CA | Trust the box again on every device |

The certificate a device receives can be checked from any machine with OpenSSL:

```bash
echo | openssl s_client -connect <box>:7000 -CAfile gateway42-ca.pem 2>/dev/null | grep "Verify return"
```

`Verify return code: 0 (ok)` means the box is fine and the device itself is missing the trust.

## Plain HTTP

Plain HTTP stays available on the same port. To stop serving it to other devices, clear
**Allow plain HTTP from other devices** in Settings → HTTPS. Other devices are then redirected
to HTTPS; the trust page stays reachable over plain HTTP, and requests from the box itself (the
inference engine, health checks) are always served.

## For operators

| Variable | Default | |
|---|---|---|
| `GW42_TLS` | `on` | `off` serves plain HTTP only. |
| `GW42_TLS_DIR` | `tls` beside the database directory | Box CA and managed certificates; `~/.gateway42/tls` for an `install.sh` service. |
| `TLS_CERT`, `TLS_KEY` | | A certificate managed outside the dashboard. Overrides it; replaced files are picked up within the hour. |

The box CA's private key is `box-ca-key.pem` in `GW42_TLS_DIR`. Back it up with the box's data
and never copy it anywhere else. If it may have leaked, Settings → HTTPS → **Create a new box
CA**; every device then has to trust the box again.

Do not forward the gateway's port on the router: the box is meant for the local network.
