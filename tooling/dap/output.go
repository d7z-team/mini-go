package dap

import (
	"io"
	"sync"
)

// OutputChunk owns a contiguous run of writes to one output stream.
type OutputChunk struct {
	Category string
	Data     []byte
}

type OutputReader interface{ Drain() []OutputChunk }

// OutputBuffer preserves the order of writes across stdout and stderr.
type OutputBuffer struct {
	mu      sync.Mutex
	pending []OutputChunk
}

type outputWriter struct {
	buffer   *OutputBuffer
	category string
}

func NewOutputBuffer() *OutputBuffer            { return &OutputBuffer{} }
func (b *OutputBuffer) StdoutWriter() io.Writer { return outputWriter{b, "stdout"} }
func (b *OutputBuffer) StderrWriter() io.Writer { return outputWriter{b, "stderr"} }
func (w outputWriter) Write(data []byte) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	b := w.buffer
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(b.pending)
	if n == 0 || b.pending[n-1].Category != w.category {
		b.pending = append(b.pending, OutputChunk{Category: w.category})
		n++
	}
	chunk := &b.pending[n-1]
	chunk.Data = append(chunk.Data, data...)
	return len(data), nil
}

// Drain transfers ownership of all pending output to the session.
func (b *OutputBuffer) Drain() []OutputChunk {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.pending
	b.pending = nil
	return out
}
