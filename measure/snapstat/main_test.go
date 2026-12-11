package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	cowblock "github.com/meganabyte/cow-block-backend"
)

const testBlocks = 64 // a bitmap of 2 marker bytes + 8 bytes

// changedDevice returns a device on an all-zero base with the given blocks
// written, so each of them differs from the base.
func changedDevice(t *testing.T, blocks ...int) (*cowblock.Device, []byte) {
	t.Helper()

	base := make([]byte, testBlocks*cowblock.BlockSize)
	dev, err := cowblock.New(base)
	if err != nil {
		t.Fatal(err)
	}

	data := bytes.Repeat([]byte{0xaa}, cowblock.BlockSize)
	for _, b := range blocks {
		if _, err := dev.WriteAt(data, int64(b)*cowblock.BlockSize); err != nil {
			t.Fatalf("WriteAt: %v", err)
		}
	}

	return dev, base
}

func TestDescribe(t *testing.T) {
	everyOther := make([]int, 0, testBlocks/2)
	for b := 0; b < testBlocks; b += 2 {
		everyOther = append(everyOther, b)
	}

	tests := []struct {
		name    string
		changed []int
		want    stats
	}{
		{"no changes", nil, stats{bitmap: 10}},

		// The README's example: gap 2, length 3, then gap 4, length 1.
		{"blocks 2, 3, 4 and 9", []int{2, 3, 4, 9}, stats{changed: 4, extents: 2, overhead: 4, bitmap: 10}},

		// 32 one-block extents would cost 64 bytes, so Serialize writes the bitmap.
		{"every other block", everyOther, stats{changed: 32, extents: 32, overhead: 10, bitmap: 10, asBitmap: true}},
	}

	for _, tt := range tests {
		dev, _ := changedDevice(t, tt.changed...)

		if got := describe(dev.Serialize(), testBlocks); got != tt.want {
			t.Errorf("%s: got %+v, want %+v", tt.name, got, tt.want)
		}
	}
}

// run reads both files and refuses a snapshot that doesn't fit the base.
func TestRun(t *testing.T) {
	dir := t.TempDir()
	basePath := filepath.Join(dir, "base.img")
	snapPath := filepath.Join(dir, "snap.bin")

	dev, base := changedDevice(t, 2, 3, 4, 9)
	if err := os.WriteFile(basePath, base, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(snapPath, dev.Serialize(), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := run(basePath, snapPath)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if want := (stats{changed: 4, extents: 2, overhead: 4, bitmap: 10}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}

	// An extent that runs past the end of the device.
	if err := os.WriteFile(snapPath, []byte{0, 100}, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(basePath, snapPath); err == nil {
		t.Error("run accepted a corrupt snapshot")
	}
}
