// Package bytecode defines Mini-Go's validated executable and debug symbol contracts.
package bytecode

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"sort"

	"github.com/d7z-team/mini-go/compiler/target"
)

// HashExecutionImage returns the content identity of an unsealed image.
// The Hash field itself is excluded from the identity.
func HashExecutionImage(image ExecutionImage) (string, error) {
	hasher := sha256.New()
	_, _ = hasher.Write([]byte(ImageHashDomain))
	var word [8]byte
	writeCount := func(count uint64) {
		binary.LittleEndian.PutUint64(word[:], count)
		_, _ = hasher.Write(word[:])
	}
	writeText := func(value string) {
		writeCount(uint64(len(value)))
		_, _ = hasher.Write([]byte(value))
	}
	writeText(image.Format)
	writeCount(uint64(image.Version))
	writeText(image.CompilerID)
	writeText(image.ContractID)
	writeCount(uint64(image.CodeMode))
	writeCount(uint64(len(image.Target.Tags)))
	for _, tag := range image.Target.Tags {
		writeText(tag)
	}
	writeText(image.Root)
	writeCount(uint64(len(image.Entries)))
	for _, entry := range image.Entries {
		writeText(entry.Name)
		writeText(entry.ModulePath)
		writeText(entry.FunctionID)
	}
	writeCount(uint64(len(image.Capabilities)))
	for _, capability := range image.Capabilities {
		writeText(capability)
	}
	paths := make([]string, 0, len(image.Packages))
	for path := range image.Packages {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	writeCount(uint64(len(paths)))
	for _, path := range paths {
		writeText(path)
		writeText(image.Packages[path].ArtifactHash)
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

const (
	// ImageHashDomain includes the NUL separator before the framed manifest.
	ImageHashDomain   = "minigo.image.manifest.v1\x00"
	ExecutionFormat   = "mini-go-execution-image"
	ExecutionVersion  = 1
	ExecutionContract = "minigo.execution.v1"
	DefaultEntryName  = "default"
)

// CodeMode fixes the lifetime of the guest code graph independently of data.
type CodeMode uint8

const (
	CodeFixed CodeMode = iota
	CodeReloadable
)

// PackageArchive carries a binary package as a canonical base64 JSON string.
type PackageArchive struct {
	Artifact     json.RawMessage `json:"artifact"`
	ArtifactHash string          `json:"artifact_hash"`
	frozen       Package
}

type Entry struct {
	Name       string `json:"name"`
	ModulePath string `json:"module_path"`
	FunctionID string `json:"function_id"`
}

// ExecutionImage is a sealed package graph with explicit callable entries.
type ExecutionImage struct {
	Format       string                    `json:"format"`
	Version      int                       `json:"version"`
	CompilerID   string                    `json:"compiler_id"`
	ContractID   string                    `json:"contract_id"`
	CodeMode     CodeMode                  `json:"code_mode"`
	Target       target.Target             `json:"target"`
	Root         string                    `json:"root"`
	Entries      []Entry                   `json:"entries"`
	Capabilities []string                  `json:"capabilities,omitempty"`
	Packages     map[string]PackageArchive `json:"packages"`
	Hash         string                    `json:"hash"`
}

// EncodeExecutionImage encodes a prepared image with canonical envelope ordering
// while preserving the exact package string bytes covered by each identity.
func EncodeExecutionImage(image *ExecutionImage) ([]byte, error) {
	return encodeCanonicalValue(image)
}

func (image ExecutionImage) DefaultEntry() (Entry, bool) {
	for _, entry := range image.Entries {
		if entry.Name == DefaultEntryName {
			return entry, true
		}
	}
	return Entry{}, false
}
