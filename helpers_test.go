package cowblock

import (
	"bytes"
	"encoding/binary"
	"math/rand"
	"slices"
	"testing"
)

// newBase returns a deterministic pseudo-random base, so every block differs
// from every other block and from the constant fills used by the tests.
func newBase(blocks int) []byte {
	base := make([]byte, blocks*BlockSize)
	rand.New(rand.NewSource(42)).Read(base)

	return base
}

func mustNew(tb testing.TB, base []byte) *Device {
	tb.Helper()

	d, err := New(base)
	if err != nil {
		tb.Fatalf("New: %v", err)
	}

	return d
}

// fill returns count blocks filled with v.
func fill(v byte, count int) []byte {
	return bytes.Repeat([]byte{v}, count*BlockSize)
}

// blocksOf returns count blocks of buf starting at block idx.
func blocksOf(buf []byte, idx, count int) []byte {
	return buf[idx*BlockSize : (idx+count)*BlockSize]
}

func writeBlocks(tb testing.TB, d *Device, idx int, data []byte) {
	tb.Helper()

	if _, err := d.WriteAt(data, int64(idx)*BlockSize); err != nil {
		tb.Fatalf("WriteAt(block %d): %v", idx, err)
	}
}

func discardBlocks(tb testing.TB, d *Device, idx, count int) {
	tb.Helper()

	if err := d.Discard(int64(idx)*BlockSize, int64(count)*BlockSize); err != nil {
		tb.Fatalf("Discard(blocks %d to %d): %v", idx, idx+count-1, err)
	}
}

func readAll(tb testing.TB, d *Device) []byte {
	tb.Helper()

	buf := make([]byte, d.Size())
	if _, err := d.ReadAt(buf, 0); err != nil {
		tb.Fatalf("ReadAt: %v", err)
	}

	return buf
}

// serializedBlocks returns the block numbers contained in the output of
// Serialize for a device of total blocks. It decodes both forms of the format
// independently of Deserialize.
func serializedBlocks(tb testing.TB, serialized []byte, total int) []int {
	tb.Helper()

	var (
		blocks []int
		next   int
	)

	if bytes.HasPrefix(serialized, []byte{0, 0}) {
		bitmap := serialized[2 : 2+(total+7)/8]
		for idx := range total {
			if bitmap[idx/8]>>(idx%8)&1 == 1 {
				blocks = append(blocks, idx)
			}
		}

		return blocks
	}

	for len(serialized) > 0 {
		gap, n := binary.Uvarint(serialized)
		if n <= 0 {
			tb.Fatal("Serialize output does not decode")
		}

		length, m := binary.Uvarint(serialized[n:])
		if m <= 0 {
			tb.Fatal("Serialize output does not decode")
		}

		for i := range int(length) {
			blocks = append(blocks, next+int(gap)+i)
		}

		next += int(gap) + int(length)
		serialized = serialized[n+m+int(length)*BlockSize:]
	}

	return blocks
}

// checkSerialized verifies that Serialize emits exactly the blocks whose
// content differs from the base.
func checkSerialized(tb testing.TB, d *Device) {
	tb.Helper()

	content := readAll(tb, d)

	var differing []int
	for idx := range int(d.Size() / BlockSize) {
		if !bytes.Equal(blocksOf(content, idx, 1), blocksOf(d.base, idx, 1)) {
			differing = append(differing, idx)
		}
	}

	if got := serializedBlocks(tb, d.Serialize(), int(d.Size()/BlockSize)); !slices.Equal(got, differing) {
		tb.Errorf("serialized blocks = %v, blocks that differ from the base = %v", got, differing)
	}
}
