// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package modules

import (
	"context"
	"crypto/sha512"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// installNpm packs an npm module at a pinned version via `npm pack`,
// verifies the tarball against the pin's dist.integrity (NpmIntegrity),
// and extracts it under <modules>/<id>/<version>/. Requires Node.js/npm
// on PATH — detected up front so the failure names the missing tool.
// No ranges or -g installs: the version is exact and the artifact is
// verified before extraction, matching the github-release posture.
func (m *Manager) installNpm(ctx context.Context, spec ModuleSpec, version string) error {
	if _, err := exec.LookPath("npm"); err != nil {
		return fmt.Errorf(
			"module %q requires Node.js/npm on PATH for install method \"npm\" (%w) — install Node.js and retry",
			spec.ID, err)
	}
	if version == "" {
		r, ok := latestReleaseForPlatform(spec)
		if !ok {
			return fmt.Errorf("module %q has no npm-pinned release", spec.ID)
		}
		version = r.Version
	}
	release, ok := spec.Release(version)
	if !ok {
		return fmt.Errorf("module %q: no pinned release for version %q", spec.ID, version)
	}
	want := strings.TrimSpace(release.NpmIntegrity)
	if want == "" {
		return fmt.Errorf(
			"module %q v%s has no npm_integrity pin — refusing to install unverified package",
			spec.ID, release.Version)
	}
	pkg := spec.Install.NpmPackage
	if pkg == "" {
		pkg = spec.Install.Binary
	}
	if pkg == "" {
		return fmt.Errorf("module %q: npm install needs npm_package or binary", spec.ID)
	}

	tmpDir, err := os.MkdirTemp("", "rhizome-npm-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	//nolint:gosec // G204: npm pack of a catalog-pinned package@version is the install path.
	cmd := exec.CommandContext(ctx, "npm", "pack", pkg+"@"+release.Version,
		"--pack-destination", tmpDir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("module %q: npm pack %s@%s failed: %w\n%s",
			spec.ID, pkg, release.Version, err, truncateNpmOutput(out))
	}
	tgzName := lastNonEmptyLine(string(out))
	if tgzName == "" || strings.ContainsAny(tgzName, "/\\") {
		return fmt.Errorf("module %q: could not parse npm pack output", spec.ID)
	}
	tgzPath := filepath.Join(tmpDir, tgzName)

	// Verify dist.integrity before extraction: sha512 of the tarball,
	// base64-encoded, prefixed "sha512-" — npm's integrity format.
	sum, err := fileSHA512(tgzPath)
	if err != nil {
		return fmt.Errorf("module %q: hash tarball: %w", spec.ID, err)
	}
	got := "sha512-" + base64.StdEncoding.EncodeToString(sum)
	if !strings.EqualFold(got, want) {
		return fmt.Errorf(
			"module %q v%s: npm integrity mismatch — got %s, want %s (refusing to install)",
			spec.ID, release.Version, got, want)
	}

	dest := filepath.Join(m.Dir(spec.ID), release.Version)
	if err := os.RemoveAll(dest); err != nil {
		return err
	}
	if err := os.MkdirAll(dest, 0o700); err != nil {
		return err
	}
	// npm tarballs carry a "package/" root; extraction keeps the layout so
	// Command templates can reference package-relative paths. No binary is
	// required — npm modules are consumed via provides, not Run.
	if _, err := extractTarGz(tgzPath, dest, "", ""); err != nil {
		_ = os.RemoveAll(dest)
		return fmt.Errorf("module %q: extract failed: %w", spec.ID, err)
	}
	return m.markInstalled(spec.ID, release.Version)
}

// fileSHA512 returns the raw sha512 sum of the file at path.
func fileSHA512(path string) ([]byte, error) {
	//nolint:gosec // G304: path is the npm pack output inside our temp dir.
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	h := sha512.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}

// lastNonEmptyLine returns the last non-empty line of s — npm pack prints
// the tarball filename as its final output line.
func lastNonEmptyLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return l
		}
	}
	return ""
}

func truncateNpmOutput(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 512 {
		return s[:512] + "…"
	}
	return s
}
