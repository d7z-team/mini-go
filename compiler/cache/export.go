// Package cache defines compiler action storage and cross-package export data.
package cache

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/identity"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

const (
	ExportFormat  = "mini-go-package-export"
	ExportVersion = 1
)

type PackageData struct {
	Instructions       []ir.InstructionContract `json:"instructions,omitempty"`
	FunctionEffects    []FunctionEffect         `json:"function_effects,omitempty"`
	InlineHashes       []InlineFingerprint      `json:"inline_hashes,omitempty"`
	InlineDependencies []InlineDependency       `json:"inline_dependencies,omitempty"`
	AssemblyExports    []AssemblyExport         `json:"assembly_exports,omitempty"`
	InlineBodies       []byte                   `json:"inline_bodies,omitempty"`
	Format             string                   `json:"format"`
	Version            int                      `json:"version"`
	ModulePath         string                   `json:"module_path"`
	Package            string                   `json:"package"`
	ArtifactHash       string                   `json:"artifact_hash"`
	ExportHash         string                   `json:"export_hash"`
	TypeTable          types.TypeTable          `json:"type_table"`
	Constants          []ir.Constant            `json:"constants,omitempty"`
	Exports            []ir.Export              `json:"exports,omitempty"`
	Requirements       []ir.Requirement         `json:"requirements,omitempty"`
	SourceFiles        []ir.SourceFile          `json:"source_files,omitempty"`
	GenericTemplates   []GenericTemplate        `json:"generic_templates,omitempty"`
}

type (
	FunctionEffect struct {
		Function string `json:"function"`
		Effects  uint32 `json:"effects"`
	}
	InlineReference   struct{ ModulePath, Function string }
	InlineFingerprint struct {
		End      int    `json:"end"`
		Function string `json:"function"`
		Hash     string `json:"hash"`
	}
)

func (effect FunctionEffect) Fingerprint() InlineFingerprint {
	key := "@effects/" + effect.Function
	var raw [4]byte
	binary.LittleEndian.PutUint32(raw[:], effect.Effects)
	return InlineFingerprint{Function: key, Hash: inlineRecordHash(key, raw[:])}
}

func (p PackageData) EffectSummaries() map[string]uint32 {
	out := make(map[string]uint32, len(p.FunctionEffects))
	for _, effect := range p.FunctionEffects {
		out[effect.Function] = effect.Effects
	}
	return out
}

type InlineDependency struct {
	ModulePath string `json:"module_path"`
	Function   string `json:"function"`
	// Empty means the referenced function had no available inline body.
	Hash string `json:"hash"`
}

type AssemblyExport struct {
	ID          string   `json:"id"`
	RequiredOps []string `json:"required_ops,omitempty"`
}

type GenericTemplate struct {
	RequiredOps []string               `json:"required_ops,omitempty"`
	DeclID      types.DeclID           `json:"decl_id"`
	Kind        string                 `json:"kind"`
	Name        string                 `json:"name"`
	Type        string                 `json:"type,omitempty"`
	Underlying  string                 `json:"underlying,omitempty"`
	Receiver    string                 `json:"receiver,omitempty"`
	TypeParams  []GenericTypeParameter `json:"type_params,omitempty"`
	Decl        ast.Decl               `json:"decl"`
	References  []GenericReference     `json:"references,omitempty"`
	Expressions []GenericExpression    `json:"expressions,omitempty"`
	Bindings    []GenericExpression    `json:"bindings,omitempty"`
}

type GenericExpression struct {
	Node ast.NodeID    `json:"node"`
	Type types.TypeRef `json:"type"`
}

type GenericTypeParameter struct {
	Name       string `json:"name"`
	Binding    string `json:"binding"`
	Constraint string `json:"constraint"`
}

