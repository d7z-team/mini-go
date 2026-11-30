package runtime

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
)

func startTestExecution(machine *vm, export string, args ...vmValue) (*Execution, error) {
	if machine == nil {
		return nil, errors.New("nil VM")
	}
	instance := &Instance{vm: machine, parallelism: 1, done: make(chan struct{})}
	execution, err := instance.start(context.Background(), false, func(revision *instanceRevision) (int64, error) {
		if revision.root != nil && revision.root.executable != nil {
			if declaration, ok := revision.root.executable.Exports[export]; ok && declaration.Kind == "function" {
				export = declaration.ID
			}
		}
		return machine.prepareFunction(export, args)
	})
	if err != nil {
		return nil, err
	}
	for execution.state == ExecutionRunning {
		if _, err := execution.Poll(); err != nil {
			break
		}
	}
	return execution, nil
}

func runTestModuleExport(machine *vm, name string, args ...vmValue) (vmResult, error) {
	execution, err := startTestExecution(machine, name, args...)
	if err != nil {
		return vmResult{}, err
	}
	return execution.result, execution.err
}

func openExecutionVectors(t *testing.T) *json.Decoder {
	t.Helper()
	file, err := os.Open("../testdata/runtime/execution.json.gz")
	if errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%v; run make runtime-execution-image", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	compressed, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = compressed.Close() })
	decoder := json.NewDecoder(compressed)
	if _, err := decoder.Token(); err != nil {
		t.Fatal(err)
	}
	return decoder
}
