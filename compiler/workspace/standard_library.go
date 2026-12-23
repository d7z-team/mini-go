package workspace

import (
	"io/fs"
	"strings"
	"sync"

	"github.com/d7z-team/mini-go/stdlib"
)

// IsPrivateStandardPath reports whether an import is reserved for the
// implementation of the embedded standard library.
func IsPrivateStandardPath(path string) bool {
	return path == "goimpl" || strings.HasPrefix(path, "goimpl/")
}

// StandardLibrary maps a flattened standard-library filesystem to compiler
// source packages with std::<import-path> identities.
func StandardLibrary(library fs.FS) (SourceSet, error) {
	return DiscoverIndexedPackageTree(library, ".")
}

// recover can be compiled with an application-only source set. Retain the
// runtime declarations alone, with the same provenance as a full stdlib load.
var runtimeDeclarations = sync.OnceValues(func() (SourceSnapshot, error) {
	library, err := StandardLibrary(stdlib.Open())
	if err != nil {
		return SourceSnapshot{}, err
	}
	snapshot, _, err := loadSourceSnapshot(library, "goimpl/runtime", false)
	return snapshot, err
})