type GenericReference struct {
	Node       ast.NodeID  `json:"node"`
	Name       string      `json:"name"`
	ModulePath string      `json:"module_path,omitempty"`
	Span       source.Span `json:"span"`
	Kind       uint8       `json:"kind,omitempty"`
	Generic    bool        `json:"generic,omitempty"`
	Type       string      `json:"type,omitempty"`
	Value      string      `json:"value,omitempty"`
	Imaginary  string      `json:"imaginary,omitempty"`
	Untyped    bool        `json:"untyped,omitempty"`
}

// SetValidatedArtifact fills the runtime portion of an unsealed export.
// The caller supplies the frozen package hash and owns the compiler type table.
func (p *PackageData) SetValidatedArtifact(artifact *ir.Artifact, hash string) {
	p.ArtifactHash, p.ExportHash = hash, ""
	p.Instructions = ir.CloneInstructions(artifact.Instructions)
	p.Constants = slices.Clone(artifact.Constants)
	p.Exports = slices.Clone(artifact.Exports)
	p.Requirements = slices.Clone(artifact.Requirements)
}

func FromArtifact(artifact ir.Artifact) (PackageData, error) {
	data := PackageData{
		Format: ExportFormat, Version: ExportVersion,
		ModulePath: strings.TrimSpace(artifact.Module.Path),
		Package:    strings.TrimSpace(artifact.Module.Package),
		TypeTable:  artifact.TypeTable,
	}
	return data.WithArtifact(artifact)
}

// WithArtifact seals compiler export data against the final runtime artifact.
// Compiler-only type nodes and generic templates remain in export data, while
// every artifact-derived field is replaced from the validated artifact.
func (p PackageData) WithArtifact(artifact ir.Artifact) (PackageData, error) {
	if err := ir.ValidateArtifact(&artifact); err != nil {
		return PackageData{}, err
	}
	modulePath := strings.TrimSpace(artifact.Module.Path)
	packageName := strings.TrimSpace(artifact.Module.Package)
	if p.ModulePath != modulePath || p.Package != packageName {
		return PackageData{}, fmt.Errorf("artifact module %s/%s does not match export data %s/%s", modulePath, packageName, p.ModulePath, p.Package)
	}
	artifactHash, err := ir.HashValidated(&artifact)
	if err != nil {
		return PackageData{}, err
	}
	p.SetValidatedArtifact(&artifact, artifactHash)
	p.ExportHash, err = p.Hash()
	if err != nil {
		return PackageData{}, err
	}
	if err := p.Validate(); err != nil {
		return PackageData{}, err
	}
	return p, nil
}

func (p PackageData) ArtifactView() ir.Artifact {
	return ir.Artifact{
		Format: ir.Format, Version: ir.CurrentVersion, OpcodeSet: ir.OpcodeSet,
		Module:       ir.Module{Path: strings.TrimSpace(p.ModulePath), Package: strings.TrimSpace(p.Package)},
		TypeTable:    p.TypeTable,
		Instructions: p.Instructions,
		Constants:    p.Constants,
		Exports:      p.Exports,
		Requirements: p.Requirements,
	}
}

