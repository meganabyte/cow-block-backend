package cowblock

import (
	"bytes"
	"fmt"
	"math/rand"
	"testing"
)

const modelBlocks = 32

// runScript applies a sequence of operations, 4 bytes each, to a device and
// to a model, and checks that they agree. The model is the simplest possible
// block device: a copy of the base that is overwritten in place.
func runScript(t *testing.T, script []byte) {
	t.Helper()

	base := newBase(modelBlocks)
	model := bytes.Clone(base)
	d := mustNew(t, base)

	for ; len(script) >= 4; script = script[4:] {
		kind, at, arg := script[0]%6, int(script[1])%modelBlocks, script[3]
		count := min(1+int(script[2])%8, modelBlocks-at)

		var data []byte

		switch kind {
		case 0: // new content
			data = fill(arg, count)

		case 1: // the base content of the same range: a no-op or a revert
			data = bytes.Clone(blocksOf(base, at, count))

		case 2: // the base content of a different block
			data = bytes.Repeat(blocksOf(base, int(arg)%modelBlocks, 1), count)

		case 3: // some blocks match the base and some do not
			data = bytes.Clone(blocksOf(base, at, count))
			for i := range count {
				if arg&(1<<i) != 0 {
					copy(blocksOf(data, i, 1), fill(arg, 1))
				}
			}

		case 4: // pause and resume
			restored, err := Deserialize(d.Serialize(), base)
			if err != nil {
				t.Fatalf("Deserialize of Serialize output: %v", err)
			}
			d = restored

			continue

		case 5: // discard: the range reads as the base again
			discardBlocks(t, d, at, count)
			copy(blocksOf(model, at, count), blocksOf(base, at, count))

			continue
		}

		writeBlocks(t, d, at, data)
		copy(blocksOf(model, at, count), data)
	}

	if !bytes.Equal(readAll(t, d), model) {
		t.Fatal("device content does not match the model")
	}

	checkSerialized(t, d)

	// The serialized size is exactly the changed blocks plus the smaller of
	// two varints per extent and the bitmap, with "changed" computed from
	// the model alone.
	pristine := newBase(modelBlocks)

	var changed []int64
	for idx := range modelBlocks {
		if !bytes.Equal(blocksOf(model, idx, 1), blocksOf(pristine, idx, 1)) {
			changed = append(changed, int64(idx))
		}
	}

	overhead, _ := overheadSize(groupExtents(changed), modelBlocks)

	if got, want := len(d.Serialize()), overhead+len(changed)*BlockSize; got != want {
		t.Fatalf("serialized size = %d, want %d", got, want)
	}

	if !bytes.Equal(base, pristine) {
		t.Fatal("the base was modified")
	}
}

func TestRandomScripts(t *testing.T) {
	for seed := range int64(100) {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			script := make([]byte, 4*200)
			rand.New(rand.NewSource(seed)).Read(script)

			runScript(t, script)
		})
	}
}
