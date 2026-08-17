#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: scripts/smoke-host.sh [--url http://127.0.0.1:7665] [--scope system] [--mutating]

Runs homelab-safe smoke checks for a Rookery host. By default this script only
inspects the local machine and optionally the Rookery HTTP API. It does not
start, stop, restart, edit, delete, pull, prune, or import workloads.

Options:
  --url URL       Probe a running Rookery instance. Authenticated installs may
                  return 401; that still proves the server is reachable.
  --token TOKEN   Bearer token for authenticated installs (or set
                  ROOKERY_SMOKE_TOKEN). Required for the /api/units systemctl
                  parity check on installs that require login; without it the
                  API checks are skipped with a warn.
  --scope SCOPE   Scope name to look for in /api/units output when --url is set.
                  Default: system.
  --mutating      Reserved for future destructive lifecycle checks. Currently
                  exits with an explanation instead of touching workloads.
  -h, --help      Show this help.
EOF
}

url=""
scope="system"
token=""
mutating=0

while [ "$#" -gt 0 ]; do
  case "$1" in
    --url)
      url="${2:-}"
      shift 2
      ;;
    --scope)
      scope="${2:-}"
      shift 2
      ;;
    --token)
      token="${2:-}"
      shift 2
      ;;
    --mutating)
      mutating=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

if [ "$mutating" -eq 1 ]; then
  cat >&2 <<'EOF'
--mutating is intentionally not implemented yet.

Rookery may already be managing real homelab workloads on this host, so this
script currently refuses to perform lifecycle or write-path checks. Use the
dogfood checklist in docs/DOGFOOD.md for explicit manual mutation tests.
EOF
  exit 2
fi

pass() { printf 'ok - %s\n' "$1"; }
warn() { printf 'warn - %s\n' "$1"; }
fail() { printf 'fail - %s\n' "$1" >&2; exit 1; }

tmpdir="$(mktemp -d)"
trap 'rm -rf "$tmpdir"' EXIT

# Every deployed Rookery requires auth (fresh data dirs bootstrap an admin),
# so the unauthenticated /api/units probe below returns 401 and the parity
# check is skipped unless a bearer token is supplied here or via
# ROOKERY_SMOKE_TOKEN. Viewer tokens suffice (read-only GET).
token="${token:-${ROOKERY_SMOKE_TOKEN:-}}"
curl_auth=()
if [ -n "$token" ]; then
  curl_auth=(-H "Authorization: Bearer $token")
fi

have() {
  command -v "$1" >/dev/null 2>&1
}

check_command() {
  if have "$1"; then
    pass "$1 is installed"
  else
    warn "$1 is not installed"
  fi
}

check_command systemctl
check_command journalctl
check_command podman
check_command git
check_command ssh

if have systemctl; then
  if systemctl is-system-running >/dev/null 2>&1; then
    pass "systemd reports system running"
  else
    state="$(systemctl is-system-running 2>/dev/null || true)"
    warn "systemd state is ${state:-unknown}"
  fi
fi

system_dir="/etc/containers/systemd"
user_dir="${XDG_CONFIG_HOME:-$HOME/.config}/containers/systemd"

if [ -d "$system_dir" ]; then
  count="$(find "$system_dir" -maxdepth 1 -type f \( -name '*.container' -o -name '*.pod' -o -name '*.network' -o -name '*.volume' -o -name '*.kube' -o -name '*.image' -o -name '*.build' \) 2>/dev/null | wc -l | tr -d ' ')"
  pass "$system_dir exists with $count Quadlet files"
else
  warn "$system_dir does not exist or is not readable"
fi

if [ -d "$user_dir" ]; then
  count="$(find "$user_dir" -maxdepth 1 -type f \( -name '*.container' -o -name '*.pod' -o -name '*.network' -o -name '*.volume' -o -name '*.kube' -o -name '*.image' -o -name '*.build' \) 2>/dev/null | wc -l | tr -d ' ')"
  pass "$user_dir exists with $count Quadlet files"
else
  warn "$user_dir does not exist or is not readable"
fi

if have podman; then
  if podman info >/dev/null 2>&1; then
    pass "podman info works"
  else
    warn "podman info failed for this user"
  fi
fi

quadlet_generator=""
for candidate in /usr/libexec/podman/quadlet /usr/lib/podman/quadlet; do
  if [ -x "$candidate" ]; then
    quadlet_generator="$candidate"
    break
  fi
done

if [ -n "$quadlet_generator" ]; then
  pass "quadlet generator found at $quadlet_generator"
else
  warn "quadlet generator not found at common Fedora/Debian paths"
fi

if [ -n "$url" ]; then
  if ! have curl; then
    warn "curl is not installed; skipping HTTP checks"
    exit 0
  fi

  auth_body="$tmpdir/auth.json"
  auth_status="$(curl -ksS -o "$auth_body" -w '%{http_code}' "$url/api/auth" || true)"
  case "$auth_status" in
    200)
      pass "$url/api/auth returned 200"
      ;;
    401|403)
      pass "$url/api/auth returned $auth_status; server is reachable and protected"
      ;;
    000)
      warn "$url/api/auth was not reachable"
      ;;
    *)
      warn "$url/api/auth returned HTTP $auth_status"
      ;;
  esac

  units_body="$tmpdir/units.json"
  units_status="$(curl -ksS "${curl_auth[@]}" -o "$units_body" -w '%{http_code}' "$url/api/units" || true)"
  case "$units_status" in
    200)
      pass "$url/api/units returned 200"
      if grep -q "\"scope\"[[:space:]]*:[[:space:]]*\"$scope\"" "$units_body"; then
        pass "units response includes scope '$scope'"
      else
        warn "units response did not include scope '$scope'"
      fi
      ;;
    401|403)
      pass "$url/api/units returned $units_status; login is required"
      ;;
    000)
      warn "$url/api/units was not reachable"
      ;;
    *)
      warn "$url/api/units returned HTTP $units_status"
      ;;
  esac

  # Systemd ground-truth parity: compare /api/units state against systemctl show.
  if [ "$units_status" = "200" ]; then
    if ! have python3; then
      warn "python3 not available; skipping systemctl parity check"
    elif ! have systemctl; then
      warn "systemctl not available; skipping parity check"
    else
      parity_tsv="$tmpdir/parity.tsv"
      if ! python3 - "$units_body" "$parity_tsv" <<'PY'
