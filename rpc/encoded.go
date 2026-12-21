package rpc

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"
)

func validateCallValues(values []Value, encoded *EncodedValues, limits Limits) error {
	if encoded == nil {
		return validateValues(values, limits)
	}
	if encoded.schema == nil || len(encoded.data) == 0 {
		return errors.New("RPC encoded values are uninitialized")
	}
	if len(values) != 0 {
		return errors.New("RPC call has both dynamic and encoded values")
	}
	if len(encoded.data) > limits.MaxMessageBytes || encoded.elements > limits.MaxValueElements || encoded.depth > limits.MaxValueDepth {
		return errValueLimit
	}
	return nil
}

func valueReferences(values []Value, encoded *EncodedValues) []ResourceRef {
	if encoded != nil {
		return encoded.Resources()
	}
	var refs []ResourceRef
	for _, value := range values {
		if value.Resource != nil {
			refs = append(refs, *value.Resource)
		}
	}
	return refs
}

// payload returns the canonical wire bytes for either caller representation.
// Encoded input remains immutable and can be shared until the frame is built.
func (s *Schema) payload(values []Value, encoded *EncodedValues) ([]byte, error) {
	if encoded == nil {
		return s.Encode(values)
	}
	converted, err := s.Convert(encoded)
	if err != nil {
		return nil, err
	}
	return converted.data, nil
}

// EncodeValues prepares immutable values for typed invocation through a schema.
func (s *Schema) EncodeValues(values []Value) (*EncodedValues, error) {
	data, err := s.Encode(values)
	if err != nil {
		return nil, err
	}
	return s.parseOwned(data)
}

// EncodedValues owns an immutable, validated schema payload. It can cross local,
// FFI and Endpoint boundaries without constructing a dynamic value tree.
type EncodedValues struct {
	schema                 *Schema
	data                   []byte
	count, elements, depth int
	resources              []encodedResource
}

type encodedResource struct {
	start, end int
	ref        ResourceRef
}

// Bytes returns a caller-owned copy of the encoded payload.
func (v *EncodedValues) Bytes() []byte { return append([]byte(nil), v.data...) }

// Count is the number of top-level values.
func (v *EncodedValues) Count() int      { return v.count }
func (v *EncodedValues) Schema() *Schema { return v.schema }

// Compare compares canonical encoded keys prepared under the same schema.
func (v *EncodedValues) Compare(other *EncodedValues) int { return bytes.Compare(v.data, other.data) }

// Resources returns the top-level resource identities in payload order.
func (v *EncodedValues) Resources() []ResourceRef {
	refs := make([]ResourceRef, len(v.resources))
	for i, resource := range v.resources {
		refs[i] = resource.ref
	}
	return refs
}

// Values materializes the dynamic representation for a dynamic handler.
func (v *EncodedValues) Values() ([]Value, error) {
	return v.schema.Decode(v.data)
}

// MapResources changes resource identities while preserving every data value.
func (v *EncodedValues) MapResources(mapRef func(ResourceRef) (ResourceRef, error)) (*EncodedValues, error) {
	if len(v.resources) == 0 {
		return v, nil
	}
	var out wireEncoder
	last := 0
	refs := make([]encodedResource, 0, len(v.resources))
	for _, resource := range v.resources {
		ref, err := mapRef(resource.ref)
		if err != nil {
			return nil, err
		}
		if err := validateResourceRef(ref); err != nil || ref.TypeHash != resource.ref.TypeHash {
			return nil, errors.New("RPC resource mapping changed its type")
		}
		out.data = append(out.data, v.data[last:resource.start]...)
		start := len(out.data)
		out.Uint(ref.Epoch)
		out.Uint(ref.ObjectID)
		out.String(ref.TypeHash)
		refs = append(refs, encodedResource{start: start, end: len(out.data), ref: ref})
		last = resource.end
	}
	out.data = append(out.data, v.data[last:]...)
	if len(out.data) > v.schema.limits.MaxMessageBytes {
		return nil, fmt.Errorf("%w: encoded bytes", errValueLimit)
	}
	return &EncodedValues{schema: v.schema, data: out.data, count: v.count, elements: v.elements, depth: v.depth, resources: refs}, nil
}

