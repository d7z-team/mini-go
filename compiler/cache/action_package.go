package cache

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

const (
	packageManifestFormat  = "mini-go-package-manifest"
	packageManifestVersion = 4
	packageStateFormat     = "mini-go-package-state"
	packageStateVersion    = 9
)

type packageState struct {
	Format     string          `json:"format"`
	Version    int             `json:"version"`
	Artifact   json.RawMessage `json:"artifact"`
	Symbols    json.RawMessage `json:"symbols"`
	ExportData json.RawMessage `json:"export_data"`
}

type packageManifestState struct {
	InlineHashes        []InlineFingerprint `json:"inline_hashes,omitempty"`
	InlineDependencies  []InlineDependency  `json:"inline_dependencies,omitempty"`
	Format              string              `json:"format"`
	Version             int                 `json:"version"`
	ArtifactHash        string              `json:"artifact_hash"`
	ExportHash          string              `json:"export_hash"`
	RuntimeDependencies []string            `json:"runtime_dependencies,omitempty"`
}

func (s Store) LookupCompileManifest(input CompileAction) (ManifestLookup, error) {
	actionID, err := packageManifestActionID(input)
	if err != nil {
		return ManifestLookup{}, err
	}
	data, found, reason, err := s.load(actionID)
	if err != nil {
		return ManifestLookup{}, err
	}
	if !found {
		return ManifestLookup{Reason: reason}, nil
	}
	var state packageManifestState
	if err := decodeStrict(data, &state); err != nil || state.Format != packageManifestFormat || state.Version != packageManifestVersion || !validHash(state.ArtifactHash) || !validHash(state.ExportHash) || !validRuntimeDependencies(state.RuntimeDependencies) {
		return ManifestLookup{Reason: "package manifest invalid"}, nil
	}
	if !inlineDependenciesMatch(input, state.InlineDependencies) {
		return ManifestLookup{Reason: "inline dependency changed"}, nil
	}
	return ManifestLookup{Manifest: Manifest{
		ArtifactHash: state.ArtifactHash, ExportHash: state.ExportHash,
		RuntimeDependencies: append([]string(nil), state.RuntimeDependencies...),
		InlineHashes:        state.InlineHashes, InlineDependencies: state.InlineDependencies,
	}, Hit: true, Reason: reason}, nil
}

func (s Store) LookupCompile(input CompileAction) (Lookup, error) {
	actionID, err := input.ID()
	if err != nil {
		return Lookup{}, err
	}
	stateJSON, found, reason, err := s.load(actionID)
	if err != nil {
		return Lookup{}, err
	}
	if !found {
		return Lookup{Reason: reason}, nil
	}
	var state packageState
	if err := decodeStrict(stateJSON, &state); err != nil || state.Format != packageStateFormat || state.Version != packageStateVersion {
		return Lookup{Reason: "package state invalid"}, nil
	}
	pkg, err := ir.DecodePackage(state.Artifact, ir.DefaultValidationLimits())
	if err != nil {
		return Lookup{Reason: "artifact json invalid"}, nil
	}
	artifactHash := pkg.Hash()
	if pkg.Module().Path != input.data.input.ModulePath || pkg.Module().Package != input.data.input.Package {
		return Lookup{Reason: "artifact identity mismatch"}, nil
	}
	var symbols ir.PackageSymbols
	if err := decodeStrict(state.Symbols, &symbols); err != nil || pkg.ValidateSymbols(&symbols) != nil {
		return Lookup{Reason: "package symbols invalid"}, nil
	}
	packageData, err := DecodeJSON(state.ExportData)
	if err != nil || packageData.ModulePath != input.data.input.ModulePath || packageData.Package != input.data.input.Package || packageData.ArtifactHash != artifactHash {
		return Lookup{Reason: "export data invalid"}, nil
	}
	compiled, err := ownCompiledPackage(pkg, symbols, packageData)
	if err != nil {
		return Lookup{Reason: "compiled package invalid"}, nil
	}
	if !inlineDependenciesMatch(input, packageData.InlineDependencies) {
		return Lookup{Reason: "inline dependency changed"}, nil
	}
	return Lookup{
		Package: compiled, Hit: true, Reason: reason,
	}, nil
}

