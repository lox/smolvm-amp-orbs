package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"time"
)

var orbID = regexp.MustCompile(`^amp-[a-zA-Z0-9][a-zA-Z0-9-]*$`)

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
		if path := m.snapshot(); path != "" && (state == "running" || state == "stopped") {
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
			// A failed pause after a clock error can leave a resumed guest running.
			now := time.Now()
			stamp := fmt.Sprintf("@%d.%09d", now.Unix(), now.Nanosecond())
			err = m.do("exec", "--name", id, "--user", "0", "--timeout", "5s", "--", "/usr/bin/date", "-u", "-s", stamp)
			if err == nil && time.Since(now) > time.Second {
				err = errors.New("timestamp more than one second old")
			}
			if err != nil {
				err = fmt.Errorf("set guest clock: %w", err)
				if state == "paused" {
					return errors.Join(err, m.do("pause", "--name", id))
				}
				return err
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
