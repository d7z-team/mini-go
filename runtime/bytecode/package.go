package bytecode

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"

	"github.com/d7z-team/mini-go/compiler/types"
)

// Package is an immutable, locally validated package. Copies share its owned
// code, encoding and identity. Copy explicitly creates editable build data.
type Package struct{ data *packageData }

type packageData struct {
	artifact Artifact
	hash     string
	encoded  []byte
	symbols  packageSymbolLayout
	facts    packageFacts
}

type packageFacts struct {
	graphs map[string]*ControlFlow
	counts artifactCounts
}

// PackageSelection derives a distribution package by retaining declarations.
// Methods identifies retained code targets across the linked module graph.
type PackageSelection struct {
	Instructions       map[string]bool
	Functions, Exports []string
	Requirements       map[string][]string
	Methods            FunctionSet
	Reflection         bool
}

// FunctionSet owns a read-only selection of code targets across a module graph.
type FunctionSet struct{ modules map[string]map[string]bool }

func NewFunctionSet(modules map[string][]string) (FunctionSet, error) {
	out := FunctionSet{modules: make(map[string]map[string]bool, len(modules))}
	for module, ids := range modules {
		var err error
		out.modules[module], err = selectionNames(ids)
		if err != nil {
			return FunctionSet{}, err
		}
	}
	return out, nil
}

func selectionNames(names []string) (map[string]bool, error) {
	out := make(map[string]bool, len(names))
	for _, name := range names {
		if out[name] {
			return nil, fmt.Errorf("duplicate selection %q", name)
		}
		out[name] = true
	}
	return out, nil
}

// InstructionReferences collects the contracts needed by the current function
// bodies, including capability queries and transitive assembly requirements.
func (a *Artifact) InstructionReferences() map[string]bool {
	used := make(map[string]bool)
	add := func(names []string) {
		for _, key := range names {
			if strings.Contains(key, "#") {
				used[key] = true
			}
		}
	}
	for _, fn := range a.Functions {
		add(fn.RequiredOps)
		if fn.Code == nil {
			continue
		}
		for _, q := range fn.Code.Descriptors.OpSet {
			add(q.Ops)
		}
		for _, p := range fn.Code.Descriptors.Extension {
			if uint64(p.Index) < uint64(len(a.Instructions)) {
				used[a.Instructions[p.Index].Key] = true
			}
		}
	}
	return used
}

// RetainInstructions compacts the contract table, copying only descriptors
// that need remapping. The function list belongs to the caller.
func (a *Artifact) RetainInstructions(keep map[string]bool) error {
	first := slices.IndexFunc(a.Instructions, func(c InstructionContract) bool { return !keep[c.Key] })
	if first < 0 {
		return nil
	}
	remap := make([]uint32, len(a.Instructions))
	retained := slices.Clone(a.Instructions[:first])
	for i, c := range a.Instructions[first:] {
		if keep[c.Key] {
			remap[first+i] = uint32(len(retained))
			retained = append(retained, c)
		}
	}
	// Check the whole selection before changing any function's descriptors.
	for _, fn := range a.Functions {
		if fn.Code == nil {
			continue
		}
		for _, p := range fn.Code.Descriptors.Extension {
			if uint64(p.Index) >= uint64(len(remap)) || !keep[a.Instructions[p.Index].Key] {
				return errors.New("missing retained instruction")
			}
		}
	}
	for i, fn := range a.Functions {
		if fn.Code == nil {
			continue
		}
		var code *MicroCode
		for j, p := range fn.Code.Descriptors.Extension {
			if uint64(p.Index) < uint64(first) {
				continue
			}
			if code == nil {
				code = new(*fn.Code)
				code.Descriptors.Extension = slices.Clone(code.Descriptors.Extension)
				a.Functions[i].Code = code
			}
			code.Descriptors.Extension[j].Index = remap[p.Index]
		}
	}
	a.Instructions = retained
	return nil
}

