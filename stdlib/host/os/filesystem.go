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
	mu   sync.Mutex
	file File
}

func (binding *fileBinding) Read(_ context.Context, size int64) ([]byte, OsOperationFault, error) {
	return binding.read(size, nil)
}

func (binding *fileBinding) ReadAt(_ context.Context, size, offset int64) ([]byte, OsOperationFault, error) {
	return binding.read(size, &offset)
}

func (binding *fileBinding) read(size int64, offset *int64) ([]byte, OsOperationFault, error) {
	binding.mu.Lock()
	defer binding.mu.Unlock()
	if binding.file == nil {
		return nil, operationFault(fs.ErrClosed), nil
	}
	if size < 0 || size > 64<<20 || offset != nil && *offset < 0 {
		return nil, operationFault(fs.ErrInvalid), nil
	}
	data := make([]byte, int(size))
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
	return data[:n], operationFault(err), nil
}

func (binding *fileBinding) Write(_ context.Context, data []byte) (int64, OsOperationFault, error) {
	return binding.write(data, nil)
}

func (binding *fileBinding) WriteAt(_ context.Context, data []byte, offset int64) (int64, OsOperationFault, error) {
	return binding.write(data, &offset)
}

func (binding *fileBinding) write(data []byte, offset *int64) (int64, OsOperationFault, error) {
	binding.mu.Lock()
	defer binding.mu.Unlock()
	if binding.file == nil {
		return 0, operationFault(fs.ErrClosed), nil
	}
	var n int
	var err error
	if offset == nil {
		n, err = binding.file.Write(data)
	} else {
		n, err = binding.file.WriteAt(data, *offset)
	}
	if n < 0 || n > len(data) {
		return 0, operationFault(fs.ErrInvalid), nil
	}
	return int64(n), operationFault(err), nil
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

func (binding *fileBinding) ReadDir(_ context.Context, count int64) ([]OsFileMetadata, OsOperationFault, error) {
	binding.mu.Lock()
	defer binding.mu.Unlock()
	if binding.file == nil {
		return nil, operationFault(fs.ErrClosed), nil
	}
	if count <= 0 {
		count = 0
	}
	nativeCount := int(count)
	if int64(nativeCount) != count {
		return nil, operationFault(fs.ErrInvalid), nil
	}
	entries, readErr := binding.file.ReadDir(nativeCount)
	if count <= 0 && errors.Is(readErr, io.EOF) {
		readErr = nil
	}
	if count > 0 && len(entries) == 0 && readErr == nil {
		readErr = io.EOF
	}
	return directoryEntries(entries), operationFault(readErr), nil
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
