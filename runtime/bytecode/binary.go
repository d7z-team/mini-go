package bytecode

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"math"
	"unicode/utf8"

	"github.com/d7z-team/mini-go/compiler/types"
)

// PackageBinaryMagic identifies the binary package layout, including its version byte.
const PackageBinaryMagic = "MGB\x01"

type packageBinaryWriter struct {
	data    []byte
	strings []string
	indexes map[string]uint32
	err     error
}

func (w *packageBinaryWriter) word(value uint64)  { w.data = binary.AppendUvarint(w.data, value) }
func (w *packageBinaryWriter) signed(value int64) { w.word(uint64(value<<1) ^ uint64(value>>63)) }
func (w *packageBinaryWriter) boolean(value bool) {
	if value {
		w.data = append(w.data, 1)
	} else {
		w.data = append(w.data, 0)
	}
}

func (w *packageBinaryWriter) text(text string) {
	index, exists := w.indexes[text]
	if !exists {
		if !utf8.ValidString(text) {
			w.err = errors.New("invalid package UTF-8")
			return
		}
		index = uint32(len(w.strings))
		w.strings = append(w.strings, text)
		w.indexes[text] = index
	}
	w.word(uint64(index))
}

func (w *packageBinaryWriter) raw(data []byte) {
	if data == nil {
		w.word(0)
		return
	}
	w.word(uint64(len(data)) + 1)
	w.data = append(w.data, data...)
}

func (w *packageBinaryWriter) section(value interface{ encodeBinary() []byte }) {
	w.raw(value.encodeBinary())
}

func (w *packageBinaryWriter) finish(sections [][]byte) ([]byte, error) {
	if w.err != nil {
		return nil, w.err
	}
	pool := binary.AppendUvarint(nil, uint64(len(w.strings)))
	for _, text := range w.strings {
		pool = binary.AppendUvarint(pool, uint64(len(text)))
		pool = append(pool, text...)
	}
	all := append([][]byte{pool}, sections...)
	out := append([]byte(nil), PackageBinaryMagic...)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(all)))
	for id, data := range all {
		if uint64(len(data)) > math.MaxUint32 {
			return nil, errors.New("binary package section exceeds uint32")
		}
		out = binary.LittleEndian.AppendUint32(out, uint32(id))
		out = binary.LittleEndian.AppendUint32(out, uint32(len(data)))
	}
	for _, data := range all {
		out = append(out, data...)
	}
	return out, nil
}

type packageBinaryReader struct {
	data    []byte
	strings []string
	err     error
	depth   int
}

func (r *packageBinaryReader) unsigned(bits int) uint64 {
	if r.err != nil {
		return 0
	}
	v, n := binary.Uvarint(r.data)
	if n <= 0 || n > 1 && r.data[n-1] == 0 || bits < 64 && v>>bits != 0 {
		r.err = errors.New("invalid binary package integer")
		return 0
	}
	r.data = r.data[n:]
	return v
}

func (r *packageBinaryReader) signed() int64 {
	v := r.unsigned(64)
	return int64(v>>1) ^ -int64(v&1)
}

func (r *packageBinaryReader) boolean() bool {
	v := r.unsigned(1)
	return v != 0
}

func (r *packageBinaryReader) count() int {
	n := r.unsigned(32)
	if n == 0 {
		return -1
	}
	n--
	if n > uint64(len(r.data)) {
		r.err = errors.New("binary package count exceeds section")
		return -1
	}
	return int(n)
}

func (r *packageBinaryReader) byteString() types.ByteString {
	data := r.raw()
	if len(data) == 0 && r.err == nil {
		r.err = errors.New("empty byte string in package metadata")
	}
	return types.ByteString(data)
}

func (r *packageBinaryReader) raw() []byte {
	n := r.count()
	if n < 0 {
		return nil
	}
	data := r.data[:n]
	r.data = r.data[n:]
	return data
}

