# HTTPS for the gateway on the local network

## Intent
Devices on the local network call the API over HTTPS. This Mac runs the gateway.
The gateway is deliberately not reachable from the internet.

**Non-goals:** public DNS, publicly trusted certificates, a reverse proxy, port 443.
**Anti-goal:** anything that needs a router port forward or exposes the gateway outside the LAN.

## Approaches
- **A. Private certificate authority (mkcert), TLS served by the gateway (chosen).**
  No internet or DNS dependency and no server code change. Each client device has
  to trust the root certificate once.
- **B. Let's Encrypt certificate for `gateway.org42.net`.** No device setup, but
  needs scriptable DNS (the domain is at Strato) and publishes the name and
  private address.
- **Caddy in front.** A second service, and the gateway would still answer plain
  HTTP on all interfaces.

## Design
Clients use `https://<LocalHostName>.local:8443` (OpenAI base URL: add `/v1`).

A new `setup-https.sh`, run after `./install.sh` and safe to run again:
1. Install `mkcert` with Homebrew if missing, then run `mkcert -install`
   (macOS asks for a password).
2. Issue a certificate into `~/.gateway42/tls/` for `<LocalHostName>.local`, the
   current LAN IP, `localhost` and `127.0.0.1`.
3. Copy the root certificate (never its key) to `~/.gateway42/tls/rootCA.pem`,
   ready to hand to other devices.
4. Set `PORT=8443`, `TLS_CERT` and `TLS_KEY` in the LaunchAgent plist, keeping
   all other settings, and reload the service.
5. Check `/health` over HTTPS with certificate verification on, and fail loudly
   if it does not answer.

`HTTPS_SETUP.md` is rewritten for this setup, replacing the Caddy and Cloudflare
guide. It covers trusting the root on macOS, iOS, Windows and Linux, pointing
Node and Python clients at it, and renewal (run the script again; certificates
last a little over two years). `README_SERVICE.md` is updated to match.

## Constraints and risks
- The gateway serves either HTTP or HTTPS, so existing `http://…:7000` clients
  must change their URL.
- `rootCA-key.pem` stays on this Mac. Anyone holding it can impersonate any site
  to devices that trust the root.
- A LAN IP change affects only clients that use the IP rather than the name.
- Clients that cannot resolve `.local` names (some containers) must use the IP.

## Left to the builder
Script wording, error handling and how the guide is laid out.
