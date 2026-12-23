package workspace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"path"
	"strings"

	"github.com/d7z-team/mini-go/compiler/source"
)

// DiscoverSourceTree maps .mgo sources and resources below one module path.
func DiscoverSourceTree(fsys fs.FS, root, modulePath string) (SourceSet, error) {
	return DiscoverSourceTreeWithLimits(fsys, root, modulePath, Limits{})
}

// DiscoverSourceTreeWithLimits applies input limits before taking the snapshot.
func DiscoverSourceTreeWithLimits(fsys fs.FS, root, modulePath string, limits Limits) (SourceSet, error) {
	budget := sourceTreeBudget{limits: limits.Normalized()}
	return budget.discover(context.Background(), fsys, root, modulePath)
}

type sourceTreeBudget struct {
	limits                                      Limits
	embedOnly                                   bool
	files, packages, sourceBytes, resourceBytes int
}

func (b *sourceTreeBudget) discover(ctx context.Context, fsys fs.FS, root, modulePath string) (SourceSet, error) {
	if fsys == nil {
		return nil, errors.New("nil source filesystem")
	}
	root, err := normalizeFSRoot(root)
	if err != nil {
		return nil, err
	}
	modulePath, err = normalizeModulePath(modulePath)
	if err != nil {
		return nil, err
	}
	tree, err := fs.Sub(fsys, root)
	if err != nil {
		return nil, fmt.Errorf("open source root %q: %w", root, err)
	}
	var files []TreeFile
	directories := make(map[string]struct{})
	patterns := make(map[string][]string)
	load := func(name string, class packageFileClass) error {
		if b.files == b.limits.MaxFiles {
			return fmt.Errorf("source tree file limit exceeded: max %d", b.limits.MaxFiles)
		}
		if class.discoverPackage {
			dir := path.Dir(name)
			if _, found := directories[dir]; !found {
				if b.packages == b.limits.MaxPackages {
					return fmt.Errorf("source tree package limit exceeded: max %d", b.limits.MaxPackages)
				}
				b.packages++
				directories[dir] = struct{}{}
			}
		}
		budget := b.limits.MaxResourceBytes - b.resourceBytes
		if class.source {
			budget = min(b.limits.MaxSourceBytes, b.limits.MaxTotalSourceBytes-b.sourceBytes)
		}
		data, err := ReadSourceFile(tree, name, budget)
		if err != nil {
			return fmt.Errorf("read source %q: %w", name, err)
		}
		if class.source {
			if b.embedOnly && class.discoverPackage {
				if list := FileEmbedPatterns(source.File{Path: name, Text: string(data)}); len(list) != 0 {
					dir := path.Dir(name)
					patterns[dir] = append(patterns[dir], list...)
				}
			}
			b.sourceBytes += len(data)
		} else {
			b.resourceBytes += len(data)
		}
		b.files++
		files = append(files, TreeFile{Path: name, Data: data})
		return nil
	}
	err = walkTree(ctx, tree, nil, func(name string) error {
		class := classifyPackageFile(name)
		if !class.resource || b.embedOnly && !class.discoverPackage {
			return nil
		}
		return load(name, class)
	})
	if err != nil {
		return nil, err
	}
	err = walkEmbeddedFiles(tree, patterns, func(name string) error {
		if classifyPackageFile(name).discoverPackage {
			return nil // Source contents are already in the snapshot.
		}
		return load(name, packageFileClass{resource: true})
	})
	if err != nil {
		return nil, err
	}
	return newTreeSourceSet(modulePath, files, true)
}

// ReadSourceFile reads one regular file without reading beyond its budget by
// more than one byte. Zero allows an empty file.
func ReadSourceFile(fsys fs.FS, name string, maxBytes int) ([]byte, error) {
	if maxBytes < 0 {
		return nil, errors.New("invalid source byte limit")
	}
	file, err := fsys.Open(name)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > int64(maxBytes) {
		if err == nil {
			err = fmt.Errorf("source file is not regular or exceeds %d bytes", maxBytes)
		}
		return nil, errors.Join(err, file.Close())
	}
	var input io.Reader = file
	if maxBytes < math.MaxInt {
		input = io.LimitReader(file, int64(maxBytes)+1)
	}
	data, readErr := io.ReadAll(input)
	closeErr := file.Close()
	if len(data) > maxBytes {
		return nil, fmt.Errorf("source file byte limit exceeded: max %d", maxBytes)
	}
	return data, errors.Join(readErr, closeErr)
}

func normalizeFSRoot(root string) (string, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		return ".", nil
	}
	if root != "." && !fs.ValidPath(root) {
		return "", fmt.Errorf("invalid filesystem root %q", root)
	}
	return root, nil
}

// All directory scans apply the same regular-file and metadata boundaries.
func walkTree(ctx context.Context, fsys fs.FS, descend func(string) bool, visit func(string) error) error {
	return fs.WalkDir(fsys, ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return walkErr
		}
		if name == "." {
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if entry.IsDir() {
			if descend != nil && !descend(name) {
				return fs.SkipDir
			}
			switch entry.Name() {
			case ".git", ".hg", ".svn", ".bzr":
				return fs.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		return visit(name)
	})
}
