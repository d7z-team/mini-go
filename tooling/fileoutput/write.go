// Package fileoutput publishes command output files with same-directory renames.
package fileoutput

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// File holds a destination and its contents.
type File struct {
	Path string
	Data []byte
}

type preparedFile struct {
	File
	temporary string
	existed   bool
	oldData   []byte
	oldMode   fs.FileMode
}

// Write replaces a single file, creating missing parent directories.
func Write(path string, data []byte, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	name, err := prepare(File{Path: path, Data: data}, mode)
	if err != nil {
		return err
	}
	defer os.Remove(name)
	return os.Rename(name, path)
}

func prepare(file File, mode fs.FileMode) (name string, err error) {
	temporary, err := os.CreateTemp(filepath.Dir(file.Path), ".mini-go-write-*.tmp")
	if err != nil {
		return "", err
	}
	name = temporary.Name()
	defer func() {
		if err != nil {
			_ = temporary.Close()
			_ = os.Remove(name)
		}
	}()
	if err := temporary.Chmod(mode.Perm()); err != nil {
		return name, err
	}
	if _, err := temporary.Write(file.Data); err != nil {
		return name, err
	}
	if err := temporary.Sync(); err != nil {
		return name, err
	}
	return name, temporary.Close()
}

// WriteBatch stages changed outputs and restores earlier destinations if a rename fails.
func WriteBatch(mode fs.FileMode, files ...File) error {
	seen := make(map[string]struct{}, len(files))
	prepared := make([]preparedFile, 0, len(files))
	defer func() {
		for _, file := range prepared {
			if file.temporary != "" {
				_ = os.Remove(file.temporary)
			}
		}
	}()
	for index, file := range files {
		dir, err := filepath.Abs(filepath.Dir(file.Path))
		if err != nil {
			return err
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		dir, err = filepath.EvalSymlinks(dir)
		if err != nil {
			return err
		}
		file.Path = filepath.Join(dir, filepath.Base(file.Path))
		if _, duplicate := seen[file.Path]; duplicate {
			return fmt.Errorf("duplicate output path %q", file.Path)
		}
		seen[file.Path] = struct{}{}
		item := preparedFile{File: file}
		if info, err := os.Lstat(file.Path); err == nil {
			if !info.Mode().IsRegular() {
				return fmt.Errorf("output %q is not a regular file", file.Path)
			}
			item.existed = true
			item.oldMode = info.Mode().Perm()
			// The last output never needs a rollback copy.
			compare := info.Size() == int64(len(file.Data)) && item.oldMode == mode.Perm()
			if compare || index+1 < len(files) {
				item.oldData, err = os.ReadFile(file.Path)
				if err != nil {
					return err
				}
				if compare && bytes.Equal(item.oldData, file.Data) {
					continue
				}
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		temporary, err := prepare(file, mode)
		if err != nil {
			return err
		}
		item.temporary = temporary
		prepared = append(prepared, item)
	}
	return commit(prepared)
}

func commit(prepared []preparedFile) error {
	for index := range prepared {
		if err := os.Rename(prepared[index].temporary, prepared[index].Path); err != nil {
			var rollbackErr error
			for rollback := index - 1; rollback >= 0; rollback-- {
				old := prepared[rollback]
				if old.existed {
					rollbackErr = errors.Join(rollbackErr, Write(old.Path, old.oldData, old.oldMode))
				} else {
					rollbackErr = errors.Join(rollbackErr, os.Remove(old.Path))
				}
			}
			return errors.Join(err, rollbackErr)
		}
		prepared[index].temporary = ""
	}
	return nil
}
