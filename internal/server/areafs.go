package server

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/rookerylabs/rookery/internal/quadlet"
	"github.com/rookerylabs/rookery/internal/rhost"
)

// verifyLocalUserPath ensures that when a rootful Rookery accesses a local
// rootless user's Quadlet directory, no component under the user's home is a
// symlink (preventing local users from redirecting root reads/writes to
// privileged paths).
func verifyLocalUserPath(area Area, target string) error {
	if !area.LocalRootless() || os.Geteuid() != 0 {
		return nil
	}
	if area.Scope.User == "" {
		return nil
	}
	u, err := user.Lookup(area.Scope.User)
	if err != nil {
		return err
	}
	wantUID, err := strconv.Atoi(u.Uid)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(u.HomeDir, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("path %q escapes user home", target)
	}
	cur := u.HomeDir
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if os.IsNotExist(err) {
			break
		}
		if err != nil {
			return err
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			// Allow symlinked subdirectories only when the resolved target is
			// a directory owned by the same user (supports git-backed Quadlet
			// subdirectory layouts while preventing cross-user/root escapes).
			resolved, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return fmt.Errorf("refusing symlink in user scope: %s", cur)
			}
			tfi, err := os.Stat(resolved)
			if err != nil || !tfi.IsDir() {
				return fmt.Errorf("refusing symlink in user scope: %s", cur)
			}
			if st, ok := tfi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != wantUID {
				return fmt.Errorf("refusing symlink owned by different user: %s", cur)
			}
			continue
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != wantUID {
			return fmt.Errorf("unexpected owner on %s", cur)
		}
	}
	return nil
}

func readRegularFileNoSymlink(p string) ([]byte, error) {
	fi, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if fi.Mode()&fs.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing non-regular file %q", filepath.Base(p))
	}
	root, err := os.OpenRoot(filepath.Dir(p))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.ReadFile(filepath.Base(p))
}

func areaReadFile(ctx context.Context, area Area, p string) ([]byte, error) {
	if !area.Remote() {
		if err := verifyLocalUserPath(area, p); err != nil {
			return nil, err
		}
		return readRegularFileNoSymlink(p)
	}
	return rhost.ReadFile(ctx, area.Scope.SSH, p)
}

func areaWriteFile(ctx context.Context, area Area, p string, data []byte) error {
	if !area.Remote() {
		if err := verifyLocalUserPath(area, p); err != nil {
			return err
		}
		uid, gid := -1, -1
		if area.LocalRootless() && os.Geteuid() == 0 && area.Scope.User != "" {
			if u, err := user.Lookup(area.Scope.User); err == nil {
				if parsedUID, err1 := strconv.Atoi(u.Uid); err1 == nil {
					if parsedGID, err2 := strconv.Atoi(u.Gid); err2 == nil {
						uid, gid = parsedUID, parsedGID
					}
				}
			}
		}
		return writeFileAtomicOwned(p, data, uid, gid)
	}
	return rhost.WriteFileAtomic(ctx, area.Scope.SSH, p, data)
}

func areaRemove(ctx context.Context, area Area, p string) error {
	if !area.Remote() {
		if err := verifyLocalUserPath(area, p); err != nil {
			return err
		}
		if fi, err := os.Lstat(p); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("refusing to remove symlink %q", filepath.Base(p))
		}
		return os.Remove(p)
	}
	return rhost.Remove(ctx, area.Scope.SSH, p)
}

