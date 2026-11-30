// Package rhost runs Rookery's operations on remote hosts over plain ssh —
// the PRD's agentless multi-host model: nothing to install or babysit on
// the target beyond an SSH server and Podman. Every operation is a single
// ssh invocation wrapping a POSIX shell script; file transfer rides stdin.
package rhost

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/rookerylabs/rookery/internal/hostinfo"
)

var (
	sshTargetRe = regexp.MustCompile(`^([A-Za-z0-9._-]+@)?([A-Za-z0-9][A-Za-z0-9._-]*|\[[0-9A-Fa-f:]+\])(:[0-9]{1,5})?$`)
)

// ValidateTarget checks that an SSH target is a safe host or user@host spec
// (never starting with '-' or containing whitespace/control characters).
func ValidateTarget(target string) error {
	target = strings.TrimSpace(target)
	if target == "" {
		return fmt.Errorf("empty ssh target")
	}
	if strings.HasPrefix(target, "-") || !sshTargetRe.MatchString(target) {
		return fmt.Errorf("invalid ssh target %q", target)
	}
	return nil
}

func sanitizedEnv() []string {
	var out []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "ROOKERY_") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func validImageArg(image string) error {
	image = strings.TrimSpace(image)
	if image == "" || strings.HasPrefix(image, "-") || strings.ContainsAny(image, " \t\r\n") {
		return fmt.Errorf("invalid image reference %q", image)
	}
	return nil
}

// SSHCommand is the ssh invocation prefix. BatchMode keeps a missing key or
// password prompt from hanging the server. Tests point this at a shim.
var SSHCommand = []string{
	"ssh",
	"-o", "BatchMode=yes",
	"-o", "ConnectTimeout=8",
}

// Quote single-quotes s for a POSIX shell.
func Quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// QuoteArgv renders argv as one shell-safe command string — ssh joins its
// remote-command arguments with spaces and hands them to the remote shell,
// so quoting is on us.
func QuoteArgv(argv []string) string {
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = Quote(a)
	}
	return strings.Join(quoted, " ")
}

// Script renders argv for remote execution. userSession additionally
// exports the environment a user-manager command (systemctl --user,
// journalctl --user) needs in a non-interactive ssh session; the target
// user should have lingering enabled (loginctl enable-linger).
func Script(userSession bool, argv []string) string {
	s := QuoteArgv(argv)
	if userSession {
		return `export XDG_RUNTIME_DIR="/run/user/$(id -u)"; export DBUS_SESSION_BUS_ADDRESS="unix:path=$XDG_RUNTIME_DIR/bus"; ` + s
	}
	return s
}

// Argv builds the full local ssh invocation that runs script on target.
// Placing "--" before target ensures OpenSSH never parses target as an option.
func Argv(target, script string) []string {
	out := append([]string{}, SSHCommand...)
	return append(out, "--", target, "sh", "-c", Quote(script))
}

// Error is a failed remote execution. ssh reserves exit code 255 for
// transport failures (unreachable host, auth), so callers can tell "the
// command failed over there" from "we never got there".
type Error struct {
	Target   string
	ExitCode int
	Stderr   string
}

func (e *Error) Error() string {
	msg := e.Stderr
	if msg == "" {
		msg = fmt.Sprintf("exit code %d", e.ExitCode)
	}
	return fmt.Sprintf("ssh %s: %s", e.Target, msg)
}

// Transport reports whether the failure was reaching the host at all.
func (e *Error) Transport() bool { return e.ExitCode == 255 || e.ExitCode == -1 }

// Run executes script on target. stdin, when non-nil, is piped to the
// remote command. Output is the remote stdout; a non-zero remote exit
// returns an *Error carrying remote stderr and the exit code.
func Run(ctx context.Context, target, script string, stdin []byte) (string, error) {
	if err := ValidateTarget(target); err != nil {
		return "", err
	}
	argv := Argv(target, script)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = sanitizedEnv()
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		code := -1
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return stdout.String(), &Error{Target: target, ExitCode: code, Stderr: msg}
	}
	return stdout.String(), nil
}

// ReadFile reads a remote file.
func ReadFile(ctx context.Context, target, p string) ([]byte, error) {
	out, err := Run(ctx, target, "cat -- "+Quote(p), nil)
	return []byte(out), err
}

