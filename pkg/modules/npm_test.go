// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package modules

import (
	"crypto/sha512"
	"os"
	"path/filepath"
	"testing"
)

func TestLastNonEmptyLine(t *testing.T) {
	if got := lastNonEmptyLine("npm notice foo\n\nmy-pkg-1.0.0.tgz\n"); got != "my-pkg-1.0.0.tgz" {
		t.Fatalf("got %q", got)
	}
	if got := lastNonEmptyLine("  \n\n"); got != "" {
		t.Fatalf("expected empty, got %q", got)
	}
}

func TestFileSHA512(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "x.tgz")
	if err := os.WriteFile(p, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	sum, err := fileSHA512(p)
	if err != nil {
		t.Fatal(err)
	}
	want := sha512.Sum512([]byte("payload"))
	if string(sum) != string(want[:]) {
		t.Fatal("sha512 mismatch")
	}
}
