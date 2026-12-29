package utils

import "testing"

func TestValidateCanonicalNonRootPOSIXDirAndOverlap(t *testing.T) {
	for _, valid := range []struct {
		in   string
		want string
	}{
		{"/Users/dev/code", "/Users/dev/code"},
		{"/srv/repos/", "/srv/repos"},
		{"/tmp/ff-work", "/tmp/ff-work"},
	} {
		got, err := ValidateCanonicalNonRootPOSIXDir(valid.in)
		if err != nil || got != valid.want {
			t.Fatalf("ValidateCanonicalNonRootPOSIXDir(%q) = (%q, %v), want (%q, nil)", valid.in, got, err, valid.want)
		}
	}

	for _, bad := range []string{"", "   ", "/", "///", "~", "~/code", "relative/dir", "/a/../b", "/a/./b", "/a\x00b", "/a\\b"} {
		if _, err := ValidateCanonicalNonRootPOSIXDir(bad); err == nil {
			t.Fatalf("expected error for invalid dir %q", bad)
		}
	}

	if _, err := ValidateAllowedRoots([]string{"/srv/code"}, "/srv/work"); err != nil {
		t.Fatalf("disjoint roots expected valid: %v", err)
	}
	for _, overlap := range [][2]string{
		{"/srv/code", "/srv/code"},
		{"/srv/code", "/srv/code/work"},
		{"/srv/code/sub", "/srv/code"},
	} {
		if _, err := ValidateAllowedRoots([]string{overlap[0]}, overlap[1]); err == nil {
			t.Fatalf("expected overlap error for allowed=%q work=%q", overlap[0], overlap[1])
		}
	}
	if _, err := ValidateAllowedRoots([]string{"/srv/code", "/srv/code/"}, "/srv/work"); err == nil {
		t.Fatalf("expected duplicate error")
	}
}

func TestValidateExtraArgs(t *testing.T) {
	if got, err := ValidateExtraArgs([]string{"--model", "sonnet", "--max-turns=5"}); err != nil || len(got) != 3 {
		t.Fatalf("safe extra_args expected ok, got (%v, %v)", got, err)
	}
	for _, bad := range []string{
		"--dangerously-skip-permissions",
		"--dangerously-bypass-approvals-and-sandbox",
		"--permission-mode=bypassPermissions",
		"--PERMISSION-MODE",
		"--approval-mode=never",
		"--yolo",
		"-y",
		"-qy",
		"--add-dir=/etc",
		"--allowed-dirs=/",
		"--sandbox=danger-full-access",
		"--full-auto",
	} {
		if _, err := ValidateExtraArgs([]string{bad}); err == nil {
			t.Fatalf("expected forbidden arg %q to be rejected", bad)
		}
	}
}
