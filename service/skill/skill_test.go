package skill

import (
	"strings"
	"testing"
)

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

func TestValidateSkillFields_R36_F17_PathTreeConflictsAndRuneLength(t *testing.T) {
	cases := [][]SkillFile{
		{{Path: "a", Content: "file"}, {Path: "a/b", Content: "nested"}},
		{{Path: "a/b", Content: "nested"}, {Path: "a", Content: "file"}},
		{{Path: "SKILL.md/nested.txt", Content: "conflict with SKILL.md"}},
		// F17: 大小写不敏感路径树与重名冲突
		{{Path: "skill.md/foo.txt", Content: "lowercase SKILL.md dir conflict"}},
		{{Path: "Ref/a.md", Content: "upper dir"}, {Path: "ref", Content: "lower file"}},
		{{Path: "docs/Guide.md", Content: "first"}, {Path: "docs/guide.md", Content: "dup case-insensitive"}},
	}
	for i, files := range cases {
		if _, _, _, err := validateSkillFields("Skill", "# Body", files); err == nil {
			t.Fatalf("[R36/F17] case %d: expected path tree conflict rejected for %+v", i, files)
		}
	}

	// F17/R57: 中文字符数 <=128 允许，129 拒绝
	if _, _, _, err := validateSkillFields(strings.Repeat("技", 60), "# Body", nil); err != nil {
		t.Fatalf("[F17/R57] expected 60-rune Chinese skill name accepted, got %v", err)
	}
	if _, _, _, err := validateSkillFields(strings.Repeat("技", 128), "# Body", nil); err != nil {
		t.Fatalf("[F17/R57] expected 128-rune Chinese skill name accepted, got %v", err)
	}
	if _, _, _, err := validateSkillFields(strings.Repeat("技", 129), "# Body", nil); err == nil {
		t.Fatalf("[F17/R57] expected 129-rune Chinese skill name rejected")
	}
}
