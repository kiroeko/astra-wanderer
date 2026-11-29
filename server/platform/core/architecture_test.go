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

const serverModule = "github.com/kiroeko/astra-wanderer/server"
const corePrefix = serverModule + "/platform/core/"
const servicesPrefix = serverModule + "/platform/services/"
const persistencePrefix = serverModule + "/platform/persistence/"
const schemaPrefix = serverModule + "/platform/schema"
const applicationPrefix = serverModule + "/platform/application/"
const httpapiPrefix = serverModule + "/platform/httpapi/"

func TestPlatformLayerDependencies(t *testing.T) {
	t.Run("core", func(t *testing.T) {
		checkLocalImports(t, ".", corePrefix)
	})
	t.Run("services", func(t *testing.T) {
		checkLocalImports(t, filepath.Join("..", "services"), corePrefix, persistencePrefix, servicesPrefix, schemaPrefix)
	})
	t.Run("persistence", func(t *testing.T) {
		checkLocalImports(t, filepath.Join("..", "persistence"))
	})
	t.Run("schema", func(t *testing.T) {
		checkLocalImports(t, filepath.Join("..", "schema"))
	})
	t.Run("application", func(t *testing.T) {
		checkLocalImports(t, filepath.Join("..", "application"), corePrefix, persistencePrefix, servicesPrefix, applicationPrefix)
	})
	t.Run("http adapters", func(t *testing.T) {
		checkLocalImports(t, filepath.Join("..", "httpapi"), corePrefix, servicesPrefix, applicationPrefix, httpapiPrefix)
	})
	t.Run("assembly", func(t *testing.T) {
		checkLocalImports(t, filepath.Join("..", "backend"), corePrefix, persistencePrefix, servicesPrefix, schemaPrefix, applicationPrefix, httpapiPrefix)
	})
}

func checkLocalImports(t *testing.T, directory string, allowed ...string) {
	t.Helper()
	// Check files for every build tag, even when the test runs on one OS.
	files := token.NewFileSet()
	err := filepath.WalkDir(directory, func(path string, entry fs.DirEntry, err error) error {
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
			if !local {
				continue
			}
			valid := false
			for _, prefix := range allowed {
				if name == strings.TrimSuffix(prefix, "/") || strings.HasSuffix(prefix, "/") && strings.HasPrefix(name, prefix) {
					valid = true
					break
				}
			}
			if !valid {
				t.Errorf("%s imports %q outside its layer", files.Position(dependency.Pos()), name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
