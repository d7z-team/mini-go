package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

type sourceDigest struct {
	path string
	hash [sha256.Size]byte
}

func readSourceManifest(path, extension string) ([]sourceDigest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var files []sourceDigest
	seen := make(map[string]bool)
	for line := range strings.Lines(string(data)) {
		hash, name, ok := strings.Cut(strings.TrimSpace(line), "  ")
		if !ok || len(hash) != sha256.Size*2 || !fs.ValidPath(name) || strings.ContainsAny(name, "\\:") ||
			!strings.HasSuffix(name, extension) || strings.HasSuffix(name, "_test"+extension) || seen[name] {
			return nil, fmt.Errorf("%s: invalid managed file %q", path, line)
		}
		file := sourceDigest{path: name}
		if _, err := hex.Decode(file.hash[:], []byte(hash)); err != nil {
			return nil, fmt.Errorf("%s: invalid checksum for %s: %w", path, name, err)
		}
		files = append(files, file)
		seen[name] = true
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("%s: empty source manifest", path)
	}
	return files, nil
}

// syncStandardLibrary prepares the whole portable source selection before
// publishing any files. Only paths tracked by the output manifest are retired.
func syncStandardLibrary() error {
	if runtime.Version() != goVersion {
		return fmt.Errorf("stdlib-sync requires %s, got %s", goVersion, runtime.Version())
	}
	const base = "stdlib/upstream/"
	plan, err := readSourceManifest(base+goVersion+".sha256", ".go")
	if err != nil {
		return err
	}
	goRoot, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		return fmt.Errorf("locate Go sources: %w", err)
	}
	root := strings.TrimSpace(string(goRoot))
	license, err := os.ReadFile(filepath.Join(root, "LICENSE"))
	if err != nil {
		return err
	}
	stage, err := os.MkdirTemp("", "mini-go-stdlib-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	paths := make([]string, 0, len(plan))
	seen := make(map[string]bool, len(plan))
	for _, file := range plan {
		name := file.path
		b, err := os.ReadFile(filepath.Join(root, "src", name))
		if err != nil {
			return err
		}
		if sha256.Sum256(b) != file.hash {
			return fmt.Errorf("Go source checksum mismatch: %s", name)
		}
		out := strings.TrimSuffix(standardSourcePath(name), ".go") + ".mgo"
		if seen[out] {
			return fmt.Errorf("duplicate destination: %s", out)
		}
		seen[out] = true
		paths = append(paths, out)
		data, err := adaptStandardSource(name, b)
		if err != nil {
			return err
		}
		destination := filepath.Join(stage, out)
		if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(destination, data, 0o644); err != nil {
			return err
		}
	}
	patch, err := os.ReadFile(base + "mini-go.patch")
	if err != nil {
		return err
	}
	command := exec.Command("git", "apply", "--whitespace=nowarn", "-")
	command.Dir = stage
	command.Stdin = bytes.NewReader(patch)
	if log, err := command.CombinedOutput(); err != nil {
		return fmt.Errorf("apply Mini-Go adaptations: %w: %s", err, log)
	}
	return publishStandardLibrary(stage, paths, license)
}

// Check both replacements and retirements before writing the first file.
// Matching the incoming content also makes an interrupted sync retryable.
func publishStandardLibrary(stage string, paths []string, license []byte) error {
	const outputs = "stdlib/upstream/files.sha256"
	old, err := readSourceManifest(outputs, ".mgo")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	managed := make(map[string][sha256.Size]byte, len(old))
	for _, file := range old {
		managed[file.path] = file.hash
	}
	files := make(map[string][]byte, len(paths))
	var manifest bytes.Buffer
	for _, path := range paths {
		data, err := os.ReadFile(filepath.Join(stage, path))
		if err != nil {
			return err
		}
		files[path] = data
		fmt.Fprintf(&manifest, "%x  %s\n", sha256.Sum256(data), path)
	}
	check := slices.Clip(paths)
	for _, file := range old {
		if _, selected := files[file.path]; !selected {
			check = append(check, file.path)
		}
	}
	var retired []string
	for _, name := range check {
		path := filepath.Join("stdlib/src", name)
		current, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		data, selected := files[name]
		if selected && bytes.Equal(current, data) {
			continue
		}
		if hash, ok := managed[name]; !ok || sha256.Sum256(current) != hash {
			return fmt.Errorf("Go source conflicts with local file: %s", path)
		}
		if !selected {
			retired = append(retired, path)
		}
	}
	for _, path := range paths {
		if err := writeGeneratedFile(filepath.Join("stdlib/src", path), files[path]); err != nil {
			return err
		}
	}
	for _, path := range retired {
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	if err := writeGeneratedFile("stdlib/LICENSE_GO", license); err != nil {
		return err
	}
	return writeGeneratedFile(outputs, manifest.Bytes())
}

var buildTags = regexp.MustCompile(`(?m)^//go:build [^\n]*\n\n`)

// Resolve the same private package prefix in source names and imports.
func standardSourcePath(path string) string {
	switch path {
	case "internal/reflectlite":
		return "reflect"
	case "runtime":
		return "goimpl/runtime"
	case "crypto/internal/fips140deps/byteorder":
		return "goimpl/byteorder"
	}
	if name, ok := strings.CutPrefix(path, "crypto/internal/"); ok {
		return "goimpl/crypto/" + name
	}
	if name, ok := strings.CutPrefix(path, "internal/"); ok {
		return "goimpl/" + name
	}
	return path
}

// adaptStandardSource applies the build selection and maps private imports.
// The patch is applied later, against the entire staged tree.
func adaptStandardSource(name string, data []byte) ([]byte, error) {
	// Use source offsets so comments and string literals remain byte-for-byte intact.
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, data, parser.ImportsOnly)
	if err != nil {
		return nil, err
	}
	var rewritten bytes.Buffer
	start := fset.PositionFor(file.Package, false).Offset
	rewritten.Write(buildTags.ReplaceAll(data[:start], nil))
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, err
		}
		replacement := standardSourcePath(path)
		if replacement == path {
			continue
		}
		rewritten.Write(data[start:fset.PositionFor(spec.Path.Pos(), false).Offset])
		if path == "internal/reflectlite" && spec.Name == nil {
			rewritten.WriteString("reflectlite ")
		}
		rewritten.WriteString(strconv.Quote(replacement))
		start = fset.PositionFor(spec.Path.End(), false).Offset
	}
	rewritten.Write(data[start:])
	return rewritten.Bytes(), nil
}
