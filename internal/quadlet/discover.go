package quadlet

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

const (
	maxDiscoverDepth   = 8
	maxDiscoverEntries = 4096
)

// SystemDirs returns the search path for rootful Quadlet units. The first
// directory is the primary one: new units are written there. Later
// directories are read-only sources (distro/runtime provided).
func SystemDirs() []string {
	return []string{
		"/etc/containers/systemd",
		"/run/containers/systemd",
		"/usr/share/containers/systemd",
	}
}

// UserDirs returns the search path for a user's rootless Quadlet units.
func UserDirs(home string) []string {
	return []string{
		filepath.Join(home, ".config", "containers", "systemd"),
	}
}

type dirID struct {
	dev uint64
	ino uint64
}

func statDirID(fi os.FileInfo) (dirID, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return dirID{}, false
	}
	return dirID{dev: uint64(st.Dev), ino: uint64(st.Ino)}, true
}

// Discover lists Quadlet unit files across dirs, recursively searching
// subdirectories per podman-systemd.unit(5) (including symlinked subdirectories
// with cycle protection, while still rejecting direct symlink files). When the
// same file name appears in several directories, the earliest directory wins.
// Missing directories are skipped silently.
func Discover(dirs []string) ([]UnitFile, error) {
	return DiscoverOwned(dirs, -1)
}

// DiscoverOwned behaves like Discover, and when requiredUID >= 0 (used when a
// rootful Rookery scans a rootless user's tree), every symlinked directory and
// discovered file must be owned by requiredUID.
func DiscoverOwned(dirs []string, requiredUID int) ([]UnitFile, error) {
	seen := map[string]bool{}
	var units []UnitFile
	totalEntries := 0

	for _, rootDir := range dirs {
		fi, err := os.Stat(rootDir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !fi.IsDir() {
			continue
		}
		visited := map[dirID]bool{}
		if id, ok := statDirID(fi); ok {
			visited[id] = true
		}

		var walk func(realDir, relSubdir string, depth int) error
		walk = func(realDir, relSubdir string, depth int) error {
			if depth > maxDiscoverDepth || totalEntries >= maxDiscoverEntries {
				return nil
			}
			entries, err := os.ReadDir(realDir)
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
				return nil
			}
			if err != nil {
				return err
			}
			type subWalk struct {
				realDir string
				rel     string
			}
			var subdirs []subWalk
			for _, e := range entries {
				totalEntries++
				if totalEntries > maxDiscoverEntries {
					break
				}
				name := e.Name()
				if strings.HasPrefix(name, ".") {
					continue
				}
				full := filepath.Join(realDir, name)
				lfi, err := os.Lstat(full)
				if err != nil {
					continue
				}
				// Directory or symlink-to-directory: recurse with loop + ownership guards.
				if lfi.IsDir() || lfi.Mode()&fs.ModeSymlink != 0 {
					if lfi.Mode()&fs.ModeSymlink != 0 {
						resolved, err := filepath.EvalSymlinks(full)
						if err != nil {
							continue
						}
						tfi, err := os.Stat(resolved)
						if err != nil || !tfi.IsDir() {
							// Direct symlink to a regular file is intentionally rejected.
							continue
						}
						if requiredUID >= 0 {
							if st, ok := tfi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != requiredUID {
								continue
							}
						}
						if id, ok := statDirID(tfi); ok {
							if visited[id] {
								continue
							}
							visited[id] = true
						}
						nextRel := name
						if relSubdir != "" {
							nextRel = path.Join(relSubdir, name)
						}
						subdirs = append(subdirs, subWalk{realDir: resolved, rel: nextRel})
						continue
					}
					if requiredUID >= 0 {
						if st, ok := lfi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != requiredUID {
							continue
						}
					}
					if id, ok := statDirID(lfi); ok {
						if visited[id] {
							continue
						}
						visited[id] = true
					}
					nextRel := name
					if relSubdir != "" {
						nextRel = path.Join(relSubdir, name)
					}
					subdirs = append(subdirs, subWalk{realDir: full, rel: nextRel})
					continue
				}
				if !lfi.Mode().IsRegular() {
					continue
				}
				if requiredUID >= 0 {
					if st, ok := lfi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != requiredUID {
						continue
					}
				}
				if CheckName(name) != nil {
					continue
				}
				kind := KindFromName(name)
				if kind == "" || seen[name] {
					continue
				}
				seen[name] = true
				units = append(units, UnitFile{
					Name:   name,
					Kind:   kind,
					Path:   full,
					Subdir: relSubdir,
				})
			}
			for _, sw := range subdirs {
				if err := walk(sw.realDir, sw.rel, depth+1); err != nil {
					return err
				}
			}
			return nil
		}

		if err := walk(rootDir, "", 0); err != nil {
			return nil, err
		}
	}
	sort.Slice(units, func(i, j int) bool { return units[i].Name < units[j].Name })
	return units, nil
}
