package oshost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/d7z-team/mini-go/rpc"
	"github.com/d7z-team/mini-go/stdlib/host/streamio"
)

// Filesystem is the host-neutral storage contract used by the os package.
type Filesystem interface {
	Open(name string, flag int, perm fs.FileMode) (File, error)
	Stat(name string) (fs.FileInfo, error)
	Lstat(name string) (fs.FileInfo, error)
	ReadDir(name string) ([]fs.DirEntry, error)
	Mkdir(name string, perm fs.FileMode) error
	MkdirAll(name string, perm fs.FileMode) error
	Remove(name string) error
	RemoveAll(name string) error
	Rename(oldName, newName string) error
	Readlink(name string) (string, error)
	Chtimes(name string, atime, mtime time.Time) error
	Getwd() (string, error)
	UserCacheDir() (string, error)
}

// File is the seekable directory-aware file shape required by the host adapter.
type File interface {
	io.Reader
	io.Writer
	io.ReaderAt
	io.WriterAt
	io.Seeker
	io.Closer
	Stat() (fs.FileInfo, error)
	ReadDir(count int) ([]fs.DirEntry, error)
}

type filesystemProviderBinding struct{ filesystemBackend Filesystem }

// NewFilesystemProvider exposes filesystem through the generated os RPC contract. The
// route owns exported file resources; the backend remains application-owned.
func NewFilesystemProvider(filesystemBackend Filesystem) (rpc.Provider, error) {
	if filesystemBackend == nil {
		return nil, errors.New("filesystem is required")
	}
	return NewOsFilesystemProvider(&filesystemProviderBinding{filesystemBackend: filesystemBackend})
}

func (binding *filesystemProviderBinding) Open(_ context.Context, name string, flag int64, perm uint32) (OsFileHandleHandler, OsOperationFault, error) {
	nativeFlag := int(flag)
	if int64(nativeFlag) != flag {
		return nil, operationFault(fs.ErrInvalid), nil
	}
	file, openErr := binding.filesystemBackend.Open(name, nativeFlag, fs.FileMode(perm))
	if openErr != nil {
		return nil, operationFault(openErr), nil
	}
	return &fileBinding{file: file}, OsOperationFault{}, nil
}

func (binding *filesystemProviderBinding) Stat(_ context.Context, name string, follow bool) (OsFileMetadata, OsOperationFault, error) {
	var info fs.FileInfo
	var err error
	if follow {
		info, err = binding.filesystemBackend.Stat(name)
	} else {
		info, err = binding.filesystemBackend.Lstat(name)
	}
	metadata, fault := fileInfoResult(info, err)
	return metadata, fault, nil
}

func (binding *filesystemProviderBinding) ReadDir(_ context.Context, name string) ([]OsFileMetadata, OsOperationFault, error) {
	entries, err := binding.filesystemBackend.ReadDir(name)
	if err != nil && entries == nil {
		return nil, operationFault(err), nil
	}
	metadata := directoryEntries(entries)
	sort.Slice(metadata, func(i, j int) bool { return metadata[i].Name < metadata[j].Name })
	return metadata, operationFault(err), nil
}

func (binding *filesystemProviderBinding) Mkdir(_ context.Context, name string, perm uint32) (OsOperationFault, error) {
	return operationFault(binding.filesystemBackend.Mkdir(name, fs.FileMode(perm))), nil
}

func removablePath(name string) bool {
	base := filepath.Base(name)
	return base != "." && base != ".." && !filepath.IsAbs(name) && strings.IndexByte(name, 0) < 0
}

func (binding *filesystemProviderBinding) MkdirAll(ctx context.Context, name string, perm uint32) (OsOperationFault, error) {
	if err := ctx.Err(); err != nil {
		return OsOperationFault{}, err
	}
	return operationFault(binding.filesystemBackend.MkdirAll(name, fs.FileMode(perm))), nil
}

func (binding *filesystemProviderBinding) RemoveAll(ctx context.Context, name string) (OsOperationFault, error) {
	if err := ctx.Err(); err != nil {
		return OsOperationFault{}, err
	}
	if name == "" {
		return OsOperationFault{}, nil
	}
	if !removablePath(name) {
		return operationFault(fs.ErrInvalid), nil
	}
	return operationFault(binding.filesystemBackend.RemoveAll(name)), nil
}

