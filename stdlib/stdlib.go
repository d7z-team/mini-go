// Package stdlib embeds the Mini-Go standard-library source tree and declares
// the host capabilities used by that source. The upstream directory records
// the selected Go sources and local patches. Host implementations live in stdlib/host.
package stdlib

import (
	"embed"
	"io/fs"
)

//go:embed src
var embedded embed.FS

type sourceTree struct{ fs.FS }

// IsSource reports whether fsys is the unmodified tree returned by Open.
func IsSource(fsys fs.FS) bool {
	_, ok := fsys.(sourceTree)
	return ok
}

// Open returns the immutable standard-library source tree.
func Open() fs.FS {
	sources, err := fs.Sub(embedded, "src")
	if err != nil {
		panic(err)
	}
	return sourceTree{sources}
}
