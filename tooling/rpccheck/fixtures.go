package rpccheck

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"

	"github.com/d7z-team/mini-go/compiler"
	"github.com/d7z-team/mini-go/compiler/cache"
	"github.com/d7z-team/mini-go/compiler/workspace"
	"github.com/d7z-team/mini-go/rpc"
	"github.com/d7z-team/mini-go/runtime"
	"github.com/d7z-team/mini-go/runtime/bytecode"
	"github.com/d7z-team/mini-go/stdlib"
	"github.com/d7z-team/mini-go/tooling/fixtures"
	"github.com/d7z-team/mini-go/tooling/mrpc"
)

// GenerateFixtures prepares small images on the host; ordinary wire fixtures
// stay handwritten and independent of compiler identity.
func GenerateFixtures(root fs.FS) (map[string][]byte, error) {
	cases, err := fs.ReadDir(root, "source")
	if err != nil {
		return nil, err
	}
	type imageCase struct {
		source       string
		optimization compiler.OptimizationLevel
	}
	images := make(map[string]imageCase)
	for _, entry := range cases {
		if entry.IsDir() {
			images["images/"+entry.Name()+".json.gz"] = imageCase{"source/" + entry.Name(), compiler.OptimizationFull}
		}
	}
	// The reload case needs two revisions of the same provider contract.
	if provider, ok := images["images/provider.json.gz"]; ok {
		const patch = "images/provider-patch.json.gz"
		if other, ok := images[patch]; ok {
			return nil, fmt.Errorf("duplicate RPC image %q for %s and %s", patch, provider.source, other.source)
		}
		images[patch] = imageCase{provider.source, compiler.OptimizationNone}
	}

	inputs := make(map[string][]byte)
	var files []workspace.TreeFile
	err = fs.WalkDir(root, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name == "images" {
				return fs.SkipDir
			}
			return nil
		}
		if name == "manifest.json" || strings.HasSuffix(name, ".md") {
			return nil
		}
		data, err := fs.ReadFile(root, name)
		if err != nil {
			return err
		}
		inputs[name] = data
		if strings.HasSuffix(name, ".mgo") {
			files = append(files, workspace.TreeFile{Path: name, Text: string(data)})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sources, err := workspace.NewTreeSourceSet("rpcfixture", files)
	if err != nil {
		return nil, err
	}
	standard, err := workspace.StandardLibrary(stdlib.Open())
	if err != nil {
		return nil, err
	}
	merged, err := workspace.MergeSourceSets(sources, standard)
	if err != nil {
		return nil, err
	}
	cacheRoot, err := cache.ResolveDiskRoot("")
	if err != nil {
		return nil, err
	}
	outputs := make(map[string][]byte)
	disk := cache.New(cache.NewDiskBackend(cacheRoot))
	sessions := make(map[compiler.OptimizationLevel]*compiler.Compiler)
	for _, name := range slices.Sorted(maps.Keys(images)) {
		fixture := images[name]
		session := sessions[fixture.optimization]
		if session == nil {
			session, err = compiler.New(compiler.Options{
				Sources: merged, Cache: disk, CodeMode: compiler.CodeReloadable, Optimization: fixture.optimization,
			})
			if err != nil {
				return nil, err
			}
			defer session.Close()
			sessions[fixture.optimization] = session
		}
		module := "rpcfixture/" + fixture.source
		prepared, err := session.Prepare(module, []compiler.EntryPoint{{Name: "default", ModulePath: module, Function: "Main"}})
		if err != nil {
			return nil, err
		}
		if !prepared.Checked.OK() || prepared.Image == nil {
			return nil, fmt.Errorf("RPC image %s: %v", name, prepared.Checked.Diagnostics)
		}
		if _, err := runtime.LoadExecutionImage(*prepared.Image); err != nil {
			return nil, fmt.Errorf("fixture %s: %w", name, err)
		}
		var compressed bytes.Buffer
		writer := gzip.NewWriter(&compressed)
		encoder := json.NewEncoder(writer)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(prepared.Image); err != nil {
			return nil, err
		}
		if err := writer.Close(); err != nil {
			return nil, err
		}
		outputs[name] = compressed.Bytes()
	}
	maps.Copy(inputs, outputs)
	manifest := fixtures.Describe(inputs, func(name string) fixtures.Entry {
		if image, ok := images[name]; ok {
			oracle := "independent Go and Rust execution"
			if image.optimization == compiler.OptimizationNone {
				oracle = "unoptimized revision with the same RPC contract"
			}
			return fixtures.Entry{Kind: "image", Source: image.source, Oracle: oracle, CompilerID: bytecode.CompilerIdentity}
		}
		entry := fixtures.Entry{Kind: "golden", Source: name, Oracle: "reviewed protocol contract"}
		switch {
		case strings.HasPrefix(name, "generated/"):
			entry = fixtures.Entry{Kind: "binding", Source: "schema/", Oracle: "MRPC catalog and generator"}
		case strings.HasPrefix(name, "source/"):
			entry.Kind = "source"
		case strings.HasPrefix(name, "schema/"):
			entry.Kind = "schema"
		case strings.HasPrefix(name, "tls/"):
			entry.Kind = "test-credential"
		case strings.Contains(name, "scenarios"):
			entry.Kind = "scenario"
			entry.Oracle = "handwritten observable results"
		}
		return entry
	})
	manifest.Protocols = map[string]string{"mrpc": mrpc.ProtocolDomain, "rpc": rpc.ContractProtocol, "ffi": rpc.FFIProtocol, "endpoint": rpc.EndpointProtocol}
	if err := manifest.AddInputs("stdlib/src/", stdlib.Open()); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	outputs["manifest.json"] = append(data, '\n')
	return outputs, nil
}