func (binding *filesystemProviderBinding) Remove(_ context.Context, name string) (OsOperationFault, error) {
	return operationFault(binding.filesystemBackend.Remove(name)), nil
}

func (binding *filesystemProviderBinding) Rename(_ context.Context, oldName, newName string) (OsOperationFault, error) {
	return operationFault(binding.filesystemBackend.Rename(oldName, newName)), nil
}

func (binding *filesystemProviderBinding) Readlink(_ context.Context, name string) (string, OsOperationFault, error) {
	value, err := binding.filesystemBackend.Readlink(name)
	return value, operationFault(err), nil
}

func (binding *filesystemProviderBinding) Chtimes(_ context.Context, name string, atimeSeconds, atimeNanoseconds, mtimeSeconds, mtimeNanoseconds int64) (OsOperationFault, error) {
	err := binding.filesystemBackend.Chtimes(name, time.Unix(atimeSeconds, atimeNanoseconds), time.Unix(mtimeSeconds, mtimeNanoseconds))
	return operationFault(err), nil
}

func (binding *filesystemProviderBinding) Getwd(context.Context) (string, OsOperationFault, error) {
	value, err := binding.filesystemBackend.Getwd()
	return value, operationFault(err), nil
}

func (binding *filesystemProviderBinding) UserCacheDir(context.Context) (string, OsOperationFault, error) {
	value, err := binding.filesystemBackend.UserCacheDir()
	return value, operationFault(err), nil
}

type fileBinding struct {
	mu           sync.Mutex
	file         File
	pending      *OsFileMetadata
	pendingErr   OsOperationFault
	releasePage  func()
	pageTooLarge bool
}

func (binding *fileBinding) clearPage() {
	if binding.releasePage != nil {
		binding.releasePage()
		binding.releasePage = nil
	}
	binding.pending = nil
	binding.pendingErr = OsOperationFault{}
	binding.pageTooLarge = false
}

const streamPathBytes = 128

var maxFileFault = OsOperationFault{
	Code: "unsupported", Op: "readdirent",
	Message: strings.Repeat("x", streamio.DiagnosticBytes), Path: strings.Repeat("x", streamPathBytes),
}

func fileFaultBudget(w *rpc.ValueEncoder) error {
	return WriteOsOperationFault(w, maxFileFault)
}

func streamFault(err error) OsOperationFault {
	fault := operationFault(err)
	fault.Message = streamio.Diagnostic(fault.Message)
	if len(fault.Path) > streamPathBytes {
		fault.Path = ""
	}
	return fault
}

func (binding *fileBinding) Read(ctx context.Context, size int64) ([]byte, OsOperationFault, error) {
	return binding.read(ctx, size, nil)
}

func (binding *fileBinding) ReadAt(ctx context.Context, size, offset int64) ([]byte, OsOperationFault, error) {
	return binding.read(ctx, size, &offset)
}

func (binding *fileBinding) read(ctx context.Context, size int64, offset *int64) ([]byte, OsOperationFault, error) {
	binding.mu.Lock()
	defer binding.mu.Unlock()
	if binding.file == nil {
		return nil, operationFault(fs.ErrClosed), nil
	}
	if size < 0 || offset != nil && *offset < 0 {
		return nil, operationFault(fs.ErrInvalid), nil
	}
	if size == 0 {
		return []byte{}, OsOperationFault{}, nil
	}
	limit, limitErr := streamio.Capacity(ctx, true, fileFaultBudget)
	if limitErr != nil {
		return nil, OsOperationFault{}, limitErr
	}
	data := make([]byte, min(size, int64(limit)))
	var n int
	var err error
	if offset == nil {
		n, err = binding.file.Read(data)
	} else {
		n, err = binding.file.ReadAt(data, *offset)
		if n < len(data) && err == nil {
			err = io.ErrUnexpectedEOF
		}
	}
	if n < 0 || n > len(data) {
		return nil, operationFault(fs.ErrInvalid), nil
	}
	return data[:n], streamFault(err), nil
}

func (binding *fileBinding) Write(ctx context.Context, data []byte) (int64, OsOperationFault, error) {
	return binding.write(ctx, data, nil)
}

