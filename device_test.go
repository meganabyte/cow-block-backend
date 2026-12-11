package cowblock

import (
	"bytes"
	"errors"
	"math"
	"slices"
	"sync"
	"testing"
)

func TestNewRejectsMisalignedBase(t *testing.T) {
	if _, err := New(make([]byte, BlockSize+1)); !errors.Is(err, ErrMisaligned) {
		t.Fatalf("err = %v, want ErrMisaligned", err)
	}
}

func TestReadWrite(t *testing.T) {
	base := newBase(8)
	pristine := bytes.Clone(base)
	d := mustNew(t, base)

	if !bytes.Equal(readAll(t, d), base) {
		t.Fatal("a device with no writes does not read as its base")
	}

	buf := fill(0xAA, 2)
	writeBlocks(t, d, 3, buf)

	// The caller reuses its buffer, as an NBD server would.
	copy(buf, fill(0xBB, 2))

	want := bytes.Clone(pristine)
	copy(blocksOf(want, 3, 2), fill(0xAA, 2))

	if !bytes.Equal(readAll(t, d), want) {
		t.Fatal("device content after the write is wrong")
	}
	if !bytes.Equal(base, pristine) {
		t.Fatal("the base was modified")
	}
}

func TestRangeValidation(t *testing.T) {
	const blocks = 4

	tests := []struct {
		name   string
		off    int64
		length int
		want   error
	}{
		{"negative offset", -BlockSize, BlockSize, ErrOutOfRange},
		{"misaligned offset", 1, BlockSize, ErrMisaligned},
		{"misaligned length", 0, BlockSize - 1, ErrMisaligned},
		{"starts at the end", blocks * BlockSize, BlockSize, ErrOutOfRange},
		{"runs past the end", (blocks - 1) * BlockSize, 2 * BlockSize, ErrOutOfRange},
		{"offset near the int64 limit", math.MaxInt64 - BlockSize + 1, BlockSize, ErrOutOfRange},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := mustNew(t, newBase(blocks))

			// Filled first, so that a rejected discard that still deleted
			// blocks would show: they would read as the base instead.
			writeBlocks(t, d, 0, fill(0xAA, blocks))

			if _, err := d.ReadAt(make([]byte, tt.length), tt.off); !errors.Is(err, tt.want) {
				t.Errorf("ReadAt: err = %v, want %v", err, tt.want)
			}
			if _, err := d.WriteAt(make([]byte, tt.length), tt.off); !errors.Is(err, tt.want) {
				t.Errorf("WriteAt: err = %v, want %v", err, tt.want)
			}
			if err := d.Discard(tt.off, int64(tt.length)); !errors.Is(err, tt.want) {
				t.Errorf("Discard: err = %v, want %v", err, tt.want)
			}
			if !bytes.Equal(readAll(t, d), fill(0xAA, blocks)) {
				t.Error("a rejected call changed the device")
			}
		})
	}
}

// TestDiscardRejectsNegativeLength covers a case the table above can't build
// a buffer for. A negative multiple of the block size would otherwise pass
// both the alignment and the end-of-device checks.
func TestDiscardRejectsNegativeLength(t *testing.T) {
	const blocks = 4

	d := mustNew(t, newBase(blocks))
	writeBlocks(t, d, 0, fill(0xAA, blocks))

	for _, length := range []int64{-BlockSize, -1} {
		if err := d.Discard(0, length); !errors.Is(err, ErrOutOfRange) {
			t.Errorf("Discard(0, %d): err = %v, want ErrOutOfRange", length, err)
		}
	}

	if !bytes.Equal(readAll(t, d), fill(0xAA, blocks)) {
		t.Error("a rejected discard changed the device")
	}
}

