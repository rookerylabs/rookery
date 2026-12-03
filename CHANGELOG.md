# Changelog

Rookery is currently pre-alpha. This file tracks human-written release notes;
GitHub release notes may include the full commit list.

## Unreleased

## v0.3.0-alpha - 2026-12-03

### Added

- **Control-plane mTLS, per-agent tokens, and native HTTPS**: Added
  `-agent-ca`, `-agent-cert`, and `-agent-key` for mTLS to `rookery-agent`
  nodes, per-agent Bearer tokens, and native TLS termination via `-tls-cert`
  and `-tls-key`.
- **Overlay mesh discovery (`/api/mesh`, `/api/mesh/config`)**: Auto-detects
  local overlay networks and integrates with Headscale/Tailscale, NetBird, and
  ZeroTier APIs to discover online mesh peers and onboard them as Agent or SSH
  nodes in one click from the Fleet UI.
- **Runtime agent management & SSH host-key pinning**: Add, refresh, and remove
  agent nodes at runtime without restarting Rookery; inspect and pin SSH
  host-key fingerprints; and extend agent parity to image updates, unused image
  pruning, Podman secrets, and backup/restore.
- **TOTP 2FA, node-scoped API tokens, and signed backup manifests**: Added
  RFC 6238 TOTP two-factor authentication for local accounts, API tokens scoped
  to specific fleet nodes, and strict SHA-256 + HMAC verification on backup
  manifests.
- **Recursive subdirectory Quadlets & Podman auto-update**: Added recursive
  subdirectory Quadlet discovery with stack and `AutoUpdate` badges in the UI,
  plus a `/api/auto-update` endpoint.
- **SLSA build provenance attestations**: Added build provenance attestations
  for release binaries and container images in CI, and updated `docs/openapi.yaml`
  and `rookery-agent-api` to `v0.9.0`.

### Changed

- **New Rookery brand identity**: Replaced the placeholder Noto Emoji seal with
  the custom geometric **Quadlet Pod Colony** pure-vector SVG logo (`assets/logo.svg`,
  `web/public/logo.svg`), regenerated `icon-192.png`, `icon-512.png`, and an
  opaque full-bleed `apple-touch-icon.png`, updated `theme-color` to `#0a1216`,
  and bumped the PWA shell cache to `rookery-shell-v2`.

## v0.2.0-alpha - 2026-11-30

### Added

- **Real-time WebSocket event broadcasts (`/api/ws`)**: Rookery now broadcasts
  `units.changed`, `resources.changed`, and `nodes.changed` envelopes to
  connected clients so open browser tabs and companion apps refresh immediately
  on mutations and failure transitions.
- **Installable PWA (`web/`)**: Added `manifest.webmanifest`, PNG icons
  (`192x192`, `512x512`, Apple touch icon), and a static-only service worker
  (`sw.js`, never caching `/api/*` or `/metrics`).
- **QR-code companion app pairing**: Minting a Bearer API token in Settings →
  Tokens now displays a one-time client-side SVG QR code and `rookery://pair`
  URI alongside the raw token.
- **Zero-backend WebAssembly Quadlet converter (`cmd/quadlet-wasm`)**: `make wasm`
  compiles Rookery's pure-Go `internal/convert` package to
  `dist/quadlet-convert.wasm` + `dist/wasm_exec.js` for embedding on static
  websites.
- **API & companion documentation**: Published OpenAPI 3.1 contract
  (`docs/openapi.yaml`) and website/licensing/companion architecture blueprint
  (`docs/WEBSITE_COMPANION_ARCHITECTURE.md`).
- **Security hardening**:
  - Persisted a random per-instance 32-byte server secret in `rookery.db`
    (`server_secrets`, schema v8) for share-link HMAC signing so OIDC-only
    deployments never share a static key.
  - Hardened OIDC SSO with S256 PKCE, cookie-bound state (Login CSRF defense),
    strict `email_verified: true` requirement for local account linking and
    `AdminUsers`, local-username collision prefixing, consistent JWKS refresh
    filtering, EC `IsOnCurve` & RSA ≥ 2048-bit validation, and trusted-proxy
    gating on `X-Forwarded-*` (`-trust-proxy-headers`).
  - Added immediate session revocation on user deletion, role demotion, admin
    password reset, and onboarding; per-IP login/password rate limiting; stdlib
    `crypto/pbkdf2`; Go `http.CrossOriginProtection` CSRF checks; baseline HTTP
    security headers (`CSP`, `X-Frame-Options`, `X-Content-Type-Options`,
    `Referrer-Policy`, `Cache-Control: no-store`); and graceful shutdown with
    `http.Server` timeouts and request body caps.
  - Eliminated SSH option injection (`--` before target + `rhost.ValidateTarget`),
    CLI flag injection (`--` in `systemctl` and remote `podman`, tightened
    `quadlet.CheckName`), Podman libpod API path traversal, backup/restore SQL
    column injection and gzip-bomb OOM (atomic `VACUUM INTO` snapshot + hardcoded
    column allowlists), registry `WWW-Authenticate` SSRF/credential leaks, and
    rootful user-directory symlink traversal (`os.OpenRoot`, `0600` unit files).
  - Updated Go toolchain/deps (`go 1.26`, `modernc.org/sqlite v1.63.0`,
    `rookery-agent-api v0.8.0`) and resolved all 8 npm security advisories
    (`npm audit`: 0 vulnerabilities).
