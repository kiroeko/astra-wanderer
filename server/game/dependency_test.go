package game

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestGameplayBuildDoesNotImportBackend(t *testing.T) {
	command := exec.CommandContext(t.Context(), "go", "list", "-deps", "-f", "{{.ImportPath}}", ".")
	command.Env = append(os.Environ(), "GOWORK=off")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("list standalone gameplay dependencies: %v\n%s", err, output)
	}
	for _, dependency := range strings.Fields(string(output)) {
		if dependency == "github.com/kiroeko/astra-wanderer/server/platform/backend" {
			t.Fatal("gameplay imports the full backend assembly")
		}
	}
}
