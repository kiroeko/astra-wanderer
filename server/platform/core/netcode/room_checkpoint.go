package netcode

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
)

const MaxRoomCheckpointBytes = 2 << 20

const restoredSeatRendezvous = 2 * time.Second

var ErrRoomRecoveryUnsupported = errors.New("room does not support authority checkpoints")
var ErrRoomRecoveryPending = errors.New("room is between stable authority checkpoints")
var ErrRoomCheckpointBudget = errors.New("authority checkpoint exceeds storage budget")
var errRestoredRoomResumeElapsed = errors.New("restored room had no eligible resume before its deadline")

// RoomRecovery enables serial capture between ticks. An optional checkpoint
// restores authority before the server registers the room. A caller publishing
// that room across processes must first fence the previous owner.
type RoomRecovery struct {
	Checkpoint []byte
	// Authority identifies the current persistence owner for critical commits.
	// The platform treats it as opaque. It is never sent to room clients.
	Authority string
	// ResumeBy parks a restored room for original seats. Previously linked
	// seats may rendezvous for a short, fixed grace after the first arrives.
	// Each seat keeps its remaining budget, capped by this outer deadline.
	ResumeBy time.Time
	// CheckResume verifies a restored principal after its token matches and
	// before its first resumed connection. A failed check never opens the seat.
	CheckResume func(context.Context, string) (bool, error)
	// ReadyToCapture can postpone periodic checkpoints until previously
	// published effects have crossed their durable recovery boundary. It must
	// return promptly and runs on the room loop between completed ticks.
	ReadyToCapture func() bool
	// RetrySignals allows deterministic, idempotent room signals. A trusted
	// sender must retry undelivered input because the queue belongs to one host.
	RetrySignals bool
	// Publish runs after restoring the world and before registering it with the
	// transport. A published room's endpoint answers resume attempts with a
	// retryable response until the server completes that registration.
	Publish func(*Room) error
}

// RoomResultCheckpoint is a private image of the same tick as a durable room
// result. The writer verifies Authority against the current room lease.
type RoomResultCheckpoint struct {
	Authority string
	Data      []byte
}

// ResultCheckpoint captures the unpublished tick from a synchronous event
// committer. The committer stores it in the same transaction as the effect.
// Read it only within that callback and only for effects that need durability.
func (batch RoomEvents) ResultCheckpoint() (RoomResultCheckpoint, error) {
	if batch.checkpoint == nil {
		return RoomResultCheckpoint{}, nil
	}
	return batch.checkpoint()
}

// RestoredFromCheckpoint ties the local runtime to the exact image whose
// ownership was moved, even if several images share the same room epoch.
func (r *Room) RestoredFromCheckpoint(digest [sha256.Size]byte) bool {
	return digest != [sha256.Size]byte{} && r.restoredCheckpoint == digest
}

// BindRecoveredActor attaches a progress projection during the unpublished
// recovery hook. A registered or ordinary room owns its own bindings.
func (r *Room) BindRecoveredActor(principal string, checkpoint *ActorCheckpoint) error {
	if r.started.Load() || r.restoredCheckpoint == [sha256.Size]byte{} || checkpoint == nil {
		return ErrInvalidAdmission
	}
	seat := r.identities[principal]
	if seat == nil {
		return ErrInvalidAdmission
	}
	state, found := r.latest.controlledAt(r.tick, seat.id)
	if !found {
		return ErrInvalidAdmission
	}
	checkpoint.state.Store(&state)
	seat.checkpoint = checkpoint
	return nil
}

type checkpointSimulation struct {
	Tick           Tick
	World          []byte
	Grid           *RecordGrid          `json:",omitempty"`
	History        []checkpointFrame    // Consecutive restartable frames ending at Tick.
	BufferedActors []bufferedActorFrame `json:",omitempty"` // Older views referenced by pending commands.
}

type checkpointReceipt struct {
	Sequence uint64
	Tick     Tick
	Code     wire.ResultCode
	Payload  []byte `json:",omitempty"`
}

