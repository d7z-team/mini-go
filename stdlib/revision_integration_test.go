package stdlib_test

import (
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"

	"github.com/d7z-team/mini-go/compiler"
	minigoruntime "github.com/d7z-team/mini-go/runtime"
)

// Vary successful and failing operations across reloads. Scratch storage
// must not pin callable values or reflect metadata from the previous code.
func TestScratchStorageReleasesRevisions(t *testing.T) {
	const root = "minigo.test/scratch"
	const src = `package main
import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
)
type node struct { ID int; Next *node }
var scratch sync.Pool

func Run(n int) int {
	scratch.Put(func() int { return VERSION })
	version := scratch.Get().(func() int)()
	value := &node{ID:n}
	if n & 1 != 0 { value.Next=value }
	data, err := json.Marshal(value)
	if (err != nil) != (value.Next != nil) { panic("cycle handling") }
	if err == nil {
		var copy node
		if json.Unmarshal(data, &copy) != nil || copy.ID != n { panic("stale encoder") }
	} else if json.Valid([]byte("{")) { panic("scanner state") }
	if fmt.Sprintf("%p", value) == fmt.Sprintf("%p", &node{}) { panic("reference collision") }
	if _, err := io.Copy(io.Discard, io.LimitReader(strings.NewReader("abc"), 2)); err != nil { panic(err) }
	return version
}
`
	random := rand.New(rand.NewPCG(42, 17))
	var instance *minigoruntime.Instance
	for revision := 1; revision <= 3; revision++ {
		program := prepareStdlibProgram(t, compiler.CodeReloadable, root, strings.ReplaceAll(src, "VERSION", strconv.Itoa(revision)), []compiler.EntryPoint{{Name: "run", ModulePath: root, Function: "Run"}})
		if instance == nil {
			var err error
			instance, err = program.Instantiate(t.Context(), minigoruntime.InstanceOptions{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := instance.Close(); err != nil {
					t.Error(err)
				}
			})
		} else {
			plan, err := instance.PreparePatch(t.Context(), program)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := instance.ApplyPatch(plan); err != nil {
				t.Fatal(err)
			}
		}
		for _, n := range []int64{0, 1, random.Int64N(32), random.Int64N(32), 2} {
			result, err := instance.Call(t.Context(), "run", minigoruntime.HostInt("Int", n))
			if err != nil {
				t.Fatal(err)
			}
			if got, ok := result.Values[0].Int64(); !ok || got != int64(revision) {
				t.Fatalf("revision %d returned %v", revision, result.Values)
			}
		}
		live, err := instance.RetainedRevisions(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if len(live) != 1 {
			t.Fatalf("revision %d retained code: %+v", revision, live)
		}
	}
}