// Select shares immutable code leaves and encodes only changed package content.
func (p Package) Select(selection PackageSelection) (Package, error) {
	if p.data == nil {
		return Package{}, errors.New("missing validated package")
	}
	functions, err := selectionNames(selection.Functions)
	if err != nil {
		return Package{}, err
	}
	exports, err := selectionNames(selection.Exports)
	if err != nil {
		return Package{}, err
	}
	original := &p.data.artifact
	out := *original
	out.Functions = make([]Function, 0, len(functions))
	for _, function := range original.Functions {
		if functions[function.ID] {
			out.Functions = append(out.Functions, function)
		}
	}
	if len(out.Functions) != len(functions) {
		return Package{}, errors.New("selection references unknown function")
	}
	out.Exports = make([]Export, 0, len(exports))
	for _, export := range original.Exports {
		if exports[export.Name] {
			out.Exports = append(out.Exports, export)
		}
	}
	if len(out.Exports) != len(exports) {
		return Package{}, errors.New("selection references unknown export")
	}
	changed := len(out.Functions) != len(original.Functions) || len(out.Exports) != len(original.Exports)
	if selection.Instructions != nil {
		if err := out.RetainInstructions(selection.Instructions); err != nil {
			return Package{}, err
		}
		changed = changed || len(out.Instructions) != len(original.Instructions)
	}
	out.Requirements = slices.Clone(original.Requirements)
	for i, requirement := range original.Requirements {
		names, selected := selection.Requirements[requirement.ModulePath]
		if !selected {
			continue
		}
		keep, err := selectionNames(names)
		if err != nil {
			return Package{}, err
		}
		retained := make([]string, 0, len(keep))
		for _, name := range requirement.Exports {
			if keep[name] {
				retained = append(retained, name)
			}
		}
		if len(retained) != len(keep) {
			return Package{}, fmt.Errorf("selection references unknown export in %q", requirement.ModulePath)
		}
		changed = changed || len(retained) != len(requirement.Exports)
		out.Requirements[i].Exports = retained
	}
	out.TypeTable = types.TypeTable{Nodes: slices.Clone(original.TypeTable.Nodes)}
	for i, node := range original.TypeTable.Nodes {
		if node.Kind != types.Named {
			continue
		}
		var retained []types.Method
		for j, method := range node.Methods {
			module := method.ModulePath
			if module == "" {
				module = original.Module.Path
			}
			if method.FunctionID != "" && !selection.Methods.modules[module][method.FunctionID] {
				if retained == nil {
					retained = slices.Clone(node.Methods)
				}
				retained[j].FunctionID = ""
				changed = true
			}
		}
		if retained != nil {
			out.TypeTable.Nodes[i].Methods = retained
		}
	}
	if selection.Reflection {
		layouts := types.ReflectionLayouts{Table: &out.TypeTable}
		for i := range out.TypeTable.Nodes {
			node := &out.TypeTable.Nodes[i]
			if node.Kind != types.Struct {
				continue
			}
			directory := types.FieldDirectory(node.Fields)
			changed = changed || directory != node.FieldDirectory
			node.FieldDirectory = directory
			if layout, ok := layouts.Layout(types.Ref(*node)); ok {
				records := types.FieldRecords(node.Fields, layout.FieldOffsets)
				changed = changed || records != node.FieldRecords
				node.FieldRecords = records
			}
		}
	}
	if !changed {
		return p, nil
	}
	var facts packageFacts
	if err := validateArtifact(&out, DefaultValidationLimits(), &facts); err != nil {
		return Package{}, err
	}
	encoded, hash, err := EncodeValidatedJSONAndHash(&out)
	if err != nil {
		return Package{}, err
	}
	return ownPackage(out, encoded, hash, facts)
}

// FreezePackage takes a snapshot of mutable build data before validating it.
func FreezePackage(artifact Artifact) (Package, error) {
	owned := CloneArtifact(artifact)
	var facts packageFacts
	if err := validateArtifact(&owned, DefaultValidationLimits(), &facts); err != nil {
		return Package{}, err
	}
	encoded, hash, err := EncodeValidatedJSONAndHash(&owned)
	if err != nil {
		return Package{}, err
	}
	return ownPackage(owned, encoded, hash, facts)
}

