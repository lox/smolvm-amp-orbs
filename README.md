# smolvm-amp-orbs

Run self-hosted Amp orbs on a Linux KVM host with SmolVM.

This experimental provider boots Amp's default Debian image and updates the
guest CLI once before the first thread. New orbs normally branch from that clean
parent. SmolVM freezes the parent on the first branch. Only the child gets the
thread token, via `machine exec --secret-env`. Amp handles checkout and setup.
On resume, the provider sets the guest wall clock from the host as guest root
before starting bootstrap as `user`. On reconnect, it reads the clock as `user`
and corrects only confirmed skew over one second. If a clock operation fails or
takes more than a second, the provider skips bootstrap and reports an error.
It tries to pause a newly resumed guest again but leaves a running guest alone.

## Run locally

Use a dedicated, unprivileged Linux account with a private home directory,
read/write access to `/dev/kvm`, and [SmolVM](https://github.com/smol-machines/smolvm)
1.42.0 and the [Amp CLI](https://ampcode.com/manual) on `PATH`. The host needs
outbound access to Amp, its image registry and your Git host. No inbound port
or Docker daemon is required.

```sh
mise install
mise run build
./smolvm-amp-orbs prepare
```

Create a [self-hosted provider](https://ampcode.com/docs/orbs/self-hosted)
in Amp Settings → Orbs. Supply `AMP_ORB_PROVIDER_TOKEN` through your secret
manager, then run `./smolvm-amp-orbs serve`. Run only one controller per token.
Select this provider when starting a thread. `serve` prepares a missing parent
and replaces itself with `amp orb provider`, passing this same executable as
the job handler.

| Variable | Default | Meaning |
| --- | ---: | --- |
| `ORB_CPUS` | 2 | vCPUs per guest at preparation |
| `ORB_MEMORY_MIB` | 2048 | RAM per guest at preparation |
| `ORB_MAX_RUNNING` | 1 | Concurrent running children, including resumed orbs |
| `ORB_MAX_GUESTS` | unset | Total stored children, including paused orbs |
| `ORB_MIN_FREE_GIB` | unset | Minimum available GiB on the state filesystem after parent refresh for a new guest. Resume and delete remain available. |
| `ORB_REFRESH_HOURS` | unset | Minimum age before a drained parent checks for a CLI update on the next new spawn |
| `ORB_HEALTH_ADDRESS` | unset | Controller health listener, e.g. `127.0.0.1:19846` for `/readyz` |
| `ORB_PROJECT_SNAPSHOTS` | 0 | Set to `1` only for experimental disk packs on a trusted host |

`prepare` replaces the parent and refuses while any child exists. Run it after
draining the host to refresh the image or change guest sizing. Paused orbs keep
their own disk and memory until Amp sends delete. Protect the state directory
like credentials and monitor free disk space. Inspect it with:

```sh
smolvm --state-dir "$HOME/.local/state/smolvm-amp-orbs/vm" machine ls --json
```

The [example systemd unit](systemd/smolvm-amp-orbs.service) expects an `amp-orbs`
user with home `/var/lib/amp-orbs`, the provider and SmolVM in `/usr/local/bin`,
and the Amp CLI in that user's `.amp/bin`. Create `/etc/smolvm-amp-orbs.env` as
root with mode 0600 and a line `AMP_ORB_PROVIDER_TOKEN=...`. Install the unit
under `/etc/systemd/system`, run `systemctl daemon-reload` and then
`systemctl enable --now smolvm-amp-orbs`.

## Limits

Use a test host and trusted workspace. Guests use `--block-private` and cannot
reach private Git servers. Only the default Amp image is supported.
Jobs serialize under a local file lock. At capacity a new spawn
fails rather than evicting another thread. The running limit does not bound
checkpoint storage or host memory during preparation.

For planned maintenance, let work finish and archive active threads. Verify
that all guests are paused before stopping the service. A supervisor that can
stop the controller while leaving VMMs alive can run `smolvm-amp-orbs pause-all`
under the same account before stopping the VMMs. It serializes with dispatch,
attempts every running guest and exits nonzero on failure. The example unit
does not perform this step. A crash can lose work since the last checkpoint.

After a restart with no children, `serve` reapplies the configured CPU and
memory sizes and restarts the prepared parent without fetching an image or
updating the CLI. A missing preparation marker on a stopped parent requires
inspection before an explicit `prepare`.

`serve` leaves a stopped parent's disks untouched while any
children exist. Amp can resume or delete them. The provider rejects new
guests until the last dependent guest is gone. The next spawn restarts
the parent without pulling another image. Keep the
SmolVM version and host compatible with saved checkpoints. Drain completely
before changing guest sizes, upgrading SmolVM or replacing the parent.

Use a dedicated filesystem to cap disk usage and enable **Idle Orb Cleanup** in
Amp Settings to reclaim old threads. Only Amp decides when to delete a thread
checkpoint. Archiving alone does not delete it. The provider logs elapsed
milliseconds for jobs and machine operations. The refresh interval only applies
when no children remain. Paused orbs still depend on the parent.

## Experimental project snapshots

By default each new project runs setup. With snapshots enabled, a pause with
`ORB_SNAPSHOT_ID` stops the setup VM and packs its disk, never its RAM. Only a
new orb with that snapshot ID can import it. An ordinary pause still saves RAM.
Run `smolvm-amp-orbs gc` periodically to remove expired packs and interrupted
pack directories after 72 hours. Keep setups free of saved credentials: files
can be shared with other project members. Packing the full image can use
several GiB of temporary space and memory. Cross-orb restore is unverified.

## Verify

Buildkite's hosted queue runs `mise run lint`, `mise run test` and
`mise run build` via `.buildkite/pipeline.yml`. The controller tests use a
stand-in for the SmolVM CLI. On a trusted KVM host with `jq`, run
`mise run integration` to pull the real image, branch two guests, verify
isolation, pause and resume, and delete them. The final phase refreshes the
parent and exercises experimental full-disk packing and restore even when
snapshots are disabled for the service. Use a dedicated test machine with
spare memory and disk capacity. This uses a temporary home and
substitutes a local witness for the authenticated bootstrap command. It needs
no provider token. Never run untrusted pull requests on your provider host.

## Releases

`mise run package` builds static Linux amd64 and arm64 binaries and checksums
in `dist/`. To publish, enable tag builds in Buildkite, protect `v*` tags and
restrict the Buildkite secret `SMOLVM_ORBS_RELEASE_TOKEN` to this pipeline's
trusted release tags only. It needs Contents write on this repository only.
Never provide it to branch or pull request jobs. A `vMAJOR.MINOR.PATCH` tag
on a commit reachable from `main` publishes a GitHub release after checks pass.
