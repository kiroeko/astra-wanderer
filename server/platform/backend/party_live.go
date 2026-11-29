package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/parties"
	"maps"
	"net/http"
	"slices"
	"time"
)

type partyStreamRead struct {
	view   partyView
	cursor uint64
	closed bool
	gap    bool
	data   []PartyData
}

func (s *Store) readPartyStream(ctx context.Context, user Identity, previous partyView, after uint64) (partyStreamRead, error) {
	// The membership, its edition and the relay rows must come from the
	// same committed view when another host changes the roster.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return partyStreamRead{}, err
	}
	defer tx.Rollback()
	if err := checkPresenceSession(ctx, tx, user); err != nil {
		return partyStreamRead{}, err
	}
	current, err := readPartyView(ctx, tx, user.ID)
	if err != nil {
		return partyStreamRead{}, err
	}
	result := partyStreamRead{view: current, cursor: current.head}
	if previous.instance != current.instance && previous.party != nil {
		err = tx.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT 1 FROM parties WHERE id = $1)`,
			previous.party.ID).Scan(&result.closed)
		if err != nil {
			return partyStreamRead{}, err
		}
	}
	if current.party != nil && previous.instance == current.instance && after < current.head {
		result.cursor = after
		if err := result.readData(ctx, tx, user.SessionID); err != nil {
			return partyStreamRead{}, err
		}
	}
	return result, tx.Commit()
}

func (r *partyStreamRead) readData(ctx context.Context, tx *sql.Tx, session string) error {
	after := r.cursor
	rows, err := tx.QueryContext(ctx, `SELECT sequence, sender_account_id, op_code, sender_session_id <> $1,
		CASE WHEN sender_session_id = $2 THEN NULL ELSE payload END FROM party_data_messages
		WHERE party_id = $3 AND sequence > $4 AND created_at > statement_timestamp() - INTERVAL '10 seconds'
		ORDER BY sequence LIMIT $5`, session, session, r.view.party.ID, r.cursor, maxPartyDataRead)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var otherSession bool
		message := PartyData{PartyID: r.view.party.ID}
		if err := rows.Scan(&message.Sequence, &message.SenderAccountID, &message.OpCode, &otherSession, &message.Data); err != nil {
			return err
		}
		if message.Sequence != r.cursor+1 {
			r.gap = true
		}
		r.cursor = message.Sequence
		if otherSession {
			if message.Data == nil {
				message.Data = []byte{}
			}
			r.data = append(r.data, message)
		}
	}
	// Whole batches can expire before the receiver reads them.
	if r.cursor == after {
		r.gap = true
		r.cursor = r.view.head
	}
	return rows.Err()
}

func equalPartyView(first, second *Party) bool {
	return first.ID == second.ID && first.LeaderID == second.LeaderID && first.Capacity == second.Capacity &&
		first.JoinPolicy == second.JoinPolicy && first.Listed == second.Listed && maps.Equal(first.Labels, second.Labels) &&
		slices.Equal(first.Members, second.Members)
}

func (a *API) streamParty(w http.ResponseWriter, r *http.Request) error {
	setup, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	user, err := a.authenticate(r.WithContext(setup), "game")
	if err != nil {
		return err
	}
	client, err := a.live.subscribe(user.ID, liveSubscription{watches: []liveWatch{{parties.Topic(user.ID), "party"}}})
	if err != nil {
		return err
	}
	defer a.live.unsubscribe(client)
	current, err := a.store.readPartyStream(setup, user, partyView{}, 0)
	if err != nil {
		return err
	}
	cancel()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	writer := http.NewResponseController(w)
	if !writePartyState(w, writer, "party_snapshot", current.view.party) {
		return nil
	}
	r, finishRealtime := a.beginRealtimeHTTP(w, writer, r, user, RealtimeSessionEvent{Transport: RealtimePartySSE})
	reason := RealtimeDisconnected
	defer func() { finishRealtime(reason) }()
	keepalive := time.NewTicker(12 * time.Second)
	defer keepalive.Stop()
	for {
		var ping bool
		if current.cursor == current.view.head {
			select {
			case <-r.Context().Done():
				return nil
			case <-a.live.done:
				reason = RealtimeHostShutdown
				return nil
			case <-client.wake:
				client.updates.Swap(0)
			case <-keepalive.C:
				ping = true
			}
		}
		if err := a.validateLive(r, user, false); err != nil {
			reason = realtimeFailureReason(err)
			return nil
		}
		query, done := context.WithTimeout(r.Context(), 3*time.Second)
		next, err := a.store.readPartyStream(query, user, current.view, current.cursor)
		done()
		if err != nil || !writePartyUpdates(w, writer, current, next, ping) {
			reason = realtimeFailureReason(err)
			return nil
		}
		current = next
	}
}

func writePartyUpdates(w http.ResponseWriter, writer *http.ResponseController, current, next partyStreamRead, ping bool) bool {
	before, after := current.view.party, next.view.party
	changed := current.view.instance != next.view.instance
	if changed && before != nil {
		reason := "membership_ended"
		if next.closed {
			reason = "closed"
		}
		if !writePartyFrame(w, writer, "party_ended", map[string]string{"party_id": before.ID, "reason": reason}) {
			return false
		}
	}
	if after != nil {
		if changed {
			if !writePartyState(w, writer, "party_snapshot", after) {
				return false
			}
		} else if !equalPartyView(before, after) {
			if !writePartyState(w, writer, "party_roster", after) {
				return false
			}
			if before.LeaderID != after.LeaderID && !writePartyFrame(w, writer, "party_leader",
				map[string]string{"party_id": after.ID, "leader_id": after.LeaderID}) {
				return false
			}
		}
		if next.gap && !writePartyFrame(w, writer, "party_data_gap", struct {
			PartyID       string `json:"party_id"`
			AfterSequence uint64 `json:"after_sequence"`
		}{after.ID, current.cursor}) {
			return false
		}
	}
	for _, message := range next.data {
		if !writePartyFrame(w, writer, "party_data", message) {
			return false
		}
	}
	return !ping || writeLive(w, writer, nil)
}

func writePartyState(w http.ResponseWriter, writer *http.ResponseController, event string, party *Party) bool {
	return writePartyFrame(w, writer, event, struct {
		Party *Party `json:"party"`
	}{party})
}

func writePartyFrame(w http.ResponseWriter, writer *http.ResponseController, event string, value any) bool {
	payload, err := json.Marshal(value)
	return err == nil && writeLiveJSON(w, writer, event, payload)
}