// WriteFileAtomic writes data to a remote path via temp file + rename, the
// same never-half-written guarantee the local writer gives the generator.
func WriteFileAtomic(ctx context.Context, target, p string, data []byte) error {
	dir := path.Dir(p)
	script := fmt.Sprintf(
		`d=%s && mkdir -p -- "$d" && t=$(mktemp "$d/.rookery-XXXXXX") && trap 'rm -f -- "$t"' EXIT && cat > "$t" && chmod 600 -- "$t" && mv -- "$t" %s && trap - EXIT`,
		Quote(dir), Quote(p))
	_, err := Run(ctx, target, script, data)
	return err
}

// Remove deletes a remote file.
func Remove(ctx context.Context, target, p string) error {
	_, err := Run(ctx, target, "rm -- "+Quote(p), nil)
	return err
}

// Exists reports whether a remote regular file exists. The script exits 0
// either way, so a returned error means transport trouble, not absence.
func Exists(ctx context.Context, target, p string) (bool, error) {
	out, err := Run(ctx, target, fmt.Sprintf(`if [ -f %s ]; then echo yes; else echo no; fi`, Quote(p)), nil)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) == "yes", nil
}

// ReadDirFiles fetches every regular file in a remote directory in ONE ssh
// round trip (a per-file fetch would make the dashboard unusable over
// WAN latency). Entries are separated by a per-call random token, so file
// content cannot forge a boundary. A missing directory yields an empty map.
func ReadDirFiles(ctx context.Context, target, dir string) (map[string][]byte, error) {
	tokenBytes := make([]byte, 16)
	if _, err := rand.Read(tokenBytes); err != nil {
		return nil, err
	}
	token := "ROOKERY-" + hex.EncodeToString(tokenBytes)
	script := fmt.Sprintf(
		`if [ -d %s ] && [ ! -L %s ]; then for f in %s/*; do [ -f "$f" ] && [ ! -L "$f" ] || continue; case "$f" in *.container|*.pod|*.network|*.volume|*.kube|*.image|*.build) printf '\n%s %%s\n' "$f"; head -c 1048576 -- "$f" ;; esac; done; fi`,
		Quote(dir), Quote(dir), Quote(dir), token)
	out, err := Run(ctx, target, script, nil)
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	for _, chunk := range strings.Split(out, "\n"+token+" ")[1:] {
		name, content, ok := strings.Cut(chunk, "\n")
		if !ok {
			continue
		}
		files[name] = []byte(content)
	}
	return files, nil
}

// SortedNames returns the map keys ordered, for deterministic listings.
func SortedNames(files map[string][]byte) []string {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// ImageDigests returns the RepoDigests the remote host's podman stores for
// image — the remote counterpart of the local Podman API lookup that drives
// update checks.
func ImageDigests(ctx context.Context, target string, userSession bool, image string) ([]string, error) {
	if err := validImageArg(image); err != nil {
		return nil, err
	}
	script := Script(userSession, []string{
		"podman", "image", "inspect", "--format", "{{range .RepoDigests}}{{println .}}{{end}}", "--", image})
	out, err := Run(ctx, target, script, nil)
	if err != nil {
		return nil, err
	}
	var digests []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			digests = append(digests, l)
		}
	}
	return digests, nil
}

// PullImage pulls image on the remote host.
func PullImage(ctx context.Context, target string, userSession bool, image string) error {
	if err := validImageArg(image); err != nil {
		return err
	}
	_, err := Run(ctx, target, Script(userSession, []string{"podman", "pull", "-q", "--", image}), nil)
	return err
}

func Metrics(ctx context.Context, target string) (hostinfo.Metrics, error) {
	script := `python3 - <<'PY'
import json, os, platform, time
m={"hostname":platform.node(),"kernel":platform.release(),"cores":os.cpu_count() or 0,"cpuPct":-1,"load1":0,"memTotalKb":0,"memAvailKb":0,"uptimeSeconds":0,"diskTotalBytes":0,"diskAvailBytes":0,"netRxBytesSec":-1,"netTxBytesSec":-1}
try:
  m["load1"]=float(open("/proc/loadavg").read().split()[0])
except Exception: pass
try:
  m["uptimeSeconds"]=int(float(open("/proc/uptime").read().split()[0]))
except Exception: pass
try:
  for line in open("/proc/meminfo"):
    k,v=line.split(":",1); n=int(v.split()[0])
    if k=="MemTotal": m["memTotalKb"]=n
    if k=="MemAvailable": m["memAvailKb"]=n
except Exception: pass
try:
  st=os.statvfs("/")
  m["diskTotalBytes"]=st.f_blocks*st.f_frsize
  m["diskAvailBytes"]=st.f_bavail*st.f_frsize
except Exception: pass
def _parse_net():
  rx=0; tx=0; n=0
  for line in open("/proc/net/dev").read().splitlines()[2:]:
    if ":" not in line: continue
    iface, rest=line.split(":",1)
    iface=iface.strip()
    if iface=="lo" or not iface: continue
    parts=rest.split()
    if len(parts)<16: raise ValueError("short net line")
    # strict: every field must be numeric
    for p in parts:
      int(p)
    rx+=int(parts[0]); tx+=int(parts[8]); n+=1
  if n==0: raise ValueError("no interfaces")
  return rx, tx
try:
  r1,t1=_parse_net()
  time.sleep(0.5)
  r2,t2=_parse_net()
  m["netRxBytesSec"]=(r2-r1)/0.5
  m["netTxBytesSec"]=(t2-t1)/0.5
  if m["netRxBytesSec"]<0 or m["netTxBytesSec"]<0:
    m["netRxBytesSec"]=-1; m["netTxBytesSec"]=-1
except Exception:
  m["netRxBytesSec"]=-1; m["netTxBytesSec"]=-1
print(json.dumps(m))
PY`
	out, err := Run(ctx, target, script, nil)
	if err != nil {
		return hostinfo.Metrics{}, err
	}
	var m hostinfo.Metrics
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		return hostinfo.Metrics{}, err
	}
	return m, nil
}

