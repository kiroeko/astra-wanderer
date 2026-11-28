package netcode

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
)

type recordedActionPolicy struct {
	Actor           ActorID
	Sequence        uint64
	Kind            uint32
	IssuedTick      Tick
	OriginalPayload []byte
	Decision        ActionHookDecision
}

func actionPolicyDigest(input TickInput, decisions []recordedActionPolicy) string {
	data, err := json.Marshal(struct {
		Tick      Tick
		Commands  []Command
		Decisions []recordedActionPolicy
	}{input.Tick, input.Commands, decisions})
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func validateRecordedPolicies(input TickInput, decisions []recordedActionPolicy, digest string) error {
	if len(decisions) == 0 && digest == "" {
		return nil
	}
	if len(decisions) == 0 || actionPolicyDigest(input, decisions) != digest {
		return errors.New("action policy record does not match its digest")
	}
	commands := make(map[actionKey]uint32, len(input.Commands))
	for _, command := range input.Commands {
		commands[actionKey{command.Actor, command.Sequence}] = command.Kind
	}
	seen := make(map[actionKey]struct{}, len(decisions))
	for _, decision := range decisions {
		key := actionKey{decision.Actor, decision.Sequence}
		kind, accepted := commands[key]
		_, duplicate := seen[key]
		if duplicate || decision.Actor == 0 || decision.Sequence == 0 || decision.Kind == 0 || len(decision.OriginalPayload) > MaxActionPayload ||
			decision.Decision < ActionPassed || decision.Decision > ActionPolicyUnavailable ||
			accepted != (decision.Decision == ActionPassed) || accepted && kind != decision.Kind {
			return errors.New("action policy record conflicts with authoritative command")
		}
		seen[key] = struct{}{}
	}
	return nil
}
