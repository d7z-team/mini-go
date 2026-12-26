package bytecode

import "slices"

const (
	SymbolsFormat   = "mini-go-program-symbols"
	SymbolsVersion  = 1
	SymbolsContract = "minigo.symbols.v1"
)

// ProgramSymbols contains optional source-level information for one exact
// execution image. It does not participate in program execution or identity.
type ProgramSymbols struct {
	Format       string                    `json:"format"`
	Version      int                       `json:"version"`
	CompilerID   string                    `json:"compiler_id"`
	ContractID   string                    `json:"contract_id"`
	ProgramHash  string                    `json:"program_hash"`
	Optimization uint8                     `json:"optimization"`
	Packages     map[string]PackageSymbols `json:"packages"`
	Hash         string                    `json:"hash"`
}

// EncodeProgramSymbols encodes the source sidecar using its fixed schema.
func EncodeProgramSymbols(symbols *ProgramSymbols) ([]byte, error) {
	return encodeCanonicalValue(symbols)
}

// PackageSymbols contains display names and final source mappings for one
// executable package artifact.
type PackageSymbols struct {
	ModulePath string            `json:"module_path"`
	CodeHash   string            `json:"code_hash"`
	SourceHash string            `json:"source_hash,omitempty"`
	Files      []SourceFile      `json:"files,omitempty"`
	Globals    []GlobalSymbol    `json:"globals,omitempty"`
	Functions  []FunctionSymbols `json:"functions,omitempty"`
}

type SourceFile struct {
	ID   string `json:"id"`
	Path string `json:"path"`
	Hash string `json:"hash,omitempty"`
}

type GlobalSymbol struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type FunctionSymbols struct {
	InlineSites []InlineSite        `json:"inline_sites,omitempty"`
	ID          string              `json:"id"`
	Name        string              `json:"name"`
	Generated   bool                `json:"generated,omitempty"`
	Declaration *Location           `json:"declaration,omitempty"`
	Locals      []LocalSymbol       `json:"locals,omitempty"`
	Upvalues    []UpvalueSymbol     `json:"upvalues,omitempty"`
	Scopes      []DebugScope        `json:"scopes,omitempty"`
	Locations   []InstructionSymbol `json:"locations,omitempty"`
}

type LocalSymbol struct {
	Optimized   bool      `json:"optimized,omitempty"`
	ID          string    `json:"id"`
	Name        string    `json:"name,omitempty"`
	Scope       int       `json:"scope,omitempty"`
	Generated   bool      `json:"generated,omitempty"`
	Declaration *Location `json:"declaration,omitempty"`
}

type UpvalueSymbol struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

type DebugScope struct {
	ID     int       `json:"id"`
	Parent int       `json:"parent,omitempty"`
	Ranges []PCRange `json:"ranges,omitempty"`
}

type PCRange struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

// InlineSite identifies a call expanded into the enclosing physical function.
// Parent and InstructionSymbol.Inline are one-based indexes; zero is the physical frame.
type InlineSite struct {
	LocalPrefix string   `json:"local_prefix"`
	Parent      int      `json:"parent,omitempty"`
	Module      string   `json:"module"`
	Function    string   `json:"function"`
	Call        Location `json:"call"`
}

type InstructionSymbol struct {
	Inline int        `json:"inline,omitempty"`
	PC     int        `json:"pc"`
	Points []Location `json:"points"`
}

// ContinuesInline reports whether adjacent PCs share one inline source stop.
func (s InstructionSymbol) ContinuesInline(prev InstructionSymbol) bool {
	return s.Inline != 0 && s.Inline == prev.Inline && s.PC == prev.PC+1 && slices.Equal(s.Points, prev.Points)
}

type Location struct {
	Module string `json:"module,omitempty"`
	File   string `json:"file"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
}

// HashProgramSymbols hashes the sidecar with its own Hash field cleared.
func HashProgramSymbols(symbols ProgramSymbols) (string, error) {
	symbols.Hash = ""
	data, err := EncodeProgramSymbols(&symbols)
	if err != nil {
		return "", err
	}
	return sha256Hex(data), nil
}

// HashPackageSymbols hashes one package as encoded in the program sidecar.
func HashPackageSymbols(symbols PackageSymbols) (string, error) {
	var w canonicalBuffer
	w.encodePackageSymbols(&symbols)
	if w.err != nil {
		return "", w.err
	}
	return sha256Hex(w.data), nil
}