type ContainerRuntime struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Service  string  `json:"service"`
	CPUPct   float64 `json:"cpuPct"`
	MemBytes int64   `json:"memBytes"`
	Health   string  `json:"health,omitempty"`
}

func ContainerStats(ctx context.Context, target string, userSession bool) ([]ContainerRuntime, error) {
	script := Script(userSession, []string{"sh", "-c", `python3 - <<'PY'
import json, subprocess
def run(args):
  try: return subprocess.check_output(args, text=True, stderr=subprocess.DEVNULL)
  except Exception: return ""
stats={}
for line in run(["podman","stats","--no-stream","--format","json"]).splitlines():
  try:
    row=json.loads(line)
    cid=row.get("ContainerID") or row.get("ID") or row.get("id") or ""
    name=row.get("Name") or row.get("name") or ""
    cpu=str(row.get("CPU") or row.get("CPUPerc") or "0").strip().rstrip("%")
    mem=str(row.get("MemUsage") or row.get("MemUsageBytes") or "0").split("/")[0].strip().split()
    mult={"KB":1024,"KIB":1024,"MB":1048576,"MIB":1048576,"GB":1073741824,"GIB":1073741824}
    mb=float(mem[0]) if mem else 0
    unit=mem[1].upper() if len(mem)>1 else ""
    stats[cid or name]={"id":cid,"name":name,"cpuPct":float(cpu or 0),"memBytes":int(mb*mult.get(unit,1))}
  except Exception: pass
out=[]
for line in run(["podman","ps","--all","--format","json"]).splitlines():
  try:
    row=json.loads(line)
    cid=row.get("Id") or row.get("ID") or row.get("id") or ""
    names=row.get("Names") or []
    name=names[0] if isinstance(names,list) and names else (row.get("Names") or row.get("Name") or cid)
    labels=row.get("Labels") or {}
    svc=labels.get("PODMAN_SYSTEMD_UNIT") or ""
    if not svc: continue
    item=stats.get(cid) or stats.get(name) or {"id":cid,"name":name,"cpuPct":0,"memBytes":0}
    item["service"]=svc
    inspect=run(["podman","inspect",cid or name])
    try:
      raw=json.loads(inspect); obj=raw[0] if isinstance(raw,list) else raw
      item["health"]=(((obj.get("State") or {}).get("Health") or {}).get("Status") or "")
    except Exception: pass
    out.append(item)
  except Exception: pass
print(json.dumps(out))
PY`})
	out, err := Run(ctx, target, script, nil)
	if err != nil {
		return nil, err
	}
	var rows []ContainerRuntime
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// Probe identifies the ssh account on target: uid decides whether Rookery
// manages the system Quadlet tree or the account's rootless one.
func Probe(ctx context.Context, target string) (uid int, home, user string, err error) {
	out, err := Run(ctx, target, `printf '%s\n%s\n%s\n' "$(id -u)" "$HOME" "$(id -un)"`, nil)
	if err != nil {
		return 0, "", "", err
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 {
		return 0, "", "", fmt.Errorf("ssh %s: unexpected probe output %q", target, out)
	}
	uid, err = strconv.Atoi(strings.TrimSpace(lines[0]))
	if err != nil {
		return 0, "", "", fmt.Errorf("ssh %s: bad uid %q", target, lines[0])
	}
	return uid, strings.TrimSpace(lines[1]), strings.TrimSpace(lines[2]), nil
}
