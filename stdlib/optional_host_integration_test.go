package stdlib_test

import (
	"bytes"
	"context"
	"fmt"
	"testing"

	"github.com/d7z-team/mini-go/ffi"
	"github.com/d7z-team/mini-go/rpc"
	rpcrouter "github.com/d7z-team/mini-go/rpc/router"
	minigoruntime "github.com/d7z-team/mini-go/runtime"
	"github.com/d7z-team/mini-go/stdlib/host"
	"github.com/d7z-team/mini-go/stdlib/host/console"
	exechost "github.com/d7z-team/mini-go/stdlib/host/exec"
	oshost "github.com/d7z-team/mini-go/stdlib/host/os"
)

func TestStandardLibraryRetriesMissingBinding(t *testing.T) {
	program := prepareStdlibRunProgram(t, "example/retry", `package retry
import (
 "fmt"
 "rpc"
)
func Run() string {
 _, err := fmt.Print("ready")
 code, _ := rpc.CodeOf(err)
 return code
}`)
	router := rpcrouter.NewDefault()
	host, err := rpc.NewHost(rpc.HostOptions{Fallback: router})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	instance, err := program.Instantiate(context.Background(), minigoruntime.InstanceOptions{FFI: host})
	if err != nil {
		t.Fatal(err)
	}
	defer instance.Close()
	result, err := instance.Call(context.Background(), "run")
	if err != nil || len(result.Values) != 1 {
		t.Fatalf("first call = %#v, %v", result, err)
	}
	if code, _ := result.Values[0].StringValue(); code != "unimplemented" {
		t.Fatalf("first status = %q", code)
	}
	output := console.NewBuffer("")
	provider, err := console.NewFmtConsoleProvider(output)
	if err != nil {
		t.Fatal(err)
	}
	publication, err := router.Publish([]rpcrouter.ProviderEntry{{Provider: provider}})
	if err != nil {
		t.Fatal(err)
	}
	defer publication.ForceClose(context.Background())
	result, err = instance.Call(context.Background(), "run")
	if err != nil || len(result.Values) != 1 {
		t.Fatalf("second call = %#v, %v", result, err)
	}
	if code, _ := result.Values[0].StringValue(); code != "" || output.Stdout() != "ready" {
		t.Fatalf("second status = %q, output=%q", code, output.Stdout())
	}
}

func TestStandardLibraryOptionalHost(t *testing.T) {
	program := prepareStdlibRunProgram(t, "example/optional", `package optional
import (
 "bytes"
 "errors"
 "fmt"
 "io/fs"
 "os"
 "rpc"
 "text/template"
 "time"
)
func Run(output, files, pipes bool) bool {
 var b bytes.Buffer
 parsed, err := template.New("test").Parse("{{.}}")
 if err != nil || parsed.Execute(&b, 42) != nil || b.String() != "42" { return false }
 if fmt.Sprintf("%d", 42) != "42" || !fs.ValidPath("a/b") || time.Unix(12, 0).Unix() != 12 { return false }
 n, err := fmt.Print("ok")
 if output { if err != nil || n != 2 { return false } } else {
  code, _ := rpc.CodeOf(err)
  if n != 0 || !errors.Is(err, errors.ErrUnsupported) || code != "unimplemented" { panic(fmt.Sprintf("print: %d %v %s", n, err, code)) }
 }
 // Failed binds are not cached; repeated calls retain the same public result.
 _, err = fmt.Print("")
 if output != (err == nil) { return false }
 file, err := os.Open("input.txt")
 if files {
  if err != nil { return false }
  if file.Close() != nil { return false }
 } else {
  var pathErr *os.PathError
  if !errors.As(err, &pathErr) || !errors.Is(err, errors.ErrUnsupported) { return false }
 }
 r, w, err := os.Pipe()
 if pipes {
  if err != nil || r.Close() != nil || w.Close() != nil { return false }
 } else if !errors.Is(err, errors.ErrUnsupported) { return false }
 value, found := os.LookupEnv("KEY")
 return (!files && !found && value == "") || (files && found && value == "value")
}`)
	filesystem, err := oshost.NewMemoryFilesystem(map[string][]byte{"input.txt": []byte("input")})
	if err != nil {
		t.Fatal(err)
	}
	options := host.DefaultOptions{Capabilities: []string{"exec"}}
	if exechost.NativeSupported {
		// Both cases use the same provider. Only the scoped host may reach it.
		pipes, err := exechost.NewProvider(exechost.Options{Programs: []string{}})
		if err != nil {
			t.Fatal(err)
		}
		options.Fallback, err = rpc.NewLocalBinder(rpc.LocalBinderOptions{}, pipes)
		if err != nil {
			t.Fatal(err)
		}
	}
	hinted, err := host.NewDefault(options)
	if err != nil {
		t.Fatal(err)
	}
	defer hinted.Close()
	consoleProvider := func() (rpc.Provider, error) { return console.NewFmtConsoleProvider(console.NewBuffer("")) }
	type scenario struct {
		name                 string
		bridge               ffi.Bridge
		output, files, pipes bool
	}
	tests := []scenario{
		{name: "no bridge"},
		{name: "exec hint only", bridge: hinted},
		{name: "console only", bridge: newFFIBridge(t, consoleProvider), output: true},
		{name: "complete host", bridge: newFFIBridge(t, consoleProvider,
			func() (rpc.Provider, error) { return oshost.NewFilesystemProvider(filesystem) },
			func() (rpc.Provider, error) { return oshost.NewEnvironmentProvider(oshost.Map{"KEY": "value"}) },
		), output: true, files: true},
	}
	if options.Fallback != nil {
		options.FallbackContracts = []rpc.Contract{exechost.ProcessContract()}
		scoped, err := host.NewDefault(options)
		if err != nil {
			t.Fatal(err)
		}
		defer scoped.Close()
		tests = append(tests, scenario{name: "process contract", bridge: scoped, pipes: true})
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			instance, err := program.Instantiate(context.Background(), minigoruntime.InstanceOptions{FFI: test.bridge})
			if err != nil {
				t.Fatal(err)
			}
			defer instance.Close()
			result, err := instance.Call(t.Context(), "run",
				minigoruntime.HostBool(test.output), minigoruntime.HostBool(test.files), minigoruntime.HostBool(test.pipes),
			)
			if err != nil || len(result.Values) != 1 {
				t.Fatalf("call = %#v, %v", result, err)
			}
			if passed, _ := result.Values[0].Bool(); !passed {
				t.Fatal("optional host behavior failed")
			}
		})
	}
}

