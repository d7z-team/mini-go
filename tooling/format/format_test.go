package format_test

import (
	"testing"

	"github.com/d7z-team/mini-go/tooling/format"
)

func TestSourceFormatsMRPC(t *testing.T) {
	input := `syntax="mrpc/v1"; namespace sample.v1;
/* Fetch raw data. */
service api{Get(id int64=1) returns(value []uint8=1,labels map[string][]optional[bytestring]=2); // Read once.
// Reserved for other methods.

Reset() returns();}`
	result := format.Source("example/sample", "api.mrpc", input)
	if len(result.Diagnostics) != 0 {
		t.Fatalf("format diagnostics: %#v", result.Diagnostics)
	}
	const want = `syntax = "mrpc/v1";
namespace sample.v1;
/* Fetch raw data. */
service api {
	Get(id int64 = 1) returns (value []uint8 = 1, labels map[string][]optional[bytestring] = 2); // Read once.
	// Reserved for other methods.

	Reset() returns ();
}
`
	if result.Text != want {
		t.Fatalf("formatted MRPC:\n%s", result.Text)
	}
	again := format.Source("example/sample", "api.mrpc", result.Text)
	if len(again.Diagnostics) != 0 || again.Text != result.Text {
		t.Fatalf("reformat changed MRPC: %+v", again)
	}
}