func (p PackageData) Validate() error {
	if p.Format != ExportFormat || p.Version != ExportVersion {
		return fmt.Errorf("unsupported export data %q version %d", p.Format, p.Version)
	}
	if strings.TrimSpace(p.ModulePath) == "" || strings.TrimSpace(p.Package) == "" {
		return errors.New("export data requires module path and package")
	}
	if !validHash(p.ArtifactHash) || !validHash(p.ExportHash) {
		return errors.New("export data contains an invalid hash")
	}
	if err := p.TypeTable.ValidateCompiler(); err != nil {
		return fmt.Errorf("validate export type table: %w", err)
	}
	hash, err := p.Hash()
	if err != nil {
		return err
	}
	if hash != p.ExportHash {
		return errors.New("export data hash mismatch")
	}
	if err := p.validateInlineRecords(); err != nil {
		return err
	}
	seenUses := make(map[InlineReference]bool, len(p.InlineDependencies))
	for _, use := range p.InlineDependencies {
		key := InlineReference{use.ModulePath, use.Function}
		if use.ModulePath == "" || use.Function == "" || seenUses[key] || use.Hash != "" && !validHash(use.Hash) {
			return errors.New("invalid inline dependency")
		}
		seenUses[key] = true
	}
	seen := make(map[types.DeclID]struct{}, len(p.GenericTemplates))
	for _, template := range p.GenericTemplates {
		if template.DeclID == "" || strings.TrimSpace(template.Name) == "" {
			return errors.New("invalid generic template declaration")
		}
		if _, exists := seen[template.DeclID]; exists {
			return fmt.Errorf("duplicate generic template %q", template.DeclID)
		}
		seen[template.DeclID] = struct{}{}
		if template.Decl.NodeID == 0 || template.Decl.Kind == ast.DeclInvalid {
			return fmt.Errorf("generic template %q has no declaration", template.DeclID)
		}
		for _, reference := range template.References {
			if reference.Node == 0 || strings.TrimSpace(reference.Name) == "" {
				return fmt.Errorf("generic template %q has an invalid package reference", template.DeclID)
			}
		}
		for _, binding := range template.Bindings {
			if binding.Node == 0 || binding.Type.Kind != types.TypeParameter {
				return fmt.Errorf("generic template %q has an invalid type parameter binding", template.DeclID)
			}
			if _, found := p.TypeTable.Node(binding.Type); !found {
				return fmt.Errorf("generic template %q refers to a missing type parameter", template.DeclID)
			}
		}
		switch template.Kind {
		case "type":
			if template.Decl.Kind != ast.DeclType || template.Decl.Type == nil || len(template.Decl.Type.TypeParams) == 0 {
				return fmt.Errorf("generic template %q has an invalid type declaration", template.DeclID)
			}
		case "function":
			if template.Decl.Kind != ast.DeclFunc || template.Decl.Func == nil || len(template.Decl.Func.TypeParams) == 0 || template.Decl.Func.Receiver != nil {
				return fmt.Errorf("generic template %q has an invalid function declaration", template.DeclID)
			}
		case "method":
			if template.Decl.Kind != ast.DeclFunc || template.Decl.Func == nil || template.Decl.Func.Receiver == nil {
				return fmt.Errorf("generic template %q has an invalid method declaration", template.DeclID)
			}
		default:
			return fmt.Errorf("generic template %q has invalid kind %q", template.DeclID, template.Kind)
		}
	}
	return nil
}

// SetInlineBodies owns the serialized source bodies and their individual identities.
func (p *PackageData) SetInlineBodies(functions []hir.Function) error {
	var encoded []byte
	hashes := make([]InlineFingerprint, 0, len(functions))
	seen := make(map[string]bool, len(functions))
	for _, function := range functions {
		if function.ID == "" || seen[function.ID] {
			return errors.New("invalid inline function identity")
		}
		seen[function.ID] = true
		start := len(encoded)
		encoded = append(encoded, encodeInlineFunction(&function)...)
		hashes = append(hashes, InlineFingerprint{Function: function.ID, End: len(encoded), Hash: inlineRecordHash(function.ID, encoded[start:])})
	}
	p.InlineBodies, p.InlineHashes = encoded, hashes
	return nil
}

// InlineFunctions decodes owned records after verifying their individual identities.
func (p PackageData) InlineFunctions() ([]hir.Function, error) {
	if err := p.validateInlineRecords(); err != nil {
		return nil, err
	}
	functions := make([]hir.Function, 0, len(p.InlineHashes))
	start := 0
	for _, fingerprint := range p.InlineHashes {
		function, err := decodeInlineFunction(p.InlineBodies[start:fingerprint.End])
		if err != nil {
			return nil, fmt.Errorf("decode inline body: %w", err)
		}
		if function.ID != fingerprint.Function {
			return nil, errors.New("inline body fingerprint mismatch")
		}
		functions = append(functions, function)
		start = fingerprint.End
	}
	return functions, nil
}

