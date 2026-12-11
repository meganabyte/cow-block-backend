#!/usr/bin/env bash
# Measures the snapshot format on real workloads. Each workload gets a fresh
# session on the same base: nbdserver serves the device, the host kernel
# attaches it as /dev/nbd0 through nbd-client, and ext4 is mounted on it.
# Unmounting and detaching makes the server write its snapshot, and snapstat
# reports how many extents it holds and what describing them cost.
#
# Linux only. Run as a normal user with sudo, after `sudo modprobe nbd`, with
# nbd-client, git, npm and python3 installed. Build the base with build-base.sh.
# Usage: ./run.sh path/to/nbdserver path/to/snapstat path/to/base.img
set -euo pipefail

# The workloads. Each runs inside the mounted device, with HOME and TMPDIR on
# it too, so caches and temporary files land on the device as they would in a
# sandbox. Versions are pinned so that a rerun writes the same files.

# An agent editing code: append to existing files and create a few new ones.
edit() {
  local files=(project/email/*.py)
  for f in "${files[@]:0:10}"; do printf '\n# edited\n' >>"$f"; done
  mkdir notes
  for i in $(seq 20); do head -c $((1024 + i * 400)) /dev/urandom | base64 >"notes/note$i.txt"; done
}

# Thousands of new files.
git_clone() {
  git clone -q --depth 1 --branch 5.1 https://github.com/django/django
}

# Thousands of small files across many folders.
npm_install() {
  mkdir web
  cd web
  npm init -y >/dev/null
  npm install --no-audit --no-fund --loglevel=error \
    express@4.21.1 react@18.3.1 react-dom@18.3.1 typescript@5.6.3 eslint@9.14.0 prettier@3.3.3
}

# A database changing pages in place, the scattered case: 20,000 random row
# updates in 200 transactions, to the table build-base.sh created.
sqlite_update() {
  python3 - <<'EOF'
import random, sqlite3
con = sqlite3.connect("app.db")
rng = random.Random(2)
rows = con.execute("select count(*) from items").fetchone()[0]
for _ in range(200):
    with con:
        for _ in range(100):
            con.execute("update items set payload = ? where id = ?", (rng.randbytes(200), rng.randrange(rows)))
con.close()
EOF
}

workloads=(edit git_clone npm_install sqlite_update)

[ $# -eq 3 ] || { echo "usage: $0 path/to/nbdserver path/to/snapstat path/to/base.img" >&2; exit 2; }
server_bin=$(realpath "$1")
snapstat_bin=$(realpath "$2")
base=$(realpath "$3")
dev=${NBD_DEVICE:-/dev/nbd0}
sys=/sys/block/$(basename "$dev")

[ "$(id -u)" -ne 0 ] || { echo "run as a normal user with sudo, not as root" >&2; exit 1; }
[ -b "$dev" ] || { echo "$dev not found: run sudo modprobe nbd" >&2; exit 1; }
for cmd in nbd-client e2fsck git npm python3; do
  command -v "$cmd" >/dev/null || { echo "$cmd not found" >&2; exit 1; }
done
[ ! -e "$sys/pid" ] || { echo "$dev is already attached" >&2; exit 1; }

work=$(mktemp -d)
cd "$work"
mkdir mnt
server_pid=""

fail() {
  echo "FAIL: $*" >&2
  sed 's/^/  server: /' server.log >&2
  exit 1
}

# Leaves nothing attached, mounted or running, whatever step failed.
cleanup() {
  local status=$?
  set +e
  cd /
  mountpoint -q "$work/mnt" && sudo umount "$work/mnt"
  [ -e "$sys/pid" ] && sudo nbd-client -d "$dev" >/dev/null 2>&1
  [ -n "$server_pid" ] && kill "$server_pid" 2>/dev/null
  if [ "$status" -eq 0 ]; then
    mountpoint -q "$work/mnt" || rm -rf "$work"
  else
    echo "left $work for inspection" >&2
  fi
}
trap cleanup EXIT

# Starts a server with no snapshot, so the session begins from the base, and
# attaches it. The device only accepts whole blocks, hence -b 4096.
start_session() {
  rm -f snap.bin nbd.sock
  "$server_bin" -base "$base" -snapshot snap.bin -socket "$work/nbd.sock" >>server.log 2>&1 &
  server_pid=$!
  for _ in $(seq 50); do [ -S nbd.sock ] && break; sleep 0.1; done
  [ -S nbd.sock ] || fail "server did not open its socket"
  sudo nbd-client -unix "$work/nbd.sock" -b 4096 -N default "$dev" >/dev/null
}

# Detaching makes the server write snap.bin and exit. The host kernel drops
# the pid file and the device's page cache together, so once it's gone the
# next session can't read stale data.
end_session() {
  sudo nbd-client -d "$dev" >/dev/null
  wait "$server_pid" || fail "server exited with status $?"
  server_pid=""
  for _ in $(seq 100); do [ -e "$sys/pid" ] || return 0; sleep 0.1; done
  fail "$dev still attached 10s after detach"
}

for workload in "${workloads[@]}"; do
  start_session
  sudo mount "$dev" mnt
  (
    cd mnt
    export HOME=$PWD/home TMPDIR=$PWD/tmp
    "$workload"
  )
  sudo umount mnt # Flushes everything to the device: this is the pause.
  sudo e2fsck -fn "$dev" >/dev/null || fail "$workload left the filesystem inconsistent"
  end_session
  echo "$workload: $("$snapstat_bin" "$base" snap.bin)"
done