func areaExists(ctx context.Context, area Area, p string) (bool, error) {
	if !area.Remote() {
		if err := verifyLocalUserPath(area, p); err != nil {
			return false, err
		}
		fi, err := os.Lstat(p)
		if err == nil {
			if fi.Mode()&fs.ModeSymlink != 0 {
				return false, fmt.Errorf("refusing symlink %q", filepath.Base(p))
			}
			return true, nil
		}
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return rhost.Exists(ctx, area.Scope.SSH, p)
}

// discovered is one unit file found in an area, with its content already
// in hand (remote listing fetches contents in the same round trip; local
// reads are cheap).
type discovered struct {
	unit quadlet.UnitFile
	data []byte // nil when the file vanished between listing and reading
}

// discoverArea lists an area's units. Directory order encodes shadowing:
// the first directory containing a name wins.
func discoverArea(ctx context.Context, area Area) ([]discovered, error) {
	if !area.Remote() {
		requiredUID := -1
		if area.LocalRootless() && os.Geteuid() == 0 && area.Scope.User != "" {
			if u, err := user.Lookup(area.Scope.User); err == nil {
				if parsed, err := strconv.Atoi(u.Uid); err == nil {
					requiredUID = parsed
				}
			}
		}
		for _, dir := range area.Dirs {
			if err := verifyLocalUserPath(area, dir); err != nil {
				return nil, err
			}
		}
		units, err := quadlet.DiscoverOwned(area.Dirs, requiredUID)
		if err != nil {
			return nil, err
		}
		out := make([]discovered, len(units))
		for i, u := range units {
			data, _ := readRegularFileNoSymlink(u.Path)
			out[i] = discovered{unit: u, data: data}
		}
		return out, nil
	}

	seen := map[string]bool{}
	var out []discovered
	for _, dir := range area.Dirs {
		files, err := rhost.ReadDirFiles(ctx, area.Scope.SSH, dir)
		if err != nil {
			return nil, err
		}
		for _, p := range rhost.SortedNames(files) {
			name := path.Base(p)
			kind := quadlet.KindFromName(name)
			if kind == "" || seen[name] {
				continue
			}
			seen[name] = true
			out = append(out, discovered{
				unit: quadlet.UnitFile{Name: name, Kind: kind, Path: p},
				data: files[p],
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].unit.Name < out[j].unit.Name })
	return out, nil
}

// areaValidate dry-runs content through the Quadlet generator of the host
// the unit will actually run on, but first gates on structural syntax
// independent of generator availability.
func (s *Server) areaValidate(ctx context.Context, area Area, name, content string) (quadlet.ValidationResult, error) {
	if _, err := quadlet.Parse([]byte(content)); err != nil {
		return quadlet.ValidationResult{Available: true, Valid: false, Output: err.Error(), Stage: "syntax"}, nil
	}
	if area.ViaAgent() {
		res, err := area.Agent.Validate(ctx, area.AgentScope, name, []byte(content))
		if err != nil {
			// Older agents predate the /validate route. Their catch-all
			// POST {name}/{action} handler answers 400 "unknown action";
			// an agent without that route answers 404/405. Both mean "no
			// validate endpoint": fall back visibly to the control plane's
			// generator (today's behavior), annotated — never silently.
			msg := err.Error()
			oldAgent := strings.Contains(msg, "unknown action") ||
				strings.Contains(msg, "404") || strings.Contains(msg, "405")
			if oldAgent {
				fb, fbErr := s.validate(ctx, !area.Scope.IsSystem(), name, content)
				if fbErr != nil {
					return quadlet.ValidationResult{}, fbErr
				}
				ann := "warning: agent does not support host validation (upgrade agent); validated on control plane's generator instead"
				if fb.Output != "" {
					fb.Output = fb.Output + "\n" + ann
				} else {
					fb.Output = ann
				}
				if fb.Stage == "" {
					fb.Stage = "generator"
				}
				fb.Issues = quadlet.ParseDiagnostics(name, fb.Output)
				return fb, nil
			}
			return quadlet.ValidationResult{}, err
		}
		if res.Stage == "" {
			res.Stage = "generator"
		}
		return res, nil
	}
	var res quadlet.ValidationResult
	var err error
	if area.Remote() {
		res, err = rhost.ValidateRemote(ctx, area.Scope.SSH, !area.Scope.IsSystem(), name, content)
	} else {
		res, err = s.validate(ctx, !area.Scope.IsSystem(), name, content)
	}
	if err != nil {
		return res, err
	}
	if res.Stage == "" {
		res.Stage = "generator"
	}
	return res, nil
}

// joinUnitPath keeps remote paths POSIX regardless of the local OS.
func joinUnitPath(area Area, dir, name string) string {
	if area.Remote() {
		return path.Join(dir, name)
	}
	return filepath.Join(dir, name)
}
