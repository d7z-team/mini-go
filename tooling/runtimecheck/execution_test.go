package runtimecheck

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/d7z-team/mini-go/runtime"
	"github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestExecutionOracleProducesSealedProgramsAndObservedResults(t *testing.T) {
	data, err := GenerateExecutionVectors(os.DirFS("../../testdata/runtime/source"), os.DirFS("../../testdata/syntax/oracle/vm"))
	if err != nil {
		t.Fatal(err)
	}
	var vectors []ExecutionVector
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	expected, err := os.ReadFile("../../testdata/runtime/execution_expected.json")
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]string
	if err := json.Unmarshal(expected, &want); err != nil {
		t.Fatal(err)
	}
	for _, vector := range vectors {
		if vector.ResultInteger != want[vector.Name] {
			t.Fatalf("%s O%d returned %s", vector.Name, vector.Optimization, vector.ResultInteger)
		}
		program, err := runtime.LoadExecutionImage(*vector.Image)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := program.WithSymbols(*vector.Symbols); err != nil {
			t.Fatal(err)
		}
		if vector.Image.CompilerID != bytecode.CompilerIdentity {
			t.Fatal("oracle identity is stale")
		}
	}
}

func TestDistributedExecutionImagesMatchIndependentResults(t *testing.T) {
	file, err := os.Open("../../testdata/runtime/execution.json.gz")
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
	var vectors []ExecutionVector
	if err := json.NewDecoder(compressed).Decode(&vectors); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("../../testdata/runtime/execution_expected.json")
	if err != nil {
		t.Fatal(err)
	}
	var expected map[string]string
	if err := json.Unmarshal(data, &expected); err != nil {
		t.Fatal(err)
	}
	for _, vector := range vectors {
		t.Run(vector.Name+"/O"+strconv.Itoa(int(vector.Optimization)), func(t *testing.T) {
			want, ok := expected[vector.Name]
			if !ok {
				t.Fatal("missing independent result")
			}
			program, err := runtime.LoadExecutionImage(*vector.Image)
			if err != nil {
				t.Fatal(err)
			}
			type run struct {
				workers  int
				disabled []string
				want     string
			}
			runs := []run{{1, nil, want}}
			if strings.HasPrefix(vector.Name, "parallel_") || vector.Name == "select_transaction" ||
				vector.Name == "stdlib_go_language_semantics" {
				runs = append(runs, run{2, nil, want}, run{4, nil, want})
			}
			switch vector.Name {
			case "stdlib_byte_search", "stdlib_sha256":
				runs = append(runs, run{1, []string{"vm/asm/ops#find_byte@1", "vm/asm/ops#sha256_compress@1"}, want})
			case "stdlib_asm_dispatch":
				runs = append(runs, run{1, []string{"vm/asm/ops#find_byte@1"}, "66"}, run{1, []string{"vm/asm/ops#sha256_compress@1"}, "2"}, run{1, []string{"vm/asm/ops#find_byte@1", "vm/asm/ops#sha256_compress@1"}, "17"})
			}
			for _, test := range runs {
				policy, err := bytecode.ParseExtensions(test.disabled)
				if err != nil {
					t.Fatal(err)
				}
				instance, err := program.Instantiate(t.Context(), runtime.InstanceOptions{Parallelism: test.workers, DisabledExtensions: policy})
				if err != nil {
					t.Fatal(err)
				}
				result, callErr := instance.Call(t.Context(), "default")
				closeErr := instance.Close()
				if callErr != nil {
					t.Fatal(callErr)
				}
				if closeErr != nil {
					t.Fatal(closeErr)
				}
				value, ok := result.Values[0].Int64()
				if !ok || strconv.FormatInt(value, 10) != test.want {
					t.Fatalf("parallelism %d, disabled %v: result %v, want %s", test.workers, test.disabled, result.Values, test.want)
				}
			}
		})
	}
}
