package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

type atomicFile struct {
	path string
	data []byte
	mode fs.FileMode
}

type preparedAtomicFile struct {
	atomicFile
	temporary string
	existed   bool
	oldData   []byte
	oldMode   fs.FileMode
}

func writeFileAtomically(path string, data []byte, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	name, err := prepareAtomicFile(atomicFile{path: path, data: data, mode: mode})
	if err != nil {
		return err
	}
	defer os.Remove(name)
	return os.Rename(name, path)
}

func prepareAtomicFile(file atomicFile) (name string, err error) {
	temporary, err := os.CreateTemp(filepath.Dir(file.path), ".mini-go-write-*.tmp")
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
	if err := temporary.Chmod(file.mode.Perm()); err != nil {
		return name, err
	}
	if _, err := temporary.Write(file.data); err != nil {
		return name, err
	}
	if err := temporary.Sync(); err != nil {
		return name, err
	}
	return name, temporary.Close()
}

func writeFilesAtomically(files []atomicFile) error {
	seen := make(map[string]struct{}, len(files))
	prepared := make([]preparedAtomicFile, 0, len(files))
	defer func() {
		for _, file := range prepared {
			if file.temporary != "" {
				_ = os.Remove(file.temporary)
			}
		}
	}()
	for index, file := range files {
		dir, err := filepath.Abs(filepath.Dir(file.path))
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
		file.path = filepath.Join(dir, filepath.Base(file.path))
		if _, duplicate := seen[file.path]; duplicate {
			return fmt.Errorf("duplicate output path %q", file.path)
		}
		seen[file.path] = struct{}{}
		item := preparedAtomicFile{atomicFile: file}
		if info, err := os.Lstat(file.path); err == nil {
			if !info.Mode().IsRegular() {
				return fmt.Errorf("output %q is not a regular file", file.path)
			}
			item.existed = true
			item.oldMode = info.Mode().Perm()
			// Only a later rename can require restoration of this file.
			if index+1 < len(files) {
				item.oldData, err = os.ReadFile(file.path)
				if err != nil {
					return err
				}
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		temporary, err := prepareAtomicFile(file)
		if err != nil {
			return err
		}
		item.temporary = temporary
		prepared = append(prepared, item)
	}
	return commitAtomicFiles(prepared)
}

// commitAtomicFiles restores already replaced destinations if a later rename fails.
func commitAtomicFiles(prepared []preparedAtomicFile) error {
	for index := range prepared {
		if err := os.Rename(prepared[index].temporary, prepared[index].path); err != nil {
			var rollbackErr error
			for rollback := index - 1; rollback >= 0; rollback-- {
				old := prepared[rollback]
				if old.existed {
					rollbackErr = errors.Join(rollbackErr, writeFileAtomically(old.path, old.oldData, old.oldMode))
				} else {
					rollbackErr = errors.Join(rollbackErr, os.Remove(old.path))
				}
			}
			return errors.Join(err, rollbackErr)
		}
		prepared[index].temporary = ""
	}
	return nil
}
