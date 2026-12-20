package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"
)

// The controller supplies an opaque ID, never a host path or machine name.
func (m machines) snapshot() string {
	id := os.Getenv("ORB_SNAPSHOT_ID")
	if id == "" || os.Getenv("ORB_PROJECT_SNAPSHOTS") != "1" {
		return ""
	}
	return filepath.Join(filepath.Dir(m.dir), "snapshots", fmt.Sprintf("%x.smolmachine", sha256.Sum256([]byte(id))))
}

// Only Amp's explicit post-setup pause can publish a disk. A memory
// checkpoint would also carry the original bootstrap process and token.
func (m machines) saveSnapshot(id, path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(dir, "packing-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	out := filepath.Join(stage, "project")
	if err := m.smolvm("pack", "create", "--from-vm", id, "--include-workspace", "--output", out).Run(); err != nil {
		return fmt.Errorf("pack project: %w", err)
	}
	return os.Rename(out+".smolmachine", path)
}

func (m machines) newGuest(id string) error {
	if os.Getenv("ORB_MIN_FREE_GIB") != "" {
		minimum, err := positive("ORB_MIN_FREE_GIB", "")
		if err != nil {
			return err
		}
		var fs syscall.Statfs_t
		if err := syscall.Statfs(filepath.Dir(m.dir), &fs); err != nil {
			return fmt.Errorf("check state disk: %w", err)
		}
		if free := fs.Bavail * uint64(fs.Bsize) >> 30; free < uint64(minimum) {
			return fmt.Errorf("state disk has %d GiB available, need %d GiB for a new orb", free, minimum)
		}
	}
	if path := m.snapshot(); path != "" {
		info, err := os.Stat(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil && time.Since(info.ModTime()) < 72*time.Hour {
			if err := m.do("create", "--name", id, "--from", path, "--block-private"); err != nil {
				return err
			}
			if err := m.do("start", "--name", id, "--branchable"); err != nil {
				return errors.Join(err, m.do("delete", "--name", id, "--force"))
			}
			return nil
		}
	}
	return m.do("branch", "--from", "base", "--freeze-source", "--branchable", "--name", id)
}

func (m machines) gc() error {
	dir := filepath.Join(filepath.Dir(m.dir), "snapshots")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	owned := regexp.MustCompile(`^([a-f0-9]{64}\.smolmachine|packing-[0-9]+)$`)
	for _, entry := range entries {
		if !owned.MatchString(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if time.Since(info.ModTime()) >= 72*time.Hour {
			if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}
