package workspace

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/d7z-team/mini-go/compiler/scanner"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/token"
)

// PackageHeader contains the source identity needed to construct the import
// graph and a package cache action without building an AST.
type PackageHeader struct {
	Source      SourcePackage
	Candidates  []SourceCandidate
	Package     string
	Imports     []string
	Hash        string
	importSpans map[string]source.Span
	snapshot    SourceSnapshot
}

func ScanPackageHeader(pkg SourcePackage) (PackageHeader, []source.Diagnostic, error) {
	return ScanPackageHeaderWithLimits(pkg, Limits{})
}

func ScanPackageHeaderWithLimits(pkg SourcePackage, limits Limits) (PackageHeader, []source.Diagnostic, error) {
	limits = limits.Normalized()
	snapshot, err := FreezeSourcePackage(pkg)
	if err != nil {
		return PackageHeader{}, nil, err
	}
	header, diagnostics := scanPackageHeader(snapshot, limits)
	header.Source = snapshot.Copy()
	return header, diagnostics, nil
}

func scanPackageHeader(snapshot SourceSnapshot, limits Limits) (PackageHeader, []source.Diagnostic) {
	pkg := snapshot.data.source
	packageName := ""
	importSpans := map[string]source.Span{}
	collector := source.NewDiagnosticCollector(limits.MaxDiagnostics)
	for fileIndex := range pkg.Files {
		file := source.InitializeFile(pkg.Files[fileIndex])
		if file.OriginPath != "" {
			file.Path = file.OriginPath
		}
		scanned := scanner.ScanHeaderFileWithLimits(file, limits.parserLimits().Scanner)
		name, spans, headerDiagnostics := scanFileHeader(scanned)
		collector.AddAll(scanned.Diagnostics...)
		collector.AddAll(headerDiagnostics...)
		if packageName == "" {
			packageName = name
		} else if name != "" && name != packageName {
			collector.Add(workspaceDiagnostic("compiler.package.name.mismatch", fmt.Sprintf("file %q has package %q, want %q", scanned.File.Path, name, packageName)))
		}
		builtin := pkg.isBuiltinFile(pkg.Files[fileIndex])
		if IsPrivateStandardPath(pkg.ModulePath) && !builtin {
			collector.Add(workspaceDiagnostic("compiler.workspace.module.private", fmt.Sprintf("package %q is reserved for the embedded standard library", pkg.ModulePath)))
		}
		for modulePath, span := range spans {
			if IsPrivateStandardPath(modulePath) && !builtin {
				d := workspaceDiagnostic("compiler.workspace.import.private", fmt.Sprintf("package %q is private to the embedded standard library", modulePath))
				d.Primary = span
				collector.Add(d)
				continue
			}
			if _, exists := importSpans[modulePath]; !exists {
				importSpans[modulePath] = span
			}
		}
	}
	ordered := make([]string, 0, len(importSpans))
	for modulePath := range importSpans {
		ordered = append(ordered, modulePath)
	}
	sort.Strings(ordered)
	return PackageHeader{
		snapshot: snapshot,
		Source:   pkg, Candidates: append([]SourceCandidate(nil), pkg.SourceCandidates...), Package: packageName,
		Imports: ordered, Hash: snapshot.data.contentHash, importSpans: importSpans,
	}, collector.Diagnostics()
}

// ParseSnapshotWithLimits parses the same input that established this header.
func (header PackageHeader) ParseSnapshotWithLimits(limits Limits) (OwnedPackage, []source.Diagnostic, error) {
	if header.snapshot.data == nil {
		return ParseOwnedPackageWithLimits(header.Source, limits)
	}
	return parseSourceSnapshot(header.snapshot, limits)
}

func scanFileHeader(scanned scanner.Result) (string, map[string]source.Span, []source.Diagnostic) {
	tokens := scanned.Tokens
	if len(tokens) < 3 || tokens[0].Kind != token.Package || tokens[1].Kind != token.Ident {
		diagnostic := workspaceDiagnostic("parser.package", "expected package declaration")
		switch {
		case len(tokens) > 1 && tokens[0].Kind == token.Package:
			diagnostic.Primary = tokens[1].Span
		case len(tokens) > 0:
			diagnostic.Primary = tokens[0].Span
		default:
			diagnostic.Primary, _ = scanned.File.Span(0, 0)
		}
		return "", nil, []source.Diagnostic{diagnostic}
	}
	packageName := tokens[1].Lexeme
	importSpans := map[string]source.Span{}
	var diagnostics []source.Diagnostic
	braceDepth := 0
	for index := 2; index < len(tokens); index++ {
		switch tokens[index].Kind {
		case token.Lbrace:
			braceDepth++
		case token.Rbrace:
			if braceDepth > 0 {
				braceDepth--
			}
		case token.Import:
			if braceDepth != 0 {
				continue
			}
			index++
			if index < len(tokens) && tokens[index].Kind == token.Lparen {
				for index++; index < len(tokens) && tokens[index].Kind != token.Rparen; {
					if tokens[index].Kind == token.Semicolon {
						index++
						continue
					}
					alias := ""
					if tokens[index].Kind == token.Ident || tokens[index].Kind == token.Period {
						alias = tokens[index].Lexeme
						index++
					}
					if index >= len(tokens) || tokens[index].Kind != token.String {
						diagnostics = append(diagnostics, workspaceDiagnostic("parser.import.path", fmt.Sprintf("file %q has an invalid import declaration", scanned.File.Path)))
						break
					}
					if modulePath, err := strconv.Unquote(tokens[index].Lexeme); err == nil && strings.TrimSpace(modulePath) != "" {
						if alias != "_" || modulePath != "embed" {
							if _, exists := importSpans[modulePath]; !exists {
								importSpans[modulePath] = tokens[index].Span
							}
						}
					} else {
						diagnostics = append(diagnostics, workspaceDiagnostic("parser.import.path", fmt.Sprintf("file %q has an invalid import path", scanned.File.Path)))
					}
					index++
				}
				continue
			}
			alias := ""
			if index < len(tokens) && (tokens[index].Kind == token.Ident || tokens[index].Kind == token.Period) {
				alias = tokens[index].Lexeme
				index++
			}
			if index >= len(tokens) || tokens[index].Kind != token.String {
				diagnostics = append(diagnostics, workspaceDiagnostic("parser.import.path", fmt.Sprintf("file %q has an invalid import declaration", scanned.File.Path)))
				continue
			}
			if modulePath, err := strconv.Unquote(tokens[index].Lexeme); err == nil && strings.TrimSpace(modulePath) != "" {
				if alias != "_" || modulePath != "embed" {
					if _, exists := importSpans[modulePath]; !exists {
						importSpans[modulePath] = tokens[index].Span
					}
				}
			} else {
				diagnostics = append(diagnostics, workspaceDiagnostic("parser.import.path", fmt.Sprintf("file %q has an invalid import path", scanned.File.Path)))
			}
		}
	}
	return packageName, importSpans, diagnostics
}
