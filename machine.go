package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

const image = "us-central1-docker.pkg.dev/amp-prod-0/amp-orb/amp-orb:latest"

type machines struct{ dir string }

func (m machines) command(args ...string) *exec.Cmd {
	cmd := exec.Command("smolvm", append([]string{"--state-dir", m.dir, "machine"}, args...)...)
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
	cmd := m.command(args...)
	cmd.Stdout = os.Stdout
	if err := cmd.Run(); err != nil {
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
	if base != "" {
		if err := m.do("delete", "--name", "base", "--force"); err != nil {
			return err
		}
	}
	slog.Info("preparing parent", "cpus", cpus, "memory_mib", memory)
	// Pull with a small guest before enabling checkpointable memory.
	for _, args := range [][]string{
		{"create", "--name", "base", "--cpus", strconv.Itoa(cpus), "--mem", "1024", "--block-private", "--image", image, "--", "sleep", "infinity"},
		{"start", "--name", "base", "--no-workload"},
		{"stop", "--name", "base"},
		{"update", "--name", "base", "--mem", strconv.Itoa(memory)},
		{"start", "--name", "base", "--branchable"},
		{"exec", "--name", "base", "--user", "user", "--workdir", "/home/user", "--", "/usr/local/bin/amp", "update", "--porcelain"},
	} {
		if err := m.do(args...); err != nil {
			return errors.Join(err, m.do("delete", "--name", "base", "--force"))
		}
	}
	return nil
}
