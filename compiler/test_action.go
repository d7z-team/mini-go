package compiler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/d7z-team/mini-go/compiler/cache"
	"github.com/d7z-team/mini-go/compiler/scanner"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/target"
	"github.com/d7z-team/mini-go/compiler/token"
	"github.com/d7z-team/mini-go/compiler/workspace"
)

const TestSelectionEntry = "test.select"

// PrepareTest builds the root package's internal and external tests as one executable image.
func PrepareTest(request Request) (PrepareResult, error) {
	request.Context = requestContext(request.Context)
	if err := request.Context.Err(); err != nil {
		return PrepareResult{}, err
	}
	if err := validateOptimizationLevel(request.Optimization); err != nil {
		return PrepareResult{}, err
	}
	normalizedTarget, err := target.Normalize(request.Target)
	if err != nil {
		return PrepareResult{}, err
	}
	request.Target = normalizedTarget
	request.Limits = normalizeCompilerLimits(request.Limits)
	snapshot, err := loadTestSourceSnapshot(request.Context, request.Sources, normalizedTarget, request.Limits)
	if err != nil {
		return PrepareResult{}, err
	}
	return prepareTestWorkspace(request, snapshot)
}

func prepareTestWorkspace(request Request, snapshot *testSourceSnapshot) (PrepareResult, error) {
	request.Context = requestContext(request.Context)
	if err := request.Context.Err(); err != nil {
		return PrepareResult{}, err
	}
	if len(snapshot.limits) != 0 {
		return PrepareResult{Checked: CheckResult{Target: snapshot.target, Diagnostics: append([]source.Diagnostic(nil), snapshot.limits...)}}, nil
	}
	rootPackage, ok := snapshot.byPath[request.Root]
	if !ok {
		return PrepareResult{}, fmt.Errorf("test root package %q is missing", request.Root)
	}
	if diagnostics := snapshot.diagnostics[request.Root]; len(diagnostics) != 0 {
		return PrepareResult{Checked: CheckResult{Target: snapshot.target, Diagnostics: diagnostics}}, nil
	}
	if len(rootPackage.TestFiles) == 0 {
		return testDiagnostic(snapshot.target, "compiler.test.files_missing", fmt.Sprintf("package %s has no test files", request.Root)), nil
	}

	tests, diagnostics, err := SelectTestSources(request.Context, rootPackage, request.Limits)
	if err != nil || source.HasErrors(diagnostics) {
		return PrepareResult{Checked: CheckResult{Target: snapshot.target, Diagnostics: diagnostics}}, err
	}
	internalTests, externalTests := tests.InternalTests, tests.ExternalTests
	internalModule, externalModule, testMainModule := tests.Internal, tests.External, tests.Main
	if len(internalTests)+len(externalTests) == 0 {
		return testDiagnostic(snapshot.target, "compiler.test.none", fmt.Sprintf("package %s has test files but no Test functions", request.Root)), nil
	}

	packages := make([]workspace.SourcePackage, 0, len(snapshot.packages)+3)
	for _, packageSource := range snapshot.packages {
		if err := request.Context.Err(); err != nil {
			return PrepareResult{}, err
		}
		if diagnostics := snapshot.diagnostics[packageSource.ModulePath]; len(diagnostics) != 0 {
			return PrepareResult{Checked: CheckResult{Target: snapshot.target, Diagnostics: diagnostics}}, nil
		}
		pkg := packageSource
		pkg.Files = slices.Clone(packageSource.Files)
		pkg.TestFiles = nil
		pkg.SourceCandidates = nil
		packages = append(packages, pkg)
	}
	testRequest := request
	packages = append(packages, tests.Packages...)
	if required := request.HostCapabilities[request.Root]; len(internalTests) != 0 && len(required) != 0 {
		testRequest.HostCapabilities = maps.Clone(request.HostCapabilities)
		testRequest.HostCapabilities[internalModule] = required
	}
	packages = append(packages, workspace.SourcePackage{
		ModulePath: testMainModule,
		Files:      []source.File{{Path: "_testmain.mgo", Text: testMainSource(request.Root, internalModule, externalModule, internalTests, externalTests)}},
	})
	sources, err := workspace.NewMemorySourceSet(packages)
	if err != nil {
		return PrepareResult{}, err
	}
	testRequest.Root = testMainModule
	testRequest.Sources = sources
	testRequest.workspace, err = workspace.NewLoader(sources, request.Target, request.Limits.workspaceLimits())
	if err != nil {
		return PrepareResult{}, err
	}
	testRequest.EntryPoints = []EntryPoint{
		{Name: "default", ModulePath: testMainModule, Function: "MiniGoTestMain"},
		{Name: TestSelectionEntry, ModulePath: testMainModule, Function: "MiniGoTestSelect"},
	}
	manifest := make([]cache.TestEntry, 0, len(internalTests)+len(externalTests))
	for _, tests := range [][]string{internalTests, externalTests} {
		for _, name := range tests {
			manifest = append(manifest, cache.TestEntry{Package: request.Root, Name: name, Index: len(manifest)})
		}
	}
	prepared, err := prepare(testRequest, "prepare_test", manifest)
	if err != nil {
		return PrepareResult{}, err
	}
	prepared.Checked.Stats.TestsDiscovered = len(prepared.TestManifest)
	return prepared, nil
}

