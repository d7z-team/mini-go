package runtime

import (
	"errors"

	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

type LoadOptions struct {
	Budget               *ServiceBudget
	DisabledExtensions   ir.Extensions
	MaxArtifactBytes     int
	MaxDependencies      int
	MaxTypes             int
	MaxFunctions         int
	MaxInstructions      int
	MaxTotalInstructions int
}

var defaultLoadOptions = LoadOptions{
	MaxArtifactBytes:     64 << 20,
	MaxDependencies:      512,
	MaxTypes:             100_000,
	MaxFunctions:         100_000,
	MaxInstructions:      1_000_000,
	MaxTotalInstructions: 4_000_000,
}

func normalizeLoadOptions(options LoadOptions) LoadOptions {
	if options.MaxArtifactBytes == 0 {
		options.MaxArtifactBytes = defaultLoadOptions.MaxArtifactBytes
	}
	if options.MaxDependencies == 0 {
		options.MaxDependencies = defaultLoadOptions.MaxDependencies
	}
	if options.MaxTypes == 0 {
		options.MaxTypes = defaultLoadOptions.MaxTypes
	}
	if options.MaxFunctions == 0 {
		options.MaxFunctions = defaultLoadOptions.MaxFunctions
	}
	if options.MaxInstructions == 0 {
		options.MaxInstructions = defaultLoadOptions.MaxInstructions
	}
	if options.MaxTotalInstructions == 0 {
		options.MaxTotalInstructions = defaultLoadOptions.MaxTotalInstructions
	}
	return options
}

func (options LoadOptions) packageLimits() ir.ValidationLimits {
	limits := ir.DefaultValidationLimits()
	limits.MaxTypes = min(limits.MaxTypes, options.MaxTypes)
	limits.MaxFunctions = min(limits.MaxFunctions, options.MaxFunctions)
	limits.MaxInstructions = min(limits.MaxInstructions, options.MaxInstructions)
	return limits
}

func (options LoadOptions) validate() error {
	if min(options.MaxArtifactBytes, options.MaxDependencies, options.MaxTypes, options.MaxFunctions,
		options.MaxInstructions, options.MaxTotalInstructions) < 0 {
		return errors.New("execution image limits cannot be negative")
	}
	return nil
}
