package integrations_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	minigo "github.com/d7z-team/mini-go"
	"github.com/d7z-team/mini-go/compiler/target"
	minigoruntime "github.com/d7z-team/mini-go/runtime"
	"github.com/d7z-team/mini-go/stdlib/host"
)

func TestEmbeddedInstanceHostBoundaryWithoutFFI(t *testing.T) {
	const key = "MINIGO_TEST_HOST_BOUNDARY_EMBEDDED"
	t.Setenv(key, "host environment fixture")
	const fileContents = "host file fixture"
	path := filepath.Join(t.TempDir(), "host.txt")
	if err := os.WriteFile(path, []byte(fileContents), 0o600); err != nil {
		t.Fatal(err)
	}

	const module = "integration/host-boundary"
	engine := newIntegrationEngine(t, "testdata/execution/host_boundary", module, target.Target{})
	program, checked, err := engine.CompileContext(t.Context(), module,
		minigo.EntryPoint{Name: "environment", Function: "EnvironmentUnavailable"},
		minigo.EntryPoint{Name: "file", Function: "FileUnavailable"},
		minigo.EntryPoint{Name: "file-write", Function: "FileWriteUnavailable"},
		minigo.EntryPoint{Name: "console", Function: "ConsoleUnavailable"},
		minigo.EntryPoint{Name: "route", Function: "RouteUnavailable"},
		minigo.EntryPoint{Name: "clock", Function: "ClockUnixNano"},
		minigo.EntryPoint{Name: "entropy", Function: "EntropyBytes"},
		minigo.EntryPoint{Name: "embedded", Function: "Embedded"},
		minigo.EntryPoint{Name: "set-state", Function: "SetState"},
		minigo.EntryPoint{Name: "state", Function: "State"},
		minigo.EntryPoint{Name: "increment-state", Function: "IncrementState"},
	)
	if err != nil || !checked.OK() || program == nil {
		t.Fatalf("compile: diagnostics=%+v err=%v", checked.Diagnostics, err)
	}
	created := time.Now()
	instance, err := program.Instantiate(t.Context(), minigoruntime.InstanceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := instance.Close(); err != nil {
			t.Error(err)
		}
	})

	call := func(t *testing.T, entry string, args ...minigoruntime.HostValue) minigoruntime.HostValue {
		t.Helper()
		result, err := instance.Call(t.Context(), entry, args...)
		if err != nil || len(result.Values) != 1 {
			t.Fatalf("call %s: values=%v err=%v", entry, result.Values, err)
		}
		return result.Values[0]
	}
	for _, test := range []struct {
		entry string
		args  []minigoruntime.HostValue
	}{
		{entry: "environment", args: []minigoruntime.HostValue{minigoruntime.HostString(key)}},
		{entry: "file", args: []minigoruntime.HostValue{minigoruntime.HostString(path)}},
		{entry: "file-write", args: []minigoruntime.HostValue{minigoruntime.HostString(path)}},
		{entry: "console"},
		{entry: "route"},
	} {
		t.Run(test.entry, func(t *testing.T) {
			value := call(t, test.entry, test.args...)
			if denied, ok := value.Bool(); !ok || !denied {
				t.Fatalf("expected the host operation to be denied, got %#v", value)
			}
		})
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != fileContents {
		t.Fatalf("host file after guest execution = %q, err=%v", data, err)
	}
	t.Run("clock", func(t *testing.T) {
		first, ok := call(t, "clock").Int64()
		second, valid := call(t, "clock").Int64()
		if !ok || !valid || first < 0 || second <= first || second > time.Since(created).Nanoseconds() {
			t.Fatalf("guest elapsed clock = %d, %d", first, second)
		}
	})
	t.Run("authorized wall clock", func(t *testing.T) {
		bridge, err := host.NewDefault(host.DefaultOptions{Capabilities: []string{"clock"}})
		if err != nil {
			t.Fatal(err)
		}
		defer bridge.Close()
		before := time.Now().UnixNano()
		authorized, err := program.Instantiate(t.Context(), minigoruntime.InstanceOptions{FFI: bridge})
		if err != nil {
			t.Fatal(err)
		}
		defer authorized.Close()
		result, err := authorized.Call(t.Context(), "clock")
		after := time.Now().UnixNano()
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := result.Values[0].Int64(); !ok || got < before || got > after {
			t.Fatalf("guest wall clock = %d, host interval = [%d, %d]", got, before, after)
		}
	})
	t.Run("entropy", func(t *testing.T) {
		requireIntegrationInt(t, call(t, "entropy"), 16)
	})
	t.Run("embedded", func(t *testing.T) {
		value := call(t, "embedded")
		if got, ok := value.StringValue(); !ok || got != "compile-time resource\n" {
			t.Fatalf("embedded data = %#v", value)
		}
	})
	t.Run("value ownership", func(t *testing.T) {
		original := []byte{10}
		argument := minigoruntime.HostBytes(original)
		if _, err := instance.Call(t.Context(), "set-state", argument); err != nil {
			t.Fatal(err)
		}
		if after, ok := argument.Bytes(); !ok || !bytes.Equal(after, []byte{10}) || original[0] != 10 {
			t.Fatalf("guest write changed host input: argument=%v original=%v", after, original)
		}
		first := call(t, "state")
		peer := callIntegrationEntry(t, program, "state")
		if other, ok := peer.Bytes(); !ok || !bytes.Equal(other, []byte{1}) {
			t.Fatalf("guest write changed another instance: %v", other)
		}
		if _, err := instance.Call(t.Context(), "increment-state"); err != nil {
			t.Fatal(err)
		}
		if snapshot, ok := first.Bytes(); !ok || !bytes.Equal(snapshot, []byte{11}) {
			t.Fatalf("guest write changed the previous host snapshot: %v", snapshot)
		}
		if current, ok := call(t, "state").Bytes(); !ok || !bytes.Equal(current, []byte{12}) {
			t.Fatalf("guest did not update its own storage: %v", current)
		}
	})
}

