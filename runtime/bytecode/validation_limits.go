package bytecode

import "fmt"

type ValidationLimits struct {
	MaxTypes               int
	MaxConstants           int
	MaxGlobals             int
	MaxFunctions           int
	MaxExports             int
	MaxRequirements        int
	MaxInstructions        int
	MaxLocalsPerFunction   int
	MaxUpvaluesPerFunction int
	MaxPayloadBytes        int
	MaxConstantBytes       int
}

func DefaultValidationLimits() ValidationLimits {
	return defaultValidationLimits
}

type artifactCounts struct {
	types, constants, globals, functions, exports, requirements int
	instructions, payloadBytes, constantBytes                   int
	locals, upvalues, slots                                     []int
	constantsBytes                                              []int
}

func measureArtifact(a *Artifact, limits ValidationLimits) (artifactCounts, error) {
	counts := artifactCounts{types: len(a.TypeTable.Nodes), constants: len(a.Constants), globals: len(a.Globals), functions: len(a.Functions), exports: len(a.Exports), requirements: len(a.Requirements)}
	if err := counts.checkTables(limits); err != nil {
		return artifactCounts{}, err
	}
	counts.locals, counts.upvalues, counts.slots = make([]int, len(a.Functions)), make([]int, len(a.Functions)), make([]int, len(a.Functions))
	counts.constantsBytes = make([]int, len(a.Constants))
	for _, c := range a.Instructions {
		counts.payloadBytes += len(c.Key) + len(c.Fingerprint) + 16 + len(c.Inputs)*64 + len(c.Outputs)*32
		for _, in := range c.Inputs {
			for _, f := range in.Fields {
				counts.payloadBytes += 8 + len(f.Path)*4
			}
		}
	}
	for i, fn := range a.Functions {
		counts.locals[i], counts.upvalues[i] = len(fn.Locals), len(fn.Upvalues)
		if code := fn.Code; code != nil {
			counts.slots[i] = len(code.Types)
			counts.instructions += len(code.Instructions)
			counts.payloadBytes += code.Descriptors.Bytes() + len(code.Instructions)*12 + len(code.Types)*32
			for _, operands := range code.Operands {
				counts.payloadBytes += len(operands.Inputs)*8 + (len(operands.Outputs)+len(operands.Release)+len(operands.ReleaseBefore))*4
			}
		}
	}
	for i, constant := range a.Constants {
		counts.constantsBytes[i] = len(constant.Value)
		counts.constantBytes += len(constant.Value)
	}
	return counts, counts.checkBody(limits)
}

func (counts artifactCounts) check(limits ValidationLimits) error {
	if err := counts.checkTables(limits); err != nil {
		return err
	}
	return counts.checkBody(limits)
}

func (counts artifactCounts) checkTables(limits ValidationLimits) error {
	if err := validateCountLimit("types", counts.types, limits.MaxTypes); err != nil {
		return err
	}
	if err := validateCountLimit("constants", counts.constants, limits.MaxConstants); err != nil {
		return err
	}
	if err := validateCountLimit("globals", counts.globals, limits.MaxGlobals); err != nil {
		return err
	}
	if err := validateCountLimit("functions", counts.functions, limits.MaxFunctions); err != nil {
		return err
	}
	if err := validateCountLimit("exports", counts.exports, limits.MaxExports); err != nil {
		return err
	}
	return validateCountLimit("requirements", counts.requirements, limits.MaxRequirements)
}

func (counts artifactCounts) checkBody(limits ValidationLimits) error {
	for i, locals := range counts.locals {
		if limits.MaxLocalsPerFunction > 0 && locals > limits.MaxLocalsPerFunction {
			return validateCountLimit(fmt.Sprintf("functions[%d].locals", i), locals, limits.MaxLocalsPerFunction)
		}
		if limits.MaxUpvaluesPerFunction > 0 && counts.upvalues[i] > limits.MaxUpvaluesPerFunction {
			return validateCountLimit(fmt.Sprintf("functions[%d].upvalues", i), counts.upvalues[i], limits.MaxUpvaluesPerFunction)
		}
		if limits.MaxLocalsPerFunction > 0 && counts.slots[i] > limits.MaxLocalsPerFunction {
			return validateCountLimit(fmt.Sprintf("functions[%d].code.types", i), counts.slots[i], limits.MaxLocalsPerFunction)
		}
	}
	if err := validateCountLimit("instructions", counts.instructions, limits.MaxInstructions); err != nil {
		return err
	}
	if err := validateCountLimit("instruction_payload_bytes", counts.payloadBytes, limits.MaxPayloadBytes); err != nil {
		return err
	}
	for i, size := range counts.constantsBytes {
		if limits.MaxConstantBytes > 0 && size > limits.MaxConstantBytes {
			return validateCountLimit(fmt.Sprintf("constants[%d].value_bytes", i), size, limits.MaxConstantBytes)
		}
	}
	return validateCountLimit("constant_value_bytes", counts.constantBytes, limits.MaxConstantBytes)
}

func validateCountLimit(path string, got, limit int) error {
	if limit <= 0 || got <= limit {
		return nil
	}
	return newCodedValidationError(ValidationLimitExceeded, path, fmt.Errorf("limit exceeded: got %d, max %d", got, limit))
}
