package quadlet

import "testing"

func TestParseDiagnostics(t *testing.T) {
	tests := []struct {
		name   string
		file   string
		output string
		want   []ValidationIssue
	}{
		{
			name:   "podman 5.x with temp dir path",
			file:   "x.container",
			output: "/tmp/rookery-validate-1q2w/x.container:5:4: Invalid key Bogus in section Container",
			want:   []ValidationIssue{{Line: 5, Col: 4, Message: "Invalid key Bogus in section Container"}},
		},
		{
			name:   "podman 5.x without dir",
			file:   "x.container",
			output: "x.container:5:4: Invalid key Bogus in section Container",
			want:   []ValidationIssue{{Line: 5, Col: 4, Message: "Invalid key Bogus in section Container"}},
		},
		{
			name:   "podman 5.x line only",
			file:   "foo.container",
			output: "/tmp/rookery-validate-abc/foo.container:12: Invalid key",
			want:   []ValidationIssue{{Line: 12, Col: 0, Message: "Invalid key"}},
		},
		{
			name:   "podman 4.x plain",
			file:   "x.container",
			output: "x.container: Invalid key Bogus in section Container",
			want:   []ValidationIssue{{Message: "Invalid key Bogus in section Container"}},
		},
		{
			name:   "journal prefix 4.x",
			file:   "my.container",
			output: "quadlet-generator[123]: my.container: Invalid key Bogus",
			want:   []ValidationIssue{{Message: "Invalid key Bogus"}},
		},
		{
			name:   "journal prefix 5.x",
			file:   "my.container",
			output: "quadlet-generator[456]: /tmp/rookery-validate-zzz/my.container:3:2: Invalid key",
			want:   []ValidationIssue{{Line: 3, Col: 2, Message: "Invalid key"}},
		},
		{
			name:   "multi-error with context and caret",
			file:   "a.container",
			output: "/tmp/rookery-validate-xyz/a.container:2:1: Invalid key Foo\nContainer:\nFoo=bar\n^\na.container: Invalid key Bar",
			want: []ValidationIssue{
				{Line: 2, Col: 1, Message: "Invalid key Foo"},
				{Message: "Invalid key Bar"},
			},
		},
		{
			name:   "caret line skipped",
			file:   "x.container",
			output: "   ^\n/tmp/rookery-validate-abc/x.container:2:1: something",
			want:   []ValidationIssue{{Line: 2, Col: 1, Message: "something"}},
		},
		{
			name:   "no-match empty issues",
			file:   "x.container",
			output: "some summary line without filename",
			want:   nil,
		},
		{
			name:   "empty output",
			file:   "x.container",
			output: "",
			want:   nil,
		},
		{
			name:   "valid output no issues",
			file:   "x.container",
			output: "ok",
			want:   nil,
		},
		{
			name:   "different file ignored",
			file:   "a.container",
			output: "b.container:5:4: Invalid key",
			want:   nil,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseDiagnostics(tc.file, tc.output)
			if len(got) != len(tc.want) {
				t.Fatalf("got %d issues %+v, want %d %+v", len(got), got, len(tc.want), tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("issue %d: got %+v want %+v", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestParseDiagnosticsPreservesRaw(t *testing.T) {
	// ParseDiagnostics must never mutate raw output; validation preserves verbatim.
	raw := "/tmp/rookery-validate-1q2w/x.container:5:4: err"
	issues := ParseDiagnostics("x.container", raw)
	if len(issues) != 1 || issues[0].Line != 5 {
		t.Fatalf("unexpected issues %+v", issues)
	}
}