func TestStandardStreamsChunkAtBindingCapacity(t *testing.T) {
	program := prepareStdlibRunProgram(t, "example/chunks", `package chunks
import ("os";"fmt";"bytes";"io")
func Run() string{
 f,err:=os.Create("data")
 if err!=nil{return err.Error()}
 defer f.Close()
 data:=bytes.Repeat([]byte{0,255,42},12000)
 if n,err:=f.Write(data);err!=nil||n!=len(data){return fmt.Sprintf("write %d %v",n,err)}
 if n,err:=f.WriteAt(data,1);err!=nil||n!=len(data){return fmt.Sprintf("writeat %d %v",n,err)}
 buf:=make([]byte,len(data))
 if n,err:=f.ReadAt(buf,1);err!=nil||n!=len(data)||!bytes.Equal(buf,data){return fmt.Sprintf("readat %d %v",n,err)}
 if pos,err:=f.Seek(0,io.SeekCurrent);err!=nil||pos!=int64(len(data)){return fmt.Sprintf("cursor %d %v",pos,err)}
 if n,err:=fmt.Print(string(data));err!=nil||n!=len(data){return fmt.Sprintf("print %d %v",n,err)}
 entries,err:=os.ReadDir("dir")
 if err!=nil||len(entries)!=300{return fmt.Sprintf("readdir %d %v",len(entries),err)}
 return entries[0].Name()+entries[299].Name()
}`)
	files := map[string][]byte{}
	for i := range 300 {
		files[fmt.Sprintf("dir/%03d", i)] = nil
	}
	backend, err := oshost.NewMemoryFilesystem(files)
	if err != nil {
		t.Fatal(err)
	}
	fs, err := oshost.NewFilesystemProvider(backend)
	if err != nil {
		t.Fatal(err)
	}
	buffer := console.NewBuffer("")
	streams, err := console.NewFmtConsoleProvider(buffer)
	if err != nil {
		t.Fatal(err)
	}
	host, err := rpc.NewHost(rpc.HostOptions{Providers: []rpc.Provider{fs, streams}, Limits: rpc.Limits{MaxMessageBytes: 16384}})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	mux, err := ffi.NewMux(ffi.MuxRoute{Route: rpc.FFIRoute, Bridge: host})
	if err != nil {
		t.Fatal(err)
	}
	instance, err := program.Instantiate(t.Context(), minigoruntime.InstanceOptions{FFI: mux})
	if err != nil {
		t.Fatal(err)
	}
	defer instance.Close()
	result, err := instance.Call(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	if value, _ := result.Values[0].StringValue(); value != "000299" || buffer.Stdout() != string(bytes.Repeat([]byte{0, 255, 42}, 12000)) {
		t.Fatalf("guest = %q, console length %d", value, len(buffer.Stdout()))
	}
}