func scanTestFile(file source.File, limits scanner.Limits) (string, []string, []source.Diagnostic) {
	scanned := scanner.ScanFileWithLimits(file, limits)
	if source.HasErrors(scanned.Diagnostics) {
		return "", nil, scanned.Diagnostics
	}
	tokens := scanned.Tokens
	if len(tokens) < 3 || tokens[0].Kind != token.Package || tokens[1].Kind != token.Ident {
		return "", nil, []source.Diagnostic{{Code: "parser.package", Severity: source.SeverityError, Message: fmt.Sprintf("file %q must start with a package declaration", file.Path)}}
	}
	var tests []string
	braceDepth := 0
	for index := 2; index+2 < len(tokens); index++ {
		switch tokens[index].Kind {
		case token.Lbrace:
			braceDepth++
		case token.Rbrace:
			if braceDepth > 0 {
				braceDepth--
			}
		case token.Func:
			if braceDepth == 0 && tokens[index+1].Kind == token.Ident && strings.HasPrefix(tokens[index+1].Lexeme, "Test") && tokens[index+2].Kind == token.Lparen {
				tests = append(tests, tokens[index+1].Lexeme)
			}
		}
	}
	slices.Sort(tests)
	return tokens[1].Lexeme, tests, nil
}

func testMainSource(root, internalModule, externalModule string, internalTests, externalTests []string) string {
	var source strings.Builder
	source.WriteString("package main\n\nimport (\n")
	if len(internalTests) != 0 {
		source.WriteString("\tptest ")
		source.WriteString(strconv.Quote(internalModule))
		source.WriteByte('\n')
	}
	if len(externalTests) != 0 {
		source.WriteString("\tpxtest ")
		source.WriteString(strconv.Quote(externalModule))
		source.WriteByte('\n')
	}
	source.WriteString("\t\"testing\"\n)\n\n")
	source.WriteString("func minigoTests() []testing.InternalTest {\n\treturn []testing.InternalTest{\n")
	for _, name := range internalTests {
		fmt.Fprintf(&source, "\t\t{Name: %q, F: ptest.%s},\n", name, name)
	}
	for _, name := range externalTests {
		fmt.Fprintf(&source, "\t\t{Name: %q, F: pxtest.%s},\n", name, name)
	}
	source.WriteString("\t}\n}\n\nfunc MiniGoTestMain() testing.Report {\n\treturn testing.Main(")
	source.WriteString(strconv.Quote(root))
	source.WriteString(", minigoTests())\n}\n\nfunc MiniGoTestSelect(selected []int) testing.Report {\n\tall := minigoTests()\n\ttests := []testing.InternalTest{}\n\tfor _, index := range selected {\n\t\tif index < 0 || index >= len(all) { panic(\"invalid test selection\") }\n\t\ttests = append(tests, all[index])\n\t}\n\treturn testing.Main(")
	source.WriteString(strconv.Quote(root))
	source.WriteString(", tests)\n}\n\nfunc main() { MiniGoTestMain() }\n")
	return source.String()
}

