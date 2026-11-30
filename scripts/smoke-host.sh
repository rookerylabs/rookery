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
  --mutating      Run destructive lifecycle checks against a disposable unit
                  (rookery-smoke.*). Requires --url and a bearer token with
                  write access. The unit is created, exercised, and cleaned up.
  --insecure      Skip TLS certificate verification (for self-signed dev certs).
  -h, --help      Show this help.
EOF
}

url=""
scope="system"
token=""
mutating=0
insecure=0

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
    --insecure)
      insecure=1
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

pass() { printf 'ok - %s\n' "$1"; }
warn() { printf 'warn - %s\n' "$1"; }
fail() { printf 'fail - %s\n' "$1" >&2; exit 1; }

tmpdir="$(mktemp -d)"
chmod 700 "$tmpdir"
trap 'rm -rf "$tmpdir"' EXIT

# Every deployed Rookery requires auth (fresh data dirs bootstrap an admin),
# so the unauthenticated /api/units probe below returns 401 and the parity
# check is skipped unless a bearer token is supplied here or via
# ROOKERY_SMOKE_TOKEN. Viewer tokens suffice (read-only GET).
token="${token:-${ROOKERY_SMOKE_TOKEN:-}}"
curl_opts=(-sS)
if [ "$insecure" -eq 1 ]; then
  curl_opts+=(-k)
fi
curl_auth=()
if [ -n "$token" ]; then
  # Pass auth via a 0600 curl config file so the bearer token does not appear in ps/cmdline.
  curl_cfg="$tmpdir/curl-auth.cfg"
  (umask 077; printf 'header = "Authorization: Bearer %s"\n' "$token" > "$curl_cfg")
  curl_auth=(-K "$curl_cfg")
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
  auth_status="$(curl "${curl_opts[@]}" -o "$auth_body" -w '%{http_code}' "$url/api/auth" || true)"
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
  units_status="$(curl "${curl_opts[@]}" "${curl_auth[@]}" -o "$units_body" -w '%{http_code}' "$url/api/units" || true)"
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
          if ! printf '%s' "$svc" | grep -Eq '^[A-Za-z0-9][A-Za-z0-9_.@:\-]*$'; then
            warn "parity check: skipping invalid service name $svc"
            continue
          fi
          systemctl_args=()
          if [ "$scopeKind" = "rootless" ]; then
            current_user="$(id -un 2>/dev/null || true)"
            if [ -n "$scopeUser" ] && [ "$scopeUser" != "$current_user" ]; then
              if printf '%s' "$scopeUser" | grep -Eq '^[A-Za-z_][A-Za-z0-9_.-]*$'; then
                systemctl_args=(--user --machine "$scopeUser@.host")
              else
                warn "parity check: skipping invalid scopeUser $scopeUser for $svc"
                continue
              fi
            else
              systemctl_args=(--user)
            fi
          fi
          show_out="$(systemctl "${systemctl_args[@]}" show --property=ActiveState,SubState,LoadState -- "$svc" 2>/dev/null || true)"
          sysActive="$(printf '%s' "$show_out" | sed -n 's/^ActiveState=//p')"
          sysSub="$(printf '%s' "$show_out" | sed -n 's/^SubState=//p')"
          sysLoad="$(printf '%s' "$show_out" | sed -n 's/^LoadState=//p')"
          if [ "$apiActive" = "$sysActive" ] && [ "$apiSub" = "$sysSub" ] && [ "$apiLoad" = "$sysLoad" ]; then
            pass "$svc parity (active=$apiActive)"
          else
            # Allow one re-fetch to tolerate a transitioning unit.
            units_body2="$tmpdir/units2.json"
            curl "${curl_opts[@]}" "${curl_auth[@]}" -o "$units_body2" "$url/api/units" >/dev/null 2>&1 || true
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

