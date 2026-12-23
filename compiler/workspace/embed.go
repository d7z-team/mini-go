package workspace

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/parser"
	"github.com/d7z-team/mini-go/compiler/source"
)

func resolveEmbeds(builder parser.PackageBuilder, resources []ResourceFile) []source.Diagnostic {
	var diagnostics []source.Diagnostic
	for _, decl := range builder.Embeds() {
		add := func(code, message string) {
			diagnostics = append(diagnostics, source.Diagnostic{
				Code: source.DiagnosticCode(code), Severity: source.SeverityError,
				Message: message, Primary: decl.Span,
			})
		}
		if !decl.ImportsEmbed {
			add("compiler.embed.import", "//go:embed requires importing package embed")
			continue
		}
		if !decl.ValidVariable {
			add("compiler.embed.declaration", "//go:embed requires one package variable without an initializer")
			continue
		}
		matched, err := matchEmbedResources(decl.Patterns, resources)
		if err != nil {
			add("compiler.embed.pattern", err.Error())
			continue
		}
		files := make([]ast.EmbedFile, len(matched))
		for index, resource := range matched {
			files[index] = ast.EmbedFile{Path: resource.Path, Data: resource.Data}
		}
		if !builder.BindEmbed(decl.File, decl.Declaration, files) {
			add("compiler.embed.declaration", "invalid embed declaration")
		}
	}
	return diagnostics
}

func FileEmbedPatterns(file source.File) EmbedPatterns {
	if !strings.Contains(file.Text, "//go:embed") {
		return nil
	}
	if file.OriginPath != "" {
		file.Path = file.OriginPath
	}
	doc := parser.ParseDocument(CommandLinePackage, file.Path, file.Text)
	var patterns []string
	for _, parsed := range doc.Program.Files {
		for _, decl := range parsed.Decls {
			if decl.Kind == ast.DeclVar {
				patterns = append(patterns, decl.Var.EmbedPatterns...)
			}
		}
	}
	return patterns
}

// EmbedPatterns includes directives whose resources are currently missing.
type EmbedPatterns []string

func (patterns EmbedPatterns) Matches(name string) bool {
	for _, pattern := range patterns {
		if matchesEmbedPath(pattern, name) {
			return true
		}
	}
	return false
}

// A direct glob can select a hidden file. A directory match excludes hidden
// descendants unless the directive uses all:.
func matchesEmbedPath(pattern, name string) bool {
	pattern = strings.TrimSpace(pattern)
	glob, all := strings.CutPrefix(pattern, "all:")
	for candidate := name; ; {
		if ok, _ := path.Match(glob, candidate); ok {
			return candidate == name || all || !hasHiddenPathElement(name[len(candidate)+1:])
		}
		slash := strings.LastIndexByte(candidate, '/')
		if slash <= 0 {
			return false
		}
		candidate = candidate[:slash]
	}
}

// Patterns are relative to the declaring package. Visit each selected path
// once even when parent and child packages embed the same file.
func walkEmbeddedFiles(tree fs.FS, patterns map[string][]string, visit func(string) error) error {
	if len(patterns) == 0 {
		return nil
	}
	// Literal prefixes let a single asset avoid a walk of unrelated projects.
	var prefixes []string
	for dir, list := range patterns {
		for _, pattern := range list {
			prefix := path.Join(dir, strings.TrimPrefix(strings.TrimSpace(pattern), "all:"))
			if wildcard := strings.IndexAny(prefix, "*?["); wildcard >= 0 {
				prefix = path.Dir(prefix[:wildcard])
			}
			prefixes = append(prefixes, prefix)
		}
	}
	descend := func(dir string) bool {
		for _, prefix := range prefixes {
			if prefix == "." || prefix == dir || strings.HasPrefix(prefix, dir+"/") || strings.HasPrefix(dir, prefix+"/") {
				return true
			}
		}
		return false
	}
	return walkTree(context.Background(), tree, descend, func(name string) error {
		if !classifyPackageFile(name).resource {
			return nil
		}
		for dir := path.Dir(name); ; dir = path.Dir(dir) {
			if EmbedPatterns(patterns[dir]).Matches(strings.TrimPrefix(name, dir+"/")) {
				return visit(name)
			}
			if dir == "." {
				return nil
			}
		}
	})
}

func matchEmbedResources(patterns []string, resources []ResourceFile) ([]ResourceFile, error) {
	matches := map[string]ResourceFile{}
	for _, original := range patterns {
		pattern := strings.TrimPrefix(strings.TrimSpace(original), "all:")
		if err := validateEmbedPattern(pattern); err != nil {
			return nil, err
		}
		matched := false
		for _, resource := range resources {
			if !matchesEmbedPath(original, resource.Path) {
				continue
			}
			if err := validateEmbedMatch(resource.Path); err != nil {
				return nil, fmt.Errorf("invalid //go:embed match %q: %v", resource.Path, err)
			}
			matched = true
			matches[resource.Path] = resource
		}
		if !matched {
			return nil, fmt.Errorf("//go:embed pattern %q matched no files", original)
		}
	}
	out := make([]ResourceFile, 0, len(matches))
	for _, resource := range matches {
		out = append(out, resource)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func validateEmbedMatch(name string) error {
	for _, part := range strings.Split(name, "/") {
		switch part {
		case "vendor", ".git", ".hg", ".svn", ".bzr":
			return fmt.Errorf("path contains excluded directory %q", part)
		}
		if strings.ContainsAny(part, ":*?\"<>|`'") {
			return fmt.Errorf("path element %q contains unsupported punctuation", part)
		}
	}
	return nil
}

func validateEmbedPattern(pattern string) error {
	if pattern == "" || strings.HasPrefix(pattern, "/") || strings.Contains(pattern, "\\") {
		return fmt.Errorf("invalid //go:embed pattern %q", pattern)
	}
	for _, part := range strings.Split(pattern, "/") {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("invalid //go:embed pattern %q", pattern)
		}
	}
	if _, err := path.Match(pattern, ""); err != nil {
		return fmt.Errorf("invalid //go:embed pattern %q: %v", pattern, err)
	}
	return nil
}