func (binding *fileBinding) WriteAt(ctx context.Context, data []byte, offset int64) (int64, OsOperationFault, error) {
	return binding.write(ctx, data, &offset)
}

func (binding *fileBinding) write(ctx context.Context, data []byte, offset *int64) (int64, OsOperationFault, error) {
	binding.mu.Lock()
	defer binding.mu.Unlock()
	if binding.file == nil {
		return 0, operationFault(fs.ErrClosed), nil
	}
	var n int
	var err error
	if _, err = streamio.Capacity(ctx, false, fileFaultBudget); err != nil {
		return 0, OsOperationFault{}, err
	}
	if offset == nil {
		n, err = binding.file.Write(data)
	} else {
		n, err = binding.file.WriteAt(data, *offset)
	}
	if n < 0 || n > len(data) {
		return 0, operationFault(fs.ErrInvalid), nil
	}
	return int64(n), streamFault(err), nil
}

func (binding *fileBinding) Seek(_ context.Context, offset, whence int64) (int64, OsOperationFault, error) {
	binding.mu.Lock()
	defer binding.mu.Unlock()
	if binding.file == nil {
		return 0, operationFault(fs.ErrClosed), nil
	}
	nativeWhence := int(whence)
	if int64(nativeWhence) != whence {
		return 0, operationFault(fs.ErrInvalid), nil
	}
	position, err := binding.file.Seek(offset, nativeWhence)
	if err == nil {
		binding.clearPage()
	}
	return position, operationFault(err), nil
}

func (binding *fileBinding) Stat(context.Context) (OsFileMetadata, OsOperationFault, error) {
	binding.mu.Lock()
	defer binding.mu.Unlock()
	if binding.file == nil {
		return OsFileMetadata{}, operationFault(fs.ErrClosed), nil
	}
	info, err := binding.file.Stat()
	metadata, fault := fileInfoResult(info, err)
	return metadata, fault, nil
}

// retainPage keeps the first unreported entry and its deferred error together.
// A backend item that cannot be retained stops this cursor until a seek.
func (binding *fileBinding) retainPage(ctx context.Context, schema *rpc.Schema) {
	if binding.releasePage != nil {
		return
	}
	held := schema.Encoder(2)
	if WriteOsFileMetadata(held, *binding.pending) == nil &&
		WriteOsOperationFault(held, binding.pendingErr) == nil &&
		held.Err() == nil && held.EncodedSize() <= streamio.Chunk {
		binding.releasePage, _ = rpc.RetainBytes(ctx, held.EncodedSize())
	}
	if binding.releasePage == nil {
		binding.clearPage()
		binding.pageTooLarge = true
	}
}

func (binding *fileBinding) ReadDir(ctx context.Context, count int64) ([]OsFileMetadata, OsOperationFault, error) {
	binding.mu.Lock()
	defer binding.mu.Unlock()
	if binding.file == nil {
		return nil, operationFault(fs.ErrClosed), nil
	}
	if count <= 0 || binding.pageTooLarge {
		return nil, OsOperationFault{}, streamio.ErrCapacity
	}
	schema, err := rpc.CallSchema(ctx)
	if err != nil {
		return nil, OsOperationFault{}, err
	}
	limits := rpc.ReplyLimits(ctx)
	w := schema.Encoder(2)
	if fileFaultBudget(w) != nil || !w.Begin("[]std.os.v1.fileMetadata", rpc.ValueSlice) {
		return nil, OsOperationFault{}, streamio.ErrCapacity
	}
	count = min(count, 256)
	w.Uint(uint64(count))
	if w.EncodedSize() >= limits.MaxMessageBytes {
		return nil, OsOperationFault{}, streamio.ErrCapacity
	}
	entries := make([]OsFileMetadata, 0, count)
	for int64(len(entries)) < count {
		if err := ctx.Err(); err != nil {
			return nil, OsOperationFault{}, err
		}
		if binding.pending == nil && binding.pendingErr.Code == "" {
			page, readErr := binding.file.ReadDir(1)
			binding.pendingErr = streamFault(readErr)
			values := directoryEntries(page)
			if len(values) > 0 {
				binding.pending = &values[0]
			} else if readErr == nil {
				binding.pendingErr = OsOperationFault{Code: "eof"}
			}
		}
		if item := binding.pending; item != nil {
			if WriteOsFileMetadata(w, *item) != nil || w.Err() != nil || w.EncodedSize() > limits.MaxMessageBytes {
				binding.retainPage(ctx, schema)
				if len(entries) == 0 {
					return nil, OsOperationFault{}, streamio.ErrCapacity
				}
				break
			}
			entries = append(entries, *item)
			binding.pending = nil
			if binding.releasePage != nil {
				binding.releasePage()
				binding.releasePage = nil
			}
		}
		if binding.pendingErr.Code != "" {
			if len(entries) > 0 && binding.pendingErr.Code == "eof" {
				binding.pendingErr = OsOperationFault{Code: "eof"}
				break
			}
			fault := binding.pendingErr
			binding.pendingErr = OsOperationFault{}
			return entries, fault, nil
		}
	}
	return entries, OsOperationFault{}, nil
}

