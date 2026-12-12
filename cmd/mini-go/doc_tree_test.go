package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	docgen "github.com/d7z-team/mini-go/tooling/doc"
)

func TestCompareMarkdownTree(t *testing.T) {
	const header = docgen.GeneratedPrefix + "minigo. -->\n\n"
	for _, mode := range []string{"equal", "missing", "content", "unexpected"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			files := []docgen.File{{Path: "index.md", Text: []byte(header + "index\n")}, {Path: "nested/item.md", Text: []byte(header + "item\n")}}
			for _, file := range files {
				name := filepath.Join(root, filepath.FromSlash(file.Path))
				if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(name, file.Text, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			switch mode {
			case "missing":
				if err := os.Remove(filepath.Join(root, "index.md")); err != nil {
					t.Fatal(err)
				}
			case "content":
				if err := os.WriteFile(filepath.Join(root, "index.md"), []byte(header+"changed"), 0o644); err != nil {
					t.Fatal(err)
				}
			case "unexpected":
				if err := os.WriteFile(filepath.Join(root, "extra.md"), []byte(header), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			change, err := compareMarkdownTree(root, files)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "equal" && change != "" || mode != "equal" && !strings.Contains(change, mode) {
				t.Fatalf("comparison: %q, want %s", change, mode)
			}
		})
	}
}

func BenchmarkCompareMarkdownTree(b *testing.B) {
	root := b.TempDir()
	files := make([]docgen.File, 32)
	for i := range files {
		files[i] = docgen.File{Path: fmt.Sprintf("package%d.md", i), Text: []byte(docgen.GeneratedPrefix + strings.Repeat("package documentation\n", 4096))}
		if err := os.WriteFile(filepath.Join(root, files[i].Path), files[i].Text, 0o644); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		if change, err := compareMarkdownTree(root, files); err != nil || change != "" {
			b.Fatalf("comparison: %q, %v", change, err)
		}
	}
}
