package main

import (
	"bytes"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	cowblock "github.com/meganabyte/cow-block-backend"
)

func testBase(blocks int) []byte {
	base := make([]byte, blocks*cowblock.BlockSize)
	rand.New(rand.NewSource(1)).Read(base)

	return base
}

func contents(t *testing.T, dev *cowblock.Device) []byte {
	t.Helper()

	buf := make([]byte, dev.Size())
	if _, err := dev.ReadAt(buf, 0); err != nil {
		t.Fatalf("ReadAt: %v", err)
	}

	return buf
}

func write(t *testing.T, dev *cowblock.Device, block int, v byte) {
	t.Helper()

	data := bytes.Repeat([]byte{v}, cowblock.BlockSize)
	if _, err := dev.WriteAt(data, int64(block)*cowblock.BlockSize); err != nil {
		t.Fatalf("WriteAt: %v", err)
	}
}

func TestFirstSessionStartsFromBase(t *testing.T) {
	base := testBase(16)

	dev, err := loadDevice(base, filepath.Join(t.TempDir(), "missing.bin"))
	if err != nil {
		t.Fatalf("loadDevice: %v", err)
	}

	if !bytes.Equal(contents(t, dev), base) {
		t.Error("a device with no snapshot does not read as the base")
	}
}

// A pause followed by a resume must give back the same device.
func TestSnapshotRoundTrip(t *testing.T) {
	base := testBase(16)
	path := filepath.Join(t.TempDir(), "snap.bin")

	dev, _ := cowblock.New(base)
	write(t, dev, 0, 0xaa)
	write(t, dev, 7, 0xbb)

	if err := saveSnapshot(dev, path); err != nil {
		t.Fatalf("saveSnapshot: %v", err)
	}

	restored, err := loadDevice(base, path)
	if err != nil {
		t.Fatalf("loadDevice: %v", err)
	}

	if !bytes.Equal(contents(t, restored), contents(t, dev)) {
		t.Error("the restored device differs from the saved one")
	}

	// A second save replaces the first.
	write(t, dev, 3, 0xcc)
	if err := saveSnapshot(dev, path); err != nil {
		t.Fatalf("second saveSnapshot: %v", err)
	}

	restored, _ = loadDevice(base, path)
	if !bytes.Equal(contents(t, restored), contents(t, dev)) {
		t.Error("the second snapshot did not replace the first")
	}

	if leftovers, _ := filepath.Glob(path + ".tmp*"); len(leftovers) > 0 {
		t.Errorf("temporary files left behind: %v", leftovers)
	}
}

// A save that fails must leave the last good snapshot exactly as it was.
func TestFailedSaveKeepsOldSnapshot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the folder permissions this test relies on")
	}

	base := testBase(16)
	dir := t.TempDir()
	path := filepath.Join(dir, "snap.bin")

	dev, _ := cowblock.New(base)
	write(t, dev, 1, 0x11)
	if err := saveSnapshot(dev, path); err != nil {
		t.Fatalf("saveSnapshot: %v", err)
	}

	before, _ := os.ReadFile(path)

	// A read-only folder makes creating the temporary file fail.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })

	write(t, dev, 2, 0x22)
	if err := saveSnapshot(dev, path); err == nil {
		t.Fatal("saveSnapshot into a read-only folder succeeded")
	}

	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Error("a failed save changed the existing snapshot")
	}
}

func TestCorruptSnapshotIsRejected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snap.bin")
	if err := os.WriteFile(path, []byte{0xff, 0xff, 0xff}, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := loadDevice(testBase(16), path); err == nil {
		t.Error("loadDevice accepted a corrupt snapshot")
	}
}
