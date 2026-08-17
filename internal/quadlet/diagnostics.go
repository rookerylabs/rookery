package quadlet

import (
	"strconv"
	"strings"
)

// ValidationIssue is one generator diagnostic mapped to a source location.
// Line/Col are 1-based; 0 means unknown (generator did not report a position).
type ValidationIssue struct {
	Line    int    `json:"line,omitempty"`
	Col     int    `json:"col,omitempty"`
	Message string `json:"message"`
}

// ParseDiagnostics extracts structured issues from combined generator output.
// It recognizes known generator shapes without ever rejecting output it cannot
// map: non-matching lines are skipped, raw Output always stays verbatim.
//
// Recognized shapes (name is the unit file name, e.g. "foo.container"):
//   - podman ≥5.x: <dir>/<name>:<line>:<col>: <message>  (+ journal prefix)
//   - podman ≥5.x without dir: <name>:<line>:<col>: <message>
//   - podman 4.x: <name>: <message>  (+ journal prefix quadlet-generator[PID]:)
//
// Source-context / caret / summary lines are ignored.
func ParseDiagnostics(name, output string) []ValidationIssue {
	if name == "" || strings.TrimSpace(output) == "" {
		return nil
	}
	var out []ValidationIssue
	for _, raw := range strings.Split(output, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		// Skip obvious non-diagnostic context lines: caret pointers and
		// standalone summaries that contain no filename.
		trimLeft := strings.TrimLeft(raw, " \t")
		if strings.HasPrefix(trimLeft, "^") || strings.HasPrefix(trimLeft, "~") {
			continue
		}
		idx := strings.Index(line, name)
		if idx == -1 {
			continue
		}
		rest := line[idx+len(name):]
		if !strings.HasPrefix(rest, ":") {
			continue
		}
		rest = rest[1:] // after first colon
		rest = strings.TrimLeft(rest, " \t")
		if rest == "" {
			continue
		}
		// Try line:col: message  or line: message
		lineNum, colNum, msg, hasPos := parsePosition(rest)
		if hasPos {
			if msg == "" {
				continue
			}
			out = append(out, ValidationIssue{Line: lineNum, Col: colNum, Message: msg})
			continue
		}
		// No position: 4.x shape — rest is directly the message.
		// Guard against caret/context lines that slipped through (e.g. "   Bogus=yes").
		if rest == "^" || strings.HasPrefix(rest, "^") {
			continue
		}
		out = append(out, ValidationIssue{Message: rest})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func parsePosition(s string) (line, col int, msg string, ok bool) {
	// s is after "<name>:" trimmed left, e.g. "5:4: Invalid key ..." or "Invalid key ..."
	// Try "<line>:<col>: <msg>"
	firstColon := strings.Index(s, ":")
	if firstColon == -1 {
		return 0, 0, "", false
	}
	first := strings.TrimSpace(s[:firstColon])
	ln, err := strconv.Atoi(first)
	if err != nil {
		return 0, 0, "", false
	}
	remainder := strings.TrimLeft(s[firstColon+1:], " \t")
	// Check for col
	secondColon := strings.Index(remainder, ":")
	if secondColon != -1 {
		second := strings.TrimSpace(remainder[:secondColon])
		if cn, err2 := strconv.Atoi(second); err2 == nil {
			msg = strings.TrimSpace(remainder[secondColon+1:])
			return ln, cn, msg, true
		}
	}
	// Only line, no col: "<line>: <msg>"
	msg = strings.TrimSpace(remainder)
	return ln, 0, msg, true
}
