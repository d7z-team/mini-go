package compiler

import (
	"context"

	"github.com/d7z-team/mini-go/compiler/cache"
	"github.com/d7z-team/mini-go/compiler/target"
	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

type linkTestRequest struct {
	Context                      context.Context
	CompilerID, ContractID, Root string
	Target                       target.Target
	Entries                      []entrySelection
	Artifacts                    map[string]ir.Artifact
	Symbols                      map[string]ir.PackageSymbols
	Order                        []string
}

func linkExecutionImage(request linkTestRequest) (ir.ExecutionImage, error) {
	packages := make(map[string]cache.CompiledPackage, len(request.Artifacts))
	for path, artifact := range request.Artifacts {
		pkg, err := ir.FreezePackage(artifact)
		if err != nil {
			return ir.ExecutionImage{}, err
		}
		data, err := cache.FromArtifact(artifact)
		if err != nil {
			return ir.ExecutionImage{}, err
		}
		symbols := request.Symbols[path]
		symbols.CodeHash = pkg.Hash()
		compiled, err := cache.NewCompiledPackage(pkg, symbols, data)
		if err != nil {
			return ir.ExecutionImage{}, err
		}
		packages[path] = compiled
	}
	image, _, err := linkProgram(linkRequest{
		Context: request.Context, CompilerID: request.CompilerID, ContractID: request.ContractID,
		Root: request.Root, Target: request.Target, Entries: request.Entries,
		Packages: packages, Order: request.Order,
	})
	return image, err
}

func linkerTestCode(slotTypes []types.TypeRef, instructions []ir.Instruction, operands []ir.RegisterFlow) *ir.MicroCode {
	if len(instructions) != len(operands) {
		panic("linker fixture instruction/operand count mismatch")
	}
	code := &ir.MicroCode{Types: slotTypes, Operands: operands}
	for pc, instruction := range instructions {
		descriptor, err := code.Descriptors.Append(instruction.Payload)
		if err != nil {
			panic(err)
		}
		code.Instructions = append(code.Instructions, ir.MicroInstruction{Op: instruction.Op, Descriptor: descriptor, Operands: uint32(pc)})
	}
	return code
}
