package mail

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

type service struct {
	db *sql.DB
}

func RegisterRoutes(protect httpapi.Player, db *sql.DB) {
	s := service{db: db}
	protect("GET /v1/player-save/mail", s.list)
	protect("POST /v1/player-save/mail/{mail}/claim", s.claim)
	protect("DELETE /v1/player-save/mail/{mail}", s.delete)
}

func (s service) list(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	var before int64
	if raw := r.URL.Query().Get("before"); raw != "" {
		var err error
		before, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || before <= 0 {
			return postgres.ErrInvalid
		}
	}
	ctx := r.Context()
	character, err := assets.AccountBackpack(ctx, s.db, user.ID)
	if err != nil {
		return err
	}
	result, err := assets.ReadMail(ctx, s.db, character, before)
	return httpjson.OK(w, result, err)
}

func (s service) claim(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	mail, err := strconv.ParseInt(r.PathValue("mail"), 10, 64)
	key := r.Header.Get("Idempotency-Key")
	if err != nil || mail <= 0 || !keys.Valid(key, 96) {
		return postgres.ErrInvalid
	}
	ctx := r.Context()
	result, err := postgres.InTx(ctx, s.db, func(tx *sql.Tx) (assets.RewardBundle, error) {
		writer, err := backpack.LockSessionTx(ctx, tx, user)
		if err != nil {
			return assets.RewardBundle{}, err
		}
		return writer.ClaimMail(ctx, mail, key)
	})
	return httpjson.OK(w, result, backpack.HTTPError(err))
}

func (s service) delete(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	mail, err := strconv.ParseInt(r.PathValue("mail"), 10, 64)
	if err != nil || mail <= 0 {
		return postgres.ErrInvalid
	}
	ctx := r.Context()
	_, err = postgres.InTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		writer, err := backpack.LockSessionTx(ctx, tx, user)
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, writer.DeleteMail(ctx, mail)
	})
	if err != nil {
		return backpack.HTTPError(err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func PruneExpired(ctx context.Context, db *sql.DB) error {
	return assets.PruneExpiredMail(ctx, db)
}
