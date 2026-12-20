// Command smolvm-amp-orbs runs an Amp orb provider on a Linux KVM host.
package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
)

const usage = `Usage: smolvm-amp-orbs prepare | serve | pause-all | gc
  prepare  Build a fresh parent when no orbs exist
  serve    Prepare or recover local state and run amp orb provider
  pause-all  Checkpoint running orbs after stopping the controller
  gc       Remove expired project packs, never thread checkpoints

Environment: AMP_ORB_PROVIDER_TOKEN (serve), ORB_CPUS (2),
ORB_MEMORY_MIB (2048), ORB_MAX_RUNNING (1), ORB_MAX_GUESTS (optional),
ORB_MIN_FREE_GIB (optional), ORB_HEALTH_ADDRESS (optional),
ORB_PROJECT_SNAPSHOTS (0), ORB_REFRESH_HOURS (optional).`

func main() {
	if err := run(os.Args[1:]); err != nil {
		slog.Error("provider failed", "error", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 && os.Getenv("ORB_OPERATION") != "" {
		return locked(dispatch)
	}
	if len(args) != 1 {
		return errors.New(usage)
	}
	switch args[0] {
	case "-h", "--help":
		fmt.Println(usage)
		return nil
	case "prepare":
		return locked(func(m machines) error { return m.prepare(true) })
	case "gc":
		return locked(machines.gc)
	case "pause-all":
		return locked(machines.pauseAll)
	case "serve":
		if os.Getenv("AMP_ORB_PROVIDER_TOKEN") == "" {
			return errors.New("set AMP_ORB_PROVIDER_TOKEN")
		}
		amp, err := exec.LookPath("amp")
		if err != nil {
			return err
		}
		self, err := os.Executable()
		if err != nil {
			return err
		}
		if err := locked(func(m machines) error { return m.prepare(false) }); err != nil {
			return err
		}
		argv := []string{"amp", "orb", "provider"}
		if addr := os.Getenv("ORB_HEALTH_ADDRESS"); addr != "" {
			argv = append(argv, "--health-address", addr)
		}
		return syscall.Exec(amp, append(argv, self), os.Environ())
	default:
		return errors.New(usage)
	}
}

func positive(key, fallback string) (int, error) {
	value := os.Getenv(key)
	if value == "" {
		value = fallback
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%s must be a positive integer", key)
	}
	return n, nil
}

// Amp starts a separate process per job. Keep inventory and admission under
// the same lock, but release it before replacing ourselves with the controller.
func locked(fn func(machines) error) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(home, ".local/state/smolvm-amp-orbs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	return fn(machines{filepath.Join(dir, "vm")})
}
