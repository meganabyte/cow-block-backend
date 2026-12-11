package cowblock

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"testing"
)

func TestSerializeWithNoChangesIsEmpty(t *testing.T) {
	if got := mustNew(t, newBase(8)).Serialize(); len(got) != 0 {
		t.Fatalf("Serialize = %d bytes, want 0", len(got))
	}
}

// TestSerializeGolden pins the format byte for byte, using the example from
// the README: blocks 2, 3, 4 and 9 of a 16-block device changed.
func TestSerializeGolden(t *testing.T) {
	d := mustNew(t, newBase(16))

	// Written out of order on purpose: the output must not depend on it.
	writeBlocks(t, d, 9, fill(0xDD, 1))
	writeBlocks(t, d, 3, fill(0xBB, 2))
	writeBlocks(t, d, 2, fill(0xAA, 1))

	want := slices.Concat(
		[]byte{2, 3}, // gap 2, length 3
		fill(0xAA, 1), fill(0xBB, 2),
		[]byte{4, 1}, // gap 4, length 1
		fill(0xDD, 1),
	)

	if got := d.Serialize(); !bytes.Equal(got, want) {
		t.Fatalf("Serialize produced %d bytes that do not match the expected %d", len(got), len(want))
	}
}

func TestRoundTrip(t *testing.T) {
	base := newBase(64)
	d := mustNew(t, base)

	writeBlocks(t, d, 0, fill(0x01, 1))          // first block
	writeBlocks(t, d, 10, fill(0x02, 5))         // an extent
	writeBlocks(t, d, 12, blocksOf(base, 12, 1)) // a hole in the extent
	writeBlocks(t, d, 30, blocksOf(base, 31, 1)) // content of another base block
	writeBlocks(t, d, 63, fill(0x00, 1))         // last block, zeros

	serialized := d.Serialize()

	restored, err := Deserialize(serialized, base)
	if err != nil {
		t.Fatalf("Deserialize: %v", err)
	}

	// The caller reuses the buffer the diff was read into.
	want := bytes.Clone(serialized)
	clear(serialized)

	if !bytes.Equal(readAll(t, restored), readAll(t, d)) {
		t.Fatal("restored device does not match the original")
	}
	if got := serializedBlocks(t, want, 64); !slices.Equal(got, []int{0, 10, 11, 13, 14, 30, 63}) {
		t.Fatalf("serialized blocks = %v", got)
	}
	if !bytes.Equal(restored.Serialize(), want) {
		t.Fatal("serializing the restored device gives different bytes")
	}
}

func TestDeserializeRejectsCorruptInput(t *testing.T) {
	const blocks = 8

	x := fill(0xAA, 1)
	huge := binary.AppendUvarint(nil, math.MaxUint64)

	tests := []struct {
		name  string
		input []byte
	}{
		{"truncated varint", []byte{0x80}},
		{"varint overflows 64 bits", bytes.Repeat([]byte{0xFF}, 11)},
		{"gap without a length", []byte{0}},
		{"empty extent", slices.Concat([]byte{0, 1}, x, []byte{0, 0})},
		{"bitmap marker without a bitmap", []byte{0, 0}},
		{"bitmap without block data", []byte{0, 0, 0x01}},
		{"bitmap with block data one byte short", slices.Concat([]byte{0, 0, 0x01}, x[:BlockSize-1])},
		{"bitmap with a block too many", slices.Concat([]byte{0, 0, 0x01}, x, x)},
		{"extent starts past the end", slices.Concat([]byte{blocks, 1}, x)},
		{"extent extends past the end", slices.Concat([]byte{blocks - 1, 2}, x, x)},
		{"huge gap", slices.Concat(huge, []byte{1}, x)},
		{"huge length", slices.Concat([]byte{0}, huge, x)},
		{"block data one byte short", slices.Concat([]byte{0, 1}, x[:BlockSize-1])},
		{"fewer blocks than the length", slices.Concat([]byte{0, 2}, x)},
		{"trailing byte", slices.Concat([]byte{0, 1}, x, []byte{0})},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := Deserialize(tt.input, newBase(blocks)); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("err = %v, want ErrCorrupt", err)
			}
		})
	}

	// A 4-block device uses bits 0 to 3 of its bitmap byte. Bit 4 is past
	// the end.
	if _, err := Deserialize(slices.Concat([]byte{0, 0, 0x10}, x), newBase(4)); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("bitmap bit past the end: err = %v, want ErrCorrupt", err)
	}

	if _, err := Deserialize(nil, make([]byte, BlockSize+1)); !errors.Is(err, ErrMisaligned) {
		t.Fatalf("misaligned base: err = %v, want ErrMisaligned", err)
	}
}

