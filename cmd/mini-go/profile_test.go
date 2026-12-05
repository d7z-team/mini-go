package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestPGOProfileRequiresCompleteJSON(t *testing.T) {
	for _, test := range []struct {
		name, text, diagnostic string
	}{
		{"object", "{} \n", ""},
		{"second-object", `{} {}`, "decode PGO profile"},
		{"trailing-text", `{} trailing`, "decode PGO profile"},
		{"truncated", `{"Samples": [`, "decode PGO profile"},
		{"oversized", "{}" + strings.Repeat(" ", 16<<20), "PGO profile exceeds"},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			writeCommandFile(t, directory, "main.mgo", "package main\nfunc main() {}\n")
			writeCommandFile(t, directory, "profile.json", test.text)
			var stdout, stderr bytes.Buffer
			err := runProgram(testCommandEnvironment(t, directory), []string{"-pgo", "profile.json", "main.mgo"}, &stdout, &stderr)
			if test.diagnostic == "" {
				if err != nil {
					t.Fatalf("valid profile: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), test.diagnostic) {
				t.Fatalf("profile diagnostic = %v, want %q", err, test.diagnostic)
			}
		})
	}
}
