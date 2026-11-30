package duel

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/schema"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/realtime/topics"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/accesschanges"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/results"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func components() []schema.Component {
	return []schema.Component{
		identity.SchemaV1(), schema.PrimitivesV1(), characters.SchemaV1(), topics.SchemaV1(), accesschanges.SchemaV1(),
		worlds.SchemaV1(), results.SchemaV1(), directory.SchemaV1(), admission.SchemaV1(), matchmaking.SchemaV1(),
	}
}

func Migrate(ctx context.Context, dsn string) error {
	db, _, err := postgres.Open(ctx, dsn, postgres.DefaultPool())
	if err != nil {
		return err
	}
	defer db.Close()
	return schema.Install(ctx, db, components()...)
}

func checkSchema(ctx context.Context, db *sql.DB) error {
	return schema.CheckSelection(ctx, db, components()...)
}
