package cache

import (
	"encoding/binary"
	"errors"

	"github.com/d7z-team/mini-go/compiler/hir"
)

type inlineWriter struct{ data []byte }

func (w *inlineWriter) word(value uint64)  { w.data = binary.AppendUvarint(w.data, value) }
func (w *inlineWriter) signed(value int64) { w.word(uint64(value<<1) ^ uint64(value>>63)) }
func (w *inlineWriter) boolean(value bool) {
	if value {
		w.data = append(w.data, 1)
	} else {
		w.data = append(w.data, 0)
	}
}

func (w *inlineWriter) text(value string) {
	w.word(uint64(len(value)) + 1)
	w.data = append(w.data, value...)
}

type inlineReader struct {
	data  []byte
	err   error
	depth int
}

func (r *inlineReader) word(bits int) uint64 {
	if r.err != nil {
		return 0
	}
	value, n := binary.Uvarint(r.data)
	if n <= 0 || n > 1 && r.data[n-1] == 0 || bits < 64 && value>>bits != 0 {
		r.err = errors.New("invalid inline integer")
		return 0
	}
	r.data = r.data[n:]
	return value
}

func (r *inlineReader) signed() int64 {
	value := r.word(64)
	return int64(value>>1) ^ -int64(value&1)
}
func (r *inlineReader) boolean() bool { return r.word(1) != 0 }
func (r *inlineReader) count() int {
	value := r.word(32)
	if value == 0 {
		return -1
	}
	value--
	if value == 0 {
		return -1
	}
	if value > uint64(len(r.data)) {
		r.err = errors.New("inline count exceeds record")
		return -1
	}
	return int(value)
}

func (r *inlineReader) text() string {
	n := r.count()
	if n < 0 {
		return ""
	}
	text := string(r.data[:n])
	r.data = r.data[n:]
	return text
}

func (r *inlineReader) enter() bool {
	if r.err != nil {
		return false
	}
	r.depth++
	if r.depth > 1024 {
		r.err = errors.New("inline nesting exceeds limit")
		return false
	}
	return true
}
func (r *inlineReader) leave() { r.depth-- }

func encodeInlineFunction(function *hir.Function) []byte {
	w := inlineWriter{data: []byte{2}}
	w.writeFunction(function)
	return w.data
}

func decodeInlineFunction(data []byte) (hir.Function, error) {
	var function hir.Function
	if len(data) == 0 || data[0] != 2 {
		return function, errors.New("invalid inline record version")
	}
	r := inlineReader{data: data[1:]}
	r.readFunction(&function)
	if r.err != nil {
		return hir.Function{}, r.err
	}
	if len(r.data) != 0 {
		return hir.Function{}, errors.New("trailing inline record data")
	}
	return function, nil
}
