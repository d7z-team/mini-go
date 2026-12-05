package compiler

import (
	"fmt"

	"github.com/d7z-team/mini-go/compiler/optimize"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

// CodeMode selects fixed code or code that accepts patches.
type CodeMode = ir.CodeMode

type (
	// Profile carries explicit offline guest samples for source inlining.
	Profile = optimize.Profile
	// ProfileSample identifies a sampled guest source location.
	ProfileSample = optimize.ProfileSample
)

const (
	// CodeFixed keeps the code graph fixed while runtime state remains mutable.
	CodeFixed = ir.CodeFixed
	// CodeReloadable allows instances to accept prepared code patches.
	CodeReloadable = ir.CodeReloadable
)

// ParseCodeMode parses "fixed" or "reloadable".
func ParseCodeMode(value string) (CodeMode, error) {
	switch value {
	case "fixed":
		return CodeFixed, nil
	case "reloadable":
		return CodeReloadable, nil
	default:
		return 0, fmt.Errorf("unsupported code mode %q", value)
	}
}

// OptimizationLevel selects the optional code-generation passes applied after
// typed HIR lowering. It does not affect parsing, semantic analysis, package
// reachability, or bytecode validation.
type OptimizationLevel uint8

const (
	// OptimizationNone preserves the control flow produced by lowering.
	OptimizationNone OptimizationLevel = iota
	// OptimizationDefault enables the standard deterministic optimization passes.
	OptimizationDefault
	// OptimizationFull enables CFG simplification, source inlining and scalar scheduling.
	OptimizationFull
)

func validateOptimizationLevel(level OptimizationLevel) error {
	if level > OptimizationFull {
		return fmt.Errorf("unsupported compiler optimization level %d", level)
	}
	return nil
}

// ParseOptimizationLevel validates a numeric optimization level.
func ParseOptimizationLevel(level int) (OptimizationLevel, error) {
	if level < 0 || level > int(OptimizationFull) {
		return 0, fmt.Errorf("unsupported compiler optimization level %d", level)
	}
	return OptimizationLevel(level), nil
}
