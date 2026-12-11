package cowblock

import (
	"testing"
)

// TestOverheadReport computes the table in the README: the bookkeeping
// overhead of a bitmap, an index list and extents on a 10 GB device, and what
// Serialize writes, for three ways of laying out the changed blocks. The
// overhead depends only on which blocks changed, so no 10 GB base is needed.
//
//	go test -run TestOverheadReport -v
func TestOverheadReport(t *testing.T) {
	const (
		deviceBlocks = 10 << 30 / BlockSize // 2,621,440
		bitmap       = deviceBlocks / 8     // one bit per block: 320 KB

		// The number of changed blocks at which a list of 4-byte block
		// numbers costs as much as the bitmap: 81,920 blocks, 320 MB.
		breakEven = bitmap / 4
	)

	// spread returns pieces ranges of length blocks each, evenly spaced
	// over the device and centred in their slots.
	spread := func(pieces, length int) []int64 {
		slot := deviceBlocks / pieces

		var changed []int64
		for p := range pieces {
			start := p*slot + (slot-length)/2
			for i := range length {
				changed = append(changed, int64(start+i))
			}
		}

		return changed
	}

	tests := []struct {
		name        string
		changed     []int64
		wantExtents int
		wantBytes   int // as extents
		wantWritten int // what Serialize writes: the smaller of extents and marker + bitmap
	}{
		{"320 contiguous ranges of 1 MB", spread(320, 256), 320, 320 * 4, 320 * 4},
		{"81,920 blocks, no two adjacent", spread(breakEven, 1), 81_920, 81_920 * 2, 81_920 * 2},
		{"every other block on the device", spread(deviceBlocks/2, 1), 1_310_720, 1_310_720 * 2, bitmap + 2},
	}

	t.Logf("%-33s %9s %9s %21s %9s %9s %9s", "what was written", "blocks", "bitmap", "index list (1 to 4 B)", "extents", "bytes", "written")

	for _, tt := range tests {
		extents := groupExtents(tt.changed)
		overhead := metadataSize(extents)
		written, _ := overheadSize(extents, deviceBlocks)

		// The index list at its smallest: the gap to the previous changed
		// block as a varint. At its largest: a 4-byte block number.
		listMin, prev := 0, int64(-1)
		for _, idx := range tt.changed {
			listMin += uvarintLen(uint64(idx - prev - 1))
			prev = idx
		}
		listMax := 4 * len(tt.changed)

		t.Logf("%-33s %9d %9d %9d to %8d %9d %9d %9d",
			tt.name, len(tt.changed), bitmap, listMin, listMax, len(extents), overhead, written)

		if len(extents) != tt.wantExtents || overhead != tt.wantBytes {
			t.Errorf("%s: %d extents in %d bytes, the README says %d extents in %d bytes",
				tt.name, len(extents), overhead, tt.wantExtents, tt.wantBytes)
		}
		if written != tt.wantWritten {
			t.Errorf("%s: Serialize writes %d bytes of overhead, the README says %d", tt.name, written, tt.wantWritten)
		}
	}
}
