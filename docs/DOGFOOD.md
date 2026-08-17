# Dogfood Checklist

This checklist is for validating Rookery on real homelab hosts without
surprising existing workloads. Start with read-only checks, then do write-path
checks only against a disposable test unit or during a maintenance window.

## 1. Preflight

- Back up `ROOKERY_DATA_DIR` (`/etc/rookery` by default for rootful installs).
- Back up the managed Quadlet directories:
  `/etc/containers/systemd/` and each managed user's
  `~/.config/containers/systemd/`.
- Confirm how Rookery is installed: bare binary service, container Quadlet, or
  temporary development binary.
- Confirm whether access is local-only, reverse-proxied with TLS, or exposed
  some other way.
- Run the non-destructive smoke script:

```sh
scripts/smoke-host.sh --url http://127.0.0.1:7665
```

Authenticated installs may return `401` or `403` for API endpoints; that is
acceptable for reachability checks.

## 2. Read-Only UI Pass

- Sign in and confirm the dashboard loads without browser console errors.
- Confirm system and rootless scopes match the hosts/users you expect Rookery
  to manage.
- Open a running unit, stopped unit, and failed unit if available.
- Confirm logs render and follow mode can be started and stopped.
- Confirm host metrics load, including disk and network tiles on agent-backed nodes after upgrading the agent image (rookery-agent-api v0.6.0; `GET /v1/metrics` now serves `diskTotalBytes`/`diskAvailBytes`/`netRxBytesSec`/`netTxBytesSec`).
- Run the systemctl parity check: `scripts/smoke-host.sh --url http://127.0.0.1:7665 --token <viewer-token>`
  (or `ROOKERY_SMOKE_TOKEN`); every unit should print an `ok - <service> parity`
  line with zero `fail -` lines. Without a token the check is skipped, since
  every deployed install requires login.
- Confirm GPU panel behavior on hosts with and without GPUs.
- Confirm update checks report digest-pinned images as unable to drift.
- Confirm viewer accounts and share links cannot see secrets, users, or
  settings, and cannot run non-GET actions.

## 3. Import/Migration Pass

Use a disposable workload first, not a production service.

- Convert a representative `podman run` command and review warnings.
- Convert a representative compose file and review generated service ordering.
- Import one existing non-critical container and compare the generated Quadlet
  with `podman inspect`.
- Save the generated unit only after reviewing paths, ports, environment,
  secrets, SELinux labels, restart policy, and `WantedBy=`.
- Reboot or manually run `systemctl daemon-reload` plus the relevant start
  command to confirm the generated unit survives outside Rookery.

## 4. Write-Path Pass

Obviously-broken files are now blocked in the browser before any request, and server-side even when the host generator is missing (SSH + systemctl fallback unchanged — files on disk remain the truth).

Run this only against a disposable unit such as `rookery-smoke.container`.

