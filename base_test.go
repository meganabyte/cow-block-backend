//go:build unix

package cowblock

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime/debug"
	"testing"
)

// writeBaseFile writes content to a new file and returns its path.
func writeBaseFile(tb testing.TB, content []byte) string {
	tb.Helper()

	path := filepath.Join(tb.TempDir(), "base.img")
	if err := os.WriteFile(path, content, 0o644); err != nil {
		tb.Fatalf("WriteFile: %v", err)
	}

	return path
}

func mustOpenBase(tb testing.TB, path string) *Base {
	tb.Helper()

	b, err := OpenBase(path)
	if err != nil {
		tb.Fatalf("OpenBase: %v", err)
	}
	tb.Cleanup(func() { b.Close() })

	return b
}

func TestOpenBase(t *testing.T) {
	want := newBase(8)
	path := writeBaseFile(t, want)
	b := mustOpenBase(t, path)

	if !bytes.Equal(b.Bytes(), want) {
		t.Fatal("the mapped base does not match the file")
	}

	d := mustNew(t, b.Bytes())
	writeBlocks(t, d, 3, fill(0xAA, 2))
	checkSerialized(t, d)

	restored, err := Deserialize(d.Serialize(), b.Bytes())
	if err != nil {
		t.Fatalf("Deserialize: %v", err)
	}
	if !bytes.Equal(readAll(t, restored), readAll(t, d)) {
		t.Fatal("the restored device does not match the original")
	}

	onDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !bytes.Equal(onDisk, want) {
		t.Fatal("writing to the device changed the base file")
	}
}

// The point of mapping read-only: a stray write to the base must crash
// instead of changing the content every device reads. SetPanicOnFault turns
// that crash into a panic the test can catch.
func TestBaseIsReadOnly(t *testing.T) {
	b := mustOpenBase(t, writeBaseFile(t, newBase(2)))

	defer debug.SetPanicOnFault(debug.SetPanicOnFault(true))
	defer func() {
		if recover() == nil {
			t.Fatal("writing to the mapped base did not fault")
		}
	}()

	b.Bytes()[0] ^= 0xFF
}

func TestOpenBaseEmptyFile(t *testing.T) {
	b := mustOpenBase(t, writeBaseFile(t, nil))

	if d := mustNew(t, b.Bytes()); d.Size() != 0 {
		t.Fatalf("Size = %d, want 0", d.Size())
	}
}

func TestOpenBaseRejectsBadFiles(t *testing.T) {
	tests := []struct {
		name string
		path string
		want error // nil when only an error of any kind is expected
	}{
		{"missing file", filepath.Join(t.TempDir(), "missing.img"), os.ErrNotExist},
		{"directory", t.TempDir(), nil},
		{"misaligned size", writeBaseFile(t, make([]byte, BlockSize+1)), ErrMisaligned},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, err := OpenBase(tt.path)
			if err == nil {
				b.Close()
				t.Fatal("OpenBase succeeded")
			}
			if tt.want != nil && !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestBaseCloseTwice(t *testing.T) {
	b := mustOpenBase(t, writeBaseFile(t, newBase(1)))

	if err := b.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := b.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if b.Bytes() != nil {
		t.Fatal("Bytes is not nil after Close")
	}
}
