package cowblock

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math/bits"
	"slices"
)

// Serialized format
//
//	diff    := extents | bitmap
//	extents := extent*
//	extent  := uvarint(gap) uvarint(length) data[length * BlockSize]
//	bitmap  := 0x00 0x00 bits[ceil(blocks / 8)] data[changed * BlockSize]
//
// An extent is a maximal range of consecutive changed blocks. gap is the
// number of unchanged blocks since the end of the previous extent (or the
// start of the device), and length is the number of blocks in the extent.
//
// There is no header or length prefix: the decoder reads extents until the
// input ends, and the device size comes from the base. The overhead is two
// varints per extent, and a device with no changes serializes to zero bytes.
//
// When the changes are so scattered that the varints would cost more than one
// bit per block of the device, Serialize writes a bitmap instead. Bit idx%8
// of byte idx/8 is set if block idx changed, and the content of the changed
// blocks follows in block order. The number of blocks comes from the base.
//
// An extent never has length 0, so the two zero bytes that mark a bitmap
// cannot start a list of extents. The extents form therefore needs no flag.

// ErrCorrupt is returned by Deserialize for input that is not a valid diff
// for the given base.
var ErrCorrupt = errors.New("cowblock: corrupt serialized data")

// bitmapMarker starts the bitmap form. Read as extents it would be gap 0,
// length 0, which is not a valid extent.
var bitmapMarker = []byte{0, 0}

type extent struct {
	start, length int64 // in blocks
}

// Serialize returns the blocks that differ from the base, in the format
// described above. The output is deterministic and is a consistent snapshot
// with respect to concurrent writes. It holds the read lock until it returns,
// so writes wait for it; it is meant to run while the sandbox is paused.
//
// A written block that holds the same content as the base at the same
// position is not a change and is left out. The comparison is done here, once
// per written block, so that the write path stays a plain copy.
func (d *Device) Serialize() []byte {
	d.mu.RLock()
	defer d.mu.RUnlock()

	changed := make([]int64, 0, len(d.overlay))
	for idx, b := range d.overlay {
		if !bytes.Equal(b[:], d.baseBlock(idx)) {
			changed = append(changed, idx)
		}
	}
	slices.Sort(changed)

	extents := groupExtents(changed)
	overhead, asBitmap := overheadSize(extents, d.Size()/BlockSize)
	out := make([]byte, 0, overhead+len(changed)*BlockSize)

	if asBitmap {
		out = append(out, bitmapMarker...) // 00 00
		out = append(out, make([]byte, overhead-len(bitmapMarker))...)

		bitmap := out[len(bitmapMarker):]
		for _, idx := range changed {
			bitmap[idx/8] |= 1 << (idx % 8) // block idx is bit idx%8 of byte idx/8
		}

		for _, idx := range changed {
			out = append(out, d.overlay[idx][:]...)
		}

		return out
	}

	var prevEnd int64
	for _, e := range extents {
		out = binary.AppendUvarint(out, uint64(e.start-prevEnd))
		out = binary.AppendUvarint(out, uint64(e.length))

		for idx := e.start; idx < e.start+e.length; idx++ {
			out = append(out, d.overlay[idx][:]...)
		}

		prevEnd = e.start + e.length
	}

	return out
}

// Deserialize creates a Device from base and the output of Serialize on a
// device with the same base. The changes are copied out of serialized.
//
// The input is treated as untrusted: malformed data returns an error wrapping
// ErrCorrupt and never panics. A different base than the one the diff was
// made against cannot be detected, since the format does not identify it.
//
// Input does not have to be in the form Serialize writes. Adjacent extents,
// blocks equal to the base, over-long varints and a bitmap where extents
// would be smaller are accepted, since each still describes exactly one
// device. Serializing the result gives the canonical form.
func Deserialize(serialized, base []byte) (*Device, error) {
	d, err := New(base)
	if err != nil {
		return nil, err
	}

	load := d.loadExtents
	if bytes.HasPrefix(serialized, bitmapMarker) {
		load = d.loadBitmap
	}

	if err := load(serialized); err != nil {
		return nil, err
	}

	return d, nil
}

func corruptAt(pos int, reason string) error {
	return fmt.Errorf("%w: %s at byte %d", ErrCorrupt, reason, pos)
}

