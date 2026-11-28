//go:build windows && amd64

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/native"
	"github.com/kiroeko/astra-wanderer/server/netcode"
)

func TestCLIReplaysHistoricalCombatDigests(t *testing.T) {
	dll := os.Getenv("ASTRA_NATIVE_DLL")
	if dll == "" {
		t.Skip("set ASTRA_NATIVE_DLL or use the integration test script")
	}
	// Golden output from commit 01dcff5 includes an active buff in both
	// fixtures and the original two-contributor death payload in the expedition.
	for _, mode := range []struct{ name, current string }{{"arena", native.ArenaRuleset}, {"expedition", native.ExpeditionRuleset}} {
		t.Run(mode.name, func(t *testing.T) {
			path := filepath.Join("..", "..", "native", "testdata", mode.name+"-v1.jsonl")
			args := []string{"-dll", dll, "-file", path}
			if err := inspectReplay(args); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			// Both generations use the same input and v1 journal schema; only
			// the named frame projection differs. The first buff changes tick 1.
			data = bytes.Replace(data, []byte(mode.name+"/v1"), []byte(mode.current), 1)
			path = filepath.Join(t.TempDir(), "current-rules.jsonl")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			var drift *netcode.ReplayDivergence
			if err := inspectReplay([]string{"-dll", dll, "-file", path}); !errors.As(err, &drift) || drift.Tick != 1 {
				t.Fatalf("using current rules on the historical file: %v", err)
			}
		})
	}
}
