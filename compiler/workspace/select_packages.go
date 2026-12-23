package workspace

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// SelectPackages resolves Go-style package patterns relative to workDir.
// The source set should contain only packages that are valid command targets.
func SelectPackages(moduleRoot, workDir, modulePath string, sources SourceSet, patterns []string) ([]string, error) {
	moduleRoot, err := filepath.Abs(moduleRoot)
	if err != nil {
		return nil, err
	}
	workDir, err = filepath.Abs(workDir)
	if err != nil {
		return nil, err
	}
	relative, err := filepath.Rel(moduleRoot, workDir)
	if err != nil {
		return nil, err
	}
	relative = filepath.ToSlash(relative)
	if relative == ".." || strings.HasPrefix(relative, "../") {
		return nil, fmt.Errorf("working directory %q is outside module root %q", workDir, moduleRoot)
	}
	current := strings.TrimSuffix(modulePath, "/")
	if relative != "." {
		current += "/" + relative
	}
	available, err := sources.PackagePaths()
	if err != nil {
		return nil, err
	}
	availableSet := make(map[string]struct{}, len(available))
	for _, packagePath := range available {
		availableSet[packagePath] = struct{}{}
	}
	if len(patterns) == 0 {
		patterns = []string{"."}
	}
	selected := make(map[string]struct{})
	for _, pattern := range patterns {
		candidate, recursive, err := packagePattern(current, pattern)
		if err != nil {
			return nil, err
		}
		if recursive {
			for _, packagePath := range available {
				if packagePath == candidate || strings.HasPrefix(packagePath, candidate+"/") {
					selected[packagePath] = struct{}{}
				}
			}
			continue
		}
		if _, ok := availableSet[candidate]; !ok {
			return nil, fmt.Errorf("package %q is not available", candidate)
		}
		selected[candidate] = struct{}{}
	}
	if len(selected) == 0 {
		return nil, errors.New("package patterns matched no packages")
	}
	packages := make([]string, 0, len(selected))
	for packagePath := range selected {
		packages = append(packages, packagePath)
	}
	sort.Strings(packages)
	return packages, nil
}

func packagePattern(current, pattern string) (string, bool, error) {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return "", false, errors.New("package pattern is empty")
	}
	recursive := strings.HasSuffix(pattern, "/...")
	name := strings.TrimSuffix(pattern, "/...")
	switch {
	case name == ".":
		name = current
	case strings.HasPrefix(name, "./"):
		rel := path.Clean(strings.TrimPrefix(name, "./"))
		if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
			return "", false, fmt.Errorf("invalid package pattern %q", pattern)
		}
		name = current + "/" + rel
	}
	return strings.TrimSuffix(name, "/"), recursive, nil
}
