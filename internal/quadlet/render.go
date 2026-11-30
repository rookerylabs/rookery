package quadlet

import (
	"fmt"
	"strings"
)

func sanitizeLine(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

// String renders the file back to systemd unit syntax, one blank line
// between sections. Newlines in section names, keys, or values are sanitized
// so untrusted converter inputs cannot inject arbitrary unit directives.
func (f *File) String() string {
	var b strings.Builder
	for i, s := range f.Sections {
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "[%s]\n", sanitizeLine(s.Name))
		for _, e := range s.Entries {
			fmt.Fprintf(&b, "%s=%s\n", sanitizeLine(e.Key), sanitizeLine(e.Value))
		}
	}
	return b.String()
}
