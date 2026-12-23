package dap

import "testing"

func TestOutputDrainPreservesOrderAndOwnership(t *testing.T) {
	b := NewOutputBuffer()
	out, errout := b.StdoutWriter(), b.StderrWriter()
	p := []byte("first")
	_, _ = out.Write(p)
	p[0] = 'x'
	_, _ = errout.Write([]byte("second"))
	_, _ = out.Write([]byte("third"))
	chunks := b.Drain()
	if b.pending != nil || len(chunks) != 3 || string(chunks[0].Data) != "first" || chunks[1].Category != "stderr" || string(chunks[1].Data) != "second" || string(chunks[2].Data) != "third" {
		t.Fatalf("drain = %v", chunks)
	}
	_, _ = out.Write([]byte("last"))
	if len(b.Drain()) != 1 || string(chunks[0].Data) != "first" || len(b.Drain()) != 0 {
		t.Fatal("buffer reused or replayed drained output")
	}
}