type checkpointSeat struct {
	ID                ActorID
	Principal         string
	ResumeHash        [sha256.Size]byte
	Linked            bool
	Reconnect         ReconnectRetention
	ResumeTicks       Tick
	ResumeDeadline    int64 // UTC Unix nanoseconds, only while awaiting a reconnect.
	MoveSequence      uint64
	ActionSequence    uint64
	InputSequence     uint64
	LinkVersion       uint64
	LifecycleSequence uint64
	Admitted, Hidden  bool
	Results           []checkpointReceipt
	DeferredActions   []deferredAction `json:",omitempty"`
}

type roomCheckpoint struct {
	Format         int
	Room           string
	Epoch          uint64
	Ruleset        string
	Config         RoomConfig
	Initial        [sha256.Size]byte
	StateContracts [sha256.Size]byte
	Simulation     checkpointSimulation
	WorldRevision  uint64            `json:",omitempty"`
	Chunks         *checkpointChunks `json:",omitempty"`
	NextActor      ActorID
	SeatLimit      int
	ReservationTTL time.Duration
	Accepting      bool
	Seats          []checkpointSeat
}

type checkpointResponse struct {
	data []byte
	err  error
}

// RecoveryCheckpointIdentity describes durable ownership without exposing
// resume credentials, digests, or private simulation data to the directory.
type RecoveryCheckpointIdentity struct {
	Room, Ruleset string
	Epoch         uint64
	Tick          Tick
	Principals    []string
	WorldRevision uint64
}

// InspectRecoveryCheckpoint validates the checkpoint envelope and ownership
// metadata. Registering a restored room additionally checks the world state.
func InspectRecoveryCheckpoint(data []byte) (RecoveryCheckpointIdentity, error) {
	checkpoint, err := decodeRoomCheckpoint(data)
	if err != nil {
		return RecoveryCheckpointIdentity{}, err
	}
	if checkpoint.Simulation.Tick == 0 || checkpoint.Simulation.Tick >= 1<<52 || !validRoomName(checkpoint.Room) ||
		checkpoint.Ruleset == "" || len(checkpoint.Ruleset) > 128 || checkpoint.Config.validate() != nil {
		return RecoveryCheckpointIdentity{}, errors.New("invalid authority checkpoint identity")
	}
	principals := make([]string, len(checkpoint.Seats))
	for i, seat := range checkpoint.Seats {
		if !validAdmission(Admission{Principal: seat.Principal}) {
			return RecoveryCheckpointIdentity{}, errors.New("invalid authority checkpoint principal")
		}
		principals[i] = seat.Principal
	}
	slices.Sort(principals)
	if len(slices.Compact(slices.Clone(principals))) != len(principals) {
		return RecoveryCheckpointIdentity{}, errors.New("duplicate authority checkpoint principal")
	}
	return RecoveryCheckpointIdentity{Room: checkpoint.Room, Ruleset: checkpoint.Ruleset, Epoch: checkpoint.Epoch,
		Tick: checkpoint.Simulation.Tick, Principals: principals, WorldRevision: checkpoint.WorldRevision}, nil
}