func (s Store) StoreCompile(input CompileAction, pkg CompiledPackage) (Manifest, error) {
	if err := validateCompileEntry(input, pkg); err != nil {
		return Manifest{}, err
	}
	actionID, err := input.ID()
	if err != nil {
		return Manifest{}, err
	}
	symbolJSON, err := canonicalJSON(pkg.state.symbols)
	if err != nil {
		return Manifest{}, err
	}
	exportJSON, err := encode(pkg.state.exports)
	if err != nil {
		return Manifest{}, err
	}
	artifactJSON := pkg.Code().Encoded()
	// Raw code identity covers the exact payload. Preserve its bytes inside
	// the envelope instead of passing them through JSON whitespace compaction.
	stateJSON := make([]byte, 0, len(artifactJSON)+len(symbolJSON)+len(exportJSON)+128)
	stateJSON = append(stateJSON, `{"format":"`+packageStateFormat+`","version":`...)
	stateJSON = strconv.AppendInt(stateJSON, int64(packageStateVersion), 10)
	stateJSON = append(stateJSON, `,"artifact":`...)
	stateJSON = append(stateJSON, artifactJSON...)
	stateJSON = append(stateJSON, `,"symbols":`...)
	stateJSON = append(stateJSON, symbolJSON...)
	stateJSON = append(stateJSON, `,"export_data":`...)
	stateJSON = append(stateJSON, exportJSON...)
	stateJSON = append(stateJSON, '}')
	if err := s.store(actionID, stateJSON); err != nil {
		return Manifest{}, err
	}
	manifest := NewManifest(pkg.Code(), pkg.ExportHash())
	manifest.InlineHashes = pkg.CopyOptimizationHashes()
	manifest.InlineDependencies = append([]InlineDependency(nil), pkg.state.exports.InlineDependencies...)
	if err := s.storeCompileManifest(input, manifest); err != nil {
		return Manifest{}, err
	}
	return manifest, nil
}

func (s Store) storeCompileManifest(input CompileAction, manifest Manifest) error {
	actionID, err := packageManifestActionID(input)
	if err != nil {
		return err
	}
	data, err := canonicalJSON(packageManifestState{
		Format: packageManifestFormat, Version: packageManifestVersion,
		ArtifactHash: manifest.ArtifactHash, ExportHash: manifest.ExportHash,
		RuntimeDependencies: append([]string(nil), manifest.RuntimeDependencies...),
		InlineHashes:        manifest.InlineHashes, InlineDependencies: manifest.InlineDependencies,
	})
	if err != nil {
		return err
	}
	return s.store(actionID, data)
}

// NewManifest projects the package action fields needed to locate a prepared image.
func NewManifest(pkg ir.Package, exportHash string) Manifest {
	requirements := pkg.Requirements()
	dependencies := make([]string, 0, len(requirements))
	for _, requirement := range requirements {
		modulePath := strings.TrimSpace(requirement.ModulePath)
		if requirement.Kind == ir.RequirementSource && modulePath != "" {
			dependencies = append(dependencies, modulePath)
		}
	}
	slices.Sort(dependencies)
	return Manifest{
		ArtifactHash: pkg.Hash(), ExportHash: exportHash,
		RuntimeDependencies: slices.Compact(dependencies),
	}
}

func validRuntimeDependencies(dependencies []string) bool {
	for i, dependency := range dependencies {
		if strings.TrimSpace(dependency) == "" || dependency != strings.TrimSpace(dependency) || i != 0 && dependencies[i-1] >= dependency {
			return false
		}
	}
	return true
}

func packageManifestActionID(input CompileAction) (ActionID, error) {
	packageID, err := input.ID()
	if err != nil {
		return ActionID{}, err
	}
	return hashAction(packageManifestDomain, packageID[:]), nil
}
