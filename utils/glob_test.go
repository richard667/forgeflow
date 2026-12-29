package utils

import "testing"

func TestValidateWritePathsAndMatch(t *testing.T) {
	if err := ValidateWritePaths(nil); err == nil {
		t.Fatalf("expected error on empty write_paths")
	}
	if err := ValidateWritePaths([]string{"!**/*_test.go"}); err == nil {
		t.Fatalf("expected error on negation-only write_paths")
	}
	for _, bad := range []string{
		"",
		"!",
		"!!a.go",
		"/abs/a.go",
		"dir/",
		"a//b.go",
		"../escape.go",
		"./a.go",
		"src/a**b.go",
		`src\a.go`,
	} {
		if _, _, err := ValidateWritePathPattern(bad); err == nil {
			t.Fatalf("expected pattern %q to be rejected", bad)
		}
	}

	rules := []string{"**/*.go", "!**/*_test.go", "dal/migrations/**", "docs/a.md"}
	if err := ValidateWritePaths(rules); err != nil {
		t.Fatalf("expected valid rules, got %v", err)
	}

	cases := []struct {
		file string
		ci   bool
		want bool
	}{
		{"main.go", false, true},
		{"service/run/run.go", false, true},
		{"service/run/run_test.go", false, false},
		{"main_test.go", false, false},
		{"dal/migrations/0014.sql", false, true},
		{"dal/migrations/sub/0015.sql", false, true},
		{"docs/a.md", false, true},
		{"docs/a.md/child", false, false},
		{"docs/b.md", false, false},
		{"DOCS/A.MD", false, false},
		{"DOCS/A.MD", true, true},
		{"SERVICE/RUN/RUN_TEST.GO", true, false},
	}
	for _, tc := range cases {
		if got := MatchWritePaths(tc.file, rules, tc.ci); got != tc.want {
			t.Errorf("MatchWritePaths(%q, ci=%v) = %v, want %v", tc.file, tc.ci, got, tc.want)
		}
	}
}
