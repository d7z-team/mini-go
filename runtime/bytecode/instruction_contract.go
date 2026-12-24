package bytecode

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/d7z-team/mini-go/compiler/types"
)

// SplitInstructionKey parses the canonical identity used by source, policy and images.
func SplitInstructionKey(key string) (module, name string, ok bool) {
	if len(key) > 1024 || !utf8.ValidString(key) {
		return "", "", false
	}
	module, rest, _ := strings.Cut(key, "#")
	if module == "" || strings.Contains(module, "@") || strings.IndexFunc(module, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return "", "", false
	}
	name, v, _ := strings.Cut(rest, "@")
	if _, reserved := ParseOpcode(name); reserved || !token.IsIdentifier(name) || name == "_" {
		return "", "", false
	}
	version, err := strconv.ParseUint(v, 10, 32)
	return module, name, err == nil && version > 0 && v == strconv.FormatUint(version, 10)
}

func (c InstructionContract) Signature() types.FunctionSignature {
	s := types.FunctionSignature{Params: make([]types.TypeParam, len(c.Inputs)), Results: c.Outputs}
	for i, in := range c.Inputs {
		s.Params[i].Type = in.Type
	}
	return s
}

func (in InstructionInput) Writable() bool {
	if in.Write {
		return true
	}
	for _, f := range in.Fields {
		if f.Write {
			return true
		}
	}
	return false
}

// InstructionFingerprint checks the portable contract and hashes the logical
// type graph. Named identities break cycles. Table IDs, code targets and
// physical layout never participate in the hash. During source checking resolve
// supplies generic layouts. Only materialized contracts can be loaded.
func InstructionFingerprint(table *types.TypeTable, c InstructionContract, resolve func(types.TypeNode) (types.TypeRef, bool)) (string, error) {
	module, _, ok := SplitInstructionKey(c.Key)
	if !ok || c.Cost == 0 || c.Cost > 1<<20 || len(c.Inputs)+len(c.Outputs) > 64 {
		return "", errors.New("invalid instruction identity, cost or arity")
	}
	e := instructionEncoder{
		table: table, resolve: resolve,
		seen:      make(map[types.TypeKey]bool),
		instances: make(map[types.TypeID]types.TypeRef),
	}
	e.text(c.Key)
	e.num(int(c.Cost))
	e.flag(c.Snapshot)
	e.num(len(c.Inputs))
	e.num(len(c.Outputs))
	var elements int64
	writes := 0
	for i, in := range c.Inputs {
		if !e.encodeType(in.Type, 0) {
			return "", fmt.Errorf("input %d requires a bounded concrete type", i)
		}
		e.num(int(in.Limit))
		e.flag(in.Immediate)
		e.flag(in.Write)
		e.num(len(in.Fields))
		t := e.underlying(in.Type)
		isString := t == types.Builtin(types.PrimitiveString)
		if (t.Kind == types.Slice || isString) != (in.Limit != 0) || in.Limit > 65536 {
			return "", fmt.Errorf("input %d requires limit exactly for slices and strings (1..65536)", i)
		}
		if in.Immediate && (t.Kind != types.Primitive || isString || t.Primitive >= types.PrimitiveError) {
			return "", fmt.Errorf("input %d requires a scalar immediate", i)
		}
		if in.Writable() {
			writes++
			if t.Kind != types.Slice && t.Kind != types.Pointer {
				return "", fmt.Errorf("input %d is not writable", i)
			}
		}
		count := int64(1)
		n, _ := e.table.Node(t)
		switch {
		case isString:
			count = int64(in.Limit)
			t = types.Builtin(types.PrimitiveUint8)
		case t.Kind == types.Slice:
			count = int64(in.Limit)
			t = n.Elem
		case t.Kind == types.Array:
			count = n.Length
			t = n.Elem
		case t.Kind == types.Pointer:
			t = n.Elem
		}
		elements += count
		if elements > 65536 || len(in.Fields) > 64 || len(in.Fields) > 0 && in.Write {
			return "", fmt.Errorf("invalid input %d extent or permissions", i)
		}
		if len(in.Fields) == 0 && !e.account(t, count, 0) {
			return "", errors.New("instruction storage limit exceeded")
		}
		var prev []uint32
		for _, f := range in.Fields {
			if len(f.Path) == 0 || len(f.Path) > 16 || prev != nil && (slices.Compare(prev, f.Path) >= 0 || len(prev) <= len(f.Path) && slices.Equal(prev, f.Path[:len(prev)])) {
				return "", fmt.Errorf("invalid or overlapping field paths on input %d", i)
			}
			prev = f.Path
			e.flag(f.Write)
			e.num(len(f.Path))
			ft := t
			for _, index := range f.Path {
				node, ok := e.table.Node(e.underlying(ft))
				if !ok || node.Kind != types.Struct || uint64(index) >= uint64(len(node.Fields)) {
					return "", errors.New("invalid instruction field")
				}
				field := node.Fields[index]
				if field.Name == "_" || field.PackagePath != "" && field.PackagePath != module && !token.IsExported(field.Name) {
					return "", errors.New("inaccessible instruction field")
				}
				e.num(int(index))
				ft = field.Type
			}
			if !e.account(ft, count, 0) {
				return "", errors.New("instruction projection limit exceeded")
			}
		}
	}
	if c.Snapshot && (writes != 1 || len(c.Inputs) < 2) {
		return "", errors.New("snapshot requires one writable input and a source")
	}
	for _, t := range c.Outputs {
		if !e.encodeType(t, 0) || !e.account(t, 1, 0) {
			return "", errors.New("invalid or oversized instruction result")
		}
	}
	if e.buf.Len() > 262144 {
		return "", errors.New("instruction contract too large")
	}
	sum := sha256.Sum256([]byte(e.buf.String()))
	return hex.EncodeToString(sum[:]), nil
}