- Create a new `.container` unit from the template.
- Validate without saving, then save without restart.
- Inspect the written file on disk.
- Start, stop, restart, enable, and disable the disposable unit from Rookery.
- Confirm the same lifecycle operations work from `systemctl`.
- Enable persistence: after `enable`, the enable target (`multi-user.target` system, `default.target` user) must list the service in its `Wants`, and the podman generator's wanted-by link must exist in the **runtime generator dir** — `/run/systemd/generator/<target>.wants/<name>` (system) or `/run/user/<uid>/systemd/generator/<target>.wants/<name>` (user) — recreated on every `daemon-reload` and at boot. Delete the link + `daemon-reload` and confirm the generator recreates it (boot-path proxy). `disable` must remove the link and drop the Wants membership. All four keys `WantedBy/RequiredBy/Alias/UpheldBy` are stripped on disable (podman-systemd.unit(5) — only these four are applied by the generator). Note: on modern systemd Quadlet-backed units report `UnitFileState=generated` (never `enabled`/`disabled`) — Wants membership is the reliable check. Verify with `scripts/smoke-host.sh --url http://127.0.0.1:7665 --mutating --token <admin-token>` (allowlist: `rookery-smoke.*` only, 3s abort window).
- Four-kind check: repeat start/enable/disable for one `.volume` or `.network` unit (e.g., `rookery-smoke.volume`) to prove non-container kinds end-to-end.
- Real-host findings (ROOK-008, n5air, podman 5.8.4): (1) the generator applies `[Install]` via the runtime generator wants dir — NOT `~/.config/systemd/user/default.target.wants/` — and `UnitFileState` stays `generated`, so the smoke asserts Wants membership + the runtime link; (2) stopping a container whose PID 1 ignores SIGTERM (e.g. `Exec=sleep infinity`) ends `failed` (podman SIGKILLs after StopTimeout, exit 137), not `inactive` — the smoke accepts both as "stopped"; (3) the generator DOES recreate the wants link after `daemon-reload` on this podman version, so the explicit symlink-management fallback is NOT implemented — if a future podman/systemd stops recreating it, the enable path must add that fallback and record the version here.
- Edit the unit, preview the diff, save with restart, and confirm logs update.
- Atomicity check: open the review dialog but close the browser before confirming; via SSH confirm the on-disk file is unchanged. After a save, confirm the file is never partial (atomic temp+rename).
- Fallback check: if a save returns a warning (e.g., `daemon-reload` failed), complete the apply over SSH with `systemctl daemon-reload` and confirm the file and service state match the UI's view.
- Delete the disposable unit and confirm the file is removed after
  `daemon-reload`.

## 5. Recovery Pass

- If `-git` is enabled, confirm save/delete operations create commits.
- View per-unit history, inspect a revision, and roll back the disposable unit.
- Confirm manual git commands still work in the Quadlet directory.
- Restart Rookery and confirm existing login sessions survive (they persist
  in `rookery.db`) while workloads keep running.
- Restore `ROOKERY_DATA_DIR` from backup on a test host and confirm accounts
  and settings return.

## 6. Remote Host Pass

- Configure one remote with `ROOKERY_REMOTES=alias=user@host`.
- Confirm the remote dashboard scope loads.
- Confirm remote validation uses the remote host's generator.
- Confirm agent validation uses the agent host's own generator (`POST /v1/units/{name}/validate` via the agent's `podman-system-generator --dryrun`); the agent container needs read-only bind mounts of `/usr/lib/systemd/system-generators`, `/usr/lib/systemd/user-generators`, `/usr/libexec/podman`, and `/usr/lib/podman` (missing source dirs auto-create as empty and the probe skips non-executables). If the agent's generator cannot exec (e.g. glibc mismatch), validation degrades to `Available=false` with the exec error — do not silently fall back to a vendored parser.
- Confirm every save (local, ssh, agent) validates on the host that will run the unit and surfaces the exact generator diagnostic inline (clickable issue list, CodeMirror line markers, raw output preserved); Podman 4.x vs 5.x output shapes are pinned by fixture tests. For older agents without `POST …/validate` (404/405), the control plane visibly falls back to its own generator and annotates `warning: agent does not support host validation (upgrade agent)` — upgrade the agent image to restore host-generator validation.
- Confirm remote logs and lifecycle work against a disposable unit.
- Confirm remote update checks and pulls work only when the remote user's
  Podman permissions allow them.
- For agent-backed hosts (`ROOKERY_AGENTS=alias=url` + `ROOKERY_AGENT_TOKEN`):
  confirm every scope on the host appears (system + rootless users), units
  list with live state, lifecycle/logs/edit work, and the Fleet row shows the
  host's metrics and GPUs.
- Use the topbar node picker to select each node in turn and confirm the
  dashboard, containers, images, volumes, and networks show only that node's
  objects; confirm "Prune unused" with a node selected touches only that node.

## 7. Exit Criteria For Public Alpha

- A real migration can be completed without SSH except for install and backup.
- A disposable write-path unit passes create, edit, validate, lifecycle, logs,
  rollback, and delete.
- A fresh install and an upgrade from `users.json` to `rookery.db` are both
  documented and tested.
- The known limitations in the README match observed behavior.
- Any production-impacting issues found during dogfooding are either fixed or
  explicitly listed before announcement.