import json, sys
path = sys.argv[1]
out_path = sys.argv[2]
try:
  data = json.load(open(path))
except Exception:
  sys.exit(0)
units = data.get("units") or []
with open(out_path, "w") as out:
  for u in units:
    svc = (u.get("service") or "").strip()
    if not svc:
      continue
    scopeKind = (u.get("scopeKind") or "")
    scopeUser = (u.get("scopeUser") or "")
    active = (u.get("active") or "")
    sub = (u.get("sub") or "")
    load = (u.get("load") or "")
    out.write(f"{svc}\t{scopeKind}\t{scopeUser}\t{active}\t{sub}\t{load}\n")
PY
      then
        warn "parity check: python reader failed"
      elif [ ! -s "$parity_tsv" ]; then
        warn "parity check: no units with service field to compare"
      else
        parity_failed=0
        while IFS="$(printf '\t')" read -r svc scopeKind scopeUser apiActive apiSub apiLoad; do
          [ -z "$svc" ] && continue
          if ! printf '%s' "$svc" | grep -Eq '^[A-Za-z0-9_.@:\-]+$'; then
            warn "parity check: skipping invalid service name $svc"
            continue
          fi
          systemctl_args=""
          if [ "$scopeKind" = "rootless" ]; then
            current_user="$(id -un 2>/dev/null || true)"
            if [ -n "$scopeUser" ] && [ "$scopeUser" != "$current_user" ]; then
              if printf '%s' "$scopeUser" | grep -Eq '^[A-Za-z0-9_.-]+$'; then
                systemctl_args="--user --machine $scopeUser@.host"
              else
                warn "parity check: skipping invalid scopeUser $scopeUser for $svc"
                continue
              fi
            else
              systemctl_args="--user"
            fi
          fi
          # shellcheck disable=SC2086
          show_out="$(systemctl $systemctl_args show "$svc" --property=ActiveState,SubState,LoadState 2>/dev/null || true)"
          sysActive="$(printf '%s' "$show_out" | sed -n 's/^ActiveState=//p')"
          sysSub="$(printf '%s' "$show_out" | sed -n 's/^SubState=//p')"
          sysLoad="$(printf '%s' "$show_out" | sed -n 's/^LoadState=//p')"
          if [ "$apiActive" = "$sysActive" ] && [ "$apiSub" = "$sysSub" ] && [ "$apiLoad" = "$sysLoad" ]; then
            pass "$svc parity (active=$apiActive)"
          else
            # Allow one re-fetch to tolerate a transitioning unit.
            units_body2="$tmpdir/units2.json"
            curl -ksS "${curl_auth[@]}" -o "$units_body2" "$url/api/units" >/dev/null 2>&1 || true
            if have python3; then
              apiActive2="$(python3 - "$units_body2" "$svc" <<'PY2'
import json, sys
path, svc = sys.argv[1], sys.argv[2]
try:
  data=json.load(open(path))
  for u in data.get("units",[]):
    if u.get("service")==svc:
      print(u.get("active") or "", end="")
      break
except Exception:
  pass
PY2
)"
              apiSub2="$(python3 - "$units_body2" "$svc" <<'PY2'
import json, sys
path, svc = sys.argv[1], sys.argv[2]
try:
  data=json.load(open(path))
  for u in data.get("units",[]):
    if u.get("service")==svc:
      print(u.get("sub") or "", end="")
      break
except Exception:
  pass
PY2
)"
              apiLoad2="$(python3 - "$units_body2" "$svc" <<'PY2'
import json, sys
path, svc = sys.argv[1], sys.argv[2]
try:
  data=json.load(open(path))
  for u in data.get("units",[]):
    if u.get("service")==svc:
      print(u.get("load") or "", end="")
      break
except Exception:
  pass
PY2
)"
              if [ "$apiActive2" = "$sysActive" ] && [ "$apiSub2" = "$sysSub" ] && [ "$apiLoad2" = "$sysLoad" ]; then
                pass "$svc parity (active=$sysActive) after re-fetch"
                continue
              fi
              apiActive="$apiActive2"; apiSub="$apiSub2"; apiLoad="$apiLoad2"
            fi
            printf 'fail - %s mismatch (api active=%s sub=%s load=%s vs systemctl active=%s sub=%s load=%s)\n' "$svc" "$apiActive" "$apiSub" "$apiLoad" "$sysActive" "$sysSub" "$sysLoad" >&2
            parity_failed=1
          fi
        done < "$parity_tsv"
        if [ "$parity_failed" -ne 0 ]; then
          exit 1
        fi
      fi
    fi
  fi
fi

pass "non-destructive smoke checks complete"
