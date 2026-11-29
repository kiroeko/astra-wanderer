package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"sync/atomic"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/configs"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

// GameplayPersistence provides the shared transaction pool for game tables and
// read access to the platform-owned character profile.
type GameplayPersistence interface {
	DB() *sql.DB
	Character(ctx context.Context, account, id string) (backend.Character, error)
}

type GameplayConfigs interface {
	Read(ctx context.Context, account, key string) (configs.Release, error)
	ReadTx(ctx context.Context, tx *sql.Tx, account, key string) (configs.Release, error)
}

// GameplayRooms provides the authority checks and world mutation boundaries
// used by gameplay. The platform continues to own room placement and leases.
type GameplayRooms interface {
	Get(room string) (directory.RoomView, error)
	WithMember(room, account, character string, run func(backend.MemberRoom) error) error
	LocalRoomActive(room string) bool
	ModeTickRate(mode string) uint32
	CheckPersonalMember(ctx context.Context, member backend.MemberRoom, caller backend.Identity, character string) error
	RequirePersonalMemberTx(ctx context.Context, tx *sql.Tx, member backend.MemberRoom, caller backend.Identity, character string) error
	FencePersonalAction(ctx context.Context, tx *sql.Tx, member backend.MemberRoom, caller backend.Identity, character string) error
	LockPublicMemberCharacter(ctx context.Context, tx *sql.Tx, member backend.MemberRoom, caller backend.Identity, character string) (backend.Character, error)
	UpdateMemberWorld(ctx context.Context, room, account, character, mode string, mutate func(*sql.Tx, backend.WorldSnapshot) (json.RawMessage, error)) error
	UpdateMemberWorldAs(ctx context.Context, room, account, character, mode string, mutate func(*sql.Tx, backend.WorldSnapshot, backend.MemberRoom) (json.RawMessage, error)) error
	PassageRoute(ctx context.Context, from string, caller backend.Identity, character, portal, request string) (string, error)
	Transfer(ctx context.Context, from string, caller backend.Identity, character, key, request string, plan func(backend.MemberRoom) (backend.LinkedTransfer, error)) (admission.Grant, error)
	SignalPersonalResult(ctx context.Context, source backend.PersonalResultSource, epoch uint64, name string, payload []byte) error
}

type settlementSignal func(context.Context, backend.PersonalResultSource, uint64, string, []byte) error

// Service wires this game's persistent operations to its host and content catalog.
type Service struct {
	Store            GameplayPersistence
	Configs          GameplayConfigs
	Rooms            GameplayRooms
	Layouts          map[string]*exploration.Layout
	Growth           GrowthRules
	Templates        TemplateCatalog
	metrics          operationMetrics
	settlementSignal atomic.Pointer[settlementSignal]
}

// BindRooms publishes the authority to the already-running effect worker.
// The HTTP service is assembled before accepting requests.
func (s *Service) BindRooms(rooms GameplayRooms) {
	s.Rooms = rooms
	if rooms == nil {
		s.settlementSignal.Store(nil)
		return
	}
	signal := settlementSignal(rooms.SignalPersonalResult)
	s.settlementSignal.Store(&signal)
}
