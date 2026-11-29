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
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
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

// ExplorationAccess resolves and fences an exploration seat for item actions.
type ExplorationAccess interface {
	WithMember(room, account, character string, run func(backend.MemberRoom) error) error
	LocalRoomActive(room string) bool
	ModeTickRate(mode string) uint32
	CheckPersonalMember(ctx context.Context, member backend.MemberRoom, caller backend.Identity, character string) error
	LockPersonalMemberCharacter(ctx context.Context, tx *sql.Tx, member backend.MemberRoom, caller backend.Identity, character string) (backend.Character, error)
	LockPublicMemberCharacter(ctx context.Context, tx *sql.Tx, member backend.MemberRoom, caller backend.Identity, character string) (backend.Character, error)
}

// FarmWorld calls the mutation with the character and saved world locked in
// the payout and receipt transaction.
type FarmWorld interface {
	UpdatePublicMemberWorld(ctx context.Context, room string, caller backend.Identity, character, mode string,
		mutate func(*sql.Tx, worlds.Snapshot) (json.RawMessage, error)) error
}

type EditableWorld interface {
	UpdateEditableMemberWorld(ctx context.Context, room string, caller backend.Identity, character string,
		mutate func(*sql.Tx, worlds.Snapshot, backend.MemberRoom) (json.RawMessage, error)) error
}

type Passages interface {
	PassageRoute(ctx context.Context, from string, caller backend.Identity, character, portal, request string) (string, error)
	Transfer(ctx context.Context, from string, caller backend.Identity, character, key, request string, plan func(backend.MemberRoom) (backend.LinkedTransfer, error)) (admission.Grant, error)
}

type settlementSignal func(context.Context, directory.PersonalResultSource, uint64, string, []byte) error

// Service wires this game's persistent operations to its host and content catalog.
type Service struct {
	Store            GameplayPersistence
	Configs          GameplayConfigs
	Exploration      ExplorationAccess
	FarmWorld        FarmWorld
	EditableWorld    EditableWorld
	Passages         Passages
	layouts          map[string]*exploration.Layout
	growth           GrowthRules
	templates        TemplateCatalog
	metrics          operationMetrics
	settlementSignal atomic.Pointer[settlementSignal]
}

// NewService receives validated authored layouts from the release catalog.
// The simulation and the gameplay service treat those compiled maps as immutable.
func NewService(store GameplayPersistence, configs GameplayConfigs, layouts map[string]*exploration.Layout,
	growth GrowthRules, templates TemplateCatalog) *Service {
	return &Service{Store: store, Configs: configs, layouts: layouts, growth: growth, templates: templates}
}

// BindSettlementSignal publishes the host's result notification to the running effect worker.
func (s *Service) BindSettlementSignal(send func(context.Context, directory.PersonalResultSource, uint64, string, []byte) error) {
	if send == nil {
		s.settlementSignal.Store(nil)
		return
	}
	signal := settlementSignal(send)
	s.settlementSignal.Store(&signal)
}
