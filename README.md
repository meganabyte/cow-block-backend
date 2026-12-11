# cowblock

An in-memory, copy-on-write block device backend in Go.

A device is a writable view over a shared, read-only base image. Writes go to
a private overlay and never touch the base. `Serialize` returns only the
blocks that differ from the base, and `Deserialize` rebuilds the device from
the base plus those changes.

```sh
go test -race ./...                          # about 10 seconds
go test -run TestOverheadReport -v           # the numbers in the table below
go test -fuzz=FuzzDeserialize -fuzztime=30s
```

## Why build this in userspace?

One of the core challenges for agent sandboxes is reducing start latency.
Each microVM should start without downloading its whole image first.
Implementing the block device in userspace allows us to fetch base blocks on
demand in the future and own the block size and snapshot format today. The
cost is that every I/O goes through userspace, via ublk or NBD.

<img src="docs/architecture.png" alt="Architecture" width="450">

Alternatives I considered include dm-thin, which keeps I/O in the kernel, but
its base must be a block device on the host, so fetching it on demand would
still need a userspace driver underneath. qcow2 (QEMU's overlay format) is
fixed, so the snapshot overhead can't be optimized further.

## Usage

Requires Go 1.22+. Targets Linux; it also builds on macOS for development.

```go
base, err := cowblock.OpenBase("rootfs.img")     // mapped read-only
defer base.Close()                               // after every device is done

dev, err := cowblock.New(base.Bytes())  // any []byte works as a base

_, err = dev.WriteAt(data, 8192)      // offset and length are multiples of 4096
_, err = dev.ReadAt(buf, 8192)
err = dev.Discard(8192, 4096)         // the guest freed these blocks (TRIM)

snapshot := dev.Serialize()           // only the blocks that differ from base
restored, err := cowblock.Deserialize(snapshot, base.Bytes())
```

## How does it work?

- The device keeps a reference to the shared base and never copies or writes
  it.
- `OpenBase` maps the base file read-only. Every sandbox on a host that uses
  the same image shares one copy of it in the kernel's page cache, even
  across processes, and only the blocks that are read take up memory. A
  stray write to the base crashes the program instead of silently changing
  what every device reads.
- Written blocks are stored in a map from block number to 4096 bytes of
  content, so memory reflects what was written.
- A write copies each block into the map. A read takes each block from the
  map if it is there, and from the base otherwise.
- A discard (TRIM) deletes each block from the map, which frees its memory
  and drops it from the next snapshot. Reads then fall back to the base.

## What counts as a change?

A snapshot should hold only the changes made by writing to the device. A block
can be written and still hold what the base already has, for example if an
editor autosaves a file. This implementation does not serialize written
blocks with the same data as their base block; `Serialize` compares each
written block with the same block of the base and leaves out the ones that
are equal.

- **The comparison is by position.** If block 5 now holds what the base has
  in block 6, that counts as a change.
- **It happens in `Serialize`, not on every write.** Writes are on a
  sandbox's I/O hot path, so they stay a plain copy and never read the base.
  Serializing happens when a sandbox is paused. The cost is that a block
  written back to its original content stays in memory until the guest
  discards it or the device is garbage collected.

## What is the serialized format?

The output is the changed blocks, which are a fixed cost of 4096 bytes each.
We also need some way to identify where each changed block belongs; the core
challenge of this design is optimizing *this* overhead.

Sizes below use binary units: 1 KB is 1024 bytes.

### Two simple options

A **bitmap** stores one bit for every block on the device. An **index list**
stores the block number of each changed block. Each index would be 4 bytes as
a 32-bit integer, and 32-bit block numbers work up to a 16 TB disk. An index
could also cost as little as 1 byte if we sort the list, store the distance from
the previous changed block instead of the block number, and write it as a
varint (a variable length integer). That's still one number per changed
block. An extent, described below, stores one pair of numbers per range.

Let's consider a 10 GB disk, a typical size for a sandbox's root
file system, as an example. The device has 2,621,440 blocks and using a bitmap gives us a
320 KB fixed cost. The index list grows with every changed block. Assuming
4 byte numbers, the index list is smaller than the bitmap until 81,920 dirty
blocks, which is 320 MB written.

### Extents

An extent is a contiguous range of blocks, usually described by where it
starts and how long it is. Here each extent is a range of dirty blocks, and
it's stored as `gap`, the number of unchanged blocks since the previous extent,
and `length`, the number of changed blocks in this one, followed by the content
of its blocks. Storing a gap instead of the start keeps the numbers small.
For example, if blocks 2, 3, 4 and 9 changed, the output is gap 2, length 3 and
the content of blocks 2 to 4, then gap 4, length 1 and the content of block 9.

The gaps and lengths together are a
[run-length encoding](https://en.wikipedia.org/wiki/Run-length_encoding) of
the bitmap.

The numbers are varints ([LEB128](https://en.wikipedia.org/wiki/LEB128)),
which cost a single byte for values up to 127 and 2 bytes up to 16,383.

### Why extents?

Let's consider the 10 GB device at the point where the bitmap and the index
list tie: 81,920 changed blocks. The overhead for extents depends on how
those blocks are laid out.

| What was written | Bitmap | Index list, 1 to 4 bytes per block | Extents | `Serialize` writes |
|---|---|---|---|---|
| 81,920 blocks as 320 contiguous ranges of 1 MB | 320 KB | 80 to 320 KB | 320 extents x 4 bytes = 1,280 bytes | extents, 1,280 bytes |
| 81,920 blocks, no two adjacent | 320 KB | 80 to 320 KB | 81,920 extents x 2 bytes = 160 KB | extents, 160 KB |
| Every other block on the device - 1,310,720 blocks, 5 GB | 320 KB | 1.25 to 5 MB | 1,310,720 extents x 2 bytes = 2.5 MB | bitmap, 320 KB + 2 bytes |

Each extent is two varints. In the first row the gap and the length are both
larger than 127, so they take 2 bytes each. In the other rows both are
smaller, so they take 1 byte each.

An extent here is a range of changed blocks on the device, whichever files
they belong to. Cloning a repository or installing packages writes thousands
of small files, but ext4 places new files next to each other, so they merge
into long ranges. That's the first row, and it's why I chose extents - they cost
per range, not per block.

A database updating pages in place is the scattered case and looks more like
the second row. I [measured this](measure/RESULTS.md): cloning a repository
and installing packages each changed about 100 MB in under 30 extents, and
random database updates still cost 25 times less as extents than as a bitmap.

### Bitmap fallback

The third row is the worst case for extents. `Serialize` computes the overhead
of both forms and writes the smaller one, which caps it at 320 KB + 2 bytes.

The bitmap form is the two bytes `00 00`, then one bit per block of the
device, then the content of the changed blocks in order. Read as an extent,
`00 00` would be gap 0, length 0, and an extent is never empty, so the two
forms can't be confused. The extents form needs no flag - its output is
exactly what it would be without the fallback, and a device with no changes
serializes to zero bytes.

## Other decisions

- **Input is validated.**
  Misaligned or out-of-range calls return an error and change nothing.
- **`Deserialize` treats its input as untrusted.** Malformed data returns
  `ErrCorrupt` and never panics, and memory use is bounded by the input size.
  Input that is valid but not in the form `Serialize` writes, such as two
  adjacent extents, is accepted.
- **Mutable data is copied.** Apart from the base, the device never
  holds memory the caller can change.
- **The device is safe for concurrent use.** A `sync.RWMutex` makes each call
  atomic, so a reader never sees half of a multi-block write or discard.
  `Serialize` holds the lock until it returns, so writes wait for it; this
  assumes it runs while the sandbox is paused.

## What was left out?

- **Fetching the base on demand.** The whole base file has to be on the
  host before a sandbox starts. To speed up cold starts, the next step is
  to fetch chunks of the base from remote storage the first time they are
  read.
- **Choosing between extents and a bitmap per region.** `Serialize` makes
  the choice once for the whole device. A compressed bitmap splits the
  device into chunks and stores each as a list, a bitmap, or runs, whichever
  is smallest. That handles a device that is contiguous in some regions and
  fragmented in others, but with added complexity. I would move to it if
  sandbox traces showed better performance with that combination.
- **Storing all zero blocks without their content.** A block that changed to
  all zeros could be recorded as an extent with a zero flag and no content
  after it. A production system could do this.
- **Memory-mapping the overlay.** Written blocks stay on the heap. A file
  mapped into memory would let the kernel write those pages to the file and
  drop them from RAM when memory is tight, but I wanted a purely in-memory
  structure.
- **Identifying the base.** `Deserialize` cannot detect whether it was given
  the base the changes were made against. A production system would use some
  checksum or id.
- **Streaming and compressing the block content.** Both are independent of
  the format.
- **Avoiding the socket.** NBD sends every request through a socket. ublk
  passes requests to the server through io_uring instead, and vhost-user-blk
  passes them from the VM monitor without going through the host kernel.

## Testing

`go test -race ./...` passes with 98% coverage. The only lines not covered
are in `OpenBase`, for operating system errors that a test can't easily cause.

- Unit tests for what counts as a change, discards, range validation, and
  malformed inputs to `Deserialize`.
- Golden tests that pin both forms of the format byte for byte.
- A model-based test: random writes, reverts, discards and
  serialize/deserialize cycles must leave the device identical to a plain
  byte slice that received the same operations.
- A fuzz target for `Deserialize` and a concurrency test under the race
  detector.
- Tests that a mapped base matches its file, survives a serialize and
  deserialize cycle, and faults when written to.
- An end-to-end test in `nbdserver/` that serves the device over NBD, mounts
  ext4 on it, and checks every file survives a pause and resume. It needs a
  Linux VM with sudo and doesn't cover discards.
