package architecture_test

import (
	"os/exec"
	"strings"
	"testing"
)

// Check the production dependency graph, including indirect imports. Integration
// tests may assemble all layers, just like cmd/astra.
func TestServerLayerDependencies(t *testing.T) {
	const module = "github.com/kiroeko/astra-wanderer/server/"
	for _, layer := range []struct {
		packages string
		forbid   []string
	}{
		{"../../netcode/...", []string{module + "gameplay", module + "backend", module + "native", module + "internal/outbox", "database/sql"}},
		{"../outbox/...", []string{module + "gameplay", module + "backend", module + "native", module + "netcode", module + "wire", "database/sql"}},
		{"../../gameplay/...", []string{module + "backend", module + "native", module + "internal/outbox", "database/sql", "go.etcd.io/bbolt"}},
	} {
		t.Run(layer.packages, func(t *testing.T) {
			output, err := exec.Command("go", "list", "-deps", layer.packages).CombinedOutput()
			if err != nil {
				t.Fatalf("list production dependencies: %v\n%s", err, output)
			}
			for _, dependency := range strings.Fields(string(output)) {
				for _, forbidden := range layer.forbid {
					if dependency == forbidden || strings.HasPrefix(dependency, forbidden+"/") {
						t.Errorf("%s depends on %s", layer.packages, dependency)
					}
				}
			}
		})
	}
}
