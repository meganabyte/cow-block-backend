#!/usr/bin/env bash
# Builds the base image that every workload in run.sh starts from: a 10 GB
# ext4 image, the README's example size. It already holds a source tree and a
# SQLite database, so the edit and database workloads change existing files
# instead of creating new ones.
#
# Linux only. Runs as a normal user: mkfs.ext4 can format a plain file.
# Usage: ./build-base.sh base.img
set -euo pipefail

[ $# -eq 1 ] || { echo "usage: $0 path/to/base.img" >&2; exit 2; }
out=$1
for cmd in mkfs.ext4 python3; do
  command -v "$cmd" >/dev/null || { echo "$cmd not found" >&2; exit 1; }
done

seed=$(mktemp -d)
trap 'rm -rf "$seed"' EXIT

# Home and temporary folders for the workloads, created here so that making
# them isn't part of what gets measured.
mkdir "$seed/home" "$seed/tmp"

# Source files for the edit workload: a copy of Python's email package.
mkdir "$seed/project"
cp -r "$(python3 -c 'import email, os; print(os.path.dirname(email.__file__))')" "$seed/project/"

# The table the database workload updates: 500,000 rows of 200 bytes, about 120 MB.
python3 - "$seed/app.db" <<'EOF'
import random, sqlite3, sys
con = sqlite3.connect(sys.argv[1])
con.execute("create table items (id integer primary key, payload blob)")
rng = random.Random(1)
con.executemany("insert into items values (?, ?)", ((i, rng.randbytes(200)) for i in range(500_000)))
con.commit()
EOF

# -b 4096: the device only accepts whole 4096-byte blocks.
# lazy_*_init=0: zero the inode tables and journal now, so the host kernel's
# background zeroing doesn't write into every snapshot.
# root_owner: the workloads run as this user, so the top folder must be theirs.
rm -f "$out"
mkfs.ext4 -F -q -b 4096 \
  -E lazy_itable_init=0,lazy_journal_init=0,root_owner="$(id -u):$(id -g)" \
  -d "$seed" "$out" 10G

echo "built $out"
