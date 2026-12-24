// Package runtime loads bytecode programs and executes them in the Mini-Go VM.
package runtime

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/d7z-team/mini-go/compiler/target"
	irtypes "github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

type Program struct {
	code    *programCode
	symbols *symbolIndex
}

// ProgramIdentity identifies immutable code and optional symbols, not a deployment.
type ProgramIdentity struct {
	Hash        string
	SymbolsHash string
	CompilerID  string
}

func (p *Program) Identity() ProgramIdentity {
	identity := ProgramIdentity{Hash: p.Hash(), SymbolsHash: p.SymbolsHash()}
	if p != nil && p.code != nil {
		identity.CompilerID = p.code.image.CompilerID
	}
	return identity
}

type programCode struct {
	readsClock            bool
	queries               []ir.Extensions
	instructions          []InstructionSpec
	disabledExtensions    ir.Extensions
	implementedExtensions ir.Extensions
	image                 ir.ExecutionImage
	root                  *executable
	modules               map[string]*executable
	genericTypes          map[irtypes.TypeKey]*executable
	moduleOrder           []string
	entries               map[string]string
	packageHashes         map[string]string
}

func (p *Program) Hash() string {
	if p == nil || p.code == nil {
		return ""
	}
	return p.code.image.Hash
}

// WithSymbols returns a program view with source-level symbols for this exact
// execution image. The executable code is shared and remains immutable.
func (p *Program) WithSymbols(symbols ir.ProgramSymbols) (*Program, error) {
	if p == nil || p.code == nil {
		return nil, errors.New("nil program")
	}
	index, err := newSymbolIndex(p.code, &symbols)
	if err != nil {
		return nil, fmt.Errorf("attach program symbols: %w", err)
	}
	return &Program{code: p.code, symbols: index}, nil
}

// WithoutSymbols returns a program view that shares the same immutable code
// without source-level symbols.
func (p *Program) WithoutSymbols() *Program {
	if p == nil {
		return nil
	}
	return &Program{code: p.code}
}

func (p *Program) SymbolsHash() string {
	if p == nil || p.symbols == nil {
		return ""
	}
	return p.symbols.hash
}

func (p *Program) Target() target.Target {
	if p == nil || p.code == nil {
		return target.Target{}
	}
	return target.Target{Tags: append([]string(nil), p.code.image.Target.Tags...)}
}

// PackagePaths returns the linked package paths in sorted order.
func (p *Program) PackagePaths() []string {
	if p == nil || p.code == nil {
		return nil
	}
	return append([]string(nil), p.code.moduleOrder...)
}

// RequiredHostCapabilities returns the explicitly required host services of the
// linked package closure. Optional standard-library services are assembly hints.
func (p *Program) RequiredHostCapabilities() []string {
	if p == nil || p.code == nil {
		return nil
	}
	return append([]string(nil), p.code.image.Capabilities...)
}

type ProgramExport struct {
	Name string
	Kind string
	Type string
}

func (p *Program) Exports() []ProgramExport {
	if p == nil || p.code == nil || p.code.root == nil {
		return nil
	}
	out := make([]ProgramExport, len(p.code.root.Artifact.Exports))
	for i, export := range p.code.root.Artifact.Exports {
		out[i] = ProgramExport{Name: export.Name, Kind: export.Kind, Type: irtypes.FormatWithTable(&p.code.root.Artifact.TypeTable, export.Type)}
	}
	return out
}

func LoadExecutionImage(image ir.ExecutionImage) (*Program, error) {
	return LoadExecutionImageWithOptions(image, LoadOptions{})
}

