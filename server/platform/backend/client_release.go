package backend

import (
	"net/http"
	"slices"
)

const clientReleaseHeader = "Astra-Client-Release"

// VerifiedRelease records the deployment inputs that were verified at startup.
// Paths and local configuration credentials are deliberately absent.
type VerifiedRelease struct {
	ProtocolVersion uint32            `json:"protocol_version"`
	Release         string            `json:"release"`
	ServerSHA256    string            `json:"server_sha256,omitempty"`
	NativeSHA256    string            `json:"native_sha256,omitempty"`
	ClientManifests []string          `json:"client_manifests,omitempty"`
	Modes           map[string]string `json:"mode_fingerprints"`
}

func ValidReleaseDigest(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, digit := range value {
		if !('0' <= digit && digit <= '9' || 'a' <= digit && digit <= 'f') {
			return false
		}
	}
	return true
}

func (a *API) requireClientRelease(r *http.Request) error {
	if a.hostStartup.Release == nil || len(a.hostStartup.Release.ClientManifests) == 0 {
		return nil
	}
	values := r.Header.Values(clientReleaseHeader)
	if len(values) != 1 || !slices.Contains(a.hostStartup.Release.ClientManifests, values[0]) {
		return &HTTPError{Status: http.StatusConflict, Code: "client_release_mismatch", Message: "install a client from the current release"}
	}
	return nil
}
