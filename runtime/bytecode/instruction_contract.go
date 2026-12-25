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
	if !utf8.ValidString(key) {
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
	return module, name, v == "1"
}

func (c InstructionContract) Signature() types.FunctionSignature {
	s := types.FunctionSignature{Params: make([]types.TypeParam, len(c.Inputs)), Results: c.Outputs}
	for i, in := range c.Inputs {
		s.Params[i].Type = in
	}
	return s
}

// InstructionFingerprint checks the portable contract and hashes the logical
// type graph. Named identities break cycles. Table IDs, code targets and
// physical layout never participate in the hash. During source checking resolve
// supplies generic layouts. Only materialized contracts can be loaded.
func InstructionFingerprint(table *types.TypeTable, c InstructionContract, resolve func(types.TypeNode) (types.TypeRef, bool)) (string, error) {
	if _, _, ok := SplitInstructionKey(c.Key); !ok {
		return "", errors.New("invalid instruction identity")
	}
	if table == nil {
		table = &types.TypeTable{}
	}
	e := instructionEncoder{
		table: table, resolve: resolve,
		seen:      make(map[types.TypeKey]bool),
		instances: make(map[types.TypeID]bool),
	}
	e.text(c.Key)
	e.num(len(c.Inputs))
	e.num(len(c.Outputs))
	for _, refs := range [][]types.TypeRef{c.Inputs, c.Outputs} {
		for _, t := range refs {
			if !e.encodeType(t, 0) {
				return "", errors.New("invalid instruction type")
			}
		}
	}
	sum := sha256.Sum256([]byte(e.buf.String()))
	return hex.EncodeToString(sum[:]), nil
}

type instructionEncoder struct {
	table     *types.TypeTable
	resolve   func(types.TypeNode) (types.TypeRef, bool)
	seen      map[types.TypeKey]bool
	instances map[types.TypeID]bool
	buf       strings.Builder
	steps     int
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
	// A valid path visits each node at most once before a named back-reference.
	e.steps++
	if e.steps > defaultValidationLimits.MaxTypes || d > len(e.table.Nodes) || e.buf.Len() > defaultValidationLimits.MaxPayloadBytes || !t.Valid() {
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
		if e.instances[n.ID] {
			return true
		}
		shape, ok := e.resolve(n)
		if !ok {
			return false
		}
		e.instances[n.ID] = true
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
		if n.Length < 0 {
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

// ValidatePackageInstructions matches imported contracts to their definitions.
func ValidatePackageInstructions(packages map[string]Package) error {
	for _, pkg := range packages {
		if pkg.data == nil {
			return errors.New("missing package")
		}
		for _, c := range pkg.data.artifact.Instructions {
			owner, _, _ := SplitInstructionKey(c.Key)
			def := packages[owner].data
			if def == nil {
				return fmt.Errorf("missing instruction package %s", owner)
			}
			i, ok := slices.BinarySearchFunc(def.artifact.Instructions, c.Key, func(c InstructionContract, k string) int { return strings.Compare(c.Key, k) })
			if !ok || def.artifact.Instructions[i].Fingerprint != c.Fingerprint {
				return fmt.Errorf("missing matching definition for %s", c.Key)
			}
		}
	}
	return nil
}

func validateContracts(a *Artifact) error {
	declared := make(map[string]bool, len(a.Instructions))
	for i, c := range a.Instructions {
		if i > 0 && a.Instructions[i-1].Key >= c.Key {
			return errors.New("unordered instruction contracts")
		}
		for _, in := range c.Inputs {
			if err := validateTypeRef("instruction.input", in, &a.TypeTable); err != nil {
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
	return a.checkInstructionReferences(declared)
}

func (a *Artifact) checkInstructionReferences(declared map[string]bool) error {
	for _, fn := range a.Functions {
		if fn.Code == nil {
			continue
		}
		for _, q := range fn.Code.Descriptors.OpSet {
			for _, key := range q.Ops {
				if !declared[key] {
					return fmt.Errorf("unknown instruction contract %q", key)
				}
			}
			if err := ValidateOperationSet(q.Ops); err != nil {
				return err
			}
		}
		for _, p := range fn.Code.Descriptors.Extension {
			if uint64(p.Index) >= uint64(len(a.Instructions)) {
				return errors.New("instruction contract index out of range")
			}
			if key := a.Instructions[p.Index].Key; !declared[key] {
				return fmt.Errorf("unknown instruction contract %q", key)
			}
		}
	}
	return nil
}
