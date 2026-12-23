package compiler

import (
	"strconv"
	"strings"

	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/workspace"
)

func (limits Limits) cacheHash() string {
	normalized := normalizeCompilerLimits(limits)
	var material strings.Builder
	material.WriteString("mini-go/compiler-limits/v1\x00")
	for _, value := range []int{
		normalized.MaxPackages, normalized.MaxFiles, normalized.MaxTotalSourceBytes,
		normalized.MaxSourceBytes, normalized.MaxResourceBytes, normalized.MaxTokens, normalized.MaxSyntaxDepth, normalized.MaxASTNodes,
		normalized.MaxDiagnostics, normalized.MaxSpecializations,
	} {
		material.WriteString(strconv.Itoa(value))
		material.WriteByte(0)
	}
	return source.HashText(material.String())
}

const DefaultMaxSpecializations = 25_000

// Limits bounds source-controlled compiler work. Positive capacities override
// defaults. Syntax depth retains its structural ceiling.
type Limits struct {
	MaxPackages         int
	MaxFiles            int
	MaxTotalSourceBytes int
	MaxSourceBytes      int
	MaxResourceBytes    int
	MaxTokens           int
	MaxSyntaxDepth      int
	MaxASTNodes         int
	MaxDiagnostics      int
	MaxSpecializations  int
}

func boundedDiagnostics(diagnostics []source.Diagnostic, limit int) []source.Diagnostic {
	if limit <= 0 || len(diagnostics) <= limit {
		return append([]source.Diagnostic(nil), diagnostics...)
	}
	values := append([]source.Diagnostic(nil), diagnostics[:limit]...)
	return append(values, source.Diagnostic{
		Code: source.DiagnosticTruncated, Severity: source.SeverityError,
		Message: "diagnostic limit reached; additional diagnostics were omitted",
	})
}

// LocalLimits is the input policy for trusted source tools.
func LocalLimits() Limits {
	return compilerLimits(workspace.LocalLimits(), DefaultMaxSpecializations)
}

func normalizeCompilerLimits(input Limits) Limits {
	return compilerLimits(input.WorkspaceLimits(), input.MaxSpecializations)
}

func compilerLimits(w workspace.Limits, specializations int) Limits {
	if specializations <= 0 {
		specializations = DefaultMaxSpecializations
	}
	return Limits{
		MaxPackages: w.MaxPackages, MaxFiles: w.MaxFiles,
		MaxTotalSourceBytes: w.MaxTotalSourceBytes, MaxSourceBytes: w.MaxSourceBytes,
		MaxResourceBytes: w.MaxResourceBytes, MaxTokens: w.MaxTokens,
		MaxSyntaxDepth: w.MaxSyntaxDepth, MaxASTNodes: w.MaxASTNodes,
		MaxDiagnostics: w.MaxDiagnostics, MaxSpecializations: specializations,
	}
}

// WorkspaceLimits returns the budgets to use before reading source files.
func (limits Limits) WorkspaceLimits() workspace.Limits {
	return workspace.Limits{
		MaxPackages: limits.MaxPackages, MaxFiles: limits.MaxFiles,
		MaxTotalSourceBytes: limits.MaxTotalSourceBytes, MaxSourceBytes: limits.MaxSourceBytes,
		MaxResourceBytes: limits.MaxResourceBytes,
		MaxTokens:        limits.MaxTokens, MaxSyntaxDepth: limits.MaxSyntaxDepth,
		MaxASTNodes: limits.MaxASTNodes, MaxDiagnostics: limits.MaxDiagnostics,
	}.Normalized()
}
