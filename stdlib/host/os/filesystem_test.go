package oshost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/d7z-team/mini-go/rpc"
	rpcrouter "github.com/d7z-team/mini-go/rpc/router"
)

func TestFilesystemUnsupportedFaultIdentity(t *testing.T) {
	code, message := operationError(fmt.Errorf("operation: %w", errors.ErrUnsupported))
	if code != "unsupported" || message != "operation: unsupported operation" {
		t.Fatalf("unsupported fault = %q, %q", code, message)
	}
}

func TestOperationFaultKeepsLogicalPath(t *testing.T) {
	hostPath := filepath.Join(t.TempDir(), "host")
	err := &os.LinkError{Op: "rename", Old: hostPath, New: hostPath + "-new", Err: fs.ErrPermission}
	fault := operationFault(&fs.PathError{Op: "open", Path: "file", Err: &fs.PathError{Op: "stat", Path: hostPath, Err: err}})
	if fault.Op != "open" || fault.Path != "file" || fault.Code != "permission" || fault.Message != fs.ErrPermission.Error() {
		t.Fatalf("fault = %+v", fault)
	}
}

func TestFileReadDirNonpositiveCountReadsAll(t *testing.T) {
	for _, count := range []int64{0, -1, -2, -1 << 63} {
		filesystem, err := NewMemoryFilesystem(map[string][]byte{"a": {}, "b": {}})
		if err != nil {
			t.Fatal(err)
		}
		file, err := filesystem.Open(".", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		binding := &fileBinding{file: file}
		entries, fault, err := binding.ReadDir(context.Background(), count)
		if err != nil || fault.Code != "" || len(entries) != 2 {
			t.Fatalf("ReadDir(%d) = %v, %#v, %v", count, entries, fault, err)
		}
		if err := binding.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

type partialDirectory struct{ Filesystem }

func (partialDirectory) ReadDir(name string) ([]fs.DirEntry, error) {
	return []fs.DirEntry{
		missingInfo{memoryEntry{memoryInfo{name: "x\xff", mode: fs.ModeSymlink}}},
		memoryEntry{memoryInfo{name: "a", size: 12}},
	}, &fs.PathError{Op: "readdirent", Path: name, Err: fs.ErrPermission}
}

type missingInfo struct{ fs.DirEntry }

func (entry missingInfo) Info() (fs.FileInfo, error) {
	return nil, &fs.PathError{Op: "lstat", Path: "dir/" + entry.Name(), Err: fs.ErrNotExist}
}

type partialReadFile struct {
	File
	reads int
}

func (f *partialReadFile) Read(p []byte) (int, error) {
	f.reads++
	switch f.reads {
	case 1:
		return 0, nil
	case 2:
		return copy(p, "ab"), io.EOF
	default:
		return len(p) + 1, nil
	}
}

func TestPartialFilesystemResults(t *testing.T) {
	provider, err := NewFilesystemProvider(partialDirectory{})
	if err != nil {
		t.Fatal(err)
	}
	binder, err := rpc.NewLocalBinder(rpc.LocalBinderOptions{}, provider)
	if err != nil {
		t.Fatal(err)
	}
	client, err := BindOsFilesystemClient(t.Context(), binder, rpc.BindOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	entries, fault, err := client.ReadDir(t.Context(), "dir")
	if err != nil || fault.Code != "permission" || fault.Op != "readdirent" || fault.Path != "dir" ||
		len(entries) != 2 || entries[0].Name != "a" || entries[0].Size != 12 || entries[0].InfoFault != nil {
		t.Fatalf("ReadDir = %+v, %+v, %v", entries, fault, err)
	}
	entry := entries[1]
	if entry.Name != "x\xff" || entry.Mode != uint32(fs.ModeSymlink) || entry.InfoFault == nil ||
		entry.InfoFault.Code != "not_exist" || entry.InfoFault.Op != "lstat" || entry.InfoFault.Path != "dir/x\xff" {
		t.Fatalf("incomplete directory entry = %+v, %+v", entry, entry.InfoFault)
	}
	file := fileBinding{file: &partialReadFile{}}
	for i, want := range []struct{ data, code string }{{"", ""}, {"ab", "eof"}, {"", "invalid"}} {
		data, fault, err := file.Read(t.Context(), 4)
		if string(data) != want.data || fault.Code != want.code || err != nil {
			t.Fatalf("read %d = %q, %+v, %v", i, data, fault, err)
		}
	}
}

func TestFilesystemPositionalIO(t *testing.T) {
	memory, err := NewMemoryFilesystem(nil)
	if err != nil {
		t.Fatal(err)
	}
	rooted, err := NewRootedFilesystem(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer rooted.Close()
	for _, test := range []struct {
		name       string
		filesystem Filesystem
	}{
		{"memory", memory}, {"rooted", rooted},
	} {
		t.Run(test.name, func(t *testing.T) {
			file, err := test.filesystem.Open("data", os.O_CREATE|os.O_RDWR, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if n, err := file.Write([]byte("abcdef")); err != nil || n != 6 {
				t.Fatalf("write = %d, %v", n, err)
			}
			if _, err := file.Seek(1, io.SeekStart); err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, 4)
			if n, err := file.ReadAt(buf, 4); n != 2 || !errors.Is(err, io.EOF) || string(buf[:n]) != "ef" {
				t.Fatalf("readat = %q, %d, %v", buf, n, err)
			}
			if n, err := file.WriteAt([]byte("XY"), 2); err != nil || n != 2 {
				t.Fatalf("writeat = %d, %v", n, err)
			}
			if offset, err := file.Seek(0, io.SeekCurrent); err != nil || offset != 1 {
				t.Fatalf("cursor = %d, %v", offset, err)
			}
			if n, err := file.ReadAt(nil, 100); n != 0 || err != nil {
				t.Fatalf("empty readat = %d, %v", n, err)
			}
			if _, err := file.ReadAt(buf, -1); err == nil {
				t.Fatal("negative read offset accepted")
			}
			if _, err := file.WriteAt(buf, -1); err == nil {
				t.Fatal("negative write offset accepted")
			}
			appended, err := test.filesystem.Open("data", os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := appended.WriteAt([]byte("x"), 0); err == nil {
				t.Fatal("positional write on append file accepted")
			}
			if err := appended.Close(); err != nil {
				t.Fatal(err)
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := file.ReadAt(buf, 0); !errors.Is(err, fs.ErrClosed) {
				t.Fatalf("read closed file = %v", err)
			}
		})
	}
}

func TestProviderRequiresBackend(t *testing.T) {
	if _, err := NewFilesystemProvider(nil); err == nil {
		t.Fatal("nil filesystem accepted")
	}
	if _, err := NewEnvironmentProvider(nil); err == nil {
		t.Fatal("nil environment accepted")
	}
}

func TestRootedFilesystemOperationsAfterClose(t *testing.T) {
	filesystem, err := NewRootedFilesystem(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := filesystem.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := filesystem.Stat("."); !errors.Is(err, fs.ErrClosed) {
		t.Fatalf("Stat after Close = %v, want fs.ErrClosed", err)
	}
	if err := filesystem.Close(); err != nil {
		t.Fatalf("second Close = %v", err)
	}
}

func TestFilesystemRPCBindingTransfersResourceLifecycle(t *testing.T) {
	ctx := context.Background()
	filesystem, err := NewMemoryFilesystem(map[string][]byte{"input.txt": []byte("input")})
	if err != nil {
		t.Fatal(err)
	}
	filesystemProvider, err := NewFilesystemProvider(filesystem)
	if err != nil {
		t.Fatal(err)
	}
	gateway := rpcrouter.New(rpcrouter.Options{})
	publication, err := gateway.Publish([]rpcrouter.ProviderEntry{{Provider: filesystemProvider}})
	if err != nil {
		t.Fatal(err)
	}
	defer publication.ForceClose(context.Background())
	filesystemClient, err := BindOsFilesystemClient(ctx, gateway, rpc.BindOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer filesystemClient.Close()
	missing, missingFault, missingErr := filesystemClient.Open(ctx, "missing.txt", 0, 0)
	if missingErr != nil || missing != nil || missingFault.Code != "not_exist" {
		t.Fatalf("missing file = (%#v, %#v, %v)", missing, missingFault, missingErr)
	}
	file, osFault, err := filesystemClient.Open(ctx, "input.txt", 0, 0)
	if err != nil || osFault.Code != "" || file == nil {
		t.Fatalf("typed open = (%#v, %#v, %v)", file, osFault, err)
	}
	data, osFault, err := file.Read(ctx, 16)
	if err != nil || osFault.Code != "" || string(data) != "input" {
		t.Fatalf("typed read = (%q, %#v, %v)", data, osFault, err)
	}
	if err := file.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(ctx); err != nil {
		t.Fatalf("resource close is not idempotent: %v", err)
	}
}

func TestMemoryFilesystemSupportsFileLifecycle(t *testing.T) {
	filesystem, err := NewMemoryFilesystem(map[string][]byte{"input.txt": []byte("input")})
	if err != nil {
		t.Fatal(err)
	}
	file, err := filesystem.Open("input.txt", 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Seek(0, io.SeekEnd); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte("+value")); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	opened, err := filesystem.Open("input.txt", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(opened)
	if err != nil || string(data) != "input+value" {
		t.Fatalf("read = %q, err=%v", data, err)
	}
	_ = opened.Close()
}

func TestRootedFilesystemRejectsEscape(t *testing.T) {
	filesystem, err := NewRootedFilesystem(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer filesystem.Close()
	if _, err := filesystem.Open("../outside", 0, 0); err == nil {
		t.Fatal("rooted filesystem accepted parent traversal")
	}
}

func TestRootedFilesystemRejectsSymlinkOutsideRoot(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "root")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "outside.txt"), []byte("outside fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "outside.txt"), filepath.Join(root, "outside-link")); err != nil {
		if runtime.GOOS == "windows" || errors.Is(err, errors.ErrUnsupported) {
			t.Skipf("symlink creation unavailable: %v", err)
		}
		t.Fatal(err)
	}
	filesystem, err := NewRootedFilesystem(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := filesystem.Close(); err != nil {
			t.Error(err)
		}
	})
	if file, err := filesystem.Open("outside-link", os.O_RDONLY, 0); err == nil {
		_ = file.Close()
		t.Fatal("rooted filesystem opened a symlink outside its root")
	}
}

func TestDirectoryOperationsAndOpenIdentity(t *testing.T) {
	memory, err := NewMemoryFilesystem(nil)
	if err != nil {
		t.Fatal(err)
	}
	backends := map[string]Filesystem{"memory": memory}
	if runtime.GOOS != "windows" {
		rooted, err := NewRootedFilesystem(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer rooted.Close()
		backends["rooted"] = rooted
	}
	for name, backend := range backends {
		t.Run(name, func(t *testing.T) {
			if err := backend.MkdirAll("dir/child", 0o755); err != nil {
				t.Fatal(err)
			}
			const path = "dir/x\xff"
			file, err := backend.Open(path, os.O_CREATE|os.O_RDWR, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if _, err := file.Write([]byte("old")); err != nil {
				t.Fatal(err)
			}
			for _, bad := range []string{"", ".", "./", "dir/.", "dir/.//", "dir/..", "dir/child/../"} {
				if err := backend.RemoveAll(bad); (err == nil) != (bad == "") {
					t.Fatalf("remove %q: %v", bad, err)
				}
				if _, err := backend.Stat(path); err != nil {
					t.Fatal(err)
				}
			}
			for _, bad := range []string{"", path, path + "/../bad"} {
				if err := backend.MkdirAll(bad, 0o755); err == nil {
					t.Fatalf("mkdir %q succeeded", bad)
				}
			}
			if _, err := backend.Stat("dir/bad"); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("created directory past file: %v", err)
			}
			dir, err := backend.Open("./dir/", os.O_RDONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer dir.Close()
			if err := backend.Rename("dir", "moved"); err != nil {
				t.Fatal(err)
			}
			entries, err := dir.ReadDir(-1)
			if err != nil || len(entries) != 2 {
				t.Fatalf("directory handle: %v %v", entries, err)
			}
			if err := backend.MkdirAll("dir", 0o755); err != nil {
				t.Fatal(err)
			}
			replacement, err := backend.Open(path, os.O_CREATE|os.O_RDWR, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			defer replacement.Close()
			if _, err := replacement.Write([]byte("new")); err != nil {
				t.Fatal(err)
			}
			if err := backend.RemoveAll("moved"); err != nil {
				t.Fatal(err)
			}
			if _, err := file.WriteAt([]byte("X"), 0); err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, 3)
			if _, err := replacement.ReadAt(buf, 0); err != nil || string(buf) != "new" {
				t.Fatalf("new node: %q %v", buf, err)
			}
			if _, err := file.ReadAt(buf, 0); err != nil || string(buf) != "Xld" {
				t.Fatalf("detached node: %q %v", buf, err)
			}
			info, err := replacement.Stat()
			if err != nil {
				t.Fatal(err)
			}
			if err := backend.Chtimes(path, time.Time{}, time.Time{}); err != nil {
				t.Fatal(err)
			}
			after, err := backend.Stat(path)
			if err != nil || !after.ModTime().Equal(info.ModTime()) {
				t.Fatalf("zero time changed metadata: %v", err)
			}
			binding := filesystemProviderBinding{filesystemBackend: backend}
			items, fault, err := binding.ReadDir(t.Context(), "./dir/")
			if err != nil || fault.Code != "" || len(items) != 1 || items[0].Name != "x\xff" {
				t.Fatalf("directory bytes: %v %v %v", items, fault, err)
			}
		})
	}
}

func TestOpenFileSurvivesNameReuse(t *testing.T) {
	random := rand.New(rand.NewPCG(0x651, 0x783))
	backend, err := NewMemoryFilesystem(nil)
	if err != nil {
		t.Fatal(err)
	}
	type handle struct {
		file File
		id   int
	}
	var open []handle
	names := map[string]int{}
	values := map[int]byte{}
	for step := 1; step <= 180; step++ {
		name := string(rune('a' + random.IntN(4)))
		switch random.IntN(5) {
		case 0, 1:
			f, err := backend.Open(name, os.O_CREATE|os.O_RDWR, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			if names[name] == 0 {
				names[name] = step
			}
			open = append(open, handle{f, names[name]})
		case 2:
			if names[name] != 0 {
				to := string(rune('a' + random.IntN(4)))
				if err := backend.Rename(name, to); err != nil {
					t.Fatal(err)
				}
				id := names[name]
				delete(names, name)
				names[to] = id
			}
		case 3:
			if err := backend.RemoveAll(name); err != nil {
				t.Fatal(err)
			}
			delete(names, name)
		case 4:
			if len(open) > 0 {
				if err := open[0].file.Close(); err != nil {
					t.Fatal(err)
				}
				open = open[1:]
			}
		}
		if len(open) == 0 {
			continue
		}
		h := open[random.IntN(len(open))]
		if _, err := h.file.WriteAt([]byte{byte(step)}, 0); err != nil {
			t.Fatal(err)
		}
		values[h.id] = byte(step)
		for _, other := range open {
			var buf [1]byte
			n, err := other.file.ReadAt(buf[:], 0)
			if values[other.id] == 0 && n == 0 && err == io.EOF {
				continue
			}
			if err != nil || n != 1 || buf[0] != values[other.id] {
				t.Fatalf("step %d, node %d: got %d %v want %d", step, other.id, buf[0], err, values[other.id])
			}
		}
	}
	for _, h := range open {
		if err := h.file.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