// Parse validates a public input and retains a private copy on success.
func (s *Schema) Parse(data []byte) (*EncodedValues, error) {
	values, err := s.parseOwned(data)
	if err != nil {
		return nil, err
	}
	values.data = bytes.Clone(data)
	return values, nil
}

func (s *Schema) parseOwned(data []byte) (*EncodedValues, error) {
	return s.scanEncoded(data, nil)
}

// Convert prepares this payload for another bound type vocabulary. Equal
// vocabularies reuse immutable storage; other vocabularies stream type headers.
func (s *Schema) Convert(v *EncodedValues) (*EncodedValues, error) {
	if v == nil || v.schema == nil || len(v.data) == 0 {
		return nil, errors.New("RPC encoded values are nil")
	}
	if v.elements > s.limits.MaxValueElements || v.depth > s.limits.MaxValueDepth || s.identity == v.schema.identity && len(v.data) > s.limits.MaxMessageBytes {
		return nil, fmt.Errorf("%w: encoded values", errValueLimit)
	}
	if s == v.schema {
		return v, nil
	}
	if s.identity == v.schema.identity {
		rebound := *v
		rebound.schema = s
		return &rebound, nil
	}
	return v.schema.scanEncoded(v.data, s)
}

// scanEncoded is shared by boundary validation and vocabulary conversion. It
// walks the wire directly, retaining only resource spans and recursion state.
func (s *Schema) scanEncoded(data []byte, target *Schema) (*EncodedValues, error) {
	if len(data) > s.limits.MaxMessageBytes {
		return nil, fmt.Errorf("%w: encoded bytes", errValueLimit)
	}
	d := newWireDecoder(data, s.limits.MaxMessageBytes)
	d.types = s.types
	count, err := d.Uint()
	if err != nil || count > uint64(s.limits.MaxValueElements) || count > uint64(d.Remaining()) {
		return nil, errors.New("invalid RPC encoded value count")
	}
	owner := s
	var out *wireEncoder
	if target != nil {
		owner = target
		out = &wireEncoder{types: target.slots}
		out.Uint(count)
	}
	values := &EncodedValues{schema: owner, count: int(count)}
	copyThrough := func(start int) error {
		if out == nil {
			return nil
		}
		body := data[start:d.offset]
		if len(body) > owner.limits.MaxMessageBytes-len(out.data) {
			return fmt.Errorf("%w: encoded bytes", errValueLimit)
		}
		out.data = append(out.data, body...)
		return nil
	}
	var visit func(int, string) error
	visit = func(depth int, expected string) error {
		values.elements++
		values.depth = max(values.depth, depth)
		if depth > owner.limits.MaxValueDepth || values.elements > owner.limits.MaxValueElements {
			return fmt.Errorf("%w: encoded structure", errValueLimit)
		}
		typ, err := d.valueType()
		if err != nil || typ == "" {
			return errors.New("invalid RPC encoded type")
		}
		if expected != "" && typ != expected {
			return errors.New("RPC encoded element type mismatch")
		}
		kindStart := d.offset
		kind, err := d.Uint()
		if err != nil || kind > uint64(ValueResource) {
			return errors.New("invalid RPC encoded kind")
		}
		if out != nil {
			if out.types == nil {
				if len(typ)+rawPrefix(len(typ)) > owner.limits.MaxMessageBytes-len(out.data) {
					return fmt.Errorf("%w: encoded type bytes", errValueLimit)
				}
				out.String(typ)
			} else {
				slot, ok := out.types[typ]
				if !ok {
					return fmt.Errorf("RPC type %q is not bound", typ)
				}
				out.Uint(slot)
			}
			if len(out.data) > owner.limits.MaxMessageBytes {
				return fmt.Errorf("%w: encoded type bytes", errValueLimit)
			}
		}
		if typ == "bytestring" && kind != uint64(ValueBytes) || typ == "string" && kind != uint64(ValueString) {
			return errors.New("invalid RPC string kind")
		}
		if kind == uint64(ValueNil) {
			return copyThrough(kindStart)
		}
		if kind == uint64(ValueResource) {
			if depth != 0 {
				return errors.New("RPC resource must be top-level")
			}
			start := d.offset
			ref := ResourceRef{}
			ref.Epoch, err = d.Uint()
			if err == nil {
				ref.ObjectID, err = d.Uint()
			}
			if err == nil {
				ref.TypeHash, err = d.String()
			}
			if err != nil || validateResourceRef(ref) != nil || typ != ref.TypeHash {
				return fmt.Errorf("invalid RPC encoded resource type %q identity %+v: %v", typ, ref, err)
			}
			mappedStart := start
			if out != nil {
				mappedStart = len(out.data) + start - kindStart
			}
			values.resources = append(values.resources, encodedResource{
				start: mappedStart, end: mappedStart + d.offset - start, ref: ref,
			})
			return copyThrough(kindStart)
		}
		var valid bool
		switch ValueKind(kind) {
		case ValueBool:
			valid = typ == "bool"
			_, err = d.Bool()
		case ValueInt:
			var number int64
			number, err = d.Int()
			switch typ {
			case "int8", "int16", "int32", "int64":
				valid = true
			default:
				valid = strings.Contains(typ, ".") && validateValueShape(typ, number) == nil
			}
		case ValueUint:
			valid = typ == "uint8" || typ == "uint16" || typ == "uint32" || typ == "uint64"
			_, err = d.Uint()
		case ValueFloat:
			valid = typ == "float32" || typ == "float64"
			_, err = d.fixed(8)
		case ValueComplex:
			valid = typ == "complex64" || typ == "complex128"
			_, err = d.fixed(16)
		case ValueString:
			valid = typ == "string"
			var text []byte
			text, err = d.rawView()
			if err == nil && !utf8.Valid(text) {
				err = errors.New("invalid RPC UTF-8 string")
			}
		case ValueBytes:
			valid = typ == "[]uint8" || typ == "bytestring"
			_, err = d.rawView()
		case ValueSlice, ValueMap, ValueStruct, ValueOptional:
			keyType, elemType := "", ""
			switch ValueKind(kind) {
			case ValueSlice:
				valid = strings.HasPrefix(typ, "[]") && typ != "[]uint8"
				if valid {
					elemType = typ[2:]
				}
			case ValueMap:
				if strings.HasPrefix(typ, "map[") {
					keyType, elemType, valid = rpcMapTypes(typ)
				}
			case ValueOptional:
				valid = strings.HasPrefix(typ, "optional[") && strings.HasSuffix(typ, "]")
				if valid {
					elemType = typ[len("optional[") : len(typ)-1]
				}
			case ValueStruct:
				valid = validateValueShape(typ, []Field{}) == nil
			}
			if !valid {
				break
			}
			children := uint64(1)
			if ValueKind(kind) != ValueOptional {
				children, err = d.Uint()
			}
			if err != nil || children > uint64(owner.limits.MaxValueElements-values.elements) || children > uint64(d.Remaining()) {
				return errors.New("invalid RPC encoded child count")
			}
			if err := copyThrough(kindStart); err != nil {
				return err
			}
			var fields map[uint64]bool
			if ValueKind(kind) == ValueStruct {
				fields = make(map[uint64]bool)
			}
			for i := uint64(0); i < children; i++ {
				if fields != nil {
					start := d.offset
					id, readErr := d.Uint()
					if readErr != nil || id == 0 || id > math.MaxUint32 || fields[id] {
						return errors.New("invalid RPC encoded field ID")
					}
					fields[id] = true
					if err := copyThrough(start); err != nil {
						return err
					}
				}
				if ValueKind(kind) == ValueMap {
					if err = visit(depth+1, keyType); err != nil {
						return err
					}
				}
				if err = visit(depth+1, elemType); err != nil {
					return err
				}
			}
			return nil
		default:
			valid = false
		}
		if err != nil {
			return err
		}
		if !valid {
			return errors.New("RPC encoded type and kind mismatch")
		}
		return copyThrough(kindStart)
	}
	for i := 0; i < int(count); i++ {
		if err := visit(0, ""); err != nil {
			return nil, err
		}
	}
	if err := d.Done(); err != nil {
		return nil, err
	}
	if out == nil {
		values.data = data
	} else {
		values.data = out.data
	}
	if len(values.data) > owner.limits.MaxMessageBytes {
		return nil, fmt.Errorf("%w: encoded bytes", errValueLimit)
	}
	return values, nil
}

