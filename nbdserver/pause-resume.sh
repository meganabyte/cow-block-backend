#!/usr/bin/env bash
# End-to-end test of the device as a real Linux disk. nbdserver serves it as an
# ordinary user, and the host kernel attaches it as /dev/nbd0 through nbd-client.
# The script mounts ext4 on it, standing in for a guest VM, and writes files.
# It pauses (the server saves its snapshot and exits) and resumes from the
# snapshot in a new server process. Then it checks every file and runs fsck.
#
# Linux only. Run as a normal user with sudo, after `sudo modprobe nbd`.
# Usage: ./pause-resume.sh ./nbdserver    (NBD_DEVICE=/dev/nbd1 for another device)
set -euo pipefail

[ $# -eq 1 ] || { echo "usage: $0 path/to/nbdserver" >&2; exit 2; }
server_bin=$(realpath "$1")
dev=${NBD_DEVICE:-/dev/nbd0}
sys=/sys/block/$(basename "$dev")

fail() {
  echo "FAIL: $*" >&2
  [ -f "$work/server.log" ] && sed 's/^/  server: /' "$work/server.log" >&2
  exit 1
}

# The point is that the server needs no root, so the script itself must not have it.
[ "$(id -u)" -ne 0 ] || { echo "run as a normal user with sudo, not as root" >&2; exit 1; }
[ -b "$dev" ] || { echo "$dev not found: run sudo modprobe nbd" >&2; exit 1; }
for cmd in nbd-client mkfs.ext4 e2fsck sha256sum; do
  command -v "$cmd" >/dev/null || { echo "$cmd not found" >&2; exit 1; }
done
[ ! -e "$sys/pid" ] || { echo "$dev is already attached" >&2; exit 1; }

work=$(mktemp -d)
cd "$work"
server_pid=""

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

start_server() {
  rm -f nbd.sock
  "$server_bin" -base base.img -snapshot snap.bin -socket "$work/nbd.sock" >>server.log 2>&1 &
  server_pid=$!
  for _ in $(seq 50); do [ -S nbd.sock ] && break; sleep 0.1; done
  [ -S nbd.sock ] || fail "server did not open its socket"
  server_user=$(ps -o user= -p "$server_pid")
  [ "$server_user" != root ] || fail "server is running as root"
}

attach() {
  sudo nbd-client -unix "$work/nbd.sock" -b 4096 -N default "$dev" >/dev/null
  # The device rejects anything that isn't 4096-aligned, so the host kernel
  # has to use 4096-byte blocks.
  [ "$(cat "$sys/queue/logical_block_size")" = 4096 ] || fail "logical block size is not 4096"
  [ $(( $(cat "$sys/size") * 512 )) -eq "$(stat -c %s base.img)" ] || fail "device size differs from the base"
}

# Detaching must make the server save its snapshot and exit 0 by itself.
detach_and_wait() {
  sudo nbd-client -d "$dev" >/dev/null
  for _ in $(seq 100); do kill -0 "$server_pid" 2>/dev/null || break; sleep 0.1; done
  kill -0 "$server_pid" 2>/dev/null && fail "server still running 10s after detach"
  local status=0
  wait "$server_pid" || status=$?
  server_pid=""
  [ "$status" -eq 0 ] || fail "server exited with status $status"

  # The host kernel drops the pid file and the device's page cache together, so
  # once it's gone the next session can't read stale data or fail with EBUSY.
  for _ in $(seq 100); do [ -e "$sys/pid" ] || return 0; sleep 0.1; done
  fail "$dev still attached 10s after detach"
}

# Every file's hash, sorted, so two sessions can be compared with diff.
# lost+found is root-only, and the script reads as a normal user.
manifest() {
  (cd mnt && find . -path ./lost+found -prune -o -type f -print0 | sort -z | xargs -0 -r sha256sum)
}

echo "== base image"
mkdir -p seed/src/lib seed/etc
for i in $(seq 20); do head -c $((i * 1237)) /dev/urandom >"seed/src/file$i.txt"; done
head -c 4M /dev/urandom >seed/big.bin
echo "hello" >seed/etc/motd
# -b 4096: below 512 MiB mkfs picks 1 KiB blocks, which won't mount on this device.
# lazy_*_init=0: no background zeroing that would write during the test.
mkfs.ext4 -F -q -b 4096 -m 0 -E lazy_itable_init=0,lazy_journal_init=0 -d seed base.img 256M
mkdir mnt

echo "== session 1: write"
start_server
attach
sudo mount "$dev" mnt
sudo chown "$(id -un)" mnt
head -c 32M /dev/urandom >mnt/random.bin
for d in $(seq 20); do
  mkdir "mnt/dir$d"
  for f in $(seq 50); do head -c $(( (d * 50 + f) * 37 % 20000 + 1 )) /dev/urandom >"mnt/dir$d/f$f"; done
done
echo "appended" >>mnt/src/file1.txt
printf 'patched' | dd of=mnt/src/file2.txt bs=1 seek=1000 conv=notrunc status=none
truncate -s 123 mnt/src/file3.txt
rm mnt/src/file4.txt
mv mnt/src/file5.txt mnt/src/lib/moved.txt
manifest >want.txt
echo "server ran as $server_user; $(wc -l <want.txt) files"

echo "== pause"
sudo umount mnt
sudo e2fsck -fn "$dev"
detach_and_wait
[ -s snap.bin ] || fail "no snapshot written"
echo "snapshot: $(( $(stat -c %s snap.bin) / 1024 )) KiB, base image: $(( $(stat -c %s base.img) / 1024 )) KiB"

echo "== session 2: resume from the snapshot"
start_server
attach
sudo e2fsck -fn "$dev" # Before mounting, so it checks exactly the restored image.
sudo mount -o ro "$dev" mnt
manifest >got.txt
# diff, not sha256sum -c, also catches a file that came back or one that's missing.
diff want.txt got.txt || fail "files differ after resume"
sudo umount mnt
detach_and_wait

echo "PASS"
