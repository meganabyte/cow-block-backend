# Do real workloads change blocks in long ranges?

The [README](../README.md#why-extents) chooses extents on the assumption that
changed blocks mostly form long ranges, and only a database updating pages in
place scatters them. I measured the snapshot the device wrote after four
workloads, and the assumption holds. Cloning and installing each changed about
100 MB in at most 26 extents, described in under 100 bytes. Random row updates
scattered 63 MB into 6,545 extents, but even those cost 12.8 KB, 25 times less
than a bitmap.

| Workload | Changed | Extents | Overhead as extents | As a bitmap |
|---|---|---|---|---|
| Edit 10 files and create 20 | 312 KB | 18 | 47 bytes | 320 KB |
| `git clone` of django 5.1 | 103 MB | 18 | 56 bytes | 320 KB |
| `npm install` of 6 packages and their dependencies | 101 MB | 26 | 82 bytes | 320 KB |
| 20,000 random row updates in SQLite | 63 MB | 6,545 | 12.8 KB | 320 KB |

## Method

- Each workload starts from the same 10 GB base image ([build-base.sh](build-base.sh)),
  served over NBD and mounted by the host kernel ([run.sh](run.sh)).
- After unmounting and detaching, the server serializes the device, and
  `snapstat` counts the extents and the bytes spent describing them.
- Ubuntu 24.04 on an EC2 m7i-flex.large, host kernel 6.17, Node 18.19.1.
  Everything cloned and installed is pinned in run.sh.

## Caveats

- Only ext4 was measured.
- Each workload started from a freshly formatted base, not a restored device,
  which may have its free space more fragmented.
- Each workload ran once.
- Discards (TRIM) weren't tested.

## Reproducing

On Linux with sudo (not macOS, which has no NBD):

```sh
sudo apt install nbd-client npm golang-go git
sudo modprobe nbd
git clone https://github.com/meganabyte/cow-block-backend && cd cow-block-backend
(cd nbdserver && go build)
go build -o measure/snapstat/snapstat ./measure/snapstat
measure/build-base.sh base.img
measure/run.sh nbdserver/nbdserver measure/snapstat/snapstat base.img   # about 10 minutes
```

I used an EC2 box from [cloudbox](https://github.com/meganabyte/cloudbox), a CLI
I wrote for disposable Linux dev boxes.