func LoadExecutionImageWithOptions(image ir.ExecutionImage, options LoadOptions) (*Program, error) {
	release, err := options.Budget.BeginBuild(context.Background())
	if err != nil {
		return nil, err
	}
	defer release()
	options = normalizeLoadOptions(options)
	if err := options.validate(); err != nil {
		return nil, err
	}
	if image.Format != ir.ExecutionFormat || image.Version != ir.ExecutionVersion {
		return nil, fmt.Errorf("unsupported execution image %q version %d", image.Format, image.Version)
	}
	if image.ContractID != ir.ExecutionContract || image.CompilerID != ir.CompilerIdentity {
		return nil, errors.New("execution image identity mismatch")
	}
	if image.CodeMode > ir.CodeReloadable {
		return nil, fmt.Errorf("unsupported code mode %d", image.CodeMode)
	}
	if err := target.Validate(image.Target); err != nil {
		return nil, fmt.Errorf("invalid execution target: %w", err)
	}
	for index, capability := range image.Capabilities {
		if strings.TrimSpace(capability) == "" || index > 0 && image.Capabilities[index-1] >= capability {
			return nil, errors.New("execution image capabilities are not sorted unique non-empty names")
		}
	}
	rootPath := strings.TrimSpace(image.Root)
	if rootPath == "" {
		return nil, errors.New("execution image requires root module")
	}
	if _, ok := image.Packages[rootPath]; !ok {
		return nil, fmt.Errorf("execution image is missing root package %q", rootPath)
	}
	if len(image.Packages)-1 > options.MaxDependencies {
		return nil, fmt.Errorf("program dependency limit exceeded: max %d", options.MaxDependencies)
	}
	totalArtifactBytes := 0
	for _, archive := range image.Packages {
		if len(archive.Artifact) > options.MaxArtifactBytes-totalArtifactBytes {
			return nil, fmt.Errorf("program artifact byte limit exceeded: max %d", options.MaxArtifactBytes)
		}
		totalArtifactBytes += len(archive.Artifact)
	}
	imageHash, err := ir.HashExecutionImage(image)
	if err != nil {
		return nil, err
	}
	if imageHash != image.Hash {
		return nil, errors.New("execution image hash mismatch")
	}
	loader := newLoader()
	loader.Limits = options.packageLimits()
	remaining := options.MaxTotalInstructions
	packages := make(map[string]ir.Package, len(image.Packages))
	paths := make([]string, 0, len(image.Packages))
	for path := range image.Packages {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	for _, path := range paths {
		archive := image.Packages[path]
		pkg, err := openPackageWithinGraphBudget(archive, loader.Limits, &remaining)
		if err != nil {
			return nil, fmt.Errorf("load package %s: %w", path, err)
		}
		if pkg.Hash() != archive.ArtifactHash || pkg.Module().Path != path {
			return nil, fmt.Errorf("package %s failed identity validation", path)
		}
		packages[path] = pkg
	}
	if err := ir.ValidatePackageAssembly(packages, image.Entries); err != nil {
		return nil, err
	}
	modules := make(map[string]*executable, len(packages))
	for _, path := range paths {
		module, err := loader.loadPackage(packages[path])
		if err != nil {
			return nil, fmt.Errorf("prepare package %s: %w", path, err)
		}
		modules[path] = module
	}
	root := modules[rootPath]
	if len(image.Entries) == 0 {
		return nil, errors.New("execution image requires at least one entry")
	}
	entries := make(map[string]string, len(image.Entries))
	for _, entry := range image.Entries {
		if entry.ModulePath != rootPath || strings.TrimSpace(entry.Name) == "" || strings.TrimSpace(entry.FunctionID) == "" {
			return nil, errors.New("execution image contains invalid entry")
		}
		if _, exists := entries[entry.Name]; exists {
			return nil, fmt.Errorf("execution image contains duplicate entry %q", entry.Name)
		}
		if _, ok := root.Functions[entry.FunctionID]; !ok {
			return nil, fmt.Errorf("execution image entry %q references unknown function id %q", entry.Name, entry.FunctionID)
		}
		entries[entry.Name] = entry.FunctionID
	}

	moduleOrder, err := prepareModuleReferences(modules)
	if err != nil {
		return nil, err
	}
	genericTypes, err := linkGenericTypes(modules, moduleOrder)
	if err != nil {
		return nil, err
	}
	if image.CodeMode == ir.CodeFixed {
		prepareStableGlobals(modules, image.Entries)
	}
	// Validation guarantees a matching definition in the owning package.
	var contracts []InstructionSpec
	for path, module := range modules {
		for _, c := range module.Artifact.Instructions {
			if strings.HasPrefix(c.Key, path+"#") {
				contracts = append(contracts, InstructionSpec{Key: c.Key, Fingerprint: c.Fingerprint})
			}
		}
	}
	slices.SortFunc(contracts, func(a, b InstructionSpec) int { return strings.Compare(a.Key, b.Key) })
	indexes := make(map[string]int, len(contracts))
	for i, spec := range contracts {
		indexes[spec.Key] = i
	}
	var queries []ir.Extensions
	var implementedNames []string
	for _, operation := range ir.IntrinsicDescriptors() {
		if operation.Compute != 0 && intrinsicImplementations[operation.ID] != nil {
			implementedNames = append(implementedNames, operation.Compute.String())
		}
	}
	implemented, err := ir.ParseExtensions(implementedNames)
	if err != nil {
		return nil, err
	}
	readsClock := false
	ids := make(map[ir.Extensions]uint32)
	for _, path := range moduleOrder {
		for _, fn := range modules[path].Functions {
			for i := range fn.Instructions {
				inst := &fn.Instructions[i]
				if inst.op == preparedCallIntrinsic && inst.primitive.ID == "host.clock_wall_v1" {
					readsClock = true
				}
				if inst.op == preparedExtension {
					inst.extension.id = indexes[inst.extension.key]
				}
				if inst.op != preparedHasOps {
					continue
				}
				set, err := ir.OperationExtensions(inst.opset.Ops)
				if err != nil {
					return nil, err
				}
				id, ok := ids[set]
				if !ok {
					id = uint32(len(queries))
					ids[set] = id
					queries = append(queries, set)
				}
				inst.queryID = id
			}
		}
	}
	ownedImage := image
	ownedImage.Target.Tags = append([]string(nil), image.Target.Tags...)
	ownedImage.Entries = append([]ir.Entry(nil), image.Entries...)
	ownedImage.Capabilities = append([]string(nil), image.Capabilities...)
	ownedImage.Packages = make(map[string]ir.PackageArchive, len(image.Packages))
	packageHashes := make(map[string]string, len(image.Packages))
	for path, archive := range image.Packages {
		packageHashes[path] = archive.ArtifactHash
		ownedImage.Packages[path] = ir.PackageArchive{ArtifactHash: archive.ArtifactHash}
	}
	return &Program{code: &programCode{
		image: ownedImage, queries: queries, instructions: contracts, disabledExtensions: options.DisabledExtensions, root: root, modules: modules, moduleOrder: moduleOrder, genericTypes: genericTypes,
		entries: entries, packageHashes: packageHashes, implementedExtensions: implemented, readsClock: readsClock,
	}}, nil
}

func openPackageWithinGraphBudget(archive ir.PackageArchive, limits ir.ValidationLimits, remaining *int) (ir.Package, error) {
	pkg, err := archive.Open(limits)
	if err != nil {
		return ir.Package{}, err
	}
	if pkg.InstructionCount() > *remaining {
		return ir.Package{}, errors.New("program total instruction budget exceeded")
	}
	*remaining -= pkg.InstructionCount()
	return pkg, nil
}

func prepareModuleReferences(modules map[string]*executable) ([]string, error) {
	moduleOrder := make([]string, 0, len(modules))
	for modulePath := range modules {
		moduleOrder = append(moduleOrder, modulePath)
	}
	sort.Strings(moduleOrder)
	moduleIndexes := make(map[string]int, len(moduleOrder))
	for index, modulePath := range moduleOrder {
		moduleIndexes[modulePath] = index
	}
	for _, modulePath := range moduleOrder {
		executable := modules[modulePath]
		for functionID, function := range executable.Functions {
			for pc := range function.Instructions {
				instruction := &function.Instructions[pc]
				if instruction.op == preparedAddressOf && instruction.address.Kind == "export" {
					address := instruction.address
					target := modules[address.ModulePath]
					if target == nil {
						return nil, fmt.Errorf("link %s.%s instruction %d: unknown module %q", modulePath, functionID, pc, address.ModulePath)
					}
					export, ok := target.Exports[address.Export]
					if !ok || export.Kind != "global" {
						return nil, fmt.Errorf("link %s.%s instruction %d: address target %s.%s is not an exported variable", modulePath, functionID, pc, address.ModulePath, address.Export)
					}
					continue
				}
				if instruction.op != preparedCallDirect && instruction.op != preparedTailCallDirect {
					continue
				}
				call := instruction.call
				targetPath := strings.TrimSpace(call.ModulePath)
				if targetPath == "" {
					targetPath = modulePath
				}
				targetModule, ok := modules[targetPath]
				if !ok {
					return nil, fmt.Errorf("link %s.%s instruction %d: unknown module %q", modulePath, functionID, pc, targetPath)
				}
				target, ok := targetModule.Functions[call.Function]
				if !ok {
					return nil, fmt.Errorf("link %s.%s instruction %d: unknown function %q in module %q", modulePath, functionID, pc, call.Function, targetPath)
				}
				if call.ArgCount != len(target.Decl.Signature.Params) || call.ResultCount != len(target.Decl.Signature.Results) {
					return nil, fmt.Errorf("link %s.%s instruction %d: call shape (%d, %d) does not match %s.%s (%d, %d)",
						modulePath, functionID, pc, call.ArgCount, call.ResultCount, targetPath, call.Function,
						len(target.Decl.Signature.Params), len(target.Decl.Signature.Results))
				}
				instruction.callModuleIndex = moduleIndexes[targetPath]
				instruction.callFunctionIndex = targetModule.FunctionIndexes[call.Function]
				instruction.arguments = make([]preparedArgument, len(instruction.operands.Inputs))
				for i, input := range instruction.operands.Inputs {
					var source vmType
					switch input.Kind {
					case ir.OperandConstant:
						source = runtimeTypeWithTable(executable.Artifact.Constants[input.Index].Type, &executable.Artifact.TypeTable)
					case ir.OperandLocal:
						source = function.LocalTypes[input.Index]
					default:
						source = function.TemporaryTypes[input.Index]
					}
					primitive := source.Underlying().ref().Primitive
					targetLayout := target.LocalLayouts[i]
					transfer := &instruction.arguments[i]
					if primitive == targetLayout.Primitive && target.Storage.scalarSlots[i] {
						transfer.primitive = primitive
					}
					transfer.copy = source.Equal(target.LocalTypes[i]) && input.Kind != ir.OperandConstant && target.Storage.localLayouts[i].Stride != 0
				}
			}
			executable.Functions[functionID] = function
		}
	}
	return moduleOrder, nil
}

func linkGenericTypes(modules map[string]*executable, order []string) (map[irtypes.TypeKey]*executable, error) {
	definitions := make(map[irtypes.TypeKey]*executable)
	for _, path := range order {
		module := modules[path]
		for _, node := range module.Artifact.TypeTable.MaterializedInstances(path) {
			if definitions[node.Identity] == nil || node.Identity.ModulePath == path {
				definitions[node.Identity] = module
			}
		}
	}
	for _, path := range order {
		module := modules[path]
		for _, node := range module.Artifact.TypeTable.Nodes {
			if node.InstanceModule == "" {
				continue
			}
			definition := definitions[node.Identity]
			if definition == nil || node.Kind != irtypes.Named || node.Alias {
				return nil, fmt.Errorf("link %s: missing generic type definition for %v", path, node.Identity)
			}
			if module != definition && !sameGenericType(module, definition, node.Identity) {
				return nil, fmt.Errorf("link %s: inconsistent generic type definition for %v", path, node.Identity)
			}
		}
	}
	return definitions, nil
}

func sameGenericType(left, right *executable, key irtypes.TypeKey) bool {
	a, aOK := left.Artifact.TypeTable.Named(key)
	b, bOK := right.Artifact.TypeTable.Named(key)
	if !aOK || !bOK || a.Alias || b.Alias || a.Name != b.Name || len(a.Methods) != len(b.Methods) {
		return false
	}
	leftTypes := irtypes.NewRelations(&left.Artifact.TypeTable)
	rightTypes := irtypes.NewRelations(&right.Artifact.TypeTable)
	equal := func(a, b irtypes.TypeRef) bool {
		return leftTypes.IdentityDigest(a) == rightTypes.IdentityDigest(b)
	}
	return equal(a.Underlying, b.Underlying) && slices.EqualFunc(a.Methods, b.Methods, func(a, b irtypes.Method) bool {
		return a.Name == b.Name &&
			(isExportedName(a.Name) || firstNonEmpty(a.DefinitionModule, a.ModulePath, left.Artifact.Module.Path) == firstNonEmpty(b.DefinitionModule, b.ModulePath, right.Artifact.Module.Path)) &&
			equal(a.Receiver, b.Receiver) && a.Signature.Variadic == b.Signature.Variadic &&
			slices.EqualFunc(a.Signature.Params, b.Signature.Params, func(a, b irtypes.TypeParam) bool {
				return equal(a.Type, b.Type)
			}) && slices.EqualFunc(a.Signature.Results, b.Signature.Results, equal)
	})
}

func (p *Program) Run() (RunResult, error) {
	return p.RunWithOptions(InstanceOptions{})
}

// RunWithOptions executes the image entry with host-provided runtime options.
func (p *Program) RunWithOptions(options InstanceOptions) (result RunResult, err error) {
	instance, err := p.Instantiate(context.Background(), options)
	if err != nil {
		return RunResult{}, err
	}
	defer func() { err = errors.Join(err, instance.Close()) }()
	return instance.CallMain(context.Background())
}

func (p *Program) RunEntry(name string, args ...HostValue) (result RunResult, err error) {
	instance, err := p.Instantiate(context.Background(), InstanceOptions{})
	if err != nil {
		return RunResult{}, err
	}
	defer func() { err = errors.Join(err, instance.Close()) }()
	return instance.Call(context.Background(), name, args...)
}
