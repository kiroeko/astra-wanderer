package identity

import "crypto/sha256"

// ProviderOwnerHash retains proof of a commerce binding without storing the
// provider's external account ID. Account-attributed evidence uses an empty digest.
func ProviderOwnerHash(id string) []byte {
	if id == "" {
		return []byte{}
	}
	sum := sha256.Sum256([]byte(id))
	return sum[:]
}
