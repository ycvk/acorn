package local

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/skills"
)

const (
	// skillsDir holds the skill packages, under the host's directory.
	skillsDir = "skills"
	// packageMarker records the hash of the package a directory holds; a
	// directory without it is not one Acorn put there.
	packageMarker = ".acorn-package"
	// maxPackageEntries bounds the files a package put may hold.
	maxPackageEntries = 512
)

// ReadPackage reads every file of a directory or zip.
func (h *Host) ReadPackage(_ context.Context, path string) ([]core.SkillFile, error) {
	path, err := h.requirePath(path)
	if err != nil {
		return nil, err
	}
	return skills.ReadPath(path)
}

// SkillPackages reports the skill directory and the package each skill there
// holds.
func (h *Host) SkillPackages(context.Context) (string, map[string]string, error) {
	dir := filepath.Join(h.home, skillsDir)
	packages := map[string]string{}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", nil, err
	}
	for _, e := range entries {
		if !e.IsDir() || !skills.ValidName(e.Name()) {
			continue
		}
		hash, err := os.ReadFile(filepath.Join(dir, e.Name(), packageMarker))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", nil, err
		}
		packages[e.Name()] = strings.TrimSpace(string(hash))
	}
	return dir, packages, nil
}

// PutSkillPackage replaces a skill's directory with the package: it is
// written beside the old one and swapped in, so the agent never reads half
// a package.
func (h *Host) PutSkillPackage(_ context.Context, name, hash, markdown string, files []core.SkillFile) error {
	switch {
	case !skills.ValidName(name):
		return fmt.Errorf("invalid skill name %q", name)
	case strings.TrimSpace(hash) == "" || strings.TrimSpace(markdown) == "":
		return errors.New("hash and markdown are required")
	}
	if err := checkPackageFiles(files); err != nil {
		return err
	}
	dir := filepath.Join(h.home, skillsDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	stamp := strconv.FormatInt(time.Now().UnixNano(), 10)
	incoming := filepath.Join(dir, ".incoming-"+name+"-"+stamp)
	write := func(rel string, content []byte, mode os.FileMode) error {
		p := filepath.Join(incoming, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		return os.WriteFile(p, content, mode)
	}
	defer os.RemoveAll(incoming)
	if err := write("SKILL.md", []byte(markdown), 0o644); err != nil {
		return err
	}
	for _, f := range files {
		mode := os.FileMode(0o644)
		if strings.HasPrefix(f.Path, "scripts/") {
			mode = 0o755
		}
		if err := write(f.Path, f.Content, mode); err != nil {
			return err
		}
	}
	if err := write(packageMarker, []byte(hash+"\n"), 0o644); err != nil {
		return err
	}
	target := filepath.Join(dir, name)
	old := filepath.Join(dir, ".old-"+name+"-"+stamp)
	if err := os.Rename(target, old); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Rename(incoming, target); err != nil {
		return err
	}
	return os.RemoveAll(old)
}

// DeleteSkillPackage removes a package Acorn put in the skill directory.
func (h *Host) DeleteSkillPackage(_ context.Context, name string) error {
	if !skills.ValidName(name) {
		return fmt.Errorf("invalid skill name %q", name)
	}
	target := filepath.Join(h.home, skillsDir, name)
	if _, err := os.Stat(filepath.Join(target, packageMarker)); err != nil {
		return fmt.Errorf("no skill package %s", name)
	}
	return os.RemoveAll(target)
}

// checkPackageFiles keeps a package's paths inside the package.
func checkPackageFiles(files []core.SkillFile) error {
	if len(files) > maxPackageEntries {
		return fmt.Errorf("the package has more than %d files", maxPackageEntries)
	}
	for _, f := range files {
		clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(f.Path)))
		if f.Path == "" || clean != f.Path || strings.HasPrefix(clean, "../") || clean == ".." || filepath.IsAbs(f.Path) || strings.Contains(f.Path, "\\") || f.Path == packageMarker || f.Path == "SKILL.md" {
			return fmt.Errorf("invalid package file path %q", f.Path)
		}
	}
	return nil
}
