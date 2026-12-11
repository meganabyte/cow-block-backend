// Command snapstat describes a snapshot written by Serialize, for the
// measurements in measure/RESULTS.md: how many blocks changed, in how many
// extents, and how many bytes the format spent saying where they are, next to
// what a bitmap of the same device would have cost.
//
// Usage: snapstat base.img snap.bin
package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"log"
	"os"

	cowblock "github.com/meganabyte/cow-block-backend"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: snapstat base.img snap.bin")
		os.Exit(2)
	}

	s, err := run(os.Args[1], os.Args[2])
	if err != nil {
		log.Fatal(err)
	}

	fmt.Println(s)
}

func run(basePath, snapPath string) (stats, error) {
	base, err := cowblock.OpenBase(basePath)
	if err != nil {
		return stats{}, err
	}
	defer base.Close()

	snap, err := os.ReadFile(snapPath)
	if err != nil {
		return stats{}, err
	}

	// Deserialize rejects a malformed snapshot, so describe can trust its input.
	if _, err := cowblock.Deserialize(snap, base.Bytes()); err != nil {
		return stats{}, err
	}

	return describe(snap, int64(len(base.Bytes())/cowblock.BlockSize)), nil
}

// stats describes one snapshot. Sizes are in bytes.
type stats struct {
	changed  int64 // blocks that differ from the base
	extents  int64 // runs of consecutive changed blocks
	overhead int64 // what the snapshot spends saying where the changed blocks are
	bitmap   int64 // what the bitmap form would spend: two marker bytes and one bit per block
	asBitmap bool  // whether Serialize chose the bitmap form
}

func (s stats) String() string {
	form := "extents"
	if s.asBitmap {
		form = "a bitmap"
	}

	return fmt.Sprintf("%d changed blocks (%.1f MiB) in %d extents; %d bytes of overhead as %s, a bitmap would be %d bytes",
		s.changed, float64(s.changed*cowblock.BlockSize)/(1<<20), s.extents, s.overhead, form, s.bitmap)
}

// describe reads a valid snapshot of a device with the given number of blocks,
// in the format documented in serialize.go. It looks only at where the changed
// blocks are and skips over their content.
func describe(snap []byte, blocks int64) stats {
	s := stats{bitmap: 2 + (blocks+7)/8}

	// The bitmap form starts with two zero bytes; count its runs of set bits.
	if bytes.HasPrefix(snap, []byte{0, 0}) {
		s.asBitmap = true
		s.overhead = s.bitmap

		bitmap, inRun := snap[2:s.bitmap], false
		for idx := range blocks {
			set := bitmap[idx/8]&(1<<(idx%8)) != 0
			if set {
				s.changed++
				if !inRun {
					s.extents++
				}
			}
			inRun = set
		}

		return s
	}

	// The extents form: a gap, a length, then that many blocks of content.
	for rest := snap; len(rest) > 0; {
		_, n := binary.Uvarint(rest)
		length, m := binary.Uvarint(rest[n:])

		s.changed += int64(length)
		s.extents++
		s.overhead += int64(n + m)
		rest = rest[n+m+int(length)*cowblock.BlockSize:]
	}

	return s
}