# --- Mutating lifecycle checks (opt-in) ---
if [ "$mutating" -eq 1 ]; then
  if [ -z "$url" ]; then
    fail "--mutating requires --url"
  fi
  if [ -z "$token" ]; then
    fail "--mutating requires a bearer token (--token or ROOKERY_SMOKE_TOKEN)"
  fi
  if ! have curl; then
    fail "curl is required for --mutating"
  fi
  if ! have python3; then
    fail "python3 is required for --mutating"
  fi
  # Loud warning + allowlist: only rookery-smoke.* units are touched.
  smoke_allowlist="rookery-smoke"
  echo "WARN: --mutating will create, start/stop/restart, enable/disable, and delete $smoke_allowlist.* units in scope '$scope' via $url" >&2
  echo "WARN: Press Ctrl+C within 3s to abort..." >&2
  sleep 3

  api_action() {
    local name="$1" action="$2"
    curl "${curl_opts[@]}" "${curl_auth[@]}" -H "Content-Type: application/json" -X POST -d "{\"action\":\"$action\"}" "$url/api/units/$scope/$name/action" -o "$tmpdir/action.json" -w '%{http_code}' 2>/dev/null
  }
  api_put() {
    local name="$1" content="$2"
    local esc
    esc=$(python3 -c 'import json,sys; print(json.dumps(sys.argv[1]))' "$content")
    curl "${curl_opts[@]}" "${curl_auth[@]}" -H "Content-Type: application/json" -X PUT -d "{\"content\":$esc}" "$url/api/units/$scope/$name" -o "$tmpdir/put.json" -w '%{http_code}' 2>/dev/null
  }
  api_delete() {
    local name="$1"
    curl "${curl_opts[@]}" "${curl_auth[@]}" -X DELETE "$url/api/units/$scope/$name" -o "$tmpdir/delete.json" -w '%{http_code}' 2>/dev/null
  }
  api_get_unit() {
    local name="$1"
    curl "${curl_opts[@]}" "${curl_auth[@]}" "$url/api/units/$scope/$name" -o "$tmpdir/get.json" -w '%{http_code}' 2>/dev/null
  }
  # want is a comma-separated list of accepted states: `systemctl stop` of a
  # Quadlet container whose PID 1 ignores SIGTERM ends failed (podman
  # SIGKILLs after StopTimeout -> exit 137), not inactive — both prove the
  # action took effect.
  check_active() {
    local svc="$1" want="$2" out state
    out=$(systemctl show "$svc" --property=ActiveState 2>/dev/null || true)
    state=$(printf '%s' "$out" | sed -n 's/^ActiveState=//p')
    case ",$want," in
      *",$state,"*) pass "$svc ActiveState=$state" ;;
      *) fail "$svc ActiveState=$state, want one of: $want" ;;
    esac
  }
  check_active_user() {
    local svc="$1" want="$2" user="$3" out state
    if [ -n "$user" ]; then
      out=$(systemctl --user --machine "$user@.host" show "$svc" --property=ActiveState 2>/dev/null || systemctl --user show "$svc" --property=ActiveState 2>/dev/null || true)
    else
      out=$(systemctl --user show "$svc" --property=ActiveState 2>/dev/null || true)
    fi
    state=$(printf '%s' "$out" | sed -n 's/^ActiveState=//p')
    case ",$want," in
      *",$state,"*) pass "$svc (user) ActiveState=$state" ;;
      *) fail "$svc (user) ActiveState=$state, want one of: $want" ;;
    esac
  }
  # wants_member exits 0 iff <target>.Wants lists <svc>. The podman generator
  # applies [Install] (podman-systemd.unit(5)) by symlinking the unit into the
  # RUNTIME generator dir (/run[/user/$UID]/systemd/generator/<target>.wants/),
  # recreated at every daemon-reload and at boot — Wants membership is the
  # behavioral persists-across-reboots proof. Modern systemd reports
  # UnitFileState=generated (not enabled/disabled) for Quadlet-backed units,
  # so membership, not UnitFileState, is the reliable check.
  wants_member() {
    local svc="$1" target="$2" out
    out=$(systemctl $systemctl_show_args show "$target" --property=Wants 2>/dev/null || true)
    printf '%s' "$out" | tr ',' '\n' | grep -qw "$svc"
  }

  # Determine wants dir and service name
  smoke_container="rookery-smoke.container"
  smoke_service="rookery-smoke.service"
  smoke_content="[Container]