// ValueEncoder is the bounded primitive writer used by generated typed codecs.
// Begin/End delimit values; Uint also writes tuple, field and collection counts.
type ValueEncoder struct {
	wire            wireEncoder
	schema          *Schema
	err             error
	depth, elements int
}

func (s *Schema) Encoder(count int) *ValueEncoder {
	w := &ValueEncoder{schema: s}
	w.wire.types = s.slots
	if count < 0 || count > s.limits.MaxValueElements {
		w.err = errValueLimit
	} else {
		w.Uint(uint64(count))
	}
	return w
}

func (w *ValueEncoder) Begin(typ string, kind ValueKind) bool {
	if w.err != nil {
		return false
	}
	w.elements++
	w.depth++
	if w.elements > w.schema.limits.MaxValueElements || w.depth-1 > w.schema.limits.MaxValueDepth {
		w.err = errValueLimit
		return false
	}
	if w.wire.types == nil {
		w.String(typ)
	} else {
		slot, ok := w.wire.types[typ]
		if !ok {
			w.err = fmt.Errorf("RPC type %q is not bound", typ)
			return false
		}
		w.Uint(slot)
	}
	w.Uint(uint64(kind))
	return w.err == nil
}

// EncodedSize reports bytes written including type slots and length prefixes.
func (w *ValueEncoder) EncodedSize() int { return len(w.wire.data) }