// TestDiscard checks that discarded blocks read as the base again, drop out of
// the snapshot and leave the overlay, and that blocks outside the range are
// left alone.
func TestDiscard(t *testing.T) {
	const blocks = 8

	base := newBase(blocks)

	// filled returns the base with the given blocks filled with v.
	filled := func(v byte, idxs ...int) []byte {
		buf := bytes.Clone(base)
		for _, idx := range idxs {
			copy(blocksOf(buf, idx, 1), fill(v, 1))
		}

		return buf
	}

	tests := []struct {
		name        string
		ops         func(d *Device)
		want        []byte
		wantChanged []int
		wantOverlay int
	}{
		{
			// Blocks 2 and 5 sit just outside both ends of the range.
			name: "the middle of a written range",
			ops: func(d *Device) {
				writeBlocks(t, d, 2, fill(0xAA, 4))
				discardBlocks(t, d, 3, 2)
			},
			want:        filled(0xAA, 2, 5),
			wantChanged: []int{2, 5},
			wantOverlay: 2,
		},
		{
			name: "the whole device",
			ops: func(d *Device) {
				writeBlocks(t, d, 1, fill(0xAA, 2))
				writeBlocks(t, d, 6, fill(0xBB, 1))
				discardBlocks(t, d, 0, blocks)
			},
			want:        base,
			wantChanged: nil,
			wantOverlay: 0,
		},
		{
			name: "blocks that were never written",
			ops: func(d *Device) {
				writeBlocks(t, d, 6, fill(0xAA, 1))
				discardBlocks(t, d, 0, 4)
			},
			want:        filled(0xAA, 6),
			wantChanged: []int{6},
			wantOverlay: 1,
		},
		{
			name: "a write after a discard",
			ops: func(d *Device) {
				writeBlocks(t, d, 3, fill(0xAA, 1))
				discardBlocks(t, d, 3, 1)
				writeBlocks(t, d, 3, fill(0xBB, 1))
			},
			want:        filled(0xBB, 3),
			wantChanged: []int{3},
			wantOverlay: 1,
		},
		{
			// Not a change, but it held memory until the discard.
			name: "a block written back to its base content",
			ops: func(d *Device) {
				writeBlocks(t, d, 5, blocksOf(base, 5, 1))
				discardBlocks(t, d, 5, 1)
			},
			want:        base,
			wantChanged: nil,
			wantOverlay: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := mustNew(t, base)
			tt.ops(d)

			if !bytes.Equal(readAll(t, d), tt.want) {
				t.Error("device content after the discard is wrong")
			}

			serialized := d.Serialize()
			if got := serializedBlocks(t, serialized, blocks); !slices.Equal(got, tt.wantChanged) {
				t.Errorf("serialized blocks = %v, want %v", got, tt.wantChanged)
			}
			if tt.wantChanged == nil && len(serialized) != 0 {
				t.Errorf("Serialize() = %d bytes, want 0 for a device with no changes", len(serialized))
			}

			if got := len(d.overlay); got != tt.wantOverlay {
				t.Errorf("overlay holds %d blocks, want %d", got, tt.wantOverlay)
			}

			checkSerialized(t, d)
		})
	}
}

// TestWhatCountsAsAChange pins down what Serialize emits: a written block is
// a change only if it differs from the same block of the base.
func TestWhatCountsAsAChange(t *testing.T) {
	base := newBase(8)

	tests := []struct {
		name        string
		writes      func(d *Device)
		wantChanged []int
	}{
		{
			name: "content identical to the base",
			writes: func(d *Device) {
				writeBlocks(t, d, 2, blocksOf(base, 2, 3))
			},
			wantChanged: nil,
		},
		{
			name: "a block written back to its base content",
			writes: func(d *Device) {
				writeBlocks(t, d, 5, fill(0xAA, 1))
				writeBlocks(t, d, 5, blocksOf(base, 5, 1))
			},
			wantChanged: nil,
		},
		{
			name: "content of a different base block",
			writes: func(d *Device) {
				writeBlocks(t, d, 5, blocksOf(base, 6, 1))
			},
			wantChanged: []int{5},
		},
		{
			name: "multi-block write is compared per block",
			writes: func(d *Device) {
				data := bytes.Clone(base)
				copy(blocksOf(data, 2, 1), fill(0xAA, 1))
				copy(blocksOf(data, 6, 1), fill(0xBB, 1))
				writeBlocks(t, d, 0, data)
			},
			wantChanged: []int{2, 6},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := mustNew(t, base)
			tt.writes(d)

			if got := serializedBlocks(t, d.Serialize(), 8); !slices.Equal(got, tt.wantChanged) {
				t.Errorf("serialized blocks = %v, want %v", got, tt.wantChanged)
			}

			checkSerialized(t, d)
		})
	}
}

// TestConcurrentAccess is meant to be run with -race. The main loop keeps
// filling the whole device with a single value or discarding all of it, so a
// reader that sees anything other than one value or exactly the base has
// observed a half-applied write or discard.
func TestConcurrentAccess(t *testing.T) {
	const (
		blocks = 8
		rounds = 2000
	)

	base := newBase(blocks)
	d := mustNew(t, base)
	writeBlocks(t, d, 0, fill(0, blocks))

	var wg sync.WaitGroup
	done := make(chan struct{})

	wg.Add(2)

	go func() {
		defer wg.Done()

		buf := make([]byte, blocks*BlockSize)

		for {
			select {
			case <-done:
				return
			default:
			}

			if _, err := d.ReadAt(buf, 0); err != nil {
				t.Errorf("ReadAt: %v", err)

				return
			}

			// The base is random, so a half-applied write or discard
			// matches neither the base nor a single fill value.
			if !bytes.Equal(buf, fill(buf[0], blocks)) && !bytes.Equal(buf, base) {
				t.Error("a read observed a half-applied write or discard")

				return
			}
		}
	}()

	go func() {
		defer wg.Done()

		for {
			select {
			case <-done:
				return
			default:
				_ = d.Serialize()
			}
		}
	}()

	for round := range rounds {
		if round%4 == 0 {
			discardBlocks(t, d, 0, blocks)

			continue
		}

		writeBlocks(t, d, 0, fill(byte(round), blocks))
	}

	close(done)
	wg.Wait()
}
