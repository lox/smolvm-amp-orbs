package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const image = "us-central1-docker.pkg.dev/amp-prod-0/amp-orb/amp-orb:latest"

type machines struct{ dir string }

func (m machines) command(args ...string) *exec.Cmd {
	return m.smolvm(append([]string{"machine"}, args...)...)
}

func (m machines) smolvm(args ...string) *exec.Cmd {
	cmd := exec.Command("smolvm", append([]string{"--state-dir", m.dir}, args...)...)
	cmd.Stderr = os.Stderr
	// The VMM outlives dispatch. Never let it inherit either Amp token.
	cmd.Env = []string{"SMOLVM_IMAGE_SEEDS=0"}
	for _, v := range os.Environ() {
		key, _, _ := strings.Cut(v, "=")
		switch key {
		case "AMP_ORB_PROVIDER_TOKEN", "ORB_TOKEN", "AMP_API_KEY", "SMOLVM_IMAGE_SEEDS":
			continue
		}
		cmd.Env = append(cmd.Env, v)
	}
	return cmd
}

func (m machines) do(args ...string) error {
	start := time.Now()
	cmd := m.command(args...)
	cmd.Stdout = os.Stdout
	err := cmd.Run()
	slog.Info("machine", "action", args[0], "elapsed_ms", time.Since(start).Milliseconds(), "ok", err == nil)
	if err != nil {
		return fmt.Errorf("machine %s: %w", args[0], err)
	}
	return nil
}

func (m machines) states() (map[string]string, error) {
	out, err := m.command("ls", "--json").Output()
	if err != nil {
		return nil, fmt.Errorf("list machines: %w", err)
	}
	var rows []struct{ Name, State string }
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, err
	}
	if rows == nil {
		return nil, errors.New("missing SmolVM inventory")
	}
	states := make(map[string]string)
	for _, r := range rows {
		if r.Name == "" || r.State == "" {
			return nil, errors.New("incomplete SmolVM inventory")
		}
		states[r.Name] = r.State
	}
	return states, nil
}

func (m machines) pauseAll() error {
	states, err := m.states()
	if err != nil {
		return err
	}
	for _, id := range slices.Sorted(maps.Keys(states)) {
		if !orbID.MatchString(id) {
			continue
		}
		switch states[id] {
		case "running":
			err = errors.Join(err, m.do("pause", "--name", id))
		case "paused", "created", "stopped":
		default:
			err = errors.Join(err, fmt.Errorf("cannot checkpoint %s in state %q", id, states[id]))
		}
	}
	return err
}

func (m machines) prepare(refresh bool) error {
	states, err := m.states()
	if err != nil {
		return err
	}
	base := states["base"]
	delete(states, "base")
	if !refresh && (base == "running" || base == "frozen") {
		return nil
	}
	if len(states) > 0 {
		if !refresh && base == "stopped" {
			// A reboot stops the frozen VMM. Its disks still back the children.
			slog.Info("preserving stopped parent", "guests", len(states))
			return nil
		}
		return errors.New("cannot rebuild parent while orbs exist")
	}
	cpus, err := positive("ORB_CPUS", "2")
	if err != nil {
		return err
	}
	memory, err := positive("ORB_MEMORY_MIB", "2048")
	if err != nil {
		return err
	}
	marker := filepath.Join(filepath.Dir(m.dir), "updated")
	if !refresh && base != "" {
		if base != "stopped" {
			return fmt.Errorf("cannot recover parent in state %q", base)
		}
		if _, err := os.Stat(marker); err != nil {
			return fmt.Errorf("cannot confirm parent preparation: %w; inspect before running prepare", err)
		}
		if err := m.do("update", "--name", "base", "--cpus", strconv.Itoa(cpus), "--mem", strconv.Itoa(memory)); err != nil {
			return err
		}
		return m.do("start", "--name", "base", "--branchable")
	}
	if base != "" {
		if err := m.do("delete", "--name", "base", "--force"); err != nil {
			return err
		}
	}
	if err := os.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	slog.Info("preparing parent", "cpus", cpus, "memory_mib", memory)
	// Pull with a small guest before enabling checkpointable memory.
	for _, args := range [][]string{
		{"create", "--name", "base", "--cpus", strconv.Itoa(cpus), "--mem", "1024", "--block-private", "--image", image, "--", "sleep", "infinity"},
		{"start", "--name", "base", "--no-workload"},
		{"stop", "--name", "base"},
		{"update", "--name", "base", "--mem", strconv.Itoa(memory)},
		{"start", "--name", "base", "--branchable"},
	} {
		if err := m.do(args...); err != nil {
			return errors.Join(err, m.do("delete", "--name", "base", "--force"))
		}
	}
	if err := m.updateCLI(); err != nil {
		return errors.Join(err, m.do("delete", "--name", "base", "--force"))
	}
	return nil
}

func (m machines) updateCLI() error {
	if err := m.do("exec", "--name", "base", "--user", "user", "--workdir", "/home/user", "--", "/usr/local/bin/amp", "update", "--porcelain"); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(filepath.Dir(m.dir), "updated"), []byte("ok\n"), 0600)
}

// A frozen parent's disks back its children, including paused guests. Only
// thaw it on a drained host, before admitting the next fresh guest.
func (m machines) admit(states map[string]string) error {
	base := states["base"]
	count := len(states)
	if base != "" {
		count--
	}
	slog.Info("admission", "guests", count)
	if os.Getenv("ORB_MAX_GUESTS") != "" {
		limit, err := positive("ORB_MAX_GUESTS", "")
		if err != nil {
			return err
		}
		if count >= limit {
			return errors.New("stored orb limit reached")
		}
	}
	if base == "stopped" {
		if count != 0 {
			return errors.New("parent stopped with dependent orbs: resume or release existing orbs before creating a new one")
		}
		if err := m.do("start", "--name", "base", "--branchable"); err != nil {
			return err
		}
	}
	if count != 0 || base == "" || os.Getenv("ORB_REFRESH_HOURS") == "" {
		return nil
	}
	hours, err := positive("ORB_REFRESH_HOURS", "")
	if err != nil {
		return err
	}
	info, err := os.Stat(filepath.Join(filepath.Dir(m.dir), "updated"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil && time.Since(info.ModTime()).Hours() < float64(hours) {
		return nil
	}
	if base == "frozen" {
		if err := m.do("stop", "--name", "base"); err != nil {
			return err
		}
		if err := m.do("start", "--name", "base", "--branchable"); err != nil {
			return err
		}
	}
	return m.updateCLI()
}