func (w *ValueEncoder) End()                      { w.depth-- }
func (w *ValueEncoder) Err() error                { return w.err }
func (w *ValueEncoder) KeyEncoder() *ValueEncoder { return w.schema.Encoder(1) }
func (w *ValueEncoder) Key(key *EncodedValues) {
	if key == nil || key.count != 1 || key.schema.identity != w.schema.identity {
		w.err = errors.New("invalid RPC encoded map key")
		return
	}
	w.elements += key.elements
	if w.elements > w.schema.limits.MaxValueElements {
		w.err = errValueLimit
	}
	if w.check(len(key.data) - 1) {
		w.wire.data = append(w.wire.data, key.data[1:]...)
	}
}

func (w *ValueEncoder) Size(count, width int) bool {
	if count < 0 || width <= 0 || count > (w.schema.limits.MaxValueElements-w.elements)/width {
		w.err = errValueLimit
		return false
	}
	w.Uint(uint64(count))
	return w.err == nil
}

func (w *ValueEncoder) check(size int) bool {
	if w.err == nil && (size < 0 || size > w.schema.limits.MaxMessageBytes-len(w.wire.data)) {
		w.err = errValueLimit
	}
	return w.err == nil
}

func (w *ValueEncoder) Uint(v uint64) {
	if w.check(0) {
		w.wire.Uint(v)
		w.check(0)
	}
}
func (w *ValueEncoder) Int(v int64) { w.Uint(uint64(v<<1) ^ uint64(v>>63)) }
func (w *ValueEncoder) Bool(v bool) {
	if w.check(1) {
		w.wire.Bool(v)
	}
}

