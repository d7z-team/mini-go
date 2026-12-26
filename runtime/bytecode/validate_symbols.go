package bytecode

import (
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Symbol-relevant shape is shared by package and image sidecar checks.
type packageSymbolLayout struct {
	globals   map[string]bool
	functions map[string]functionSymbolLayout
}

// SymbolLayout binds debug symbols to a validated package without retaining
// its execution payload. Copies share private, immutable shape information.
type SymbolLayout struct {
	module, hash string
	shape        packageSymbolLayout
}

// Retain selects the source symbols for the linked package, preserving
// their source order. The caller supplies an owned copy of the symbols.
func (layout SymbolLayout) Retain(symbols PackageSymbols) PackageSymbols {
	symbols.Globals = slices.DeleteFunc(symbols.Globals, func(g GlobalSymbol) bool { return !layout.shape.globals[g.ID] })
	symbols.Functions = slices.DeleteFunc(symbols.Functions, func(f FunctionSymbols) bool {
		_, found := layout.shape.functions[f.ID]
		return !found
	})
	symbols.CodeHash = layout.hash
	return symbols
}

func (layout SymbolLayout) Validate(symbols *PackageSymbols) error {
	if layout.hash == "" {
		return errors.New("missing validated package")
	}
	if symbols == nil {
		return errors.New("package symbols are required")
	}
	return validatePackageSymbolLayout(layout.module, layout.hash, layout.shape, symbols)
}

type functionSymbolLayout struct {
	locals, upvalues []string
	pcCount          int
}

func packageSymbolLayoutFor(artifact *Artifact, validated bool) (packageSymbolLayout, error) {
	layout := packageSymbolLayout{
		functions: make(map[string]functionSymbolLayout, len(artifact.Functions)),
	}
	if len(artifact.Globals) > 0 {
		layout.globals = make(map[string]bool, len(artifact.Globals))
		for _, global := range artifact.Globals {
			layout.globals[global.ID] = true
		}
	}
	for _, function := range artifact.Functions {
		if function.Code == nil {
			return packageSymbolLayout{}, errors.New("missing microcode")
		}
		shape := functionSymbolLayout{
			locals:   make([]string, len(function.Locals)),
			upvalues: make([]string, len(function.Upvalues)),
		}
		for i, local := range function.Locals {
			shape.locals[i] = local.ID
		}
		for i, upvalue := range function.Upvalues {
			shape.upvalues[i] = upvalue.ID
		}
		for _, instruction := range function.Code.Instructions {
			if !validated {
				if !IsKnownOpcode(instruction.Op) {
					return packageSymbolLayout{}, newCodedValidationError(ValidationOpcodeUnknown, "instructions", errors.New("unknown opcode"))
				}
				if _, err := function.Code.Descriptors.Payload(instruction.Op, instruction.Descriptor); err != nil {
					return packageSymbolLayout{}, err
				}
			}
			shape.pcCount++
		}
		layout.functions[function.ID] = shape
	}
	return layout, nil
}

// ValidateProgramSymbols verifies a complete sidecar against one immutable
// execution image. Validation does not mutate either input.
func ValidateProgramSymbols(image *ExecutionImage, symbols *ProgramSymbols) error {
	if image == nil || symbols == nil {
		return errors.New("program and symbols are required")
	}
	if symbols.Format != SymbolsFormat || symbols.Version != SymbolsVersion || symbols.ContractID != SymbolsContract {
		return errors.New("unsupported program symbols")
	}
	if symbols.CompilerID != image.CompilerID || symbols.ProgramHash != image.Hash {
		return errors.New("program symbols identity mismatch")
	}
	imageHash, err := HashExecutionImage(*image)
	if err != nil || imageHash != image.Hash {
		return errors.New("execution image hash mismatch")
	}
	if len(symbols.Packages) != len(image.Packages) {
		return errors.New("program symbols package closure mismatch")
	}
	for modulePath, archive := range image.Packages {
		pkg, ok := symbols.Packages[modulePath]
		if !ok {
			return fmt.Errorf("program symbols missing package %q", modulePath)
		}
		code, err := archive.Open(DefaultValidationLimits())
		if err != nil {
			return fmt.Errorf("decode package %q: %w", modulePath, err)
		}
		if err := code.ValidateSymbols(&pkg); err != nil {
			return fmt.Errorf("validate package symbols %q: %w", modulePath, err)
		}
	}
	if err := ValidateSymbolSources(symbols); err != nil {
		return err
	}
	hash, err := HashProgramSymbols(*symbols)
	if err != nil {
		return err
	}
	if symbols.Hash != hash {
		return errors.New("program symbols hash mismatch")
	}
	return nil
}

// ValidateSymbolSources resolves cross-package inlining positions against their defining files.
func ValidateSymbolSources(symbols *ProgramSymbols) error {
	files := make(map[string]map[string]struct{}, len(symbols.Packages))
	for path, pkg := range symbols.Packages {
		index, err := validateSymbolFiles(pkg.Files)
		if err != nil {
			return err
		}
		files[path] = index
	}
	check := func(p Location) error {
		if p.Module != "" {
			if _, ok := files[p.Module][p.File]; !ok {
				return fmt.Errorf("unknown inline source %s/%s", p.Module, p.File)
			}
		}
		return nil
	}
	for _, pkg := range symbols.Packages {
		for _, fn := range pkg.Functions {
			for _, site := range fn.InlineSites {
				if _, ok := files[site.Module]; !ok {
					return fmt.Errorf("unknown inline module %s", site.Module)
				}
				if err := check(site.Call); err != nil {
					return err
				}
			}
			for _, loc := range fn.Locations {
				for _, point := range loc.Points {
					if err := check(point); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// ValidatePackageSymbols verifies source symbols against a final code artifact.
func ValidatePackageSymbols(artifact *Artifact, codeHash string, symbols *PackageSymbols) error {
	if artifact == nil || symbols == nil {
		return errors.New("artifact and package symbols are required")
	}
	layout, err := packageSymbolLayoutFor(artifact, false)
	if err != nil {
		return err
	}
	return validatePackageSymbolLayout(artifact.Module.Path, codeHash, layout, symbols)
}

func validatePackageSymbolLayout(module, codeHash string, layout packageSymbolLayout, symbols *PackageSymbols) error {
	if symbols.ModulePath != module || symbols.CodeHash != codeHash || !validSymbolHash(codeHash) {
		return errors.New("package symbols code identity mismatch")
	}
	if symbols.SourceHash != "" && !validSymbolHash(symbols.SourceHash) {
		return errors.New("package symbols source hash is invalid")
	}
	files, err := validateSymbolFiles(symbols.Files)
	if err != nil {
		return err
	}
	if len(symbols.Globals) != len(layout.globals) {
		return errors.New("global symbol count mismatch")
	}
	globals := maps.Clone(layout.globals)
	for index, global := range symbols.Globals {
		if !globals[global.ID] || strings.TrimSpace(global.Name) == "" {
			return fmt.Errorf("invalid global symbol %d", index)
		}
		delete(globals, global.ID)
	}
	if len(symbols.Functions) != len(layout.functions) {
		return errors.New("function symbol count mismatch")
	}
	functions := maps.Clone(layout.functions)
	for index := range symbols.Functions {
		function := &symbols.Functions[index]
		code, ok := functions[function.ID]
		if !ok || strings.TrimSpace(function.Name) == "" {
			return fmt.Errorf("invalid function symbol %d", index)
		}
		if err := validateFunctionSymbols(code, function, files); err != nil {
			return fmt.Errorf("function %q: %w", function.ID, err)
		}
		delete(functions, function.ID)
	}
	return nil
}

func validateSymbolFiles(input []SourceFile) (map[string]struct{}, error) {
	files := make(map[string]struct{}, len(input)*2)
	for index, file := range input {
		id, path := strings.TrimSpace(file.ID), strings.TrimSpace(file.Path)
		if id == "" || path == "" {
			return nil, fmt.Errorf("invalid source file %d", index)
		}
		if file.Hash != "" && !validSymbolHash(file.Hash) {
			return nil, fmt.Errorf("source file %d has invalid hash", index)
		}
		if _, duplicate := files[id]; duplicate {
			return nil, fmt.Errorf("duplicate source file identity %q", id)
		}
		if _, duplicate := files[path]; duplicate {
			return nil, fmt.Errorf("duplicate source file identity %q", path)
		}
		files[id], files[path] = struct{}{}, struct{}{}
	}
	return files, nil
}

func validateFunctionSymbols(code functionSymbolLayout, symbols *FunctionSymbols, files map[string]struct{}) error {
	if err := validateSymbolLocation(symbols.Declaration, files); err != nil {
		return fmt.Errorf("declaration: %w", err)
	}
	locals := make(map[string]struct{}, len(code.locals))
	for _, local := range code.locals {
		locals[local] = struct{}{}
	}
	if len(symbols.Locals) != len(locals) {
		return errors.New("local symbol count mismatch")
	}
	scopes := make(map[int]struct{}, len(symbols.Scopes))
	pcCount := code.pcCount
	for index, scope := range symbols.Scopes {
		if scope.ID <= 0 {
			return fmt.Errorf("scope %d has invalid id", index)
		}
		if _, duplicate := scopes[scope.ID]; duplicate {
			return fmt.Errorf("duplicate scope %d", scope.ID)
		}
		if scope.Parent != 0 {
			if _, ok := scopes[scope.Parent]; !ok {
				return fmt.Errorf("scope %d has unknown parent %d", scope.ID, scope.Parent)
			}
		}
		previousEnd := 0
		for _, pcRange := range scope.Ranges {
			if pcRange.Start < 0 || pcRange.Start >= pcRange.End || pcRange.End > pcCount || pcRange.Start < previousEnd {
				return fmt.Errorf("scope %d has invalid range [%d,%d)", scope.ID, pcRange.Start, pcRange.End)
			}
			previousEnd = pcRange.End
		}
		scopes[scope.ID] = struct{}{}
	}
	for index, local := range symbols.Locals {
		if _, ok := locals[local.ID]; !ok {
			return fmt.Errorf("local symbol %d references unknown id %q", index, local.ID)
		}
		if local.Scope != 0 {
			if _, ok := scopes[local.Scope]; !ok {
				return fmt.Errorf("local %q references unknown scope %d", local.ID, local.Scope)
			}
		}
		if err := validateSymbolLocation(local.Declaration, files); err != nil {
			return fmt.Errorf("local %q declaration: %w", local.ID, err)
		}
		delete(locals, local.ID)
	}
	upvalues := make(map[string]struct{}, len(code.upvalues))
	for _, upvalue := range code.upvalues {
		upvalues[upvalue] = struct{}{}
	}
	if len(symbols.Upvalues) != len(upvalues) {
		return errors.New("upvalue symbol count mismatch")
	}
	for index, upvalue := range symbols.Upvalues {
		if _, ok := upvalues[upvalue.ID]; !ok {
			return fmt.Errorf("upvalue symbol %d references unknown id %q", index, upvalue.ID)
		}
		delete(upvalues, upvalue.ID)
	}
	for i, site := range symbols.InlineSites {
		if site.LocalPrefix == "" || site.Parent < 0 || site.Parent > i || site.Function == "" || site.Module == "" {
			return fmt.Errorf("invalid inline site %d", i+1)
		}
		if err := validateSymbolLocation(&site.Call, files); err != nil {
			return err
		}
	}
	previousPC := -1
	for index, location := range symbols.Locations {
		if location.Inline < 0 || location.Inline > len(symbols.InlineSites) || location.PC < 0 || location.PC >= pcCount || location.PC <= previousPC || len(location.Points) == 0 {
			return fmt.Errorf("invalid instruction symbol %d", index)
		}
		seen := make(map[Location]struct{}, len(location.Points))
		for _, point := range location.Points {
			if _, duplicate := seen[point]; duplicate {
				return fmt.Errorf("instruction symbol %d contains duplicate source point", index)
			}
			if err := validateSymbolLocation(&point, files); err != nil {
				return fmt.Errorf("instruction symbol %d: %w", index, err)
			}
			seen[point] = struct{}{}
		}
		previousPC = location.PC
	}
	return nil
}

func validateSymbolLocation(location *Location, files map[string]struct{}) error {
	if location == nil {
		return nil
	}
	if _, ok := files[strings.TrimSpace(location.File)]; strings.TrimSpace(location.File) == "" || !ok && location.Module == "" {
		return fmt.Errorf("unknown source file %q", location.File)
	}
	if location.Line <= 0 || location.Column < 0 {
		return errors.New("invalid source position")
	}
	return nil
}

func validSymbolHash(value string) bool {
	data, err := hex.DecodeString(value)
	return err == nil && len(data) == 32
}
