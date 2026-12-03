package bytecode

import (
	"encoding/base64"
	"encoding/json"
	"reflect"
	"testing"
)

func TestExecutionSectionsDecodeCanonicalRecords(t *testing.T) {
	encoded, err := json.Marshal(base64.StdEncoding.EncodeToString([]byte{1, 1, 7, 0, 0, 1}))
	if err != nil {
		t.Fatal(err)
	}
	var instructions InstructionSection
	if err := json.Unmarshal(encoded, &instructions); err != nil {
		t.Fatal(err)
	}
	want := InstructionSection{{Op: Opcode(7), Cost: 1}}
	if !reflect.DeepEqual(instructions, want) {
		t.Fatalf("instructions = %+v", instructions)
	}
	actual, err := json.Marshal(instructions)
	if err != nil || string(actual) != string(encoded) {
		t.Fatalf("canonical encoding = %s, %v", actual, err)
	}
}

func FuzzExecutionSections(f *testing.F) {
	for _, bytes := range [][]byte{
		{1, 1, 7, 0, 0, 1},
		{1, 1, 0, 1, 255, 255, 255, 255, 15, 1},
		{1, 1, 1, 2, 0, 1, 128, 128, 128, 128, 8, 0, 0},
		{1, 255, 255, 255, 255, 15},
		{1, 128, 0},
	} {
		f.Add(bytes)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 4096 {
			data = data[:4096]
		}
		raw, err := json.Marshal(base64.StdEncoding.EncodeToString(data))
		if err != nil {
			t.Fatal(err)
		}
		for _, target := range []any{
			&InstructionSection{{Op: OpReturn, Cost: 1}},
			&BlockSection{{Count: 1, Fallthrough: NoBlock, Cost: 1}},
			&OperandSection{{Outputs: []uint32{LocalOutput}}},
		} {
			before, err := json.Marshal(target)
			if err != nil {
				t.Fatal(err)
			}
			err = json.Unmarshal(raw, target)
			after, encodeErr := json.Marshal(target)
			if encodeErr != nil {
				t.Fatal(encodeErr)
			}
			if err != nil {
				if string(before) != string(after) {
					t.Fatal("failed decode changed its destination")
				}
				continue
			}
			decoded := reflect.New(reflect.TypeOf(target).Elem()).Interface()
			if err := json.Unmarshal(after, decoded); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(target, decoded) {
				t.Fatal("successful section round trip changed records")
			}
		}
	})
}
