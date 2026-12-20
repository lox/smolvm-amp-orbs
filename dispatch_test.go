package main

import (
	"os"
	"strings"
	"testing"
)

func TestLifecycle(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("AMP_ORB_PROVIDER_TOKEN", "controller-only")
	t.Setenv("ORB_TOKEN", "child-only")
	t.Setenv("ORB_IMAGE", "us-central1-docker.pkg.dev/amp-prod-0/amp-orb/amp-orb:latest")
	t.Setenv("ORB_ID", "amp-one")
	t.Setenv("ORB_MAX_RUNNING", "1")
	t.Setenv("ORB_MAX_GUESTS", "1")
	t.Setenv("ORB_MIN_FREE_GIB", "")
	t.Setenv("ORB_REFRESH_HOURS", "")
	t.Setenv("ORB_PROJECT_SNAPSHOTS", "0")
	t.Setenv("AMP_URL", "https://example.org")
	const stub = `#!/bin/sh
set -eu
test -z "${AMP_ORB_PROVIDER_TOKEN-}"
if [ "$3" = pack ]; then
  test -z "${ORB_TOKEN-}"
  test "$4 $5 $6 $7 $8" = 'create --from-vm amp-one --include-workspace --output'
  echo disk > "$9.smolmachine"
  if [ "${FAIL_PACK-}" = yes ]; then exit 5; fi
  exit 0
fi
test "$1" = --state-dir && test "$3" = machine || exit 2
shift 3
case "$*" in *child-only*|*controller-only*) exit 3;; esac
case "$*" in
  *'orb bootstrap') test "$ORB_TOKEN" = child-only;;
  *) test -z "${ORB_TOKEN-}";;
esac
case "$*" in
  'exec --name amp-one --user user --timeout 5s -- /usr/bin/date +%s%N')
    echo probe >> "$HOME/calls"
    if [ "${SLOW_PROBE-}" = yes ]; then sleep 1; fi
    if [ "${SKEW-}" = yes ]; then echo 0; else date +%s%N; fi
    exit 0;;
  'exec --name amp-one --user 0 --timeout 5s -- /usr/bin/date -u -s @'*)
    stamp=${12#@}
    test "${stamp%.*}" -ge "$(($(date +%s)-2))"
    test "${stamp%.*}" -le "$(date +%s)"
    echo clock >> "$HOME/calls"
    if [ "${SLOW_CLOCK-}" = yes ]; then sleep 1; fi
    test "${FAIL_CLOCK-}" != yes
    exit 0;;
esac
if [ "$1" = ls ]; then echo "$INVENTORY"; else echo "$*" >> "$HOME/calls"; fi
if [ "$1" = pause ] && [ "${FAIL_PAUSE-}" = yes ]; then exit 6; fi
if [ "$1" = exec ] && [ "${FAIL_EXEC-}" = yes ]; then exit 4; fi
`
	if err := os.WriteFile(dir+"/smolvm", []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	const running = `[{"name":"amp-one","state":"running"}]`
	const paused = `[{"name":"amp-one","state":"paused"}]`
	const base = `[{"name":"base","state":"frozen"}]`
	const recovered = `[{"name":"base","state":"stopped"},{"name":"amp-one","state":"paused"}]`
	const bootstrap = "exec --name amp-one --user user --workdir /home/user --detach --secret-env ORB_TOKEN=ORB_TOKEN --env AMP_URL=https://example.org -- /usr/local/bin/amp orb bootstrap\n"
	for _, tc := range []struct {
		name, op, inventory, want string
		fail                      bool
	}{
		{"new", "spawn", base, "branch --from base --freeze-source --branchable --name amp-one\n" + bootstrap, false},
		{"second", "spawn", `[{"name":"base","state":"frozen"},{"name":"amp-two","state":"running"}]`, "branch --from base --freeze-source --branchable --name amp-one\n" + bootstrap, false},
		{"third running", "spawn", `[{"name":"amp-two","state":"running"},{"name":"amp-three","state":"running"}]`, "", true},
		{"third stored", "spawn", `[{"name":"base","state":"frozen"},{"name":"amp-two","state":"paused"},{"name":"amp-three","state":"running"}]`, "branch --from base --freeze-source --branchable --name amp-one\n" + bootstrap, false},
		{"fourth stored", "spawn", `[{"name":"amp-two","state":"paused"},{"name":"amp-three","state":"paused"},{"name":"amp-four","state":"paused"}]`, "", true},
		{"resume after shutdown", "spawn", recovered, "resume --name amp-one\nclock\n" + bootstrap, false},
		{"retry", "spawn", running, "probe\n" + bootstrap, false},
		{"retry skew", "spawn", running, "probe\nclock\n" + bootstrap, false},
		{"slow probe", "spawn", running, "probe\n", true},
		{"pause", "pause", running, "pause --name amp-one\n", false},
		{"paused", "pause", paused, "", false},
		{"resume", "spawn", paused, "resume --name amp-one\nclock\n" + bootstrap, false},
		{"clock failure", "spawn", paused, "resume --name amp-one\nclock\npause --name amp-one\n", true},
		{"slow clock", "spawn", paused, "resume --name amp-one\nclock\npause --name amp-one\n", true},
		{"rollback failure", "spawn", paused, "resume --name amp-one\nclock\npause --name amp-one\n", true},
		{"retry clock failure", "spawn", running, "probe\nclock\n", true},
		{"delete", "delete", paused, "delete --name amp-one --force\n", false},
		{"deleted", "delete", base, "", false},
		{"stored limit", "spawn", `[{"name":"amp-two","state":"paused"}]`, "", true},
		{"low disk", "spawn", base, "", true},
		{"defer refresh", "spawn", `[{"name":"base","state":"frozen"},{"name":"amp-two","state":"paused"}]`, "branch --from base --freeze-source --branchable --name amp-one\n" + bootstrap, false},
		{"refresh", "spawn", base, "stop --name base\nstart --name base --branchable\nexec --name base --user user --workdir /home/user -- /usr/local/bin/amp update --porcelain\nbranch --from base --freeze-source --branchable --name amp-one\n" + bootstrap, false},
		{"full", "spawn", `[{"name":"amp-two","state":"running"}]`, "", true},
		{"full on resume", "spawn", `[{"name":"amp-two","state":"running"},{"name":"amp-one","state":"paused"}]`, "", true},
		{"bad inventory", "delete", "bad", "", true},
		{"missing inventory", "delete", "null", "", true},
		{"failed branch bootstrap", "spawn", base, "branch --from base --freeze-source --branchable --name amp-one\n" + bootstrap + "delete --name amp-one --force\n", true},
		{"failed resume bootstrap", "spawn", paused, "resume --name amp-one\nclock\n" + bootstrap + "pause --name amp-one\n", true},
		{"failed reconnect", "spawn", running, "probe\n" + bootstrap, true},
		{"wrong id", "delete", base, "", true},
		{"missing token", "spawn", base, "", true},
		{"wrong image", "spawn", base, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("INVENTORY", tc.inventory)
			t.Setenv("ORB_OPERATION", tc.op)
			if strings.HasPrefix(tc.name, "failed") {
				t.Setenv("FAIL_EXEC", "yes")
			}
			switch tc.name {
			case "second", "third running", "third stored", "fourth stored":
				t.Setenv("ORB_MAX_RUNNING", "2")
				t.Setenv("ORB_MAX_GUESTS", "3")
			case "slow probe":
				t.Setenv("SLOW_PROBE", "yes")
			case "retry skew":
				t.Setenv("SKEW", "yes")
			case "retry clock failure":
				t.Setenv("SKEW", "yes")
				t.Setenv("FAIL_CLOCK", "yes")
			case "slow clock":
				t.Setenv("SLOW_CLOCK", "yes")
			case "rollback failure":
				t.Setenv("FAIL_PAUSE", "yes")
				fallthrough
			case "clock failure":
				t.Setenv("FAIL_CLOCK", "yes")
			case "low disk", "resume", "delete":
				t.Setenv("ORB_MIN_FREE_GIB", "999999999")
			case "defer refresh":
				t.Setenv("ORB_MAX_GUESTS", "2")
				t.Setenv("ORB_REFRESH_HOURS", "1")
			case "refresh":
				t.Setenv("ORB_REFRESH_HOURS", "1")
			case "wrong id":
				t.Setenv("ORB_ID", "base")
			case "missing token":
				t.Setenv("ORB_TOKEN", "")
			case "wrong image":
				t.Setenv("ORB_IMAGE", "other")
			}
			if err := os.WriteFile(dir+"/calls", nil, 0600); err != nil {
				t.Fatal(err)
			}
			err := run(nil)
			if (err != nil) != tc.fail {
				t.Fatalf("run: %v", err)
			}
			calls, err := os.ReadFile(dir + "/calls")
			if err != nil {
				t.Fatal(err)
			}
			if strings.TrimSpace(string(calls)) != strings.TrimSpace(tc.want) {
				t.Fatalf("got %q, want %q", calls, tc.want)
			}
		})
	}
	t.Run("snapshot routing", func(t *testing.T) {
		t.Setenv("ORB_PROJECT_SNAPSHOTS", "1")
		t.Setenv("ORB_SNAPSHOT_ID", "project-a")
		t.Setenv("INVENTORY", running)
		t.Setenv("ORB_OPERATION", "pause")
		if err := run(nil); err != nil {
			t.Fatal(err)
		}
		t.Setenv("ORB_SNAPSHOT_ID", "project-b")
		t.Setenv("INVENTORY", paused)
		if err := run(nil); err == nil {
			t.Fatal("acknowledged a project pack for an already checkpointed guest")
		}
		t.Setenv("INVENTORY", running)
		t.Setenv("FAIL_PACK", "yes")
		if err := run(nil); err == nil {
			t.Fatal("failed pack reported success")
		}
		t.Setenv("INVENTORY", base)
		t.Setenv("ORB_OPERATION", "spawn")
		t.Setenv("ORB_ID", "amp-two")
		for _, item := range []struct{ id, action string }{{"project-a", "create --name amp-two --from "}, {"project-b", "branch --from base "}} {
			t.Setenv("ORB_SNAPSHOT_ID", item.id)
			if err := os.WriteFile(dir+"/calls", nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := run(nil); err != nil {
				t.Fatal(err)
			}
			calls, err := os.ReadFile(dir + "/calls")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(string(calls), item.action) {
				t.Fatalf("%s: %s", item.id, calls)
			}
		}
	})
	t.Run("new guest during recovery", func(t *testing.T) {
		t.Setenv("INVENTORY", recovered)
		t.Setenv("ORB_OPERATION", "spawn")
		t.Setenv("ORB_ID", "amp-two")
		t.Setenv("ORB_MAX_GUESTS", "2")
		if err := os.WriteFile(dir+"/calls", nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := run(nil); err == nil {
			t.Fatal("admitted a new guest over dependent disks")
		}
		if calls, err := os.ReadFile(dir + "/calls"); err != nil || len(calls) != 0 {
			t.Fatalf("touched storage during recovery: %q, %v", calls, err)
		}
		t.Setenv("INVENTORY", `[{"name":"base","state":"stopped"}]`)
		if err := run(nil); err != nil {
			t.Fatal(err)
		}
		want := "start --name base --branchable\nbranch --from base --freeze-source --branchable --name amp-two\n" + strings.Replace(bootstrap, "amp-one", "amp-two", 1)
		if calls, err := os.ReadFile(dir + "/calls"); err != nil || string(calls) != want {
			t.Fatalf("did not reuse drained parent: %q, %v", calls, err)
		}
	})
	t.Run("service stop", func(t *testing.T) {
		t.Setenv("INVENTORY", `[{"name":"base","state":"frozen"},{"name":"amp-one","state":"running"},{"name":"amp-two","state":"paused"},{"name":"amp-three","state":"running"}]`)
		for _, fail := range []string{"no", "yes"} {
			t.Setenv("FAIL_PAUSE", fail)
			if err := os.WriteFile(dir+"/calls", nil, 0600); err != nil {
				t.Fatal(err)
			}
			err := run([]string{"pause-all"})
			if (err != nil) != (fail == "yes") {
				t.Fatalf("pause-all: %v", err)
			}
			calls, err := os.ReadFile(dir + "/calls")
			if err != nil || string(calls) != "pause --name amp-one\npause --name amp-three\n" {
				t.Fatalf("pause calls: %q, %v", calls, err)
			}
		}
	})
	t.Run("service recovery", func(t *testing.T) {
		t.Setenv("INVENTORY", recovered)
		if err := os.WriteFile(dir+"/calls", nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := locked(func(m machines) error { return m.prepare(false) }); err != nil {
			t.Fatal(err)
		}
		if err := run([]string{"prepare"}); err == nil {
			t.Fatal("explicit rebuild allowed with dependent guests")
		}
		if calls, err := os.ReadFile(dir + "/calls"); err != nil || len(calls) != 0 {
			t.Fatalf("changed backing disks during recovery: %q, %v", calls, err)
		}
	})
	t.Run("prepare", func(t *testing.T) {
		t.Setenv("INVENTORY", paused)
		t.Setenv("ORB_CPUS", "3")
		t.Setenv("ORB_MEMORY_MIB", "3072")
		if err := run([]string{"prepare"}); err == nil {
			t.Fatal("replaced a parent with a paused child")
		}
		t.Setenv("INVENTORY", "[]")
		if err := run([]string{"prepare"}); err != nil {
			t.Fatal(err)
		}
		calls, err := os.ReadFile(dir + "/calls")
		if err != nil {
			t.Fatal(err)
		}
		want := `create --name base --cpus 3 --mem 1024 --block-private --image ` + image + ` -- sleep infinity
start --name base --no-workload
stop --name base
update --name base --mem 3072
start --name base --branchable
exec --name base --user user --workdir /home/user -- /usr/local/bin/amp update --porcelain
`
		if !strings.HasSuffix(string(calls), want) {
			t.Fatalf("got %q, want %q", calls, want)
		}
		t.Setenv("INVENTORY", `[{"name":"base","state":"stopped"}]`)
		t.Setenv("ORB_MEMORY_MIB", "1024")
		t.Setenv("FAIL_EXEC", "yes") // The updater is unavailable during boot.
		if err := os.WriteFile(dir+"/calls", nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := locked(func(m machines) error { return m.prepare(false) }); err != nil {
			t.Fatal(err)
		}
		want = "update --name base --cpus 3 --mem 1024\nstart --name base --branchable\n"
		if calls, err := os.ReadFile(dir + "/calls"); err != nil || string(calls) != want {
			t.Fatalf("restarting prepared parent: %q, %v", calls, err)
		}
	})
}
