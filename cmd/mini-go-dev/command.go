package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/d7z-team/mini-go/tooling/runtimecheck"
)

func runDevCLI(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: mini-go-dev stdlib-sync|unicode|compiler-binary|bytecode-json|bytecode-binary|inline-binary|compiler-identity|contract-spec|runtime-contract|runtime-vectors|runtime-state-vectors|runtime-stdlib-vectors|runtime-manifest|runtime-host-broker|rpc-fixtures|core-api|vscode-grammar")
	}
	var generate func() error
	switch args[0] {
	case "stdlib-sync":
		generate = syncStandardLibrary
	case "unicode":
		generate = generateUnicode
	case "rpc-fixtures":
		return runRPCFixtures(args[1:], stderr)
	case "runtime-host-broker":
		if len(args) != 1 {
			return errors.New("runtime-host-broker accepts no arguments")
		}
		return runtimecheck.RunHostBroker(context.Background(), os.Stdin, stdout)
	case "compiler-binary":
		generate = generateCompilerBinary
	case "bytecode-json":
		generate = generateBytecodeJSON
	case "bytecode-binary":
		generate = generateBytecodeBinary
	case "inline-binary":
		generate = generateInlineBinary
	case "runtime-contract":
		return runRuntimeContract(args[1:], stderr)
	case "runtime-vectors", "runtime-stdlib-vectors":
		return runRuntimeVectorGeneration(args[0], args[1:], stderr)
	case "runtime-state-vectors":
		return runRuntimeStateVectors(args[1:], stderr)
	case "runtime-manifest":
		return runRuntimeManifest(args[1:], stderr)
	case "vscode-grammar":
		return runVSCodeGrammar(args[1:], stderr)
	case "compiler-identity":
		return runCompilerIdentity(args[1:], stderr)
	case "contract-spec":
		return runContractSpec(args[1:], stderr)
	case "core-api":
		return runCoreAPI(args[1:], stdout, stderr)
	default:
		return fmt.Errorf("unknown development command %q", args[0])
	}
	if len(args) != 1 {
		return fmt.Errorf("%s accepts no arguments", args[0])
	}
	return generate()
}
