// Package cowblock implements an in-memory, copy-on-write block device
// backend: a writable view over a shared, read-only base image. Writes go to
// a private overlay, and Serialize returns only the blocks that differ from
// the base.
package cowblock

import (
	"errors"
	"fmt"
	"io"
	"sync"
)

// BlockSize is the granularity of the device in bytes. Offsets and lengths
// passed to ReadAt, WriteAt and Discard must be multiples of it.
const BlockSize = 4096

var (
	// ErrMisaligned is returned when an offset or a length is not a multiple
	// of BlockSize.
	ErrMisaligned = errors.New("cowblock: offset and length must be multiples of the block size")

	// ErrOutOfRange is returned when an access starts or ends outside the
	// device, or has a negative length.
	ErrOutOfRange = errors.New("cowblock: access outside the device")
)

type block [BlockSize]byte

// Device is an in-memory copy-on-write block device backend. It is safe for
// concurrent use.
type Device struct {
	base []byte // shared, never written, not copied

	mu      sync.RWMutex
	overlay map[int64]*block // every block that was written and not discarded, by block number
}

// Device has the methods of io.ReaderAt and io.WriterAt, with a stricter
// contract: buffers must be block aligned, and an access past the end returns
// ErrOutOfRange instead of a short read with io.EOF.
var (
	_ io.ReaderAt = (*Device)(nil)
	_ io.WriterAt = (*Device)(nil)
)

// New returns a Device on top of base with no changes.
//
// The base is retained, not copied. It can be shared by any number of devices
// and must not be modified while any of them is in use. Pass the Bytes of a
// Base from OpenBase to have that enforced and the base shared between
// processes.
func New(base []byte) (*Device, error) {
	if len(base)%BlockSize != 0 {
		return nil, fmt.Errorf("%w: base length %d", ErrMisaligned, len(base))
	}

	return &Device{base: base, overlay: make(map[int64]*block)}, nil
}

// Size returns the size of the device in bytes.
func (d *Device) Size() int64 {
	return int64(len(d.base))
}

// ReadAt fills p with the device content starting at byte offset off. Each
// block comes from the overlay if it was written, and from the base otherwise.
func (d *Device) ReadAt(p []byte, off int64) (int, error) {
	if err := d.checkRange(off, int64(len(p))); err != nil {
		return 0, err
	}

	d.mu.RLock()
	defer d.mu.RUnlock()

	first := off / BlockSize
	for i := range len(p) / BlockSize {
		idx := first + int64(i)
		dst := p[i*BlockSize : (i+1)*BlockSize]

		if b, ok := d.overlay[idx]; ok {
			copy(dst, b[:])
		} else {
			copy(dst, d.baseBlock(idx))
		}
	}

	return len(p), nil
}

// WriteAt writes p to the device starting at byte offset off. The data is
// copied, so the caller can reuse p afterwards.
//
// A write is a plain copy into the overlay. Whether a block actually differs
// from the base is decided in Serialize, off the write path.
func (d *Device) WriteAt(p []byte, off int64) (int, error) {
	if err := d.checkRange(off, int64(len(p))); err != nil {
		return 0, err
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	first := off / BlockSize
	for i := range len(p) / BlockSize {
		d.setBlock(first+int64(i), p[i*BlockSize:(i+1)*BlockSize])
	}

	return len(p), nil
}

// Discard tells the device that a range of blocks no longer holds data, as a
// guest does with TRIM when it deletes files. Without it, deleted files keep
// using memory and space in every snapshot. Discarded blocks read as the
// base again.
func (d *Device) Discard(off, length int64) error {
	if err := d.checkRange(off, length); err != nil {
		return err
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	// TODO: Go maps never shrink, so after a large discard the map keeps its
	// slots (about 28 bytes per block it once held). Rebuilding it when it
	// falls far below its peak would return that memory.
	first, end := off/BlockSize, (off+length)/BlockSize // checkRange rules out overflow
	for idx := first; idx < end; idx++ {
		delete(d.overlay, idx)
	}

	return nil
}

// setBlock stores a copy of src as block idx. The caller must hold the write
// lock, or hold the only reference to the device, as Deserialize does while
// it builds one.
func (d *Device) setBlock(idx int64, src []byte) {
	b, ok := d.overlay[idx]
	if !ok {
		b = new(block)
		d.overlay[idx] = b
	}

	copy(b[:], src)
}

func (d *Device) baseBlock(idx int64) []byte {
	return d.base[idx*BlockSize : (idx+1)*BlockSize]
}

// checkRange rejects misaligned or out-of-range accesses. Without it, a bad
// call would panic or silently read, write or discard the wrong blocks.
func (d *Device) checkRange(off, length int64) error {
	if off < 0 {
		return fmt.Errorf("%w: negative offset %d", ErrOutOfRange, off)
	}

	// Checked before alignment: a negative multiple of the block size would
	// pass both the alignment and the end-of-device checks.
	if length < 0 {
		return fmt.Errorf("%w: negative length %d", ErrOutOfRange, length)
	}

	if off%BlockSize != 0 || length%BlockSize != 0 {
		return fmt.Errorf("%w: offset %d, length %d", ErrMisaligned, off, length)
	}

	if size := d.Size(); off > size || length > size-off { // Subtraction, so that off + length cannot overflow.
		return fmt.Errorf("%w: offset %d, length %d, device size %d", ErrOutOfRange, off, length, size)
	}

	return nil
}