Image=docker.io/library/alpine:latest
Exec=sleep infinity
"
  # Detect scope kind and compute the enable target + wants dirs. The podman
  # generator materializes [Install] links in the runtime generator dir; the
  # persistent unit dir only holds links created by manual `systemctl enable`
  # (impossible for Quadlet units) or older setups, so both are accepted as
  # evidence but Wants membership is authoritative.
  is_system=1
  target="multi-user.target"
  persistent_wants_dir="/etc/systemd/system/multi-user.target.wants"
  gen_wants_dir="/run/systemd/generator/multi-user.target.wants"
  systemctl_show_args=""
  if [ "$scope" != "system" ]; then
    is_system=0
    target="default.target"
    systemctl_show_args="--user"
    persistent_wants_dir="$HOME/.config/systemd/user/default.target.wants"
    gen_wants_dir="/run/user/$(id -u)/systemd/generator/default.target.wants"
    # If Rookery reports scopeUser for this scope, prefer that; fetch via API
    units_tmp="$tmpdir/units_scope.json"
    curl "${curl_opts[@]}" "${curl_auth[@]}" -o "$units_tmp" "$url/api/units" >/dev/null 2>&1 || true
    detected_user=$(python3 - "$units_tmp" "$scope" <<'PYU'
import json,sys
path,scope=sys.argv[1],sys.argv[2]
try:
  data=json.load(open(path))
  for u in data.get("units",[]):
    if u.get("scope")==scope and u.get("scopeUser"):
      print(u.get("scopeUser"))
      break
except: pass
PYU
)
    if [ -n "$detected_user" ]; then
      if printf '%s' "$detected_user" | grep -Eq '^[A-Za-z_][A-Za-z0-9_.-]*$'; then
        persistent_wants_dir="/home/$detected_user/.config/systemd/user/default.target.wants"
      else
        fail "refusing invalid detected scopeUser from API: $detected_user"
      fi
    fi
  fi

  echo "mutating: exercising $smoke_container in scope $scope via $url" >&2

  # Create or overwrite the smoke unit
  echo "create $smoke_container..." >&2
  status=$(api_put "$smoke_container" "$smoke_content")
  if [ "$status" != "200" ]; then
    fail "PUT $smoke_container returned HTTP $status: $(cat "$tmpdir/put.json")"
  fi
  pass "created $smoke_container"

  # start -> active
  status=$(api_action "$smoke_container" "start")
  if [ "$status" != "200" ]; then fail "start $smoke_container returned $status: $(cat "$tmpdir/action.json")"; fi
  sleep 2
  if [ "$is_system" -eq 1 ]; then check_active "$smoke_service" "active"; else check_active_user "$smoke_service" "active" "${detected_user:-}"; fi

  # stop -> not active (inactive, or failed when the payload ignores SIGTERM
  # and is SIGKILLed — see check_active)
  status=$(api_action "$smoke_container" "stop")
  if [ "$status" != "200" ]; then fail "stop $smoke_container returned $status"; fi
  sleep 2
  if [ "$is_system" -eq 1 ]; then check_active "$smoke_service" "inactive,failed"; else check_active_user "$smoke_service" "inactive,failed" "${detected_user:-}"; fi

  # restart -> active
  status=$(api_action "$smoke_container" "restart")
  if [ "$status" != "200" ]; then fail "restart $smoke_container returned $status"; fi
  sleep 2
  if [ "$is_system" -eq 1 ]; then check_active "$smoke_service" "active"; else check_active_user "$smoke_service" "active" "${detected_user:-}"; fi

  # enable -> the generator applies [Install] during the daemon-reload that
  # follows the file rewrite: <target> must list the service in Wants (boot
  # runs the same generator, so this is the persists-across-reboots proof).
  status=$(api_action "$smoke_container" "enable")
  if [ "$status" != "200" ]; then fail "enable $smoke_container returned $status: $(cat "$tmpdir/action.json")"; fi
  sleep 1
  gen_link="$gen_wants_dir/$smoke_service"
  persist_link="$persistent_wants_dir/$smoke_service"
  if wants_member "$smoke_service" "$target"; then
    pass "enable: $target Wants $smoke_service (will start at boot)"
  else
    fail "enable: $target does not Wants $smoke_service (no generator link at $gen_link or $persist_link)"
  fi
  if [ -e "$gen_link" ]; then
    pass "enable: generator wants link $gen_link"
  elif [ -e "$persist_link" ]; then
    pass "enable: persistent wants link $persist_link"
  fi
  # Informational only: Quadlet-backed units report UnitFileState=generated on
  # modern systemd; Wants membership above is the authoritative state.
  ufs=$(systemctl $systemctl_show_args show "$smoke_service" --property=UnitFileState 2>/dev/null | sed -n 's/^UnitFileState=//p')
  pass "UnitFileState=$ufs (informational)"

  # boot-proxy check: remove the generator's wants link, daemon-reload, and
  # expect the generator to recreate it — boot runs the identical generator,
  # so recreation here is the persists-across-reboots evidence.
  boot_link=""
  if [ -e "$gen_link" ]; then
    boot_link="$gen_link"
  elif [ -e "$persist_link" ]; then
    boot_link="$persist_link"
  fi
  if [ -n "$boot_link" ]; then
    echo "boot-proxy: removing $boot_link then daemon-reload..." >&2
    rm -f "$boot_link"
    systemctl $systemctl_show_args daemon-reload 2>/dev/null || warn "daemon-reload failed"
    sleep 1
    if wants_member "$smoke_service" "$target" && { [ -e "$gen_link" ] || [ -e "$persist_link" ]; }; then
      pass "boot-proxy: generator recreated the wants link after daemon-reload (boot-path proxy)"
    else
      # Contract (ROOK-008 Step 6): stop and record the finding — explicit
      # symlink management would then be required in the enable path.
      fail "boot-proxy: generator did NOT recreate the wants link after daemon-reload (podman $(podman --version 2>/dev/null || echo unknown)); enable must fall back to explicit symlink management per task contract"
    fi
  else
    warn "boot-proxy: no wants link found to remove, skipping recreation check"
  fi

  # disable -> not wanted by the target and no wants link remains
  status=$(api_action "$smoke_container" "disable")
  if [ "$status" != "200" ]; then fail "disable $smoke_container returned $status"; fi
  sleep 1
  if wants_member "$smoke_service" "$target"; then
    fail "disable: $target still Wants $smoke_service"
  else
    pass "disable: $target no longer Wants $smoke_service"
  fi
  if [ -e "$gen_link" ] || [ -e "$persist_link" ]; then
    fail "disable: wants link still exists ($gen_link / $persist_link)"
  else
    pass "disable: wants links removed"
  fi

  # Exercise a non-container kind: .volume
  smoke_volume="rookery-smoke.volume"
  smoke_vol_service="rookery-smoke-volume.service"
  smoke_vol_content="[Volume]
