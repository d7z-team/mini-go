package runtime

import (
	"encoding/json"
	"strconv"
	"testing"

	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func FuzzValueSwitch(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6}, uint64(3), false)
	f.Add([]byte{0, 17, 120, 255, 200}, ^uint64(0), true)
	f.Add([]byte{0, 1, 2, 3, 4, 255}, uint64(1<<63), true)
	f.Add([]byte{0, 1, 2, 3, 4, 255}, ^uint64(0)-3, false)
	f.Fuzz(func(t *testing.T, data []byte, subject uint64, signed bool) {
		if len(data) > 64 {
			return
		}
		kind := types.PrimitiveUint64
		if signed {
			kind = types.PrimitiveInt64
		}
		typ := types.Builtin(kind)
		payload := ir.SwitchValuePayload{Type: typ, Default: 71}
		artifact := ir.Artifact{}
		constantIndexes := make(map[string]int)
		targets := make(map[uint64]int)
		for i, b := range data {
			key := subject + uint64(b)
			if signed {
				key = subject + uint64(int64(int8(b)))
			}
			if _, exists := targets[key]; exists {
				continue
			}
			targets[key] = i
			id := strconv.Itoa(i)
			text := strconv.FormatUint(key, 10)
			if signed {
				text = strconv.FormatInt(int64(key), 10)
			}
			// Both supported integer encodings must describe the same key.
			if i%2 == 0 {
				text = strconv.Quote(text)
			}
			constantIndexes[id] = len(artifact.Constants)
			artifact.Constants = append(artifact.Constants, ir.Constant{ID: id, Type: typ, Value: json.RawMessage(text)})
			payload.Cases = append(payload.Cases, ir.ValueCase{Constant: id, Target: uint32(i)})
		}
		prepared, err := prepareValueSwitch(payload, &artifact, constantIndexes)
		if err != nil {
			t.Fatal(err)
		}
		value := newVMValue("Uint64", subject)
		if signed {
			value = newVMValue("Int64", int64(subject))
		}
		want, exists := targets[subject]
		if !exists {
			want = int(payload.Default)
		}
		if got := prepared.target(value); got != want {
			t.Fatalf("target=%d want=%d", got, want)
		}
		for key, want := range targets {
			if got := prepared.numericTarget(key); got != want {
				t.Fatalf("case %x: target=%d want=%d", key, got, want)
			}
		}
	})
}

func TestValueSwitchPreservesStringBytes(t *testing.T) {
	texts := []string{"", "\xff", "\xfe", "alpha", "é", "世界"}
	for _, count := range []int{0, 3, len(texts)} {
		artifact := ir.Artifact{}
		constantIndexes := make(map[string]int)
		payload := ir.SwitchValuePayload{Type: types.Builtin(types.PrimitiveString), Default: 71}
		for i, text := range texts[:count] {
			id := strconv.Itoa(i)
			constantIndexes[id] = i
			artifact.Constants = append(artifact.Constants, ir.Constant{ID: id, Type: payload.Type, Value: ir.EncodeStringConstant(text)})
			payload.Cases = append(payload.Cases, ir.ValueCase{Constant: id, Target: uint32(i)})
		}
		prepared, err := prepareValueSwitch(payload, &artifact, constantIndexes)
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range append([]string{"missing", "\xef\xbf\xbd"}, texts...) {
			want := int(payload.Default)
			for i, candidate := range texts[:count] {
				if candidate == text {
					want = i
				}
			}
			if got := prepared.target(newVMValue("String", text)); got != want {
				t.Fatalf("%d cases, key %x: target=%d want=%d", count, text, got, want)
			}
		}
	}
}