func (r *packageBinaryReader) text() string {
	index := r.unsigned(32)
	if index >= uint64(len(r.strings)) {
		r.err = errors.New("invalid package string index")
		return ""
	}
	return r.strings[index]
}

func (r *packageBinaryReader) section(value interface{ decodeBinary([]byte) error }) {
	data := r.raw()
	if r.err == nil {
		r.err = value.decodeBinary(data)
	}
}

func (r *packageBinaryReader) enter() bool {
	if r.err != nil {
		return false
	}
	r.depth++
	if r.depth > 128 {
		r.err = errors.New("binary package nesting exceeds limit")
		return false
	}
	return true
}
func (r *packageBinaryReader) leave() { r.depth-- }
func (r *packageBinaryReader) finish() error {
	if r.err != nil {
		return r.err
	}
	if len(r.data) != 0 {
		return errors.New("trailing binary package data")
	}
	return nil
}

func openBinaryPackage(data []byte) ([][]byte, []string, error) {
	if len(data) < 8 || string(data[:4]) != PackageBinaryMagic {
		return nil, nil, errors.New("invalid binary package version")
	}
	count := binary.LittleEndian.Uint32(data[4:8])
	if count == 0 || uint64(count)*8 > uint64(len(data)-8) {
		return nil, nil, errors.New("invalid package section directory")
	}
	header := data[8 : 8+int(count)*8]
	payload := data[8+int(count)*8:]
	sections := make([][]byte, count)
	for i := range sections {
		id, size := binary.LittleEndian.Uint32(header[i*8:]), binary.LittleEndian.Uint32(header[i*8+4:])
		if id != uint32(i) || uint64(size) > uint64(len(payload)) {
			return nil, nil, errors.New("invalid package section boundary")
		}
		sections[i] = payload[:size]
		payload = payload[size:]
	}
	if len(payload) != 0 {
		return nil, nil, errors.New("trailing package sections")
	}
	r := packageBinaryReader{data: sections[0]}
	n := r.unsigned(32)
	if n > uint64(len(r.data)) {
		return nil, nil, errors.New("invalid package string count")
	}
	strings := make([]string, n)
	for i := range strings {
		size := r.unsigned(32)
		if size > uint64(len(r.data)) {
			return nil, nil, errors.New("invalid package string length")
		}
		text := r.data[:size]
		r.data = r.data[size:]
		if !utf8.Valid(text) {
			return nil, nil, errors.New("invalid package UTF-8")
		}
		strings[i] = string(text)
	}
	if err := r.finish(); err != nil {
		return nil, nil, err
	}
	return sections[1:], strings, nil
}

// Package payloads use a canonical base64 JSON string in the image envelope.
// Its exact bytes are hashed; the contents are typed binary sections.
func encodePackagePayload(a *Artifact) ([]byte, error) {
	data, err := encodeBinaryArtifact(a)
	if err != nil {
		return nil, err
	}
	out := make([]byte, base64.StdEncoding.EncodedLen(len(data))+2)
	out[0] = '"'
	out[len(out)-1] = '"'
	base64.StdEncoding.Encode(out[1:len(out)-1], data)
	return out, nil
}

func decodePackagePayload(payload []byte) (Artifact, error) {
	if len(payload) < 2 || payload[0] != '"' || payload[len(payload)-1] != '"' {
		return Artifact{}, errors.New("package payload requires a base64 string")
	}
	raw := payload[1 : len(payload)-1]
	data := make([]byte, base64.StdEncoding.DecodedLen(len(raw)))
	n, err := base64.StdEncoding.Strict().Decode(data, raw)
	if err != nil {
		return Artifact{}, err
	}
	// CR/LF and escaped spellings are not part of canonical package base64.
	if base64.StdEncoding.EncodedLen(n) != len(raw) {
		return Artifact{}, errors.New("noncanonical package base64")
	}
	artifact, err := decodeBinaryArtifact(data[:n])
	return artifact, err
}
