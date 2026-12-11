package cowblock

import (
	"bytes"
	"errors"
	"testing"
)

const fuzzBlocks = 16

// FuzzDeserialize feeds arbitrary bytes to Deserialize. It must never panic:
// input is either rejected with ErrCorrupt, or it yields a device that
// serializes exactly its changed blocks and survives a round trip.
//
// A valid diff needs 4096 bytes of data per block, which a mutating fuzzer
// almost never produces. So every input is also tried in an expanded form in
// which the two bytes 0xFF v stand for a whole block filled with v.
//
//	go test -fuzz=FuzzDeserialize -fuzztime=30s
func FuzzDeserialize(f *testing.F) {
	f.Add([]byte{})
	f.Add([]byte{2, 3, 0xFF, 0xAA, 0xFF, 0xBB, 0xFF, 0xCC, 4, 1, 0xFF, 0xDD}) // the README example
	f.Add([]byte{0, 1, 0xFF, 0xAA, 0, 1, 0xFF, 0xBB})                         // adjacent extents
	f.Add([]byte{3, 1, 0xFF, 3})                                              // identical to the base
	f.Add([]byte{16, 1, 0xFF, 0xAA})                                          // starts past the end
	f.Add([]byte{0, 2, 0xFF, 0xAA})                                           // missing data
	f.Add([]byte{0x80})                                                       // truncated varint
	f.Add([]byte{0, 0, 0x2A, 0, 0xFF, 0xAA, 0xFF, 0xBB, 0xFF, 0xCC})          // bitmap: blocks 1, 3 and 5
	f.Add([]byte{0, 0, 0x08, 0, 0xFF, 3})                                     // bitmap: identical to the base
	f.Add([]byte{0, 0, 0, 0})                                                 // bitmap: nothing marked
	f.Add([]byte{0, 0, 0x01, 0})                                              // bitmap: missing data

	// Block i of the base is filled with the byte i, so that the expanded
	// form can also produce blocks identical to the base.
	var base []byte
	for idx := range fuzzBlocks {
		base = append(base, fill(byte(idx), 1)...)
	}

	f.Fuzz(func(t *testing.T, input []byte) {
		for _, in := range [][]byte{input, expandBlocks(input)} {
			d, err := Deserialize(in, base)
			if err != nil {
				if !errors.Is(err, ErrCorrupt) {
					t.Fatalf("error does not wrap ErrCorrupt: %v", err)
				}

				continue
			}

			checkSerialized(t, d)

			// The canonical form is never larger than another valid
			// encoding of the same device.
			canonical := d.Serialize()
			if len(canonical) > len(in) {
				t.Fatalf("canonical form is %d bytes, input was %d", len(canonical), len(in))
			}

			restored, err := Deserialize(canonical, base)
			if err != nil {
				t.Fatalf("Deserialize of Serialize output: %v", err)
			}
			if !bytes.Equal(readAll(t, restored), readAll(t, d)) {
				t.Fatal("round trip changed the content")
			}
		}
	})
}

func expandBlocks(compact []byte) []byte {
	var out []byte

	// The cap keeps a long input from expanding into a huge allocation.
	for i, blocks := 0, 0; i < len(compact); i++ {
		if compact[i] == 0xFF && i+1 < len(compact) && blocks < 2*fuzzBlocks {
			out = append(out, fill(compact[i+1], 1)...)
			blocks++
			i++
		} else {
			out = append(out, compact[i])
		}
	}

	return out
}
