package exploration

import (
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
)

var ErrInteractionOutOfRange = &httpapi.HTTPError{
	Status: http.StatusConflict, Code: "interaction_out_of_range",
	Message: "exploration interaction is unavailable at the current position",
}