// DecodePackage owns the input bytes and validates their code once. Identity is
// the digest of the actual payload; decoding does not re-encode it for hashing.
func DecodePackage(encoded []byte, limits ValidationLimits) (Package, error) {
	owned := bytes.Clone(bytes.Trim(encoded, " \n\t\r"))
	artifact, err := decodePackagePayload(owned)
	if err != nil {
		return Package{}, err
	}
	var facts packageFacts
	if err := validateArtifact(&artifact, limits, &facts); err != nil {
		return Package{}, err
	}
	sum := sha256.Sum256(owned)
	return ownPackage(artifact, owned, hex.EncodeToString(sum[:]), facts)
}

func ownPackage(artifact Artifact, encoded []byte, hash string, facts packageFacts) (Package, error) {
	layout, err := packageSymbolLayoutFor(&artifact, true)
	if err != nil {
		return Package{}, err
	}
	return Package{data: &packageData{artifact: artifact, encoded: encoded, hash: hash, symbols: layout, facts: facts}}, nil
}

// CopyControlFlow exports editable local analysis for backend preparation.
// The package retains its proof independently from the caller's scratch data.
func (p Package) CopyControlFlow(function string) (*ControlFlow, error) {
	if p.data == nil || p.data.facts.graphs[function] == nil {
		return nil, fmt.Errorf("unknown package function %q", function)
	}
	graph := *p.data.facts.graphs[function]
	graph.Blocks = slices.Clone(graph.Blocks)
	for i := range graph.Blocks {
		graph.Blocks[i].Successors = slices.Clone(graph.Blocks[i].Successors)
	}
	return &graph, nil
}

func (p Package) Hash() string {
	if p.data == nil {
		return ""
	}
	return p.data.hash
}

func (p Package) Module() Module {
	if p.data == nil {
		return Module{}
	}
	return p.data.artifact.Module
}

func (p Package) Copy() Artifact {
	if p.data == nil {
		return Artifact{}
	}
	return CloneArtifact(p.data.artifact)
}

// CopyDeclarations exports editable declarations and temporary types. Code is
// consumed through FunctionCode; no execution-body copy is retained here.
func (p Package) CopyDeclarations() Artifact {
	if p.data == nil {
		return Artifact{}
	}
	headers := p.data.artifact
	headers.Functions = slices.Clone(headers.Functions)
	for i := range headers.Functions {
		headers.Functions[i].Code = nil
	}
	out := CloneArtifact(headers)
	for i, fn := range p.data.artifact.Functions {
		if fn.Code != nil {
			out.Functions[i].Code = &MicroCode{Types: slices.Clone(fn.Code.Types)}
		}
	}
	return out
}

// FunctionCode is a read-only view into a frozen package. Mutable register
// flow and payload data are explicitly copied at the backend boundary.
type FunctionCode struct{ function *Function }

func (p Package) FunctionCode(index int) FunctionCode {
	return FunctionCode{function: &p.data.artifact.Functions[index]}
}
func (code FunctionCode) InstructionCount() int { return len(code.function.Code.Instructions) }
func (code FunctionCode) Instructions() iter.Seq2[int, MicroInstruction] {
	return func(yield func(int, MicroInstruction) bool) {
		for i, inst := range code.function.Code.Instructions {
			if !yield(i, inst) {
				return
			}
		}
	}
}

func (code FunctionCode) CopyPayload(op Opcode, index uint32) (Payload, error) {
	payload, err := code.function.Code.Descriptors.Payload(op, index)
	if err != nil {
		return nil, err
	}
	return clonePayload(payload), nil
}

func (code FunctionCode) CopyOperands() OperandSection {
	out := make(OperandSection, len(code.function.Code.Operands))
	for i, flow := range code.function.Code.Operands {
		out[i] = RegisterFlow{Inputs: slices.Clone(flow.Inputs), Outputs: slices.Clone(flow.Outputs), Release: slices.Clone(flow.Release), ReleaseBefore: slices.Clone(flow.ReleaseBefore)}
	}
	return out
}

func (code FunctionCode) PrepareReferences(locals, temporaries, cells []bool, flow *ControlFlow) (FrameReferences, error) {
	return PrepareFrameReferences(code.function, locals, temporaries, cells, flow)
}