// The graph traversal and projected storage check share resolved instances
// and a bounded work budget. Each fingerprint starts with a fresh encoder.
type instructionEncoder struct {
	table       *types.TypeTable
	resolve     func(types.TypeNode) (types.TypeRef, bool)
	seen        map[types.TypeKey]bool
	instances   map[types.TypeID]types.TypeRef
	buf         strings.Builder
	steps       int
	bytes, refs int64
}

func (e *instructionEncoder) num(n int) {
	e.buf.WriteString(strconv.Itoa(n))
	e.buf.WriteByte(';')
}

func (e *instructionEncoder) flag(x bool) {
	if x {
		e.num(1)
	} else {
		e.num(0)
	}
}

func (e *instructionEncoder) text(s string) {
	e.num(len(s))
	e.buf.WriteString(s)
}

func (e *instructionEncoder) underlying(t types.TypeRef) types.TypeRef {
	t = e.table.Underlying(t)
	for depth := 0; t.Kind == types.Instance && depth < 64; depth++ {
		t = e.table.Underlying(e.instances[t.Node])
	}
	return t
}

func (e *instructionEncoder) signature(s types.FunctionSignature, d int) bool {
	e.flag(s.Variadic)
	e.num(len(s.Params))
	e.num(len(s.Results))
	for _, p := range s.Params {
		if !e.encodeType(p.Type, d+1) {
			return false
		}
	}
	for _, r := range s.Results {
		if !e.encodeType(r, d+1) {
			return false
		}
	}
	return true
}

