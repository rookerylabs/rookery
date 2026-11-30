# Website, Companion App & Cloud Infrastructure Architecture

This document captures how Rookery's self-hosted control plane connects to a
future website (`rookerylabs.com`), offline licensing portal, and companion
apps — while keeping **unit files on disk as the single source of truth** and
never making cloud connectivity a requirement for workloads.

---

## 1. Progressive Delivery Roadmap

| Phase | Surface | Purpose | Infra Needed |
|---|---|---|---|
| **Phase 1 (Shipped)** | **Embedded PWA** + **QR Token Pairing** + **`/api/ws` Events** + **OpenAPI Spec** | Installable mobile/desktop app from any Rookery host, instant UI updates, and zero-friction Bearer token pairing. | None (self-hosted binary) |
| **Phase 2** | **Website + Interactive WASM Converter** | Acquisition & SEO wedge: landing page, Podman/Quadlet docs, copy-paste install script, and in-browser `podman run` / Compose → Quadlet converter powered by `dist/quadlet-convert.wasm`. | Static hosting (Cloudflare Pages / Netlify / GitHub Pages) |
| **Phase 3** | **Self-Service License Portal** | Monetize >3-node Enterprise fleets via Polar.sh / LemonSqueezy / Stripe webhooks issuing **offline-verifiable Ed25519 signed license keys**. | Lightweight webhook worker + DB (zero runtime dependency from self-hosted Rookery) |
| **Phase 4 (When Validated)** | **Native Companion App (Mobile / Desktop)** | Multi-instance switcher (homelab + VPS + work), biometric keychain storage, home-screen fleet/GPU widgets, and optional push relay for failed-unit notifications. | Existing `/api/*` + `/api/ws` + optional stateless APNs/FCM push relay |

---

## 2. Zero-Backend Website Quadlet Converter (WASM)

Build the WebAssembly artifact directly from Rookery's pure-Go `internal/convert` package:

```bash
make wasm
# Produces:
#   dist/quadlet-convert.wasm
#   dist/wasm_exec.js
```

Embed on any static website with zero backend server:

```html
<script src="/wasm_exec.js"></script>
<script>
  const go = new Go();
  WebAssembly.instantiateStreaming(fetch("/quadlet-convert.wasm"), go.importObject)
    .then(({ instance }) => {
      go.run(instance);
      // Kind: "run" | "compose" | "inspect"
      const res = JSON.parse(
        window.rookeryConvert("run", "podman run -d --name jellyfin -p 8096:8096 jellyfin/jellyfin:latest")
      );
      console.log(res.units, res.error);
    });
</script>
```

Because it compiles the exact same `internal/convert` Go code shipped inside Rookery, website conversions and in-app conversions never drift.

---

## 3. Companion App Pairing & Real-Time Contract

Rookery already exposes everything a thin native mobile (Expo/React Native, Flutter) or desktop (Qt Quick, Tauri) companion app needs:

1. **Pairing Flow (`rookery://pair`):**
   - Admin creates a scoped token in **Settings → Tokens** (`POST /api/tokens`).
   - Rookery renders a one-time client-side SVG QR code encoding:
     ```text
     rookery://pair?url=<encoded-origin>&token=<bearer-token>&name=<name>&role=<admin|viewer>
     ```
   - Companion app scans the QR code, verifies connectivity with `GET /api/auth` (`Authorization: Bearer <token>`), and stores the token in the OS Keychain / Keystore.
2. **Real-Time Updates (`GET /api/ws`):**
   - Companion app connects to `wss://<host>/api/ws` with `Authorization: Bearer <token>`.
   - Receives `hello`, `units.changed`, `resources.changed`, and `nodes.changed` envelopes to refresh views immediately without tight polling.
3. **API Contract:**
   - Canonical OpenAPI 3.1 schema lives in [docs/openapi.yaml](./openapi.yaml), usable with `openapi-typescript`, `oapi-codegen`, or `openapi-generator` to generate strongly-typed SDKs.

---

## 4. Offline-Verifiable Licensing Architecture (Website Portal)

To honor Rookery's self-hosted guarantees (never phoning home, never gating workload execution on a cloud outage):

- **Key format:** Compact base64url-encoded JSON payload + Ed25519 signature (`ROOKERY-1.<payload>.<sig>`), verified against a public key embedded in the Rookery binary.
- **Payload fields:** `{ "iss": "rookerylabs.com", "sub": "<org>", "plan": "enterprise", "nodes": 25, "iat": ..., "exp": ... }`.
- **Enforcement:** Soft-grace UX on node-limit overage — existing workloads and `systemctl` access are never interrupted.
