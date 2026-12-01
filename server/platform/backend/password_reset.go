package backend

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

var errResetUnavailable = errors.New("password recovery is unavailable")

type PasswordResetSender func(ctx context.Context, recipient, code string) error

func (a *API) registerPasswordResetRoutes() {
	a.handle("POST /v1/accounts/password-reset/requests", a.rateAuth(func(w http.ResponseWriter, r *http.Request) error {
		if a.resetSender == nil {
			return errResetUnavailable
		}
		var input struct {
			Username string `json:"username"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		if username, valid := identity.NormalizeUsername(input.Username); valid {
			select {
			case a.resetRequests <- username:
			default:
				return errRateLimited
			}
		}
		return emptyResponse(w, nil)
	}))
	a.handle("POST /v1/accounts/password-reset", a.rateAuth(func(w http.ResponseWriter, r *http.Request) error {
		var input struct {
			Code     string `json:"code"`
			Password string `json:"password"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		return emptyResponse(w, identity.ResetPassword(r.Context(), a.store.db, a.store.passwords, input.Code, input.Password))
	}))
}

// RunAuthMaintenance delivers email off the request path and reaps expired
// grants in bounded batches. Verification has its own delivery worker.
func (a *API) RunAuthMaintenance(ctx context.Context) {
	if a.emailVerificationSender != nil {
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			a.runEmailVerificationDelivery(ctx)
		}()
		defer func() { <-stopped }()
	}

	cleanup := time.NewTicker(time.Minute)
	defer cleanup.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case username := <-a.resetRequests:
			a.deliverPasswordReset(ctx, username)
		case <-cleanup.C:
			work, cancel := context.WithTimeout(ctx, time.Second)
			err := identity.PruneExpiredPasswordResets(work, a.store.db)
			err = errors.Join(err, identity.PruneExpiredEmailVerifications(work, a.store.db), staff.PruneExpiredInvitations(work, a.store.db))
			cancel()
			if err != nil && ctx.Err() == nil {
				a.logger.Warn("Expired authentication grants could not be cleaned up", "error", err)
			}
		}
	}
}

func (a *API) deliverPasswordReset(ctx context.Context, username string) {
	work, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	mail, err := identity.StartPasswordReset(work, a.store.db, username)
	if err != nil {
		a.logger.Warn("Could not prepare password reset")
		return
	}
	if mail.Code != "" && a.resetSender(work, mail.Recipient, mail.Code) != nil {
		a.logger.Warn("Could not deliver password reset")
	}
}