func TestEmbeddedSnapshotAndResidentAdmission(t *testing.T) {
	const module = "integration/host-boundary"
	engine := newIntegrationEngine(t, "testdata/execution/host_boundary", module, target.Target{})
	program, checked, err := engine.CompileContext(t.Context(), module,
		minigo.EntryPoint{Name: "snapshot", Function: "Snapshot"},
		minigo.EntryPoint{Name: "allocate", Function: "Allocate"},
		minigo.EntryPoint{Name: "named-text", Function: "NamedText"},
	)
	if err != nil || !checked.OK() || program == nil {
		t.Fatalf("compile: diagnostics=%+v err=%v", checked.Diagnostics, err)
	}
	instance, err := program.Instantiate(t.Context(), minigoruntime.InstanceOptions{Limits: minigoruntime.Limits{MaxResidentBytes: 32 << 20}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = instance.Close() })
	var limit minigoruntime.ResourceLimitError
	if _, err := instance.Call(t.Context(), "allocate", minigoruntime.HostInt("Int", 32<<20)); !errors.As(err, &limit) || limit.Code != "execution.resident_limit" {
		t.Fatalf("resident limit: %v", err)
	}
	result, err := instance.Call(t.Context(), "snapshot")
	if err != nil || len(result.Values) != 1 {
		t.Fatalf("snapshot: %+v, %v", result, err)
	}
	fields, ok := result.Values[0].Fields()
	if !ok || len(fields) != 3 || fields[0].Name != "Text" || fields[1].Name != "Bytes" || fields[2].Name != "Values" {
		t.Fatalf("snapshot fields: %+v", fields)
	}
	text, _ := fields[0].Value.Items()
	if len(text) != 2 {
		t.Fatalf("text items: %+v", text)
	}
	full, _ := text[0].StringValue()
	part, _ := text[1].StringValue()
	if full != "ABCD" || part != "BC" {
		t.Fatalf("string snapshot: %q, %q", full, part)
	}
	if data, _ := fields[1].Value.Bytes(); !bytes.Equal(data, []byte{12, 12}) {
		t.Fatalf("deferred byte view: %v", data)
	}
	entries, _ := fields[2].Value.Entries()
	if len(entries) != 2 {
		t.Fatalf("map: %+v", entries)
	}
	first, _ := entries[0].Key.StringValue()
	last, _ := entries[1].Key.StringValue()
	value, _ := entries[0].Value.Dynamic()
	requireIntegrationInt(t, value, 7)
	value, _ = entries[1].Value.Dynamic()
	lastText, _ := value.StringValue()
	if first != "a" || last != "z" || lastText != "ABCD" {
		t.Fatalf("ordered map snapshot: %q, %q, %q", first, last, lastText)
	}
	large, err := program.Instantiate(t.Context(), minigoruntime.InstanceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = large.Close() })
	for _, size := range []int{8<<20 - len("Slice<Uint8>"), 8<<20 - len("Slice<Uint8>") + 1} {
		result, err := large.Call(t.Context(), "allocate", minigoruntime.HostInt("Int", int64(size)))
		if size+len("Slice<Uint8>") == 8<<20 {
			if err != nil || len(result.Values) != 1 {
				t.Fatalf("snapshot at default limit: %+v, %v", result, err)
			}
			if data, _ := result.Values[0].Bytes(); len(data) != size || data[0] != 17 {
				t.Fatalf("large snapshot: bytes=%d", len(data))
			}
		} else if !errors.As(err, &limit) || limit.Code != "execution.boundary_limit" || len(result.Values) != 0 {
			t.Fatalf("snapshot above default limit: %+v, %v", result, err)
		}
	}
	textResult, err := large.Call(t.Context(), "named-text", minigoruntime.HostInt("Int", 4096))
	if err != nil || len(textResult.Values) != 1 {
		t.Fatalf("named text: %+v, %v", textResult, err)
	}
	textValue, _ := textResult.Values[0].StringValue()
	if len(textValue) != 4094 || textValue[0] != 'A' {
		t.Fatalf("named text view: length=%d", len(textValue))
	}
}
