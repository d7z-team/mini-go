package dap

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"

	protocol "github.com/google/go-dap"
)

// SourceIdentity binds debugger text to a frame's exact program and symbols.
type SourceIdentity struct {
	Generation  uint64
	ProgramHash string
	SymbolsHash string
	Module      string
	File        string
	SourceHash  string
}

func (s *Session) runtimeLine(line int) int {
	if s.linesStartAt1 {
		return line
	}
	return line + 1
}

func (s *Session) clientLine(line int) int {
	if s.linesStartAt1 {
		return line
	}
	return line - 1
}

func (s *Session) clientPath(path string) string {
	if s.pathFormat == "uri" {
		return (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String()
	}
	return path
}

func (s *Session) diskPath(id SourceIdentity) string {
	if s.target.Locations != nil {
		path, _ := s.target.Locations.File(id.Module, id.File)
		return path
	}
	if id.Module == s.target.ModulePath && filepath.IsLocal(id.File) {
		return filepath.Join(s.target.RootPath, id.File)
	}
	return ""
}

// Source columns are zero-based byte offsets. DAP uses UTF-16 code units.
func (s *Session) clientColumn(ctx context.Context, id SourceIdentity, line, column int) int {
	base := 0
	if s.columnsStartAt1 {
		base++
	}
	if column <= 0 {
		return base
	}
	var text string
	if s.target.Source != nil {
		text, _ = s.target.Source(ctx, id)
	} else if data, err := os.ReadFile(s.diskPath(id)); err == nil {
		text = string(data)
	}
	for part := range strings.SplitSeq(text, "\n") {
		line--
		if line == 0 && column <= len(part) {
			for _, r := range part[:column] {
				base += utf16.RuneLen(r)
			}
			return base
		}
		if line <= 0 {
			break
		}
	}
	return base + column
}

func (s *Session) frameSource(identity SourceIdentity, epoch uint64) *protocol.Source {
	if s.sourceEpoch != epoch || s.debugSources == nil {
		s.debugSources = make(map[int]SourceIdentity)
		s.sourceEpoch = epoch
	}
	source := &protocol.Source{Name: filepath.Base(identity.File), Origin: fmt.Sprintf("%s · generation %d", identity.Module, identity.Generation)}
	if identity.SourceHash != "" {
		source.Checksums = []protocol.Checksum{{Algorithm: "SHA256", Checksum: identity.SourceHash}}
	}
	path := s.diskPath(identity)
	relative, err := filepath.Rel(s.target.RootPath, path)
	if path != "" && (!s.target.VirtualDependencies || err == nil && filepath.IsLocal(relative)) {
		if data, err := os.ReadFile(path); err == nil && fmt.Sprintf("%x", sha256.Sum256(data)) == identity.SourceHash {
			source.Path = s.clientPath(path)
			return source
		}
	}
	reference := 0
	for id, source := range s.debugSources {
		if source == identity {
			reference = id
			break
		}
	}
	if reference == 0 {
		s.sourceNext++
		reference = s.sourceNext
		s.debugSources[reference] = identity
	}
	if path == "" || err == nil && !filepath.IsLocal(relative) {
		source.AdapterData, _ = json.Marshal(map[string]string{"module": identity.Module, "path": identity.File})
	}
	// VS Code uses Path to construct a debug: URI and infer the language.
	source.Path = identity.File
	source.SourceReference = reference
	return source
}

func (s *Session) resolveSourceReference(reference int) (SourceIdentity, error) {
	snapshot, err := s.debugSnapshot()
	if err != nil || snapshot.Epoch != s.sourceEpoch {
		return SourceIdentity{}, errors.New("source reference expired")
	}
	identity, ok := s.debugSources[reference]
	if !ok {
		return SourceIdentity{}, errors.New("unknown source reference")
	}
	return identity, nil
}

func (s *Session) sourceContent(ctx context.Context, reference int) (string, error) {
	identity, err := s.resolveSourceReference(reference)
	if err != nil {
		return "", err
	}
	if identity.SourceHash == "" {
		return "", errors.New("historical source identity is unavailable")
	}
	var text string
	if s.target.Source != nil {
		text, err = s.target.Source(ctx, identity)
	} else {
		path := s.diskPath(identity)
		if path == "" {
			return "", errors.New("historical source is unavailable")
		}
		var data []byte
		data, err = os.ReadFile(path)
		text = string(data)
	}
	if err != nil {
		return "", err
	}
	if fmt.Sprintf("%x", sha256.Sum256([]byte(text))) != identity.SourceHash {
		return "", errors.New("source content does not match frame revision")
	}
	return text, nil
}

func (s *Session) sourceIdentity(source protocol.Source) (string, string, error) {
	if source.SourceReference != 0 {
		identity, err := s.resolveSourceReference(source.SourceReference)
		return identity.Module, identity.File, err
	}
	path := source.Path
	if s.pathFormat == "uri" {
		parsed, err := url.Parse(path)
		if err != nil || parsed.Scheme != "file" || parsed.Host != "" && parsed.Host != "localhost" {
			return "", "", errors.New("breakpoint source must be a file URI")
		}
		path = filepath.FromSlash(parsed.Path)
	}
	if path == "" {
		return "", "", errors.New("breakpoint source path is required")
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(s.target.RootPath, path)
	}
	if s.target.Locations != nil {
		if location, ok := s.target.Locations.Identity(path); ok {
			return location.ModulePath, location.Path, nil
		}
		return "", "", errors.New("breakpoint source is not registered")
	}
	relative, err := filepath.Rel(s.target.RootPath, path)
	if err != nil || !filepath.IsLocal(relative) {
		return "", "", errors.New("breakpoint source is outside the workspace")
	}
	dir := filepath.ToSlash(filepath.Dir(relative))
	modulePath := s.target.ModulePath
	if dir != "." {
		modulePath += "/" + dir
	}
	return modulePath, filepath.ToSlash(relative), nil
}
