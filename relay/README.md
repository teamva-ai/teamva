# Teamva E2E Relay (`teamva-relay`, Rust)

Standalone, stateless **End-to-End Encrypted (E2E) blind relay server** and **native local E2E client proxy**, deployable as a single binary or via Docker.

## Security Model

- End-to-end encryption uses **X25519 ephemeral key exchange + Pre-Shared Pairing Passphrase (PSK mutual authentication) + HKDF-SHA256 + AES-256-GCM** (per-direction nonces, AAD bound to `tunnel_id:client_id:seq`, strictly monotonic sequence numbers for replay protection).
- The relay server blindly forwards opaque ciphertext frames by `tunnel_id` / `client_id` and never sees plaintext business data, source code, prompts, cookies, or session tokens.
- Even if an external computer has a hostile root CA certificate installed for HTTPS MITM inspection, the proxy cannot decrypt or forge E2E frames. Using the native `teamva-relay client` local proxy (or an offline copy of `portal.html`) also defends against active MITM tampering of web assets.

## 1. Deploy the Relay Server (Public Host)

### Option A: Docker Compose

```bash
cd relay
TEAMVA_RELAY_HOST_TOKEN="your-host-register-token" docker compose up -d --build
```

To let external browsers open the full Teamva workbench directly at `https://<relay>/relay`, mount the built `web/dist` directory and set `TEAMVA_RELAY_WEB_DIR=/web-dist` in `docker-compose.yml`.

### Option B: Single Binary

```bash
cd relay
cargo build --release
./target/release/teamva-relay serve \
  --listen 0.0.0.0:8443 \
  --token "your-host-register-token" \
  --web-dir ../web/dist
```

## 2. Configure Your Local Teamva Host

Open **Settings → E2E Relay** in your local Teamva workbench and configure:
- Public relay URL (e.g. `wss://relay.example.com:8443` or `ws://<public-ip>:8443`)
- Tunnel ID (e.g. `my-home-teamva`)
- Host registration token (if the relay runs with `--token`)
- E2E pairing passphrase (stored locally in a `0600` file, never sent to the relay)

## 3. Connect from an External Computer

### Option A: Native Local E2E Proxy (Highest Security, Immune to Hostile CA MITM)

```bash
./teamva-relay client \
  --relay ws://<public-ip>:8443 \
  --tunnel my-home-teamva \
  --passphrase "your-e2e-passphrase" \
  --listen 127.0.0.1:41721
```

Then open `http://127.0.0.1:41721` in your browser or Teamva desktop app.

### Option B: Direct Browser Access

Open `https://<relay-host>:8443/relay?tunnel=my-home-teamva` (when `--web-dir` is enabled) or `https://<relay-host>:8443/` (built-in minimal portal) and enter your Tunnel ID and E2E pairing passphrase. All encryption runs locally in browser WebCrypto.