- Dashboard host metrics strip now shows CPU, memory, disk, and network throughput (disk via `statvfs`, net via two-sample `/proc/net/dev` excluding loopback); ssh-remote and agent-backed nodes keep parity via `rookery-agent-api` v0.6.0 (`diskTotalBytes`/`diskAvailBytes`/`netRxBytesSec`/`netTxBytesSec`) delivered by the agent image rebuild (ghcr `latest`). Four-kind (` .container`/`.pod`/`.network`/`.volume`) systemctl parity is proven by `TestListUnitsFourKindSystemdParity` and `scripts/smoke-host.sh --url` comparing `/api/units` against `systemctl show`.
- WebSocket channel at `GET /api/ws` (JSON `hello`/`ping`/`pong` envelope, auth-gated via existing session/Bearer gate, 30s keepalive) as plumbing for later log/stats slices; SSE remains the current transport. Proven by Go handshake/protocol tests and a Playwright E2E that boots the real binary at 390×844, asserts no horizontal overflow and correct bottom-nav/sidebar visibility, and observes the live `hello` frame. Single-binary SPA serving is now regression-tested (`index.html` fallback and asset serving).
- rookery-agent connector: `-agents alias=url` (with a shared `-agent-token`)
  connects a per-host agent that serves every scope on its host — system plus
  each rootless user — with full read/write parity: units, lifecycle, logs,
  unit files, live stats, resources, host metrics, and GPUs.
- Live resources: the Networks, Volumes, and Images pages list the real
  podman objects in every scope's store (local rootful, local rootless served
  natively, and agent hosts), flagged managed/unmanaged and used/unused, with
  click-through inspect overlays including "used by", and delete for
  unmanaged objects.
- Node-scoped management: a node picker in the top bar scopes the dashboard,
  containers, pods, images, volumes, networks, sidebar counts, and actions
  (prune unused, update all) to one node; "All nodes" shows the whole fleet.
  Fleet rows gained a one-click "manage" shortcut, and the Resources page
  dropdown stays in sync with the global picker.
- "Prune unused" images across every node — local scopes natively, agent
  scopes via per-image delete — with per-scope error reporting, scopable to
  one node (`POST /api/images/prune?all=true&node=<id>`).
- Typed resource pages: Units split into Containers / Pods / Networks /
  Volumes / Images; the Updates page folded into Images.
- Fleet: add and remove ssh nodes at runtime from the UI (persisted in
  `rookery.db`), per-node display names and colors, node detail dialogs, and
  a context-aware "+ Add" that opens a guided create wizard with live Quadlet
  preview.
- Node metrics and GPU inventory for agent-backed nodes.
- Update-drift rows carry their node so they follow the node picker.
- CodeMirror editor with Quadlet key autocompletion, Ctrl+S save, and
  unsaved-changes guards.
- Validate-before-save now validates on the host that will run the unit
  (local, ssh, and agent via `POST /v1/units/{name}/validate` with read-only
  bind mounts of the generator dirs) and surfaces the exact generator
  diagnostic inline: structured `issues` (line/col/message, temp-path stripped),
  clickable issue list, CodeMirror line markers, and raw output preserved
  (collapsed when issues exist). Podman 4.x and 5.x output shapes are pinned
  by fixture tests; older agents without the endpoint visibly fall back to the
  control plane's generator with an upgrade warning.
- Safe apply: the editor's review dialog now diffs against a fresh disk read (rebase on concurrent edit with a "changed on disk" banner) and offers restart at the commit decision point (write → daemon-reload → restart). The atomic apply ordering and zero-loss fallback (reload/restart/git failure → file persisted + warning) are proven by automated tests across local, ssh-remote, and agent-backed areas, plus Playwright E2E on desktop and 390×844 mobile.
- Lifecycle contract hardening: enable/disable now takes effect identically on local, ssh-remote, and agent scopes — file rewrite → daemon-reload → podman generator applies `[Install]` (`WantedBy/RequiredBy/Alias/UpheldBy` per podman-systemd.unit(5); generated services are transient and cannot be `systemctl enable`d). Cheap post-transition action responses (no `Containers+Stats+Inspect` sweep) are applied immediately by the UI (sub-2s feedback, independent of the 5s poll), with `warnings` surfaced. Four-kind coverage (`.container/.pod/.network/.volume`) and `scripts/smoke-host.sh --mutating` (allowlist `rookery-smoke.*`) prove persistence via the wanted-by symlink and its generator recreation (boot-path proxy) plus disable cleanup.

