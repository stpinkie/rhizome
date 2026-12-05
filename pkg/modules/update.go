// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package modules

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// managedInstallMethods are the install methods `update`/`rollback` can
// move a `current` pointer across. "config" has no versions; "detect"
// produces no version dirs. "npm" packs produce the same
// <id>/<version>/ layout as github-release.
func managedInstallMethod(method string) bool {
	return method == "github-release" || method == "npm"
}

// versionDirs returns the on-disk version directories under a module's
// root, newest first by modification time. Non-version entries ("logs",
// state files, the "current" marker) are excluded — only directories whose
// names are not reserved count.
func (m *Manager) versionDirs(id string) ([]string, error) {
	entries, err := os.ReadDir(m.Dir(id))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	type dirEnt struct {
		name    string
		modTime time.Time
	}
	var dirs []dirEnt
	for _, e := range entries {
		if !e.IsDir() || e.Name() == "logs" {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		dirs = append(dirs, dirEnt{name: e.Name(), modTime: info.ModTime()})
	}
	sort.Slice(dirs, func(i, j int) bool {
		if dirs[i].modTime.Equal(dirs[j].modTime) {
			return dirs[i].name > dirs[j].name
		}
		return dirs[i].modTime.After(dirs[j].modTime)
	})
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		out = append(out, d.name)
	}
	return out, nil
}

// InstalledVersions lists the managed version directories on disk,
// newest first. Detect/config modules return nil.
func (m *Manager) InstalledVersions(id string) ([]string, error) {
	return m.versionDirs(id)
}

// latestReleaseForPlatform returns the newest pinned release installable
// here — for github-release a platform digest, for npm an npm_integrity
// pin. Catalog order is newest-last, so scan backwards.
func latestReleaseForPlatform(spec ModuleSpec) (ReleasePin, bool) {
	platform := Platform()
	for i := len(spec.Install.Releases) - 1; i >= 0; i-- {
		r := spec.Install.Releases[i]
		if spec.Install.Method == "npm" {
			if strings.TrimSpace(r.NpmIntegrity) != "" {
				return r, true
			}
			continue
		}
		if d, _ := r.Digest(platform); d != "" {
			return r, true
		}
	}
	return ReleasePin{}, false
}

// UpdateInfo is the per-module result of an update check or update run.
type UpdateInfo struct {
	ID          string `json:"id"`
	Installed   string `json:"installed,omitempty"`
	Latest      string `json:"latest,omitempty"`
	UpdateAvail bool   `json:"update_available"`
	Managed     bool   `json:"managed"`
	Err         string `json:"error,omitempty"`
}

// UpdateAvailable reports whether a newer pinned release exists for the
// current platform than the installed one. Managed methods only.
func (m *Manager) UpdateAvailable(spec ModuleSpec, installed string) (latest string, avail bool) {
	if !managedInstallMethod(spec.Install.Method) || installed == "" {
		return "", false
	}
	r, ok := latestReleaseForPlatform(spec)
	if !ok {
		return "", false
	}
	return r.Version, installed != r.Version
}

// UpdateResult describes what Update did.
type UpdateResult struct {
	ID        string `json:"id"`
	From      string `json:"from,omitempty"`
	To        string `json:"to"`
	Changed   bool   `json:"changed"`
	Restarted bool   `json:"restarted"`
}

// Update installs a module release and moves `current` to it. version ""
// or "latest" selects the newest pin for this platform. Only managed
// install methods (github-release, npm) are updatable. When the module is
// running under the daemon it is restarted onto the new version, and
// on-disk versions are garbage-collected to keep-2 (current + newest
// previous).
func (m *Manager) Update(ctx context.Context, id, version string) (UpdateResult, error) {
	spec, _, ok := m.lookupSpec(id)
	if !ok {
		return UpdateResult{}, fmt.Errorf("unknown module %q", id)
	}
	if !managedInstallMethod(spec.Install.Method) {
		return UpdateResult{}, fmt.Errorf(
			"module %q uses install method %q — update is only supported for managed releases",
			id, spec.Install.Method)
	}
	target := version
	if target == "" || target == "latest" {
		r, ok := latestReleaseForPlatform(spec)
		if !ok {
			return UpdateResult{}, fmt.Errorf(
				"module %q has no pinned release for %s", id, Platform())
		}
		target = r.Version
	}
	from := m.installedVersion(id)
	if from == target {
		return UpdateResult{ID: id, From: from, To: target}, nil
	}
	if err := m.Install(ctx, id, target); err != nil {
		return UpdateResult{}, err
	}
	res := UpdateResult{ID: id, From: from, To: target, Changed: true}
	if m.sup != nil && m.sup.IsRunning(id) {
		if err := m.sup.Restart(id); err != nil {
			return res, fmt.Errorf("updated to %s but restart failed: %w", target, err)
		}
		res.Restarted = true
	}
	m.gcVersions(id)
	m.publish("module.updated", map[string]any{
		"module": id, "from": from, "to": target,
	})
	return res, nil
}

