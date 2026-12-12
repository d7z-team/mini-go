package runtime

import (
	"encoding/json"
	"testing"
)

func TestDecodeByteSliceConstantPreservesBinaryData(t *testing.T) {
	module := &moduleInstance{}
	value, err := module.decodeConstant(runtimeTypeFromText("Slice<Uint8>"), json.RawMessage(`"ALj/Cg=="`))
	if err != nil {
		t.Fatal(err)
	}
	slice, ok := value.Data.(*vmSlice)
	if !ok || slice == nil {
		t.Fatalf("decoded constant = %#v", value)
	}
	if got := slice.bytes(); string(got) != string([]byte{0, 0xb8, 0xff, '\n'}) {
		t.Fatalf("decoded bytes = %v", got)
	}
}