### Fixed

- Viewer accounts can now sign out cleanly (`POST /api/logout` no longer
  returns `403 Forbidden`), and `GET /metrics` enforces mandatory first-login
  onboarding.
- Agent-backed scopes now route `POST /api/units/bulk-action` to the agent
  (passing Quadlet unit names) instead of local `systemd`, and
  `POST /api/units/{scope}/{name}/update` returns `400` cleanly instead of
  panicking.
- Web UI now defaults auth state fail-closed with an offline retry card, uses a
  real class-based React Error Boundary, neutralizes CSV formula prefixes in
  audit exports, validates hex node colors, strips `?share=` from the URL bar,
  deduplicates polling via React Context, and avoids reopening log SSE streams
  when toggling timestamps.
- Agent-backed nodes no longer report themselves as the local node, which
  leaked the local host's GPUs onto them and mislabeled them in node pickers.
- Local GPUs no longer leak onto remote nodes that report no metrics.
- Startup panic when agent-backed areas hit git/backup/update paths.
- Policy findings rendering.

## v0.1.0-alpha - 2026-07-08

### Added

- Added dark/light/auto theme switching, grouped sidebar navigation, and a
  more professional operations-console visual polish pass.
- Polished the Import page with source-type cards, clearer target-scope
  selection, and one-click sample input for command and compose imports.
- Added status-count filters and a persisted compact-density option to the
  Units list for faster operational scanning.
- Added severity and waiver-status filters to the Policy page so critical
  active findings stay easy to isolate as fleets grow.
- Clarified the Enterprise Free model in the license API, About panel, and
  docs: local users and SSO identities are unlimited; node scale is the
  commercial boundary.
- Added remaining-node and over-limit counts to the license API and Fleet /
  About displays for clearer Enterprise Free allowance visibility.
- Improved Settings → Users with account summary tiles, role/search filters,
  and setup-required badges for local accounts.
- Improved Settings → Audit with event summary tiles, actor/action/search
  filters, refresh control, and wrapped JSON details.
- Improved Updates with summary tiles and scope/status/search filters for
  checked image drift rows.
- Added an initial read-only edition/license status API and Settings/About
  display for the planned 3-node Enterprise Free model. Enforcement remains
  disabled in alpha.
- Added a read-only Fleet page and `/api/nodes` inventory endpoint that groups
  local and remote scopes into managed nodes.
- Added persistent Rookery-owned node labels in `rookery.db`, editable from
  the Fleet page by admins.
- Added label-derived node groups on the Fleet page and `GET /api/groups`.
- Added a read-only Policy page and `/api/policies` endpoint for risky
  Quadlet patterns such as `latest` tags, privileged containers, and
  unlabeled bind mounts.
- Added policy waivers with reasons, stored in `rookery.db`, plus waive /
  unwaive controls on the Policy page.
- Added a SQLite-backed audit log for admin mutations with a Settings →
  Audit view and `GET /api/audit`.
- Extended audit logging to setup, login, logout, onboarding, OIDC login, and
  share-link creation events.
- Added a Settings → Backup export and `GET /api/backup` tar.gz download for
  Rookery metadata and managed Quadlet files.
- Documented the alpha-readiness path and clarified that Quadlet files remain
  the workload source of truth while `rookery.db` stores local admin metadata.
- Added a non-destructive host smoke script for homelab validation.
- Added release checklist and tag-driven binary release workflow.

### Fixed

- Fixed Quadlet enable/disable actions to mutate the source unit's
  `[Install]` section instead of calling `systemctl enable` on generated
  services.
- Fixed agentless remote commands to run under `sh -c` so targets with
  non-POSIX login shells still work.
- Fixed remote rootless log retrieval by querying journal fields for the
  user unit instead of relying on `journalctl --user -u`.

### Upgrade Notes

- Existing Quadlet files remain the source of truth. Enabling or disabling a
  unit from Rookery now edits the unit file and runs `daemon-reload`, which is
  the persistent Quadlet model.
- Container installs that manage remote hosts need SSH credentials available
  inside the container.

### Known Limitations

- Rookery is an alpha and should sit behind your own TLS/reverse-proxy layer
  when exposed beyond localhost.
- Remote hosts are SSH-only and agentless; the target still needs sshd,
  Podman, systemd, and compatible permissions.
- SELinux bind-mount hints and podman secret management are local-host only.
- Containerized Rookery depends on host namespace and socket mounts for full
  lifecycle control; missing mounts degrade specific features rather than
  changing the underlying Quadlet files.
- Importers cover common `podman run`, compose, and existing-container cases
  and emit warnings for guessed or unsupported fields. Review generated units
  before saving them.

## Release Note Template

Use this shape when cutting a tag:

```md
## vX.Y.Z - YYYY-MM-DD

### Added

### Changed

### Fixed

### Upgrade Notes

### Known Limitations
```