// TestSerializeBitmapGolden pins the bitmap form byte for byte. Blocks 1, 3
// and 5 of a 16-block device are three extents, which would cost 6 bytes. The
// marker and a 2-byte bitmap cost 4.
func TestSerializeBitmapGolden(t *testing.T) {
	base := newBase(16)
	d := mustNew(t, base)

	writeBlocks(t, d, 5, fill(0xCC, 1))
	writeBlocks(t, d, 1, fill(0xAA, 1))
	writeBlocks(t, d, 3, fill(0xBB, 1))

	want := slices.Concat(
		[]byte{0, 0},           // marker: not a valid extent
		[]byte{0b0010_1010, 0}, // one bit per block: 1, 3 and 5
		fill(0xAA, 1), fill(0xBB, 1), fill(0xCC, 1),
	)

	got := d.Serialize()
	if !bytes.Equal(got, want) {
		t.Fatalf("Serialize produced %d bytes that do not match the expected %d", len(got), len(want))
	}

	restored, err := Deserialize(got, base)
	if err != nil {
		t.Fatalf("Deserialize: %v", err)
	}
	if !bytes.Equal(readAll(t, restored), readAll(t, d)) {
		t.Fatal("restored device does not match the original")
	}
	if !bytes.Equal(restored.Serialize(), want) {
		t.Fatal("serializing the restored device gives different bytes")
	}
}

// TestSerializeWritesTheSmallerForm checks the choice between extents and
// the bitmap on a 16-block device, where the bitmap form costs 4 bytes.
func TestSerializeWritesTheSmallerForm(t *testing.T) {
	tests := []struct {
		name       string
		changed    []int
		wantBitmap bool
	}{
		{"one extent, 2 bytes", []int{4, 5, 6, 7, 8}, false},
		{"two extents, 4 bytes: extents win the tie", []int{1, 3}, false},
		{"three extents, 6 bytes", []int{1, 3, 5}, true},
		{"every other block, 16 bytes", []int{0, 2, 4, 6, 8, 10, 12, 14}, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := mustNew(t, newBase(16))
			for _, idx := range tt.changed {
				writeBlocks(t, d, idx, fill(0xAA, 1))
			}

			out := d.Serialize()
			if got := bytes.HasPrefix(out, []byte{0, 0}); got != tt.wantBitmap {
				t.Errorf("bitmap form = %v, want %v", got, tt.wantBitmap)
			}
			if got := serializedBlocks(t, out, 16); !slices.Equal(got, tt.changed) {
				t.Errorf("serialized blocks = %v, want %v", got, tt.changed)
			}
		})
	}
}

// TestDeserializeAcceptsAnyValidBitmap covers bitmap input that Serialize
// would not write. It describes exactly one device, so it is accepted, and
// serializing the result gives the canonical form.
func TestDeserializeAcceptsAnyValidBitmap(t *testing.T) {
	base := newBase(8)
	x := fill(0xAA, 1)

	tests := []struct {
		name  string
		input []byte
		want  []byte // what the device serializes to
	}{
		{"nothing marked", []byte{0, 0, 0}, nil},
		{"a block equal to the base", slices.Concat([]byte{0, 0, 0x08}, blocksOf(base, 3, 1)), nil},
		{"extents would be smaller", slices.Concat([]byte{0, 0, 0x01}, x), slices.Concat([]byte{0, 1}, x)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, err := Deserialize(tt.input, base)
			if err != nil {
				t.Fatalf("Deserialize: %v", err)
			}
			if got := d.Serialize(); !bytes.Equal(got, tt.want) {
				t.Fatalf("Serialize = %d bytes, want %d", len(got), len(tt.want))
			}
		})
	}

	// A device with no blocks has an empty bitmap.
	if _, err := Deserialize([]byte{0, 0}, nil); err != nil {
		t.Fatalf("empty device: %v", err)
	}
}

func TestUvarintLen(t *testing.T) {
	for _, x := range []uint64{0, 127, 128, 16383, 16384, math.MaxUint64} {
		if got, want := uvarintLen(x), len(binary.AppendUvarint(nil, x)); got != want {
			t.Errorf("uvarintLen(%d) = %d, want %d", x, got, want)
		}
	}
}
