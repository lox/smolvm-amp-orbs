package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSnapshotRetention(t *testing.T) {
	m := machines{filepath.Join(t.TempDir(), "vm")}
	t.Setenv("ORB_SNAPSHOT_ID", "../../outside")
	t.Setenv("ORB_PROJECT_SNAPSHOTS", "0")
	if m.snapshot() != "" {
		t.Fatal("snapshots must be opt-in")
	}
	t.Setenv("ORB_PROJECT_SNAPSHOTS", "1")
	old := m.snapshot()
	t.Setenv("ORB_SNAPSHOT_ID", "project-B")
	fresh := m.snapshot()
	if old == fresh || filepath.Dir(old) != filepath.Join(filepath.Dir(m.dir), "snapshots") {
		t.Fatal("unsafe snapshot names")
	}
	if err := os.MkdirAll(filepath.Dir(old), 0700); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(filepath.Dir(old), "keep")
	for _, path := range []string{old, fresh, unrelated} {
		if err := os.WriteFile(path, []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-73 * time.Hour)
	for _, path := range []string{old, unrelated} {
		if err := os.Chtimes(path, past, past); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.gc(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("stale snapshot retained")
	}
	for _, path := range []string{fresh, unrelated} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
}