func (e *instructionEncoder) encodeType(t types.TypeRef, d int) bool {
	e.steps++
	if e.steps > 8192 || d > 64 || e.buf.Len() > 262144 || !t.Valid() {
		return false
	}
	n, found := e.table.Node(t)
	if t.Kind == types.Named && !found {
		n, found = e.table.Named(t.Named)
	}
	if t.Kind == types.Named && n.Alias {
		return e.encodeType(n.AliasTarget, d+1)
	}
	e.num(int(t.Kind))
	switch t.Kind {
	case types.Instance:
		if e.resolve == nil || !found {
			return false
		}
		e.text(string(n.ID))
		if _, visited := e.instances[n.ID]; visited {
			return true
		}
		shape, ok := e.resolve(n)
		if !ok {
			return false
		}
		e.instances[n.ID] = shape
		return e.encodeType(shape, d+1)
	case types.Any:
		return true
	case types.Primitive:
		e.num(int(t.Primitive))
		return t.Primitive > 0 && t.Primitive <= types.PrimitiveFunction
	}
	if !found || n.Kind != t.Kind {
		return false
	}
	switch t.Kind {
	case types.Named:
		e.text(n.Identity.ModulePath)
		e.text(string(n.Identity.DeclID))
		if e.seen[n.Identity] {
			return true
		}
		e.seen[n.Identity] = true
		e.num(len(n.TypeArgs))
		for _, a := range n.TypeArgs {
			if !e.encodeType(a, d+1) {
				return false
			}
		}
		if !e.encodeType(n.Underlying, d+1) {
			return false
		}
	case types.Struct:
		e.num(len(n.Fields))
		for _, f := range n.Fields {
			e.text(f.Name)
			e.text(f.PackagePath)
			e.text(hex.EncodeToString([]byte(f.Tag)))
			e.flag(f.Embedded)
			if !e.encodeType(f.Type, d+1) {
				return false
			}
		}
		return true
	case types.Interface:
		if n.TypeSet {
			return false
		}
	case types.Function:
		return n.Signature != nil && e.signature(*n.Signature, d)
	case types.Map:
		return e.encodeType(n.Key, d+1) && e.encodeType(n.Elem, d+1)
	case types.Array:
		if n.Length < 0 || n.Length > 1<<20 {
			return false
		}
		e.num(int(n.Length))
		return e.encodeType(n.Elem, d+1)
	case types.Waitable:
		e.num(int(n.Direction))
		return e.encodeType(n.Elem, d+1)
	case types.Slice, types.Pointer:
		return e.encodeType(n.Elem, d+1)
	default:
		return false
	}
	methods := slices.Clone(n.Methods)
	slices.SortFunc(methods, func(a, b types.Method) int { return strings.Compare(a.Name, b.Name) })
	e.num(len(methods))
	for _, m := range methods {
		e.text(m.Name)
		e.flag(m.Receiver.Kind == types.Pointer)
		if !e.signature(m.Signature, d) {
			return false
		}
	}
	return true
}

func (e *instructionEncoder) account(t types.TypeRef, count int64, depth int) bool {
	e.steps++
	if count < 0 || count > 65536 || e.steps > 16384 || depth > 64 {
		return false
	}
	t = e.underlying(t)
	n, _ := e.table.Node(t)
	switch t.Kind {
	case types.Array:
		return n.Length >= 0 && n.Length <= 65536 && e.account(n.Elem, count*n.Length, depth+1)
	case types.Struct:
		for _, f := range n.Fields {
			if !e.account(f.Type, count, depth+1) {
				return false
			}
		}
	case types.Primitive:
		e.bytes += count * int64(primitiveStorageWidths[t.Primitive])
		if t.Primitive == types.PrimitiveString || t.Primitive >= types.PrimitiveError {
			e.refs += count
		}
	default:
		e.refs += count
		e.bytes += count * 32
	}
	return e.bytes <= 1<<20 && e.refs <= 16384
}

func validateContracts(a *Artifact) error {
	if len(a.Instructions) > 1024 {
		return errors.New("too many instruction contracts")
	}
	declared := make(map[string]bool, len(a.Instructions))
	for i, c := range a.Instructions {
		if i > 0 && a.Instructions[i-1].Key >= c.Key {
			return errors.New("unordered instruction contracts")
		}
		for _, in := range c.Inputs {
			if err := validateTypeRef("instruction.input", in.Type, &a.TypeTable); err != nil {
				return err
			}
		}
		for _, t := range c.Outputs {
			if err := validateTypeRef("instruction.output", t, &a.TypeTable); err != nil {
				return err
			}
		}
		fingerprint, err := InstructionFingerprint(&a.TypeTable, c, nil)
		if err != nil {
			return fmt.Errorf("%s: %w", c.Key, err)
		}
		if fingerprint != c.Fingerprint {
			return fmt.Errorf("%s: contract fingerprint mismatch", c.Key)
		}
		declared[c.Key] = true
	}
	check := func(names []string) error {
		for _, key := range names {
			if strings.Contains(key, "#") && !declared[key] {
				return fmt.Errorf("unknown instruction contract %q", key)
			}
		}
		return ValidateOperationSet(names)
	}
	for _, fn := range a.Functions {
		if err := check(fn.RequiredOps); err != nil {
			return err
		}
		if fn.Code == nil {
			continue
		}
		for _, q := range fn.Code.Descriptors.OpSet {
			if err := check(q.Ops); err != nil {
				return err
			}
		}
		for _, p := range fn.Code.Descriptors.Extension {
			if uint64(p.Index) >= uint64(len(a.Instructions)) {
				return errors.New("instruction contract index out of range")
			}
		}
	}
	return nil
}
