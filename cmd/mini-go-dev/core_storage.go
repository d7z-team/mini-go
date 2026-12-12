package main

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"os"
)

func writeSnapshot(path string, value snapshot) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return writeGeneratedGzip(path, data)
}

func readSnapshot(path string) (snapshot, error) {
	file, err := os.Open(path)
	if err != nil {
		return snapshot{}, err
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		return snapshot{}, err
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil {
		return snapshot{}, err
	}
	var out snapshot
	if err := json.Unmarshal(data, &out); err != nil {
		return snapshot{}, err
	}
	if out.Schema != schema || out.Version != version || out.GoVersion != goVersion {
		return snapshot{}, errors.New("core API baseline has an unsupported schema or Go version")
	}
	seen := make(map[string]bool)
	for _, pkg := range out.Packages {
		if pkg.Path == "" || seen[pkg.Path] {
			return snapshot{}, errors.New("core API baseline has invalid or duplicate package coverage")
		}
		seen[pkg.Path] = true
	}
	if len(seen) == 0 {
		return snapshot{}, errors.New("core API baseline is empty")
	}
	return out, nil
}
