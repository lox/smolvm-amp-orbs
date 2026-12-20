#!/usr/bin/env bash
# Exercise real branches and memory checkpoints without connecting to Amp.
set -euo pipefail
[[ -r /dev/kvm && -w /dev/kvm ]] || { echo 'Need read/write access to /dev/kvm' >&2; exit 1; }
unset AMP_ORB_PROVIDER_TOKEN AMP_API_KEY AMP_URL ORB_TOKEN ORB_OPERATION ORB_SNAPSHOT_ID ORB_PROJECT_SNAPSHOTS ORB_REFRESH_HOURS
REAL_SMOLVM=$(command -v smolvm)
export REAL_SMOLVM ORB_MAX_RUNNING=1
export ORB_IMAGE=us-central1-docker.pkg.dev/amp-prod-0/amp-orb/amp-orb:latest
root=$(mktemp -d)
export HOME=$root
vm() { "$REAL_SMOLVM" --state-dir "$root/.local/state/smolvm-amp-orbs/vm" machine "$@"; }
cleanup() {
  for name in amp-one amp-two base; do
    vm delete --name "$name" --force 2>/dev/null || true
  done
  vm ls --json | jq -e 'length == 0'
  rm -rf -- "$root"
}
trap cleanup EXIT
./smolvm-amp-orbs prepare

# Replace only the detached bootstrap payload. A fresh guest must see no
# witness from its sibling; a resumed one must see the same tmpfs and disk.
cat > "$root/smolvm" <<'SH'
#!/usr/bin/env bash
set -eu
if [[ $4 == exec && ${*: -3} == '/usr/local/bin/amp orb bootstrap' ]]; then
  set -- "${@:1:$#-3}" bash -ec '
    test "$(id -un)" = user
    case "$ORB_TOKEN" in
      first|second)
        test ! -e ~/witness && test ! -e /dev/shm/witness || exit 1
        echo "$ORB_TOKEN" > ~/witness
        cp ~/witness /dev/shm/witness ;;
      resumed)
        grep -qx first ~/witness
        cmp ~/witness /dev/shm/witness ;;
      restored)
        grep -qx second ~/witness
        test ! -e /dev/shm/witness ;;
      *) exit 1 ;;
    esac
    touch ~/"$ORB_TOKEN"'
fi
exec "$REAL_SMOLVM" "$@"
SH
chmod 700 "$root/smolvm"
job() { PATH="$root:$PATH" ORB_OPERATION=$1 ORB_ID=$2 ORB_TOKEN=${3-} ./smolvm-amp-orbs; }
spawn() {
  job spawn "$1" "$2"
  vm exec --name "$1" --user user --timeout 30s -- bash -ec 'until test -f "$HOME/$1"; do sleep 0.1; done' bash "$2"
}
spawn amp-one first
if job spawn amp-two second; then echo 'capacity check failed' >&2; exit 1; fi
job pause amp-one
job pause amp-one
vm ls --json | jq -e 'any(.[]; .name == "amp-one" and .state == "paused")'
spawn amp-two second
job delete amp-two
# A restored KVM clock would otherwise lag by at least this interval.
sleep 3
spawn amp-one resumed
before=$(date +%s%3N)
guest=$(vm exec --name amp-one --user user -- date +%s%3N)
after=$(date +%s%3N)
echo "resume clock (ms): host=$before..$after guest=$guest"
[[ $guest =~ ^[0-9]+$ ]] && (( guest >= before - 1000 && guest <= after + 1000 )) || exit 1
job delete amp-one
job delete amp-one
vm ls --json | jq -e 'length == 1 and .[0].name == "base"'

# Force an overdue CLI refresh on a drained host. Use a different orb ID
# for the snapshot reader to rule out resuming the original VM.
export ORB_REFRESH_HOURS=1 ORB_PROJECT_SNAPSHOTS=1 ORB_SNAPSHOT_ID=demo
touch -d '2 hours ago' "$root/.local/state/smolvm-amp-orbs/updated"
spawn amp-one second
job pause amp-one
job delete amp-one
spawn amp-two restored
job delete amp-two
vm ls --json | jq -e 'length == 1 and .[0].name == "base"'