func (w *ValueEncoder) Float(v float64) {
	if w.check(8) {
		w.wire.Float64(v)
	}
}

func (w *ValueEncoder) String(v string) {
	if !utf8.ValidString(v) {
		w.err = errors.New("invalid RPC UTF-8 string")
		return
	}
	w.ByteString(v)
}

// ByteString writes the original bytes without UTF-8 conversion.
func (w *ValueEncoder) ByteString(v string) {
	if w.check(len(v) + rawPrefix(len(v))) {
		w.wire.String(v)
	}
}

func (w *ValueEncoder) Bytes(v []byte) {
	if w.check(len(v) + rawPrefix(len(v))) {
		w.wire.Raw(v)
	}
}

func (w *ValueEncoder) Resource(ref ResourceRef) {
	w.Uint(ref.Epoch)
	w.Uint(ref.ObjectID)
	w.String(ref.TypeHash)
}

func (w *ValueEncoder) Finish() (*EncodedValues, error) {
	if w.err != nil {
		return nil, w.err
	}
	if w.depth != 0 {
		return nil, errors.New("unfinished RPC typed value")
	}
	data := w.wire.data
	w.wire.data = nil
	w.err = errors.New("RPC value encoder is finished")
	return w.schema.parseOwned(data)
}

// ValueDecoder reads typed data directly from an immutable encoded payload.
type ValueDecoder struct {
	wire *wireDecoder
	err  error
}

func (v *EncodedValues) Decoder(count int) *ValueDecoder {
	d := &ValueDecoder{wire: newWireDecoder(v.data, len(v.data))}
	d.wire.types = v.schema.types
	if d.Uint() != uint64(count) {
		d.err = errors.New("RPC tuple count mismatch")
	}
	return d
}

func (d *ValueDecoder) Header(typ string) ValueKind {
	if d.err != nil {
		return ValueKind(255)
	}
	var got string
	got, d.err = d.wire.valueType()
	if d.err == nil && got != typ {
		d.err = fmt.Errorf("RPC type %q does not match %q", got, typ)
	}
	return ValueKind(d.Uint())
}

func (d *ValueDecoder) Uint() uint64 {
	if d.err != nil {
		return 0
	}
	v, err := d.wire.Uint()
	d.err = err
	return v
}
func (d *ValueDecoder) Int() int64 { v := d.Uint(); return int64(v>>1) ^ -int64(v&1) }
func (d *ValueDecoder) Bool() bool {
	if d.err != nil {
		return false
	}
	v, err := d.wire.Bool()
	d.err = err
	return v
}

func (d *ValueDecoder) Float() float64 {
	if d.err != nil {
		return 0
	}
	v, err := d.wire.Float64()
	d.err = err
	return v
}

func (d *ValueDecoder) String() string {
	if d.err != nil {
		return ""
	}
	v, err := d.wire.String()
	d.err = err
	return v
}

// ByteString reads a length-prefixed byte string.
func (d *ValueDecoder) ByteString() string {
	if d.err != nil {
		return ""
	}
	raw, err := d.wire.rawView()
	d.err = err
	return string(raw)
}

func (d *ValueDecoder) Bytes() []byte {
	if d.err != nil {
		return nil
	}
	v, err := d.wire.rawView()
	d.err = err
	return append([]byte{}, v...)
}

func (d *ValueDecoder) Resource() ResourceRef {
	return ResourceRef{Epoch: d.Uint(), ObjectID: d.Uint(), TypeHash: d.String()}
}

func (d *ValueDecoder) Count() int {
	v := d.Uint()
	if v > uint64(d.wire.Remaining()) {
		d.err = errors.New("invalid RPC typed count")
		return 0
	}
	return int(v)
}
func (d *ValueDecoder) Err() error { return d.err }
func (d *ValueDecoder) Done() error {
	if d.err != nil {
		return d.err
	}
	return d.wire.Done()
}
