package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var orbID = regexp.MustCompile(`^amp-[a-zA-Z0-9][a-zA-Z0-9-]*$`)

func staleSample(start, end time.Time) bool {
	// The monotonic clock can stop during host suspend. Check wall time too.
	return end.Sub(start) > time.Second || end.Sub(start.Round(0)).Abs() > time.Second
}

func (m machines) syncClock(id string, running bool) error {
	// A failed rollback can leave a resumed guest running. Avoid stepping
	// the clock of an already healthy guest on a normal reconnect.
	if running {
		start := time.Now()
		out, err := m.command("exec", "--name", id, "--user", "user", "--timeout", "5s", "--", "/usr/bin/date", "+%s%N").Output()
		end := time.Now()
		if err != nil {
			return fmt.Errorf("read guest clock: %w", err)
		}
		if staleSample(start, end) {
			return errors.New("stale guest clock probe")
		}
		ns, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
		if err != nil {
			return errors.New("invalid guest clock")
		}
		guest := time.Unix(0, ns)
		if !guest.Before(start.Add(-time.Second)) && !guest.After(end.Add(time.Second)) {
			return nil
		}
	}
	now := time.Now()
	stamp := fmt.Sprintf("@%d.%09d", now.Unix(), now.Nanosecond())
	if err := m.do("exec", "--name", id, "--user", "0", "--timeout", "5s", "--", "/usr/bin/date", "-u", "-s", stamp); err != nil {
		return fmt.Errorf("set guest clock: %w", err)
	}
	if staleSample(now, time.Now()) {
		return errors.New("stale guest clock update")
	}
	return nil
}

func dispatch(m machines) (result error) {
	start := time.Now()
	id, op := os.Getenv("ORB_ID"), os.Getenv("ORB_OPERATION")
	defer func() {
		slog.Info("job finished", "operation", op, "elapsed_ms", time.Since(start).Milliseconds(), "ok", result == nil)
	}()
	if !orbID.MatchString(id) {
		return errors.New("invalid ORB_ID")
	}
	states, err := m.states()
	if err != nil {
		return err
	}
	state := states[id]
	slog.Info("dispatch", "operation", op, "orb", id, "state", state)
	switch op {
	case "delete":
		if state == "" {
			return nil
		}
		return m.do("delete", "--name", id, "--force")
	case "pause":
		if path := m.snapshot(); path != "" {
			if state != "running" && state != "stopped" {
				return fmt.Errorf("cannot export project snapshot from state %q; start the guest before retrying", state)
			}
			if state == "running" {
				if err := m.do("stop", "--name", id); err != nil {
					return err
				}
			}
			return m.saveSnapshot(id, path)
		}
		switch state {
		case "running":
			return m.do("pause", "--name", id)
		case "", "paused", "stopped", "created":
			return nil
		}
	case "spawn":
		if os.Getenv("ORB_IMAGE") != image {
			return errors.New("only the default Amp image is supported")
		}
		token := os.Getenv("ORB_TOKEN")
		if token == "" {
			return errors.New("missing ORB_TOKEN")
		}
		max, err := positive("ORB_MAX_RUNNING", "1")
		if err != nil {
			return err
		}
		for name, s := range states {
			if name != "base" && name != id && s != "paused" && s != "stopped" && s != "created" {
				max--
			}
		}
		if state != "running" && max <= 0 {
			return errors.New("running orb limit reached")
		}
		switch state {
		case "":
			if err := m.admit(states); err != nil {
				return err
			}
			err = m.newGuest(id)
		case "paused", "running":
			if state == "paused" {
				if err := m.do("resume", "--name", id); err != nil {
					return err
				}
			}
			err = m.syncClock(id, state == "running")
			if err != nil && state == "paused" {
				return errors.Join(err, m.do("pause", "--name", id))
			}
		case "created", "stopped":
			err = m.do("start", "--name", id, "--branchable")
		default:
			return fmt.Errorf("cannot spawn from state %q", state)
		}
		if err != nil {
			return err
		}
		args := []string{"exec", "--name", id, "--user", "user", "--workdir", "/home/user", "--detach", "--secret-env", "ORB_TOKEN=ORB_TOKEN"}
		if url := os.Getenv("AMP_URL"); url != "" {
			args = append(args, "--env", "AMP_URL="+url)
		}
		cmd := m.command(append(args, "--", "/usr/local/bin/amp", "orb", "bootstrap")...)
		cmd.Env = append(cmd.Env, "ORB_TOKEN="+token)
		if err := cmd.Run(); err != nil {
			launchErr := fmt.Errorf("launch bootstrap: %w", err)
			// Release capacity without discarding a returning thread's work.
			switch state {
			case "":
				return errors.Join(launchErr, m.do("delete", "--name", id, "--force"))
			case "paused", "stopped", "created":
				return errors.Join(launchErr, m.do("pause", "--name", id))
			}
			return launchErr
		}
		return nil
	}
	return fmt.Errorf("unsupported operation %q in state %q", op, state)
}