// InlineFunction decodes only the requested body. Structured package admission
// validates the inventory once; the selected record keeps its own identity.
func (p PackageData) InlineFunction(id string) (hir.Function, bool, error) {
	start := 0
	for _, fingerprint := range p.InlineHashes {
		if fingerprint.End <= start || fingerprint.End > len(p.InlineBodies) {
			return hir.Function{}, false, errors.New("invalid inline body index")
		}
		if fingerprint.Function == id {
			data := p.InlineBodies[start:fingerprint.End]
			if inlineRecordHash(id, data) != fingerprint.Hash {
				return hir.Function{}, false, errors.New("inline body fingerprint mismatch")
			}
			fn, err := decodeInlineFunction(data)
			if err != nil {
				return hir.Function{}, false, err
			}
			if fn.ID != id {
				return hir.Function{}, false, errors.New("inline body fingerprint mismatch")
			}
			return fn, true, nil
		}
		start = fingerprint.End
	}
	return hir.Function{}, false, nil
}

func (p PackageData) validateInlineRecords() error {
	start := 0
	seen := make(map[string]bool, len(p.InlineHashes))
	for _, fingerprint := range p.InlineHashes {
		if fingerprint.End <= start || fingerprint.End > len(p.InlineBodies) || fingerprint.Function == "" || seen[fingerprint.Function] {
			return errors.New("invalid inline body index")
		}
		if inlineRecordHash(fingerprint.Function, p.InlineBodies[start:fingerprint.End]) != fingerprint.Hash {
			return errors.New("inline body fingerprint mismatch")
		}
		start = fingerprint.End
		seen[fingerprint.Function] = true
	}
	if start != len(p.InlineBodies) {
		return errors.New("inline body index mismatch")
	}
	return nil
}

func inlineRecordHash(function string, data []byte) string {
	hash := sha256.New()
	var length [8]byte
	binary.LittleEndian.PutUint64(length[:], uint64(len(function)))
	hash.Write(length[:])
	hash.Write([]byte(function))
	hash.Write(data)
	return hex.EncodeToString(hash.Sum(nil))
}

func (p PackageData) Hash() (string, error) {
	data := p
	data.ArtifactHash = ""
	data.ExportHash = ""
	data.SourceFiles = nil
	data.Requirements = nil
	data.InlineBodies = nil
	data.InlineHashes = nil
	data.InlineDependencies = nil
	data.FunctionEffects = nil
	exportedConstants := map[string]struct{}{}
	for _, exported := range data.Exports {
		if exported.Kind == "const" {
			exportedConstants[strings.TrimSpace(exported.ID)] = struct{}{}
		}
	}
	constants := make([]ir.Constant, 0, len(exportedConstants))
	for _, constant := range data.Constants {
		if _, ok := exportedConstants[strings.TrimSpace(constant.ID)]; ok {
			var compact bytes.Buffer
			if err := json.Compact(&compact, constant.Value); err != nil {
				return "", err
			}
			constant.Value = compact.Bytes()
			constants = append(constants, constant)
		}
	}
	data.Constants = constants
	w := identity.New("mini-go/export/binary/v1")
	EncodeIdentityPackageData(w, data)
	sum, err := w.Sum()
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(sum[:]), nil
}

func EncodeJSON(data PackageData) ([]byte, error) {
	if err := data.Validate(); err != nil {
		return nil, err
	}
	return encode(data)
}

func DecodeJSON(data []byte) (PackageData, error) {
	var out PackageData
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&out); err != nil {
		return PackageData{}, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return PackageData{}, errors.New("unexpected trailing JSON value")
		}
		return PackageData{}, err
	}
	if err := out.Validate(); err != nil {
		return PackageData{}, err
	}
	return out, nil
}

func encode(data PackageData) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(data); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte{'\n'}), nil
}

func validHash(hash string) bool {
	hash = strings.TrimSpace(hash)
	if len(hash) != 64 {
		return false
	}
	for i := range hash {
		if hash[i] < '0' || hash[i] > '9' && hash[i] < 'a' || hash[i] > 'f' {
			return false
		}
	}
	return true
}