func testDiagnostic(buildTarget target.Target, code source.DiagnosticCode, message string) PrepareResult {
	return PrepareResult{Checked: CheckResult{Target: buildTarget, Diagnostics: []source.Diagnostic{{Code: code, Severity: source.SeverityError, Message: message}}}}
}

// TestSources holds the test-only package variants shared by analysis and execution.
type TestSources struct {
	Internal, External, Main     string
	InternalTests, ExternalTests []string
	Packages                     []workspace.SourcePackage
}

// SelectTestSources classifies the tests of an already target-selected package.
func SelectTestSources(ctx context.Context, rootPackage workspace.SourcePackage, limits Limits) (TestSources, []source.Diagnostic, error) {
	ctx = requestContext(ctx)
	limits = normalizeCompilerLimits(limits)
	rootHeader, diagnostics, err := workspace.ScanPackageHeaderWithLimits(rootPackage, limits.workspaceLimits())
	if err != nil {
		return TestSources{}, nil, err
	}
	if source.HasErrors(diagnostics) {
		return TestSources{}, diagnostics, nil
	}
	rootName := rootHeader.Package
	var internalFiles, externalFiles []source.File
	var internalTests, externalTests []string
	productionPaths := make(map[string]bool, len(rootPackage.Files))
	for _, file := range rootPackage.Files {
		productionPaths[file.Path] = true
	}
	for _, file := range rootPackage.TestFiles {
		if err := ctx.Err(); err != nil {
			return TestSources{}, nil, err
		}
		packageName, tests, scanDiagnostics := scanTestFile(file, scanner.Limits{
			MaxSourceBytes: limits.MaxSourceBytes,
			MaxTokens:      limits.MaxTokens,
			MaxDiagnostics: limits.MaxDiagnostics,
		})
		if source.HasErrors(scanDiagnostics) {
			return TestSources{}, scanDiagnostics, nil
		}
		// The variant compiles tests as ordinary sources. Keep their original
		// locations for diagnostics and symbols, even when an alias is taken.
		compiled := file
		if compiled.OriginPath == "" {
			compiled.OriginPath = file.Path
		}
		compiled.Path += ".mgo"
		for productionPaths[compiled.Path] {
			compiled.Path += ".mgo"
		}
		switch packageName {
		case rootName:
			internalFiles = append(internalFiles, compiled)
			internalTests = append(internalTests, tests...)
		case rootName + "_test":
			externalFiles = append(externalFiles, compiled)
			externalTests = append(externalTests, tests...)
		default:
			span, _ := file.Span(0, 0)
			return TestSources{}, []source.Diagnostic{{Primary: span, Severity: source.SeverityError, Code: "compiler.test.package", Message: fmt.Sprintf("test file %s declares package %q, expected %q or %q", file.Path, packageName, rootName, rootName+"_test")}}, nil
		}
	}
	hash := sha256.Sum256([]byte("mini-go-test-v1|" + rootPackage.ModulePath))
	suffix := hex.EncodeToString(hash[:])[:16]
	internalModule := "minigo.test/" + suffix + "/internal"
	externalModule := "minigo.test/" + suffix + "/external"
	testMainModule := "minigo.test/" + suffix + "/main"

	var packages []workspace.SourcePackage
	if len(internalFiles) != 0 {
		// Preserve per-file provenance for embedded production sources.
		// Renamed test files have no matching entry in the builtin hash table.
		variant := rootPackage
		variant.ModulePath = internalModule
		variant.ID = workspace.PackageID{}
		if rootPackage.ID.Namespace == "std" {
			variant.ID = workspace.PackageID{Namespace: "std", Path: internalModule}
		}
		variant.Files = append(slices.Clone(rootPackage.Files), internalFiles...)
		variant.TestFiles = nil
		variant.SourceCandidates = nil
		packages = append(packages, variant)
	}
	if len(externalFiles) != 0 {
		packages = append(packages, workspace.SourcePackage{
			ModulePath: externalModule,
			Files:      externalFiles,
			Resources:  slices.Clone(rootPackage.Resources),
		})
	}
	return TestSources{Internal: internalModule, External: externalModule, Main: testMainModule, InternalTests: internalTests, ExternalTests: externalTests, Packages: packages}, nil, nil
}