func (code FunctionCode) ExecutableBlocks(flow *ControlFlow) []BasicBlock {
	return flow.ExecutableBlocks(code.function.Code)
}

// Encoded returns an independently owned transport payload.
func (p Package) Encoded() []byte {
	if p.data == nil {
		return nil
	}
	return bytes.Clone(p.data.encoded)
}

func (p Package) Requirements() []Requirement {
	if p.data == nil {
		return nil
	}
	out := append([]Requirement(nil), p.data.artifact.Requirements...)
	for i := range out {
		out[i].Exports = append([]string(nil), out[i].Exports...)
	}
	return out
}

// SymbolLayout returns the immutable shape needed to bind independent symbols.
// It retains neither executable code nor the encoded package.
func (p Package) SymbolLayout() SymbolLayout {
	if p.data == nil {
		return SymbolLayout{}
	}
	return SymbolLayout{module: p.Module().Path, hash: p.Hash(), shape: p.data.symbols}
}

func (p Package) ValidateSymbols(symbols *PackageSymbols) error {
	return p.SymbolLayout().Validate(symbols)
}

// CheckLimits rechecks request-specific counts without repeating type and code
// proofs. A package validated under larger limits cannot bypass stricter ones.
func (p Package) CheckLimits(limits ValidationLimits) error {
	if p.data == nil {
		return errors.New("missing validated package")
	}
	return p.data.facts.counts.check(limits)
}

// InstructionCount returns the validated package's logical instruction count.
func (p Package) InstructionCount() int {
	if p.data == nil {
		return 0
	}
	return p.data.facts.counts.instructions
}

// RetainedBytes conservatively accounts for the encoding, semantic tables and
// symbol indexes retained by a package in a bounded structured cache.
func (p Package) RetainedBytes() int64 {
	if p.data == nil {
		return 0
	}
	counts := p.data.facts.counts
	return 512 + int64(len(p.data.encoded))*4 + int64(counts.instructions)*256 + int64(counts.types)*1024 + int64(counts.functions)*512
}

func (p Package) Archive() PackageArchive {
	return PackageArchive{Artifact: p.Encoded(), ArtifactHash: p.Hash(), frozen: p}
}

// NewPackageArchive snapshots and validates mutable producer data.
func NewPackageArchive(artifact *Artifact) (PackageArchive, error) {
	if artifact == nil {
		return PackageArchive{}, errors.New("nil artifact")
	}
	pkg, err := FreezePackage(*artifact)
	if err != nil {
		return PackageArchive{}, err
	}
	return pkg.Archive(), nil
}

func (a PackageArchive) hasCanonicalProof() bool {
	return a.frozen.data != nil && bytes.Equal(a.Artifact, a.frozen.data.encoded)
}

func (a PackageArchive) ValidationBytes() int64 { return a.frozen.RetainedBytes() }

// Open verifies mutable archive bytes before reusing a frozen package.
func (a PackageArchive) Open(limits ValidationLimits) (Package, error) {
	if a.frozen.Hash() == a.ArtifactHash && a.hasCanonicalProof() {
		if err := a.frozen.CheckLimits(limits); err != nil {
			return Package{}, err
		}
		return a.frozen, nil
	}
	sum := sha256.Sum256(bytes.Trim(a.Artifact, " \n\t\r"))
	if hex.EncodeToString(sum[:]) != a.ArtifactHash {
		return Package{}, errors.New("package content hash mismatch")
	}
	return DecodePackage(a.Artifact, limits)
}

func (a PackageArchive) Validate(module string, entries []Entry) error {
	pkg, err := a.Open(DefaultValidationLimits())
	if err != nil {
		return fmt.Errorf("execution image package %q invalid: %w", module, err)
	}
	if pkg.Module().Path != module {
		return fmt.Errorf("execution image package %q invalid", module)
	}
	for _, entry := range entries {
		if entry.ModulePath == module {
			if _, ok := pkg.data.symbols.functions[entry.FunctionID]; !ok {
				return fmt.Errorf("execution image entry %q references unknown function", entry.Name)
			}
		}
	}
	return nil
}
