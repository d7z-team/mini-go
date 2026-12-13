package oshost

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"time"
)

// MemoryFilesystem stores byte-named entries under a single logical root.
// Names belong to directory entries. Open files retain the node itself.
type MemoryFilesystem struct {
	mu   sync.RWMutex
	root *memoryNode
}

type memoryNode struct {
	children map[string]*memoryNode
	names    []string // Sorted on demand, shared by all open directory handles.
	data     []byte
	mode     fs.FileMode
	modified time.Time
}

func memoryDirectory(perm fs.FileMode) *memoryNode {
	return &memoryNode{mode: fs.ModeDir | perm.Perm(), children: make(map[string]*memoryNode)}
}

func NewMemoryFilesystem(files map[string][]byte) (*MemoryFilesystem, error) {
	m := &MemoryFilesystem{root: memoryDirectory(0o777)}
	for name, data := range files {
		i := strings.LastIndexByte(name, '/')
		if i >= 0 {
			if err := m.MkdirAll(name[:i+1], 0o777); err != nil {
				return nil, err
			}
		}
		f, err := m.Open(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o666)
		if err != nil {
			return nil, err
		}
		if _, err = f.Write(data); err != nil {
			return nil, err
		}
		if err = f.Close(); err != nil {
			return nil, err
		}
	}
	return m, nil
}

type memoryEntryPath struct {
	parent, node *memoryNode
	name         string
}

// walk resolves each component before processing the next one, including "..".
// A missing final component is returned with its parent for creation.
func (m *MemoryFilesystem) walk(name string, mkdir *fs.FileMode, exclude *memoryNode) (memoryEntryPath, error) {
	if name == "" {
		return memoryEntryPath{}, fs.ErrNotExist
	}
	if name[0] == '/' || strings.IndexByte(name, 0) >= 0 {
		return memoryEntryPath{}, fs.ErrInvalid
	}
	stack := []memoryEntryPath{{node: m.root, name: "."}}
	for start := 0; start < len(name); {
		end := start
		for end < len(name) && name[end] != '/' {
			end++
		}
		part := name[start:end]
		start = end + 1
		parent := stack[len(stack)-1].node
		if parent == nil {
			return memoryEntryPath{}, fs.ErrNotExist
		}
		switch part {
		case "", ".":
			continue
		case "..":
			if len(stack) == 1 {
				return memoryEntryPath{}, fs.ErrPermission
			}
			stack = stack[:len(stack)-1]
		default:
			node := parent.children[part]
			if node == nil && mkdir != nil {
				node = memoryDirectory(*mkdir)
				parent.setChild(part, node)
			}
			if node != nil && !node.mode.IsDir() && (mkdir != nil || end < len(name)) {
				if mkdir != nil {
					return memoryEntryPath{}, &fs.PathError{Op: "mkdir", Path: name[:end], Err: errNotDirectory}
				}
				return memoryEntryPath{}, errNotDirectory
			}
			stack = append(stack, memoryEntryPath{parent: parent, name: part, node: node})
		}
	}
	entry := stack[len(stack)-1]
	if exclude != nil {
		for _, ancestor := range stack[:len(stack)-1] {
			if ancestor.node == exclude {
				return memoryEntryPath{}, fs.ErrInvalid
			}
		}
	}
	return entry, nil
}

var errNotDirectory = errors.New("not a directory")

func (m *MemoryFilesystem) Open(name string, flag int, perm fs.FileMode) (File, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, err := m.walk(name, nil, nil)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	node := entry.node
	switch {
	case node == nil:
		if flag&os.O_CREATE == 0 || strings.HasSuffix(name, "/") {
			return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
		}
		node = &memoryNode{mode: perm.Perm(), modified: time.Unix(0, 0)}
		entry.parent.setChild(entry.name, node)
	case flag&os.O_CREATE != 0 && flag&os.O_EXCL != 0:
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrExist}
	case node.mode.IsDir() && flag&3 != os.O_RDONLY:
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
	case flag&os.O_TRUNC != 0 && flag&3 != os.O_RDONLY:
		node.data = nil
	}
	return &memoryFile{filesystem: m, node: node, name: name, flag: flag}, nil
}

func (m *MemoryFilesystem) Stat(name string) (fs.FileInfo, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	entry, err := m.walk(name, nil, nil)
	if err != nil {
		return nil, err
	}
	if entry.node == nil {
		return nil, fs.ErrNotExist
	}
	return memoryInfoFor(name, entry.node), nil
}

func (m *MemoryFilesystem) Lstat(name string) (fs.FileInfo, error) { return m.Stat(name) }

func (n *memoryNode) setChild(name string, child *memoryNode) {
	n.names = nil
	if child == nil {
		delete(n.children, name)
	} else {
		n.children[name] = child
	}
}

