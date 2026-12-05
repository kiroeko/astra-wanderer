package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"sync/atomic"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/objectives"
	"github.com/kiroeko/astra-wanderer/server/game/profile"
	"github.com/kiroeko/astra-wanderer/server/game/progression"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/game/shop"
	"github.com/kiroeko/astra-wanderer/server/game/stamina"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/configs"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

// GameplayPersistence provides the shared pool for game-owned transactions.
type GameplayPersistence interface {
	DB() *sql.DB
}

type GameplayConfigs interface {
	Read(ctx context.Context, account, key string) (configs.Release, error)
	ReadTx(ctx context.Context, tx *sql.Tx, account, key string) (configs.Release, error)
}

// RoomObservation carries the fields used by gameplay. Authorized writes
// must go through the seat or world mutation capability that supplied it.
type RoomObservation struct {
	ID, Mode, WorldID, Owner string
	Personal                 bool
	Actor                    netcode.ActorState
	HasActor                 bool
}

// ExplorationSeat binds checks to the original caller and member. A write
// revalidates that seat under the authority's locks in the supplied transaction.
type ExplorationSeat interface {
	Observation() RoomObservation
	CheckPersonal(ctx context.Context) error
	LockCharacter(ctx context.Context, tx *sql.Tx) (characters.Profile, error)
	AuthorityEpoch() uint64
}

type ExplorationAccess interface {
	WithMember(room string, caller identity.Identity, character string, run func(ExplorationSeat) error) error
	WithMemberTransition(ctx context.Context, room string, caller identity.Identity, character string, run func(ExplorationSeat) error) error
}

// FarmWorld calls the mutation with the character and saved world locked in
// the payout and receipt transaction.
type FarmWorld interface {
	UpdatePublicMemberWorld(ctx context.Context, room string, caller identity.Identity, character, mode string,
		mutate func(*sql.Tx, worlds.Snapshot) (json.RawMessage, error)) error
}

type EditableWorld interface {
	UpdateEditableMemberWorld(ctx context.Context, room string, caller identity.Identity, character string,
		mutate func(*sql.Tx, worlds.Snapshot, RoomObservation) (json.RawMessage, error)) error
}

type PersonalMemberWorld interface {
	UpdatePersonalMemberWorld(ctx context.Context, room string, caller identity.Identity, character string,
		mutate func(*sql.Tx, worlds.Snapshot, RoomObservation, worlds.MemberAccess) (json.RawMessage, error)) error
}

type Passages interface {
	PassageRoute(ctx context.Context, from string, caller identity.Identity, character, portal, request string) (string, error)
	Transfer(ctx context.Context, from string, caller identity.Identity, character, key, request string, plan func(RoomObservation) (admission.LinkedTransfer, error)) (admission.Grant, error)
}

// ActivityRooms provides the host-owned seat transitions for a temporary
// activity attached to a saved map. The game owns the roster and entry rules.
type ActivityRooms interface {
	ActivityAlive(ctx context.Context, room string) (bool, error)
	LocalActivity(room string) (admission.ActivityInstance, error)
	CloseActivity(ctx context.Context, room string) error
	CharacterRoom(ctx context.Context, character string) (directory.RoomView, error)
	ConnectedPersonalWorldAccounts(world string) []string
	PersonalMapRoom(ctx context.Context, from, target string) (directory.RoomView, error)
	OpenLinkedActivity(ctx context.Context, origin, owner, mode, request string, members int, enterUntil time.Time) (directory.RoomView, error)
	TransferLinkedActivity(ctx context.Context, from, to string, caller identity.Identity, character, key, request string,
		plan func(RoomObservation) (admission.LinkedTransfer, error)) (admission.Grant, error)
	LeaveActivity(ctx context.Context, room string, caller identity.Identity, character string) error
}

type settlementSignal func(context.Context, directory.PersonalResultSource, uint64, string, []byte) error

// Service wires this game's persistent operations to its host and content catalog.
type Service struct {
	Store              GameplayPersistence
	Configs            GameplayConfigs
	Exploration        ExplorationAccess
	FarmWorld          FarmWorld
	EditableWorld      EditableWorld
	PersonalWorld      PersonalMemberWorld
	Passages           Passages
	ActivityRooms      ActivityRooms
	layouts            map[string]*exploration.Layout
	growth             GrowthRules
	templates          roles.TemplateCatalog
	quests             quests.Catalog
	inventory          assets.InventoryRules
	food               FoodRules
	objectives         objectives.Catalog
	progression        progression.Rules
	stamina            stamina.Rules
	profiles           profile.Rules
	shop               shop.Catalog
	worldPolicies      map[string]WorldPolicy
	enabledHomes       map[string]bool
	questHost          string
	startingWorld      string
	activities         []Activity
	SignalRoom         func(context.Context, string, string, []byte) ([]byte, error)
	OwnedPersonalRooms func(context.Context, string) ([]directory.RoomView, error)
	HasFormationSeat   func(context.Context, *sql.Tx, string) (bool, error)
	HasDungeonSeat     func(context.Context, *sql.Tx, string, string) (bool, error)
	HasWorldGuests     func(context.Context, *sql.Tx, string, string) (bool, error)
	CloseQuestRoom     func(context.Context, string, string) error
	OpenOwnedWorld     func(context.Context, identity.Identity, string, string) (admission.Grant, error)
	OpenOwnedWorldMap  func(context.Context, identity.Identity, string, string) (admission.Grant, error)
	VisitSavedWorld    func(context.Context, identity.Identity, string, string, string) (admission.Grant, error)
	VisitSavedWorldAt  func(context.Context, identity.Identity, string, string, string, worlds.PersonalPosition) (admission.Grant, error)
	ResumeVisitAt      func(context.Context, identity.Identity, string, string, string, worlds.PersonalPosition) (admission.Grant, error)
	DepartEnteredWorld func(context.Context, identity.Identity, string, admission.WorldSeat) error
	OpenActivityRoom   func(context.Context, identity.Identity, string, string, json.RawMessage) (admission.Grant, error)
	MatchActivity      func(context.Context, identity.Identity, matchmaking.Request) (matchmaking.Status, error)
	settlementSignal   atomic.Pointer[settlementSignal]
}

// NewService receives validated authored layouts from the release catalog.
// The simulation and the gameplay service treat those compiled maps as immutable.
func NewService(store GameplayPersistence, configs GameplayConfigs, layouts map[string]*exploration.Layout,
	growth GrowthRules, templates roles.TemplateCatalog, start PlayerStart) *Service {
	return &Service{Store: store, Configs: configs, layouts: layouts, growth: growth, templates: templates,
		quests: start.quests, inventory: start.inventoryRules(), food: start.foodRules(), objectives: start.objectives, progression: start.progression, stamina: start.stamina, profiles: start.profiles, shop: start.shop,
		worldPolicies: start.worldPolicies, startingWorld: start.mode, questHost: rand.Text()}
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
