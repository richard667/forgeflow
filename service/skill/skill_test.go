package skill

import "testing"

func TestSanitizeSkillRelativePath(t *testing.T) {
	cases := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "valid nested", input: "references/checklist.md", want: "references/checklist.md"},
		{name: "valid script", input: "scripts/lint.sh", want: "scripts/lint.sh"},
		{name: "empty rejected", input: "", wantErr: true},
		{name: "absolute rejected", input: "/etc/passwd", wantErr: true},
		{name: "traversal rejected", input: "../secret.txt", wantErr: true},
		{name: "mid traversal rejected", input: "a/../../secret.txt", wantErr: true},
		{name: "backslash rejected", input: `scripts\run.bat`, wantErr: true},
		{name: "skill md rejected", input: "SKILL.md", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := sanitizeSkillRelativePath(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got %q", tc.input, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for %q: %v", tc.input, err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
