package workspace

import (
	"math"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/parser"
	"github.com/d7z-team/mini-go/compiler/scanner"
)

const (
	DefaultMaxPackages         = 512
	DefaultMaxFiles            = 4096
	DefaultMaxTotalSourceBytes = 32 << 20
	DefaultMaxResourceBytes    = 16 << 20
	DefaultMaxDiagnostics      = 100
)

// LocalLimits accepts any input representable by a local Go slice. Parser
// depth and work limits still apply. The zero value keeps service defaults.
func LocalLimits() Limits {
	return Limits{MaxPackages: math.MaxInt, MaxFiles: math.MaxInt, MaxTotalSourceBytes: math.MaxInt, MaxResourceBytes: math.MaxInt, MaxSourceBytes: math.MaxInt}.Normalized()
}

// Limits bounds deterministic work performed while loading a source graph.
// Positive capacities override defaults; syntax depth retains its structural ceiling.
type Limits struct {
	MaxPackages         int
	MaxFiles            int
	MaxTotalSourceBytes int
	MaxResourceBytes    int
	MaxSourceBytes      int
	MaxTokens           int
	MaxSyntaxDepth      int
	MaxASTNodes         int
	MaxDiagnostics      int
}

// Normalized applies workspace defaults and the parser nesting ceiling.
func (limits Limits) Normalized() Limits {
	if limits.MaxPackages <= 0 {
		limits.MaxPackages = DefaultMaxPackages
	}
	if limits.MaxFiles <= 0 {
		limits.MaxFiles = DefaultMaxFiles
	}
	if limits.MaxTotalSourceBytes <= 0 {
		limits.MaxTotalSourceBytes = DefaultMaxTotalSourceBytes
	}
	if limits.MaxResourceBytes <= 0 {
		limits.MaxResourceBytes = DefaultMaxResourceBytes
	}
	if limits.MaxSourceBytes <= 0 {
		limits.MaxSourceBytes = scanner.DefaultMaxSourceBytes
	}
	if limits.MaxTokens <= 0 {
		limits.MaxTokens = scanner.DefaultMaxTokens
	}
	if limits.MaxSyntaxDepth <= 0 || limits.MaxSyntaxDepth > parser.DefaultMaxNesting {
		limits.MaxSyntaxDepth = parser.DefaultMaxNesting
	}
	if limits.MaxASTNodes <= 0 {
		limits.MaxASTNodes = ast.DefaultMaxNodes
	}
	if limits.MaxDiagnostics <= 0 {
		limits.MaxDiagnostics = DefaultMaxDiagnostics
	}
	return limits
}

func (limits Limits) parserLimits() parser.Limits {
	normalized := limits.Normalized()
	return parser.Limits{
		Scanner: scanner.Limits{
			MaxSourceBytes: normalized.MaxSourceBytes,
			MaxTokens:      normalized.MaxTokens,
			MaxDiagnostics: normalized.MaxDiagnostics,
		},
		MaxNesting: normalized.MaxSyntaxDepth, MaxASTNodes: normalized.MaxASTNodes, MaxDiagnostics: normalized.MaxDiagnostics,
	}
}
