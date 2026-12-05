package cache

import (
	"errors"
	"fmt"
	"slices"

	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

// CompiledPackage shares code, source exports and symbols across compiler cache
// hits. Mutable build inputs are obtained explicitly through the Copy methods.
type CompiledPackage struct{ state *compiledPackageState }

type compiledPackageState struct {
	code                   ir.Package
	symbols                ir.PackageSymbols
	exports                PackageData
	entryFunctions         map[string]string
	symbolJSON, exportJSON []byte
	bytes                  int64
}

func NewCompiledPackage(code ir.Package, symbols ir.PackageSymbols, exports PackageData) (CompiledPackage, error) {
	ownedSymbols, ownedExports := ir.ClonePackageSymbols(symbols), clonePackageData(exports)
	if err := code.ValidateSymbols(&ownedSymbols); err != nil {
		return CompiledPackage{}, fmt.Errorf("validate package symbols: %w", err)
	}
	if err := ownedExports.Validate(); err != nil {
		return CompiledPackage{}, fmt.Errorf("validate export data: %w", err)
	}
	return ownCompiledPackage(code, ownedSymbols, ownedExports)
}

func ownCompiledPackage(code ir.Package, symbols ir.PackageSymbols, exports PackageData) (CompiledPackage, error) {
	module := code.Module()
	if exports.ModulePath != module.Path || exports.Package != module.Package || exports.ArtifactHash != code.Hash() {
		return CompiledPackage{}, errors.New("export data does not match package code")
	}
	symbolJSON, err := canonicalJSON(symbols)
	if err != nil {
		return CompiledPackage{}, err
	}
	exportJSON, err := encode(exports)
	if err != nil {
		return CompiledPackage{}, err
	}
	methodTargets := make(map[string]bool)
	for _, node := range exports.TypeTable.Nodes {
		if node.Identity.ModulePath != module.Path {
			continue
		}
		for _, method := range node.Methods {
			if method.FunctionID != "" && (method.ModulePath == "" || method.ModulePath == module.Path) {
				methodTargets[method.FunctionID] = true
			}
		}
	}
	entryFunctions := make(map[string]string, len(symbols.Functions))
	for _, function := range symbols.Functions {
		if methodTargets[function.ID] {
			continue
		}
		if _, found := entryFunctions[function.Name]; !found {
			entryFunctions[function.Name] = function.ID
		}
	}
	size := cacheEntryBytes("", code.RetainedBytes(), estimatePackageSymbolsBytes(symbols), estimatePackageDataBytes(exports), int64(len(symbolJSON)+len(exportJSON)), int64(len(entryFunctions))*64)
	return CompiledPackage{state: &compiledPackageState{code: code, symbols: symbols, exports: exports, entryFunctions: entryFunctions, symbolJSON: symbolJSON, exportJSON: exportJSON, bytes: size}}, nil
}

func (p CompiledPackage) Code() ir.Package {
	if p.state == nil {
		return ir.Package{}
	}
	return p.state.code
}
func (p CompiledPackage) Hash() string { return p.Code().Hash() }
func (p CompiledPackage) ExportHash() string {
	if p.state == nil {
		return ""
	}
	return p.state.exports.ExportHash
}

func (p CompiledPackage) CopyInlineHashes() []InlineFingerprint {
	if p.state == nil {
		return nil
	}
	return slices.Clone(p.state.exports.InlineHashes)
}

// CopyOptimizationHashes includes the individual effect summaries consulted
// by callers as well as their bounded inline-body inventory.
func (p CompiledPackage) CopyOptimizationHashes() []InlineFingerprint {
	result := p.CopyInlineHashes()
	if p.state != nil {
		for _, effect := range p.state.exports.FunctionEffects {
			result = append(result, effect.Fingerprint())
		}
	}
	return result
}

func (p CompiledPackage) CopyExports() PackageData {
	if p.state == nil {
		return PackageData{}
	}
	return clonePackageData(p.state.exports)
}

func (p CompiledPackage) CopySymbols() ir.PackageSymbols {
	if p.state == nil {
		return ir.PackageSymbols{}
	}
	return ir.ClonePackageSymbols(p.state.symbols)
}

// FunctionID resolves a package-level function name for an execution entry.
func (p CompiledPackage) FunctionID(name string) (string, bool) {
	if p.state == nil {
		return "", false
	}
	id, found := p.state.entryFunctions[name]
	return id, found
}

func (p CompiledPackage) RetainedBytes() int64 {
	if p.state == nil {
		return 0
	}
	return p.state.bytes
}

func validateCompileEntry(action CompileAction, pkg CompiledPackage) error {
	if _, err := action.ID(); err != nil {
		return err
	}
	if pkg.Hash() == "" {
		return errors.New("missing compiled package")
	}
	module := pkg.Code().Module()
	if module.Path != action.data.input.ModulePath || module.Package != action.data.input.Package {
		return errors.New("package does not match cache action")
	}
	if !inlineDependenciesMatch(action, pkg.state.exports.InlineDependencies) {
		return errors.New("inline dependencies do not match cache action")
	}
	return nil
}

func inlineDependenciesMatch(action CompileAction, uses []InlineDependency) bool {
	for _, use := range uses {
		if action.data.input.InlineInputs[InlineReference{use.ModulePath, use.Function}] != use.Hash {
			return false
		}
	}
	return true
}
