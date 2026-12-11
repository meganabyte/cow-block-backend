// Command nbdserver serves a cowblock device to the host's Linux kernel over NBD,
// for one session: it answers the host kernel on a Unix socket, and when the
// host kernel disconnects cleanly it saves the device as a snapshot and exits.
// It needs no root; only attaching the device with nbd-client and mounting it
// do. A guest VM given the attached disk never sees NBD, only a block device.
//
// Usage: nbdserver -base base.img -snapshot snap.bin -socket /tmp/nbd.sock
package main

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"os"
	"path/filepath"

	cowblock "github.com/meganabyte/cow-block-backend"

	"github.com/pojntfx/go-nbd/pkg/backend"
	"github.com/pojntfx/go-nbd/pkg/server"
)

// exportName is the name nbd-client must ask for, with -N.
const exportName = "default"

func main() {
	basePath := flag.String("base", "", "base image file")
	snapPath := flag.String("snapshot", "", "snapshot file: loaded at start if it exists, written after a clean disconnect")
	socket := flag.String("socket", "", "Unix socket to listen on")
	flag.Parse()

	if *basePath == "" || *snapPath == "" || *socket == "" {
		flag.Usage()
		os.Exit(2)
	}

	if err := run(*basePath, *snapPath, *socket); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func run(basePath, snapPath, socket string) error {
	base, err := cowblock.OpenBase(basePath)
	if err != nil {
		return err
	}
	defer base.Close()

	dev, err := loadDevice(base.Bytes(), snapPath)
	if err != nil {
		return err
	}

	// A socket file left by an earlier run would make Listen fail.
	if err := os.Remove(socket); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	ln, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}

	log.Printf("serving %s (%d bytes) on %s", basePath, dev.Size(), socket)

	conn, err := ln.Accept()
	ln.Close() // One session per process: no second client can attach.
	if err != nil {
		return err
	}

	if err := serve(conn, dev); err != nil {
		return fmt.Errorf("session ended without a clean disconnect, snapshot not written: %w", err)
	}

	if err := saveSnapshot(dev, snapPath); err != nil {
		return err
	}

	log.Printf("clean disconnect, wrote snapshot %s", snapPath)

	return nil
}

// serve answers the host kernel's NBD requests on conn until it disconnects
// (nil) or a request fails, for example one the device rejects as misaligned.
func serve(conn net.Conn, dev *cowblock.Device) error {
	// go-nbd sends a read's success header before reading the device. If the
	// read then fails, only closing the connection stops the host kernel from
	// waiting forever for the data: it gets an I/O error instead.
	defer conn.Close()

	return server.Handle(conn, []*server.Export{{Name: exportName, Backend: nbdBackend{dev}}}, &server.Options{
		MinimumBlockSize:   cowblock.BlockSize,
		PreferredBlockSize: cowblock.BlockSize,
		SupportsMultiConn:  true, // Also sets the "has flags" bit, which the NBD spec says must always be set.
	})
}

// nbdBackend is the device in the shape go-nbd expects, which differs only in
// Size returning an error and in having Sync.
type nbdBackend struct{ *cowblock.Device }

var _ backend.Backend = nbdBackend{}

func (b nbdBackend) Size() (int64, error) { return b.Device.Size(), nil }

// Sync has nothing to flush: the device lives in memory, and the snapshot
// written after the session is what persists it.
func (b nbdBackend) Sync() error { return nil }

// loadDevice returns the device to serve: the saved snapshot on top of the base
// if there is one, or an unchanged device for the first session.
func loadDevice(base []byte, snapPath string) (*cowblock.Device, error) {
	data, err := os.ReadFile(snapPath)
	if errors.Is(err, fs.ErrNotExist) {
		return cowblock.New(base)
	}

	if err != nil {
		return nil, err
	}

	return cowblock.Deserialize(data, base)
}

// saveSnapshot writes the device's changes to path so that a crash at any point
// leaves the old snapshot or the new one, never a torn file: it writes a
// temporary file, flushes it to disk, then renames it over path.
func saveSnapshot(dev *cowblock.Device, path string) error {
	dir := filepath.Dir(path)

	f, err := os.CreateTemp(dir, filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}

	_, err = f.Write(dev.Serialize())
	if err == nil {
		err = f.Sync()
	}

	if closeErr := f.Close(); err == nil {
		err = closeErr
	}

	if err == nil {
		err = os.Rename(f.Name(), path)
	}

	if err != nil {
		os.Remove(f.Name())
		return err
	}

	// Flush the folder too, so the rename itself survives a power cut.
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()

	return d.Sync()
}
