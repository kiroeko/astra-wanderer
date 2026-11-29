package backend

import (
	"crypto/rand"
	"os"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/schema"
)

func TestPostgresSchemaComponentDependencies(t *testing.T) {
	dsn := os.Getenv("ASTRA_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set ASTRA_TEST_POSTGRES_DSN to a disposable test database")
	}
	ctx := t.Context()
	store, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	components := platformComponents()
	for _, component := range components {
		t.Run(component.Name, func(t *testing.T) {
			// The temporary namespace hides all platform tables outside this
			// dependency closure. Rolling back removes the test DDL.
			tx, err := store.DB().BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			namespace := `"schema_probe_` + rand.Text() + `"`
			if _, err := tx.ExecContext(ctx, "CREATE SCHEMA "+namespace); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.ExecContext(ctx, "SET LOCAL search_path TO "+namespace); err != nil {
				t.Fatal(err)
			}
			needed := map[string]bool{component.Name: true}
			for i := len(components) - 1; i >= 0; i-- {
				if needed[components[i].Name] {
					for _, dependency := range components[i].Requires {
						needed[dependency] = true
					}
				}
			}
			var selection []schema.Component
			for _, candidate := range components {
				if needed[candidate.Name] {
					selection = append(selection, candidate)
				}
			}
			if err := schema.InstallTx(ctx, tx, selection...); err != nil {
				t.Fatal(err)
			}
		})
	}
}