// Checkpoint retrieves a completed checkpoint without performing persistence
// work on the room owner. Pending seat tickets and transport queues are not
// transferred. Active and reconnecting seats keep their existing credentials.
func (r *Room) Checkpoint(ctx context.Context) ([]byte, error) {
	if !r.RecoveryEnabled() {
		return nil, ErrRoomRecoveryUnsupported
	}
	if !r.started.Load() || r.Closed() {
		return nil, ErrRoomClosed
	}
	reply := make(chan checkpointResponse, 1)
	select {
	case r.checkpointRequests <- reply:
	case <-r.done:
		return nil, ErrRoomClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case snapshot := <-reply:
		return snapshot.data, snapshot.err
	case <-r.done:
		return nil, ErrRoomClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// RecoveryEnabled reports whether this room supports authority checkpoints.
func (r *Room) RecoveryEnabled() bool { return r.checkpointRequests != nil }

func (r *Room) captureCheckpoint() (_ []byte, err error) {
	return r.captureCheckpointAt(r.tick, nil, r.stateRevision, nil)
}

func (r *Room) captureResultCheckpoint(input TickInput, frame Frame, denied []ActionHookResult) (RoomResultCheckpoint, error) {
	if len(frame.KickActors) != 0 {
		return RoomResultCheckpoint{}, ErrRoomRecoveryPending
	}
	decisions := make(map[actionKey]checkpointReceipt, len(input.Commands)+len(denied))
	for index, action := range input.Commands {
		if seat := r.seats[action.Actor]; seat != nil && seat.isDeferred(action.Sequence) {
			continue
		}
		code, payload := commandReceipt(frame, index)
		decisions[actionKey{action.Actor, action.Sequence}] = checkpointReceipt{action.Sequence, input.Tick, code, payload}
	}
	for _, decision := range denied {
		decisions[actionKey{decision.Caller.Actor, decision.Sequence}] = checkpointReceipt{decision.Sequence, input.Tick, decision.Code, nil}
	}
	worldRevision := r.stateRevision
	if input.WorldState != nil {
		worldRevision = input.WorldState.Revision
	}
	state, err := r.captureCheckpointAt(input.Tick, &frame, worldRevision, decisions)
	return RoomResultCheckpoint{Authority: r.recoveryAuthority, Data: state}, err
}

func (r *Room) captureCheckpointAt(tick Tick, frame *Frame, worldRevision uint64, decisions map[actionKey]checkpointReceipt) (_ []byte, err error) {
	operation := "capture authority checkpoint"
	defer recoverRoomPanic(&err, &operation, tick)
	if r.active != nil && !r.active() {
		return nil, errRoomAuthorityLost
	}
	if r.waitingForResume || len(r.nextSeats) != 0 || tick == 0 || frame == nil && r.termination.Load() != nil {
		return nil, ErrRoomRecoveryPending
	}
	if frame == nil && r.checkpointReady != nil && !r.checkpointReady() {
		return nil, ErrRoomRecoveryPending
	}
	world, err := r.world.(ReplayCheckpointWorld).SaveReplayState()
	if err != nil {
		return nil, err
	}
	if len(world) > MaxRoomCheckpointBytes-sha256.Size {
		return nil, errCheckpointBudget
	}
	image := roomCheckpoint{Format: ProtocolVersion, Room: r.name, Epoch: r.epoch, Ruleset: r.checkpointRuleset,
		Config: r.config, Initial: r.checkpointInitial, StateContracts: r.checkpointSchema,
		NextActor: r.nextActor, SeatLimit: r.seatLimit, WorldRevision: worldRevision,
		ReservationTTL: r.reservationTTL, Accepting: r.accepting,
		Simulation: checkpointSimulation{Tick: tick, World: world}}
	if err := r.latest.captureProjection(&image.Simulation, frame); err != nil {
		return nil, err
	}
	if err := r.captureBufferedActorFrames(&image.Simulation); err != nil {
		return nil, err
	}
	if image.Chunks, err = r.captureCheckpointChunks(tick, frame); err != nil {
		return nil, err
	}
	for _, id := range slices.Sorted(maps.Keys(r.seats)) {
		s := r.seats[id]
		linked := s.peer != nil
		if s.baselineTick == 0 && frame == nil {
			return nil, ErrRoomRecoveryPending
		}
		saved := checkpointSeat{ID: s.id, Principal: s.principal, ResumeHash: s.resumeHash, Linked: linked, Reconnect: s.reconnect,
			MoveSequence: s.moveSequence, ActionSequence: s.actionSeq, InputSequence: s.stepInputs.consumed,
			LinkVersion: s.linkVersion, LifecycleSequence: s.lifecycleSequence, Admitted: s.membershipAdmitted, Hidden: s.membershipHidden,
			DeferredActions: s.deferredActions}
		if !linked {
			now, deadline := time.Now(), s.reconnectBy()
			if s.reconnectExpired(tick, now) {
				return nil, ErrRoomRecoveryPending
			}
			saved.ResumeDeadline = deadline.UnixNano()
			saved.ResumeTicks = retentionTicks(deadline.Sub(now), r.config.TicksPerSecond)
			if s.resumeBy.IsZero() {
				saved.ResumeTicks = min(saved.ResumeTicks, s.expires-tick)
			}
		}
		for index := range s.results {
			result := &s.results[index]
			if result.Sequence == 0 {
				continue
			}
			if receipt, found := decisions[actionKey{id, result.Sequence}]; found {
				saved.Results = append(saved.Results, receipt)
			} else if result.Code == wire.ResultCode_RESULT_CODE_UNSPECIFIED {
				return nil, ErrRoomRecoveryPending
			} else {
				saved.Results = append(saved.Results, checkpointReceipt{result.Sequence, Tick(result.Tick), result.Code, result.Payload})
			}
		}
		image.Seats = append(image.Seats, saved)
	}
	data, err := json.Marshal(image)
	if err != nil {
		return nil, err
	}
	if len(data) > MaxRoomCheckpointBytes-sha256.Size {
		return nil, errCheckpointBudget
	}
	sum := sha256.Sum256(data)
	return append(data, sum[:]...), nil
}

func decodeRoomCheckpoint(data []byte) (*roomCheckpoint, error) {
	if len(data) <= sha256.Size || len(data) > MaxRoomCheckpointBytes {
		return nil, errors.New("invalid authority checkpoint length")
	}
	payload, checksum := data[:len(data)-sha256.Size], data[len(data)-sha256.Size:]
	sum := sha256.Sum256(payload)
	if !bytes.Equal(sum[:], checksum) {
		return nil, errors.New("authority checkpoint checksum failed")
	}
	var saved roomCheckpoint
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&saved); err != nil {
		return nil, fmt.Errorf("read authority checkpoint: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF || saved.Format != ProtocolVersion || saved.Epoch == 0 ||
		saved.StateContracts == [sha256.Size]byte{} ||
		saved.NextActor == 0 || saved.NextActor > 1<<31 || saved.SeatLimit < 1 || saved.SeatLimit > saved.Config.MaxPlayers ||
		saved.ReservationTTL <= 0 || saved.ReservationTTL > MaxReservationTTL || len(saved.Seats) > saved.Config.MaxPlayers {
		return nil, errors.New("invalid authority checkpoint metadata")
	}
	return &saved, nil
}

func (r *Room) restoreCheckpoint(saved *roomCheckpoint, grid *RecordGrid) (Frame, error) {
	history, frame, err := saved.Simulation.restore(r.world.(ReplayCheckpointWorld), r.config, grid,
		r.projectionFields, uint32(len(r.latest.bufferedActors)))
	if err != nil {
		return Frame{}, err
	}
	r.latest, r.tick, r.nextActor = history, saved.Simulation.Tick, saved.NextActor
	r.seatLimit, r.reservationTTL, r.accepting = saved.SeatLimit, saved.ReservationTTL, saved.Accepting
	if r.stateRevision = saved.WorldRevision; r.stateRevision != 0 {
		r.worldState.Store(&WorldStateInput{Revision: r.stateRevision})
	}
	r.nextRecordPublish = r.tick + r.recordInterval
	for _, entry := range saved.Seats {
		if err := r.restoreCheckpointSeat(entry, frame); err != nil {
			return Frame{}, err
		}
	}
	if err := r.restoreCheckpointChunks(saved.Chunks, frame.Actors); err != nil {
		return Frame{}, err
	}
	r.membershipDirty = true
	r.publishMembership()
	return frame, nil
}

func (r *Room) waitForOriginalSeat(deadline time.Time) {
	r.waitingForResume = true
	now := time.Now()
	for _, seat := range r.seats {
		seat.resumeBy = now.Add(min(seat.reconnectDeadline.Sub(now), deadline.Sub(now)))
	}
}

func (r *Room) restoredSeatsReady(now time.Time) bool {
	if len(r.byPeer) == 0 {
		return false
	}
	if r.resumeTogetherUntil.IsZero() {
		r.resumeTogetherUntil = now.Add(restoredSeatRendezvous)
	}
	if now.Before(r.resumeTogetherUntil) {
		for _, seat := range r.seats {
			if seat.resumeTogether && seat.peer == nil {
				return false
			}
		}
	}
	return true
}

func (r *Room) restoreCheckpointSeat(entry checkpointSeat, frame Frame) error {
	if entry.ID == 0 || entry.ID >= r.nextActor || r.seats[entry.ID] != nil ||
		!validAdmission(Admission{Principal: entry.Principal}) || r.identities[entry.Principal] != nil ||
		entry.ResumeHash == [sha256.Size]byte{} || r.byToken[entry.ResumeHash] != nil ||
		entry.LinkVersion == 0 || !entry.Reconnect.valid() || entry.ResumeTicks > entry.Reconnect.ticks(r.config) ||
		entry.Linked == (entry.ResumeTicks != 0) || entry.Linked == (entry.ResumeDeadline != 0) || entry.ResumeDeadline < 0 ||
		len(entry.Results) > r.config.ResultHistorySize {
		return errors.New("invalid authority checkpoint seat")
	}
	if _, found := findControlledActor(frame.Actors, entry.ID); !found {
		return errors.New("authority checkpoint seat has no world actor")
	}
	now := time.Now()
	grace := entry.ResumeTicks
	remaining := min(time.Unix(0, entry.ResumeDeadline).Sub(now), tickRetention(grace, r.config.TicksPerSecond))
	if entry.Linked {
		grace = entry.Reconnect.ticks(r.config)
		remaining = entry.Reconnect.duration(r.config)
	}
	s := &seat{id: entry.ID, principal: entry.Principal, resumeHash: entry.ResumeHash, expires: r.tick + grace,
		reconnect: entry.Reconnect, reconnectDeadline: now.Add(remaining),
		resumeTogether: entry.Linked, baselineTick: r.tick, moveSequence: entry.MoveSequence, actionSeq: entry.ActionSequence,
		stepInputs: seatInputs{consumed: entry.InputSequence, received: entry.InputSequence},
		results:    make([]wire.ActionResult, r.config.ResultHistorySize), linkVersion: entry.LinkVersion,
		lifecycleSequence: entry.LifecycleSequence, membershipAdmitted: entry.Admitted, membershipHidden: entry.Hidden}
	for _, result := range entry.Results {
		slot := &s.results[result.Sequence%uint64(len(s.results))]
		if result.Sequence == 0 || result.Sequence > entry.ActionSequence ||
			entry.ActionSequence-result.Sequence >= uint64(len(s.results)) || slot.Sequence != 0 ||
			result.Tick == 0 || result.Tick > r.tick || len(result.Payload) > MaxActionResponseBytes ||
			result.Code != wire.ResultCode_RESULT_CODE_APPLIED && result.Code != wire.ResultCode_RESULT_CODE_REJECTED &&
				result.Code != wire.ResultCode_RESULT_CODE_EXPIRED {
			return errors.New("invalid authority checkpoint action receipt")
		}
		*slot = wire.ActionResult{Epoch: r.epoch, Sequence: result.Sequence, Tick: uint64(result.Tick), Code: result.Code, Payload: result.Payload}
	}
	if err := r.restoreDeferredActions(s, entry.DeferredActions); err != nil {
		return err
	}
	r.seats[s.id], r.byToken[s.resumeHash], r.identities[s.principal] = s, s, s
	return nil
}
