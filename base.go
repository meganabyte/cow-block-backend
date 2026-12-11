// This project targets Linux. The tag also allows macOS, so the tests run on
// a development laptop: both map files the same way.

//go:build unix

package cowblock

import (
	"fmt"
	"os"
	"syscall"
)

// Base is a base image mapped read-only from a file. Every device and every
// process on the host that maps the same file shares one copy of it in the
// kernel's page cache, and only the blocks that are read are loaded into
// memory. A write to the base crashes the program instead of silently
// changing what every device built on it reads.
//
// Pass Bytes to New or Deserialize. Close the Base only after every device
// built on it is no longer used. Using such a device after Close does not
// reliably crash: the kernel can reuse the freed addresses for the next
// mapping, and the device then silently reads that mapping's data.
type Base struct {
	data []byte
}

// OpenBase maps the file at path read-only as a base image. Its size must be
// a multiple of BlockSize.
//
// The file must not be modified or truncated while it is mapped. Changes
// would show through on every device built on it, and reading a block that
// was cut off by truncation crashes the program.
func OpenBase(path string) (*Base, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close() // The mapping stays valid after the file is closed.

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}

	// A block device or a pipe reports a size of zero, which would quietly
	// become an empty device.
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("cowblock: base %s is not a regular file", path)
	}

	size := info.Size()
	if size%BlockSize != 0 {
		return nil, fmt.Errorf("%w: base file %s is %d bytes", ErrMisaligned, path, size)
	}

	// The kernel refuses to map zero bytes, and there is nothing to map.
	if size == 0 {
		return &Base{}, nil
	}

	// On a 32-bit platform, a file over 2 GB would be mapped only in part.
	if int64(int(size)) != size {
		return nil, fmt.Errorf("cowblock: base file %s is too large to map on this platform", path)
	}

	data, err := syscall.Mmap(int(f.Fd()), 0, int(size), syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		return nil, fmt.Errorf("cowblock: mapping %s: %w", path, err)
	}

	return &Base{data: data}, nil
}

// Bytes returns the mapped content of the base file. The returned slice is
// read-only: writing to it crashes the program.
func (b *Base) Bytes() []byte {
	return b.data
}

// Close unmaps the base. Devices built on it must no longer be used: they
// may read another mapping's data instead of failing. Calling Close again
// does nothing.
func (b *Base) Close() error {
	if b.data == nil {
		return nil
	}

	data := b.data
	b.data = nil

	return syscall.Munmap(data)
}
