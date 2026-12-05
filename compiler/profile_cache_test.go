package compiler

import (
	"testing"

	"github.com/d7z-team/mini-go/compiler/cache"
	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/workspace"
)

func TestProfileCacheSeparatesFeedbackAndCanonicalizesSampleOrder(t *testing.T) {
	sources, err := workspace.NewTreeSourceSet("app", []workspace.TreeFile{{Path: "main.mgo", Text: "package main\nfunc Main() int { return 42 }"}})
	if err != nil {
		t.Fatal(err)
	}
	a := ProfileSample{Module: "app", FunctionID: "fn.Main", Count: 2, Location: hir.Location{File: "main.mgo", Line: 2, Column: 1}}
	b := a
	b.Count = 3
	b.Location.Column = 2
	request := Request{Root: "app", Sources: sources, Cache: cache.New(cache.NewMemoryBackend()), Optimization: OptimizationFull, EntryPoints: []EntryPoint{{Name: "run", Function: "Main"}}}
	for i, profile := range []*Profile{nil, {Samples: []ProfileSample{a, b}}, {Samples: []ProfileSample{b, a}}} {
		request.Profile = profile
		result, err := Prepare(request)
		if err != nil || result.Image == nil {
			t.Fatalf("prepare: %v %+v", err, result.Checked.Diagnostics)
		}
		if i < 2 && result.Checked.Stats.PackagesCompiled == 0 {
			t.Fatal("distinct profile reused compiled package")
		}
		if i == 2 && result.Checked.Stats.PrepareCacheHits == 0 {
			t.Fatal("reordered source samples missed cache")
		}
	}
}