// loadExtents decodes the extents form into d, which must be new.
func (d *Device) loadExtents(serialized []byte) error {
	total := uint64(len(d.base) / BlockSize)
	rest := serialized
	corrupt := func(reason string) error {
		return corruptAt(len(serialized)-len(rest), reason)
	}

	var next uint64 // the first block after the previous extent, where the next gap starts

	for len(rest) > 0 {
		gap, n := binary.Uvarint(rest) // n is the varint's length in bytes, or <= 0 if it is invalid
		if n <= 0 {
			return corrupt("invalid gap")
		}
		rest = rest[n:]

		length, n := binary.Uvarint(rest)
		if n <= 0 {
			return corrupt("invalid extent length")
		}
		rest = rest[n:]

		// Subtractions on the side known to be in range, so that hostile
		// values cannot overflow.
		if gap > total-next {
			return corrupt("extent starts past the end of the device")
		}
		start := next + gap

		if length == 0 {
			return corrupt("empty extent")
		}

		if length > total-start {
			return corrupt("extent extends past the end of the device")
		}

		// Checked before anything is stored, so memory use is bounded by
		// the size of the input.
		if length > uint64(len(rest))/BlockSize {
			return corrupt("truncated block data")
		}

		for i := range length {
			d.setBlock(int64(start+i), rest[i*BlockSize:(i+1)*BlockSize])
		}

		rest = rest[length*BlockSize:]
		next = start + length
	}

	return nil
}

// loadBitmap decodes the bitmap form into d, which must be new.
func (d *Device) loadBitmap(serialized []byte) error {
	total := len(d.base) / BlockSize
	size := bitmapLen(int64(total))
	rest := serialized[len(bitmapMarker):]

	if len(rest) < size {
		return corruptAt(len(serialized), "truncated bitmap")
	}
	bitmap, data := rest[:size], rest[size:]

	// The last byte has spare bits when the device is not a multiple of 8
	// blocks. A spare bit that is set names a block outside the device.
	if used := total % 8; used != 0 && bitmap[size-1]>>used != 0 {
		return corruptAt(len(bitmapMarker)+size-1, "bitmap marks a block past the end of the device")
	}

	var marked int
	for _, b := range bitmap {
		marked += bits.OnesCount8(b)
	}

	// Checked before anything is stored, so memory use is bounded by the
	// size of the input. marked is at most total, so this cannot overflow.
	if len(data) != marked*BlockSize {
		return corruptAt(len(bitmapMarker)+size, "block data does not match the bitmap")
	}

	for idx := range total {
		if bitmap[idx/8]&(1<<(idx%8)) != 0 { // block idx changed
			d.setBlock(int64(idx), data[:BlockSize])
			data = data[BlockSize:]
		}
	}

	return nil
}

// groupExtents turns sorted, distinct block numbers into maximal extents. For
// example, blocks 2, 3, 4 and 9 become two extents: start 2, length 3 and
// start 9, length 1.
func groupExtents(sorted []int64) []extent {
	var extents []extent

	for _, idx := range sorted {
		if n := len(extents); n > 0 && extents[n-1].start+extents[n-1].length == idx {
			extents[n-1].length++
		} else {
			extents = append(extents, extent{start: idx, length: 1})
		}
	}

	return extents
}

// overheadSize returns the bytes Serialize spends on describing where the
// changed blocks are on a device of total blocks, which is the entire
// overhead of the format, and whether it uses the bitmap form to get there.
// Extents win a tie, so a device with no changes is always zero bytes.
func overheadSize(extents []extent, total int64) (size int, asBitmap bool) {
	asExtents := metadataSize(extents)

	if bitmap := len(bitmapMarker) + bitmapLen(total); bitmap < asExtents {
		return bitmap, true
	}

	return asExtents, false
}

// bitmapLen returns the size in bytes of a bitmap with one bit per block.
func bitmapLen(total int64) int {
	return int((total + 7) / 8)
}

// metadataSize returns the bytes the extents form spends on describing where
// the extents are: two varints each.
func metadataSize(extents []extent) int {
	var (
		size    int
		prevEnd int64
	)

	for _, e := range extents {
		size += uvarintLen(uint64(e.start-prevEnd)) + uvarintLen(uint64(e.length)) // gap + length
		prevEnd = e.start + e.length
	}

	return size
}

// uvarintLen returns the encoded size of x: one byte per 7 bits.
func uvarintLen(x uint64) int {
	return (bits.Len64(x|1) + 6) / 7
}
