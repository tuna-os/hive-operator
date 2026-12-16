// Package docguard keeps Markdown from restating toolchain versions that
// Renovate bumps in manifests (go.mod, Dockerfile, workflows). The docs must
// name the manifest instead of a number, so a Renovate PR cannot make them wrong.
package docguard

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var versionClaim = regexp.MustCompile("(?i)\\b(go|golang|gradle|kotlin|jdk|agp)[ :@v]+[0-9]+\\.[0-9]+")

func TestDocsDoNotRestateToolchainVersions(t *testing.T) {
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "vendor", "node_modules", "changelog.d":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".md") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(b), "\n") {
			if m := versionClaim.FindString(line); m != "" {
				t.Errorf("%s:%d restates a toolchain version (%q); name the manifest (for example the `go` line of go.mod) instead", path, i+1, m)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