func (binding *fileBinding) Close(context.Context) error {
	if binding == nil {
		return nil
	}
	binding.mu.Lock()
	defer binding.mu.Unlock()
	if binding.file == nil {
		return nil
	}
	file := binding.file
	binding.file = nil
	binding.clearPage()
	return file.Close()
}

func fileInfoResult(info fs.FileInfo, err error) (OsFileMetadata, OsOperationFault) {
	if err != nil || info == nil {
		if err == nil {
			err = errors.New("filesystem returned nil file info")
		}
		return OsFileMetadata{}, operationFault(err)
	}
	return fileInfoValue(info), OsOperationFault{}
}

func directoryEntries(entries []fs.DirEntry) []OsFileMetadata {
	values := make([]OsFileMetadata, 0, len(entries))
	for _, entry := range entries {
		if entry == nil {
			continue
		}
		info, err := entry.Info()
		metadata, fault := fileInfoResult(info, err)
		if fault.Code != "" {
			fault.Message = streamio.Diagnostic(fault.Message)
			metadata = OsFileMetadata{Name: entry.Name(), Directory: entry.IsDir(), Mode: uint32(entry.Type()), InfoFault: &fault}
		}
		values = append(values, metadata)
	}
	return values
}

func fileInfoValue(info fs.FileInfo) OsFileMetadata {
	if info == nil {
		return OsFileMetadata{}
	}
	return OsFileMetadata{
		Name: info.Name(), Size: info.Size(), Mode: uint32(info.Mode()),
		ModifiedSeconds: info.ModTime().Unix(), ModifiedNanoseconds: int64(info.ModTime().Nanosecond()),
		Directory: info.IsDir(),
	}
}

func operationFault(err error) OsOperationFault {
	if err == nil {
		return OsOperationFault{}
	}
	var fault OsOperationFault
	var pathErr *fs.PathError
	var linkErr *os.LinkError
	for {
		switch {
		case errors.As(err, &pathErr):
			if fault.Op == "" {
				switch pathErr.Op {
				case "open", "read", "write", "readat", "writeat", "stat", "lstat", "mkdir", "remove", "RemoveAll", "readdir", "readdirent", "readlink", "seek", "chtimes":
					fault.Op = pathErr.Op
				}
			}
			if fault.Path == "" && !filepath.IsAbs(pathErr.Path) {
				fault.Path = pathErr.Path
			}
			err = pathErr.Err
		case errors.As(err, &linkErr):
			err = linkErr.Err
		default:
			fault.Code, fault.Message = operationError(err)
			return fault
		}
	}
}

func operationError(err error) (string, string) {
	switch {
	case errors.Is(err, errors.ErrUnsupported):
		return "unsupported", err.Error()
	case errors.Is(err, fs.ErrInvalid):
		return "invalid", err.Error()
	case errors.Is(err, fs.ErrPermission):
		return "permission", err.Error()
	case errors.Is(err, fs.ErrExist):
		return "exist", err.Error()
	case errors.Is(err, fs.ErrNotExist):
		return "not_exist", err.Error()
	case errors.Is(err, fs.ErrClosed):
		return "closed", err.Error()
	case errors.Is(err, io.EOF):
		return "eof", err.Error()
	default:
		return "io", fmt.Sprint(err)
	}
}