func (m *MemoryFilesystem) ReadDir(name string) ([]fs.DirEntry, error) {
	f, err := m.Open(name, os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.ReadDir(-1)
}

func (m *MemoryFilesystem) Mkdir(name string, perm fs.FileMode) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, err := m.walk(name, nil, nil)
	if err != nil {
		return err
	}
	if entry.node != nil {
		return fs.ErrExist
	}
	entry.parent.setChild(entry.name, memoryDirectory(perm))
	return nil
}

func (m *MemoryFilesystem) MkdirAll(name string, perm fs.FileMode) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, err := m.walk(name, &perm, nil)
	return err
}

func (m *MemoryFilesystem) Remove(name string) error { return m.remove(name, false) }

func (m *MemoryFilesystem) RemoveAll(name string) error { return m.remove(name, true) }

func (m *MemoryFilesystem) remove(name string, all bool) error {
	if all && name == "" {
		return nil
	}
	if !removablePath(name) {
		return fs.ErrInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, err := m.walk(name, nil, nil)
	if err == nil && entry.node == nil {
		err = fs.ErrNotExist
	}
	if all && errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if entry.parent == nil {
		return fs.ErrInvalid
	}
	if !all && len(entry.node.children) > 0 {
		return errors.New("directory not empty")
	}
	entry.parent.setChild(entry.name, nil)
	if all {
		// Unlink descendants too, including those held by open directories.
		pending := []*memoryNode{entry.node}
		for len(pending) > 0 {
			node := pending[len(pending)-1]
			pending = pending[:len(pending)-1]
			for _, child := range node.children {
				if len(child.children) > 0 {
					pending = append(pending, child)
				}
			}
			clear(node.children)
			node.names = nil
		}
	}
	return nil
}

func (m *MemoryFilesystem) Rename(oldName, newName string) error {
	if !removablePath(oldName) || !removablePath(newName) {
		return fs.ErrInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	from, err := m.walk(oldName, nil, nil)
	if err != nil {
		return err
	}
	if from.node == nil {
		return fs.ErrNotExist
	}
	to, err := m.walk(newName, nil, from.node)
	if err != nil {
		return err
	}
	if from.parent == nil || to.parent == nil || to.node == nil && strings.HasSuffix(newName, "/") {
		return fs.ErrInvalid
	}
	if to.node == from.node {
		return nil
	}
	if to.node != nil && (to.node.mode.IsDir() || from.node.mode.IsDir()) {
		return fs.ErrExist
	}
	to.parent.setChild(to.name, from.node)
	from.parent.setChild(from.name, nil)
	return nil
}

func (m *MemoryFilesystem) Readlink(name string) (string, error) {
	if _, err := m.Stat(name); err != nil {
		return "", err
	}
	return "", fs.ErrInvalid
}

func (m *MemoryFilesystem) Chtimes(name string, _, mtime time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, err := m.walk(name, nil, nil)
	if err != nil {
		return err
	}
	if entry.node == nil {
		return fs.ErrNotExist
	}
	if !mtime.IsZero() {
		entry.node.modified = mtime
	}
	return nil
}

func (*MemoryFilesystem) Getwd() (string, error) { return ".", nil }

func (*MemoryFilesystem) UserCacheDir() (string, error) { return ".cache", nil }

type memoryFile struct {
	node       *memoryNode
	filesystem *MemoryFilesystem
	name       string
	flag       int
	offset     int64
	closed     bool
	lastName   string
}

func (file *memoryFile) Read(buffer []byte) (int, error) {
	file.filesystem.mu.Lock()
	defer file.filesystem.mu.Unlock()
	count, err := file.readAt(buffer, file.offset)
	file.offset += int64(count)
	if count > 0 && err == io.EOF {
		err = nil
	}
	return count, err
}

func (file *memoryFile) ReadAt(buffer []byte, offset int64) (int, error) {
	file.filesystem.mu.RLock()
	defer file.filesystem.mu.RUnlock()
	return file.readAt(buffer, offset)
}

// readAt and writeAt require the filesystem lock and leave the file cursor unchanged.
func (file *memoryFile) readAt(buffer []byte, offset int64) (int, error) {
	if file.closed {
		return 0, fs.ErrClosed
	}
	if offset < 0 {
		return 0, fs.ErrInvalid
	}
	node := file.node
	if node.mode.IsDir() || file.flag&3 == os.O_WRONLY {
		return 0, fs.ErrPermission
	}
	if len(buffer) == 0 {
		return 0, nil
	}
	if offset >= int64(len(node.data)) {
		return 0, io.EOF
	}
	count := copy(buffer, node.data[offset:])
	if count < len(buffer) {
		return count, io.EOF
	}
	return count, nil
}

func (file *memoryFile) Write(data []byte) (int, error) {
	file.filesystem.mu.Lock()
	defer file.filesystem.mu.Unlock()
	offset := file.offset
	if node := file.node; node != nil && file.flag&os.O_APPEND != 0 {
		offset = int64(len(node.data))
	}
	count, err := file.writeAt(data, offset)
	if err == nil {
		file.offset = offset + int64(count)
	}
	return count, err
}

func (file *memoryFile) WriteAt(data []byte, offset int64) (int, error) {
	file.filesystem.mu.Lock()
	defer file.filesystem.mu.Unlock()
	if file.flag&os.O_APPEND != 0 {
		return 0, errors.New("os: invalid use of WriteAt on file opened with O_APPEND")
	}
	return file.writeAt(data, offset)
}

func (file *memoryFile) writeAt(data []byte, offset int64) (int, error) {
	if file.closed {
		return 0, fs.ErrClosed
	}
	if offset < 0 || offset > int64(int(^uint(0)>>1))-int64(len(data)) {
		return 0, fs.ErrInvalid
	}
	node := file.node
	if node.mode.IsDir() || file.flag&3 == os.O_RDONLY {
		return 0, fs.ErrPermission
	}
	if len(data) == 0 {
		return 0, nil
	}
	end := offset + int64(len(data))
	if end > int64(len(node.data)) {
		node.data = append(node.data, make([]byte, int(end)-len(node.data))...)
	}
	copy(node.data[offset:end], data)
	return len(data), nil
}

func (file *memoryFile) Seek(offset int64, whence int) (int64, error) {
	file.filesystem.mu.Lock()
	defer file.filesystem.mu.Unlock()
	if file.closed {
		return 0, fs.ErrClosed
	}
	node := file.node
	if node.mode.IsDir() {
		return 0, fs.ErrInvalid
	}
	position := offset
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		position += file.offset
	case io.SeekEnd:
		position += int64(len(node.data))
	default:
		return 0, fs.ErrInvalid
	}
	if position < 0 {
		return 0, fs.ErrInvalid
	}
	file.offset = position
	return position, nil
}

func (file *memoryFile) Close() error {
	file.filesystem.mu.Lock()
	defer file.filesystem.mu.Unlock()
	if file.closed {
		return fs.ErrClosed
	}
	file.closed = true
	file.node = nil
	file.lastName = ""
	return nil
}

func (file *memoryFile) Stat() (fs.FileInfo, error) {
	file.filesystem.mu.RLock()
	defer file.filesystem.mu.RUnlock()
	if file.closed {
		return nil, fs.ErrClosed
	}
	node := file.node
	return memoryInfoFor(file.name, node), nil
}

func (file *memoryFile) ReadDir(count int) ([]fs.DirEntry, error) {
	file.filesystem.mu.Lock()
	defer file.filesystem.mu.Unlock()
	if file.closed {
		return nil, fs.ErrClosed
	}
	node := file.node
	if !node.mode.IsDir() {
		return nil, errNotDirectory
	}
	if node.names == nil {
		node.names = make([]string, 0, len(node.children))
		for name := range node.children {
			node.names = append(node.names, name)
		}
		slices.Sort(node.names)
	}
	names := node.names
	// Resume strictly after the last name, even if it has been unlinked.
	if file.lastName != "" {
		start, found := slices.BinarySearch(names, file.lastName)
		if found {
			start++
		}
		names = names[start:]
	}
	if count > 0 {
		if len(names) == 0 {
			return []fs.DirEntry{}, io.EOF
		}
		names = names[:min(count, len(names))]
	}
	entries := make([]fs.DirEntry, len(names))
	for i, name := range names {
		entries[i] = memoryEntry{memoryInfoFor(name, node.children[name])}
		file.lastName = name
	}
	return entries, nil
}

type memoryInfo struct {
	name     string
	size     int64
	mode     fs.FileMode
	modified time.Time
}

func memoryInfoFor(name string, node *memoryNode) memoryInfo {
	size := int64(len(node.data))
	if node.mode.IsDir() {
		size = 0
	}
	return memoryInfo{name: path.Base(name), size: size, mode: node.mode, modified: node.modified}
}

func (info memoryInfo) Name() string { return info.name }

func (info memoryInfo) Size() int64 { return info.size }

func (info memoryInfo) Mode() fs.FileMode { return info.mode }

func (info memoryInfo) ModTime() time.Time { return info.modified }

func (info memoryInfo) IsDir() bool { return info.mode.IsDir() }

func (info memoryInfo) Sys() any { return nil }

type memoryEntry struct{ info memoryInfo }

func (entry memoryEntry) Name() string { return entry.info.Name() }

func (entry memoryEntry) IsDir() bool { return entry.info.IsDir() }

func (entry memoryEntry) Type() fs.FileMode { return entry.info.Mode().Type() }

func (entry memoryEntry) Info() (fs.FileInfo, error) { return entry.info, nil }
