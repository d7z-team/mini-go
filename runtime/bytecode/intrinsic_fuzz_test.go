package bytecode

import "testing"

func FuzzHostImportSignature(f *testing.F) {
	f.Add("host.clock_wall_v1", "function() tuple(Int64, Int64)")
	f.Add("host.entropy_read_v1", "function(Slice<Uint8>) tuple(Int, String, Bool)")
	f.Fuzz(func(t *testing.T, name, signature string) {
		op := Instruction{Op: OpCallImport, Payload: CallImportPayload{Name: IntrinsicID(name), Signature: signature}}
		d, known := Intrinsic(IntrinsicID(name))
		valid := known && d.Opcode() == OpCallImport && d.Signature == signature
		err := validateInstruction("instruction", &op)
		if (err == nil) != valid {
			t.Fatalf("validation of %q with %q: %v", name, signature, err)
		}
		args, results, err := instructionArity(&op, nil)
		if valid && (err != nil || args != d.ArgCount || results != d.ResultCount) {
			t.Fatalf("arity %d,%d: %v", args, results, err)
		}
	})
}
