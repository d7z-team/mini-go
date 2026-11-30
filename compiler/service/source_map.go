package service

import (
	"github.com/d7z-team/mini-go/compiler/language"
	"github.com/d7z-team/mini-go/compiler/target"
	"github.com/d7z-team/mini-go/compiler/workspace"
)

// BuildSource binds debugger content to the exact prepared input revision.
type BuildSource struct {
	Module string `json:"module"`
	Path   string `json:"path"`
	Text   string `json:"text"`
}

// SourceMap binds debugger source identifiers to the files selected for this build.
func SourceMap(sources workspace.SourceSet, order []string, buildTarget target.Target, resolveURI func(string, string) language.DocumentURI) (map[string]BuildSource, error) {
	mapping := make(map[string]BuildSource)
	for _, module := range order {
		pkg, found, err := sources.Package(module)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		selected, _, err := workspace.SelectPackage(pkg, buildTarget)
		if err != nil {
			return nil, err
		}
		for _, file := range selected.Files {
			uri := "mini-go://" + module + "/" + file.Path
			if resolveURI != nil {
				uri = string(resolveURI(module, file.Path))
			}
			mapping[uri] = BuildSource{Module: module, Path: file.Path, Text: file.Text}
		}
	}
	return mapping, nil
}
