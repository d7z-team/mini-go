package dap

import (
	"io"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	protocol "github.com/google/go-dap"
)

func FuzzDAPSourceIdentity(f *testing.F) {
	f.Add("main.mgo", false)
	f.Add("pkg/main.mgo", true)
	f.Add("../outside.mgo", false)
	f.Add("file:///outside/main.mgo", true)
	f.Fuzz(func(t *testing.T, input string, useURI bool) {
		if len(input) > 4096 {
			return
		}
		session := NewSession(strings.NewReader(""), io.Discard, nil)
		session.target = LaunchTarget{RootPath: "/workspace", ModulePath: "fuzz"}
		path := input
		if useURI {
			session.pathFormat = "uri"
			if !strings.HasPrefix(path, "file:") {
				path = (&url.URL{Scheme: "file", Path: filepath.ToSlash(filepath.Join(session.target.RootPath, path))}).String()
			}
		}

		modulePath, file, err := session.sourceIdentity(protocol.Source{Path: path})
		if err != nil {
			return
		}
		if modulePath != "fuzz" && !strings.HasPrefix(modulePath, "fuzz/") {
			t.Fatalf("module path %q escaped root", modulePath)
		}
		if filepath.IsAbs(file) || file == ".." || strings.HasPrefix(file, "../") {
			t.Fatalf("source path %q escaped root", file)
		}

		absolute := filepath.Join(session.target.RootPath, filepath.FromSlash(file))
		roundModule, roundFile, err := session.sourceIdentity(protocol.Source{Path: session.clientPath(absolute)})
		if err != nil || roundModule != modulePath || roundFile != file {
			t.Fatalf("source identity round trip = %q, %q, %v; want %q, %q", roundModule, roundFile, err, modulePath, file)
		}
	})
}
