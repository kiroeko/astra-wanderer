package backend

import (
	"context"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

const emailVerificationPath = "/v1/accounts/email-verification"

var errEmailVerificationUnavailable = &HTTPError{Status: http.StatusServiceUnavailable, Code: "email_verification_unavailable", Message: "email verification delivery is unavailable"}

type EmailVerificationSender func(ctx context.Context, recipient, code string) error

type emailVerificationRequest struct {
	account string
	email   string
}

type emailVerificationView struct {
	Available  bool       `json:"available"`
	Verified   bool       `json:"verified"`
	VerifiedAt *time.Time `json:"verified_at,omitempty"`
}

func (a *API) registerEmailVerificationRoutes() {
	a.Protect("GET "+emailVerificationPath, func(w http.ResponseWriter, r *http.Request, user Identity) error {
		proof, err := identity.EmailVerification(r.Context(), a.store.db, user.ID)
		if err != nil {
			return err
		}
		return Respond(w, emailVerificationView{
			Available: a.emailVerificationSender != nil && proof.HasEmail, Verified: proof.VerifiedAt != nil, VerifiedAt: proof.VerifiedAt,
		}, nil)
	})
	a.handle("POST "+emailVerificationPath+"/requests", a.rateAuth(func(w http.ResponseWriter, r *http.Request) error {
		user, err := a.authenticate(r, "game")
		if err != nil {
			return err
		}
		if a.emailVerificationSender == nil {
			return errEmailVerificationUnavailable
		}
		if user.Email == "" {
			return ErrConflict
		}
		select {
		case a.emailVerificationRequests <- emailVerificationRequest{account: user.ID, email: user.Email}:
			return emptyResponse(w, nil)
		default:
			return errRateLimited
		}
	}))
	a.Protect("POST "+emailVerificationPath, func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input struct {
			Code string `json:"code"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		return emptyResponse(w, identity.ConfirmEmailVerification(r.Context(), a.store.db, user, input.Code))
	})
}

func (a *API) runEmailVerificationDelivery(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case request := <-a.emailVerificationRequests:
			if ctx.Err() != nil {
				return
			}
			a.deliverEmailVerification(ctx, request)
		}
	}
}

func (a *API) deliverEmailVerification(ctx context.Context, request emailVerificationRequest) {
	work, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	code, err := identity.StartEmailVerification(work, a.store.db, request.account, request.email)
	if err != nil {
		if ctx.Err() == nil {
			a.logger.Warn("Could not prepare email verification")
		}
		return
	}
	if code != "" && a.emailVerificationSender(work, request.email, code) != nil && ctx.Err() == nil {
		a.logger.Warn("Could not deliver email verification")
	}
}
