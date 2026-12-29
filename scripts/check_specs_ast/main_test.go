package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestExtractSpecIDs_IgnoresCommentsAndStringsAndRejectsPlaceholder(t *testing.T) {
	dir := t.TempDir()
	src := `package sample_test

import "testing"

func TestSpec001_B1_B2_RealCoverage(t *testing.T) {
	// spec: "B9"
	/* spec: "E9" */
	msg := "spec: \"B8\""
	_ = msg

	cases := []struct {
		name string
		spec string
	}{
		{name: "bad input", spec: "E1"},
		{name: "unauthorized", spec: "E2"},
	}
	_ = cases
}
`
	if err := os.WriteFile(filepath.Join(dir, "sample_test.go"), []byte(src), 0o600); err != nil {
		t.Fatalf("write test file: %v", err)
	}

	ids, err := extractSpecIDs(dir, "001")
	if err != nil {
		t.Fatalf("extractSpecIDs failed: %v", err)
	}
	want := []string{"B1", "B2", "E1", "E2"}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("got IDs %v, want %v", ids, want)
	}
}

func TestExtractSpecIDs_RejectsBlankPlaceholderAssignment(t *testing.T) {
	dir := t.TempDir()
	src := `package sample_test

import "testing"

func TestSpec001_Fake(t *testing.T) {
	_ = struct{ spec string }{spec: "B1"}
}
`
	if err := os.WriteFile(filepath.Join(dir, "fake_test.go"), []byte(src), 0o600); err != nil {
		t.Fatalf("write test file: %v", err)
	}

	if _, err := extractSpecIDs(dir, "001"); err == nil {
		t.Fatalf("expected error for blank placeholder assignment, got nil")
	}
}
