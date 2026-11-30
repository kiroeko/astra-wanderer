// Package httpapi defines the HTTP policies supplied by an application's host.
package httpapi

import (
	"context"
	"net/http"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
)

type Endpoint = func(http.ResponseWriter, *http.Request) error
type AccountEndpoint = func(http.ResponseWriter, *http.Request, identity.Identity) error

// HTTPError carries a feature error through the host's HTTP policy.
type HTTPError struct {
	Status        int
	Code, Message string
}

func (e *HTTPError) Error() string { return e.Message }

// The host owns timeouts, error responses, authentication and authorization.
// A feature registers its routes with just the policies it uses.
type Public = func(pattern string, handle Endpoint)
type Player = func(pattern string, handle AccountEndpoint)
type Operator = func(pattern, permission string, handle AccountEndpoint)

type Authenticate = func(context.Context, string) (identity.Identity, error)

func AuthenticateBearer(r *http.Request, authenticate Authenticate) (identity.Identity, error) {
	scheme, token, found := strings.Cut(r.Header.Get("Authorization"), " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return identity.Identity{}, identity.ErrUnauthorized
	}
	return authenticate(r.Context(), token)
}

// BearerHash identifies the live access credential when a write must recheck it
// inside the domain transaction. Route authentication runs before this call.
func BearerHash(r *http.Request) ([32]byte, error) {
	_, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	hash, valid := credentials.TokenHash(token)
	if !valid {
		return hash, identity.ErrUnauthorized
	}
	return hash, nil
}