// Rollback flips `current` back to the most recently installed version
// other than the current one, and restarts the module when running.
func (m *Manager) Rollback(id string) (string, error) {
	spec, _, ok := m.lookupSpec(id)
	if !ok {
		return "", fmt.Errorf("unknown module %q", id)
	}
	if !managedInstallMethod(spec.Install.Method) {
		return "", fmt.Errorf(
			"module %q uses install method %q — rollback is only supported for managed releases",
			id, spec.Install.Method)
	}
	current := m.installedVersion(id)
	if current == "" {
		return "", fmt.Errorf("module %q has no installed version to roll back from", id)
	}
	dirs, err := m.versionDirs(id)
	if err != nil {
		return "", err
	}
	var prev string
	for _, d := range dirs {
		if d != current {
			prev = d
			break
		}
	}
	if prev == "" {
		return "", fmt.Errorf("module %q has no previous version on disk", id)
	}
	if err := m.markInstalled(id, prev); err != nil {
		return "", err
	}
	restarted := false
	if m.sup != nil && m.sup.IsRunning(id) {
		if err := m.sup.Restart(id); err != nil {
			return prev, fmt.Errorf("rolled back to %s but restart failed: %w", prev, err)
		}
		restarted = true
	}
	m.publish("module.rolled_back", map[string]any{
		"module": id, "from": current, "to": prev, "restarted": restarted,
	})
	return prev, nil
}

// gcVersions enforces keep-2 retention: the current version plus the
// newest other version dir survive; older dirs are removed. The current
// marker and running process always win — a running module's version is
// `current` by construction (binaryPath resolves through installedVersion).
func (m *Manager) gcVersions(id string) {
	current := m.installedVersion(id)
	dirs, err := m.versionDirs(id)
	if err != nil {
		return
	}
	keep := map[string]bool{current: true}
	for _, d := range dirs {
		if len(keep) >= 2 {
			break
		}
		keep[d] = true
	}
	for _, d := range dirs {
		if keep[d] {
			continue
		}
		_ = os.RemoveAll(filepath.Join(m.Dir(id), d))
	}
}

// CheckUpdates reports update availability for every catalog module —
// the read-only half of `module update --check/--all`.
func (m *Manager) CheckUpdates() []UpdateInfo {
	out := make([]UpdateInfo, 0, len(m.specs()))
	for _, spec := range m.specs() {
		installed := m.installedVersion(spec.ID)
		latest, avail := m.UpdateAvailable(spec, installed)
		out = append(out, UpdateInfo{
			ID:          spec.ID,
			Installed:   installed,
			Latest:      latest,
			UpdateAvail: avail,
			Managed:     managedInstallMethod(spec.Install.Method),
		})
	}
	return out
}

// UpdateAll runs Update for every module with an available update,
// best-effort — per-module failures are collected, not fatal.
func (m *Manager) UpdateAll(ctx context.Context) []UpdateInfo {
	var out []UpdateInfo
	for _, spec := range m.specs() {
		installed := m.installedVersion(spec.ID)
		latest, avail := m.UpdateAvailable(spec, installed)
		ui := UpdateInfo{
			ID: spec.ID, Installed: installed, Latest: latest,
			UpdateAvail: avail, Managed: managedInstallMethod(spec.Install.Method),
		}
		if !avail {
			out = append(out, ui)
			continue
		}
		if _, err := m.Update(ctx, spec.ID, ""); err != nil {
			ui.Err = err.Error()
		}
		out = append(out, ui)
	}
	return out
}
