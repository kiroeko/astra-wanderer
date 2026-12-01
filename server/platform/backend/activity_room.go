package backend

import (
	"context"
	"crypto/sha256"
	"fmt"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

// OpenUnlistedRoom reserves a seat in a caller-owned transient instance.
// Request keys let a repeated entry reuse the same instance while it is live.
func (r *Rooms) OpenUnlistedRoom(ctx context.Context, user Identity, character, mode string) (admission.Grant, error) {
	profile, err := r.store.Character(ctx, user.ID, character)
	if err != nil {
		return admission.Grant{}, err
	}
	profile.roomAccess = roomAccessFor(user)
	key := fmt.Sprintf("resume-%x", sha256.Sum256([]byte(character+"/"+mode)))
	name := r.modes[mode].Name
	if !validName(name) {
		name = mode
	}
	room, err := r.Create(ctx, user.ID, directory.CreateRoom{Name: name, Mode: mode, Unlisted: true}, key)
	if err != nil {
		return admission.Grant{}, err
	}
	grants, err := r.reserveHosted(ctx, room, []Character{profile}, nil)
	if err != nil {
		return admission.Grant{}, err
	}
	return grants[0], nil
}
