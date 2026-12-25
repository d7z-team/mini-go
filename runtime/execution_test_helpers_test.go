package runtime

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"iter"
	"os"
	"testing"

	ir "github.com/d7z-team/mini-go/runtime/bytecode"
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

type executionVector struct {
	Name         string          `json:"name"`
	Optimization int             `json:"optimization"`
	Image        json.RawMessage `json:"image"`
}

// Stream the corpus and decode only images selected by the caller.
func executionVectors(t testing.TB) iter.Seq[executionVector] {
	return func(yield func(executionVector) bool) {
		t.Helper()
		file, err := os.Open("../testdata/runtime/execution.json.gz")
		if errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%v; run make runtime-execution-image", err)
		}
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		compressed, err := gzip.NewReader(file)
		if err != nil {
			t.Fatal(err)
		}
		defer compressed.Close()
		decoder := json.NewDecoder(compressed)
		if _, err := decoder.Token(); err != nil {
			t.Fatal(err)
		}
		for decoder.More() {
			var vector executionVector
			if err := decoder.Decode(&vector); err != nil {
				t.Fatal(err)
			}
			if !yield(vector) {
				return
			}
		}
		if _, err := decoder.Token(); err != nil {
			t.Fatal(err)
		}
	}
}

func (v executionVector) decodeImage(t testing.TB) ir.ExecutionImage {
	t.Helper()
	var image ir.ExecutionImage
	if err := json.Unmarshal(v.Image, &image); err != nil {
		t.Fatalf("%s O%d: %v", v.Name, v.Optimization, err)
	}
	return image
}
