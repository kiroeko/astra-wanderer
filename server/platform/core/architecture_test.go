package core_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestCoreDoesNotImportApplicationPackages(t *testing.T) {
	const serverModule = "github.com/kiroeko/astra-wanderer/server"
	const corePrefix = serverModule + "/platform/core/"
	// Check files for every build tag, even when the test runs on one OS.
	files := token.NewFileSet()
	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(path) != ".go" {
			return err
		}
		file, err := parser.ParseFile(files, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, dependency := range file.Imports {
			name, err := strconv.Unquote(dependency.Path.Value)
			if err != nil {
				return err
			}
			local := strings.HasPrefix(name, serverModule+"/") || name == serverModule
			if local && !strings.HasPrefix(name, corePrefix) {
				t.Errorf("%s: core imports %q outside its package boundary", files.Position(dependency.Pos()), name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