"
  echo "mutating: exercising $smoke_volume..." >&2
  status=$(api_put "$smoke_volume" "$smoke_vol_content")
  if [ "$status" = "200" ]; then
    pass "created $smoke_volume"
    status=$(api_action "$smoke_volume" "start")
    if [ "$status" = "200" ]; then pass "start $smoke_volume ok"; else warn "start $smoke_volume returned $status"; fi
    status=$(api_action "$smoke_volume" "enable")
    if [ "$status" = "200" ]; then
      sleep 1
      vol_gen_link="$gen_wants_dir/$smoke_vol_service"
      vol_persist_link="$persistent_wants_dir/$smoke_vol_service"
      if wants_member "$smoke_vol_service" "$target" || [ -e "$vol_gen_link" ] || [ -e "$vol_persist_link" ]; then
        pass "$smoke_vol_service wanted by $target"
      else
        fail "$smoke_vol_service enable: not wanted by $target and no wants link exists"
      fi
    else
      warn "enable $smoke_volume returned $status"
    fi
    status=$(api_action "$smoke_volume" "disable")
    if [ "$status" = "200" ]; then pass "disable $smoke_volume ok"; else warn "disable $smoke_volume returned $status"; fi
    api_delete "$smoke_volume" >/dev/null 2>&1 || true
    pass "cleaned $smoke_volume"
  else
    warn "could not create $smoke_volume (HTTP $status), skipping volume smoke"
  fi

  # Cleanup container unit: stop if needed and delete
  api_action "$smoke_container" "stop" >/dev/null 2>&1 || true
  sleep 1
  status=$(api_delete "$smoke_container")
  if [ "$status" = "200" ]; then
    pass "deleted $smoke_container"
  else
    warn "delete $smoke_container returned $status"
  fi

  pass "mutating lifecycle checks complete"
  exit 0
fi

pass "non-destructive smoke checks complete"
