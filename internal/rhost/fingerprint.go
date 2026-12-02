package rhost

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// HostKeyFingerprint represents one SSH host public key and its SHA-256 fingerprint.
type HostKeyFingerprint struct {
	KeyType     string `json:"keyType"`
	Fingerprint string `json:"fingerprint"`
	KeyLine     string `json:"keyLine"`
}

func extractSSHHostPort(target string) (host, port string, err error) {
	if err := ValidateTarget(target); err != nil {
		return "", "", err
	}
	t := strings.TrimSpace(target)
	if idx := strings.LastIndexByte(t, '@'); idx >= 0 {
		t = t[idx+1:]
	}
	if h, p, splitErr := net.SplitHostPort(t); splitErr == nil {
		return h, p, nil
	}
	return strings.Trim(t, "[]"), "", nil
}

// ScanHostKeys retrieves SSH host key fingerprints for target using ssh-keyscan
// and ssh-keygen (never modifying known_hosts).
func ScanHostKeys(ctx context.Context, target string) (string, []HostKeyFingerprint, error) {
	host, port, err := extractSSHHostPort(target)
	if err != nil {
		return "", nil, err
	}
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	args := []string{"-T", "5"}
	if port != "" {
		args = append(args, "-p", port)
	}
	args = append(args, "--", host)
	cmd := exec.CommandContext(cctx, "ssh-keyscan", args...)
	cmd.Env = sanitizedEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil && stdout.Len() == 0 {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return host, nil, fmt.Errorf("ssh-keyscan: %s", msg)
	}
	var out []HostKeyFingerprint
	for _, rawLine := range strings.Split(stdout.String(), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		fpCmd := exec.CommandContext(cctx, "ssh-keygen", "-lf", "-")
		fpCmd.Env = sanitizedEnv()
		fpCmd.Stdin = strings.NewReader(line + "\n")
		var fpOut bytes.Buffer
		fpCmd.Stdout = &fpOut
		if err := fpCmd.Run(); err != nil {
			continue
		}
		fpFields := strings.Fields(fpOut.String())
		if len(fpFields) < 2 {
			continue
		}
		out = append(out, HostKeyFingerprint{
			KeyType:     fields[1],
			Fingerprint: fpFields[1],
			KeyLine:     line,
		})
	}
	if len(out) == 0 {
		return host, nil, fmt.Errorf("no SSH host keys returned by %s", host)
	}
	return host, out, nil
}

// PinHostKey validates keyLine and appends it to the current user's
// ~/.ssh/known_hosts (mode 0600) if not already present.
func PinHostKey(target, keyLine string) error {
	host, port, err := extractSSHHostPort(target)
	if err != nil {
		return err
	}
	keyLine = strings.TrimSpace(keyLine)
	if keyLine == "" || strings.ContainsAny(keyLine, "\r\n\x00") {
		return fmt.Errorf("invalid host key line")
	}
	fields := strings.Fields(keyLine)
	if len(fields) < 3 {
		return fmt.Errorf("malformed host key line")
	}
	expectedHost := host
	if port != "" && port != "22" {
		expectedHost = fmt.Sprintf("[%s]:%s", host, port)
	}
	if fields[0] != host && fields[0] != expectedHost {
		return fmt.Errorf("host key entry %q does not match target host %q", fields[0], host)
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return fmt.Errorf("cannot determine home directory for known_hosts")
	}
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		return err
	}
	khPath := filepath.Join(sshDir, "known_hosts")
	existing, _ := os.ReadFile(khPath)
	for _, line := range strings.Split(string(existing), "\n") {
		if strings.TrimSpace(line) == keyLine {
			return nil
		}
	}
	f, err := os.OpenFile(khPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	prefix := ""
	if len(existing) > 0 && existing[len(existing)-1] != '\n' {
		prefix = "\n"
	}
	_, err = f.WriteString(prefix + keyLine + "\n")
	return err
}
