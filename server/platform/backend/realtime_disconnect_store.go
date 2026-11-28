package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

const maxPendingRealtimeDisconnects = 128

func realtimeDisconnectTopic(host string) string { return "realtime-disconnect:" + host }

func checkRealtimeDisconnectSession(ctx context.Context, db rowQuery, target realtimeSessionTarget) error {
	var exists bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM auth_sessions s JOIN accounts a ON a.id = s.account_id
		WHERE s.id = $1 AND a.id = $2 AND s.scope = 'game' AND s.revoked_at IS NULL
		AND s.refresh_expires > statement_timestamp() AND a.deletion_requested_at IS NULL
	)`, target.Session, target.Account).Scan(&exists)
	if err == nil && !exists {
		return ErrNotFound
	}
	return err
}

func (s *Store) realtimeDisconnectHosts(ctx context.Context) ([]realtimeDisconnectHost, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, incarnation, api_origin FROM room_hosts
		WHERE lease_until > statement_timestamp() ORDER BY id LIMIT $1`, maxRealtimeDisconnectHosts+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hosts []realtimeDisconnectHost
	for rows.Next() {
		var host realtimeDisconnectHost
		if err := rows.Scan(&host.node.ID, &host.incarnation, &host.node.API); err != nil {
			return nil, err
		}
		hosts = append(hosts, host)
	}
	if len(hosts) > maxRealtimeDisconnectHosts {
		return nil, errRateLimited
	}
	return hosts, rows.Err()
}

func (s *Store) enqueueRealtimeDisconnect(ctx context.Context, owner realtimeSessionTarget, reason RealtimeDisconnectReason, hosts []realtimeDisconnectHost) (RealtimeDisconnectResult, error) {
	if len(hosts) == 0 {
		return RealtimeDisconnectResult{}, nil
	}
	id := rand.Text()
	return InTx(ctx, s, func(tx *sql.Tx) (RealtimeDisconnectResult, error) {
		if err := checkRealtimeDisconnectSession(ctx, tx, owner); err != nil {
			return RealtimeDisconnectResult{}, err
		}
		var result RealtimeDisconnectResult
		for _, host := range hosts {
			if !host.targets.valid() {
				return RealtimeDisconnectResult{}, errHostUnavailable
			}
			// Serialize bounded control admission and fence recycled host IDs.
			var active string
			err := tx.QueryRowContext(ctx, `SELECT incarnation FROM room_hosts
				WHERE id = $1 AND incarnation = $2 AND lease_until > clock_timestamp()
				FOR UPDATE`, host.node.ID, host.incarnation).Scan(&active)
			if IsMissing(err) {
				return RealtimeDisconnectResult{}, errHostUnavailable
			}
			if err != nil {
				return RealtimeDisconnectResult{}, err
			}
			var pending int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM realtime_disconnect_commands
				WHERE host_id = $1 AND incarnation = $2 AND expires_at > statement_timestamp()`,
				host.node.ID, host.incarnation).Scan(&pending); err != nil {
				return RealtimeDisconnectResult{}, err
			}
			if pending >= maxPendingRealtimeDisconnects {
				return RealtimeDisconnectResult{}, errRateLimited
			}
			payload, err := json.Marshal(host.targets)
			if err != nil {
				return RealtimeDisconnectResult{}, err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO realtime_disconnect_commands
				(host_id, incarnation, id, account_id, session_id, reason, targets)
				VALUES ($1, $2, $3, $4, $5, $6, $7)`,
				host.node.ID, host.incarnation, id, owner.Account, owner.Session, reason, payload)
			if err != nil {
				return RealtimeDisconnectResult{}, err
			}
			if err := markLive(ctx, tx, realtimeDisconnectTopic(host.node.ID)); err != nil {
				return RealtimeDisconnectResult{}, err
			}
			result.SSE += len(host.targets.SSE)
			result.GNS += len(host.targets.GNS)
		}
		return result, nil
	})
}

func (t realtimeDisconnectTargets) valid() bool {
	if t.empty() || len(t.SSE) > maxLiveSubscriptionsPerAccount || len(t.GNS) > maxCharactersPerAccount {
		return false
	}
	for _, id := range t.SSE {
		if len(id) != 26 || !ValidKey(id, 26) {
			return false
		}
	}
	for _, link := range t.GNS {
		if !ValidKey(link.Room, 64) || !ValidKey(link.Character, 64) || link.Epoch == 0 || link.Link.Actor == 0 || link.Link.Version == 0 {
			return false
		}
	}
	return true
}

type pendingRealtimeDisconnect struct {
	id      string
	owner   realtimeSessionTarget
	reason  RealtimeDisconnectReason
	targets realtimeDisconnectTargets
}

func (s *Store) readRealtimeDisconnects(ctx context.Context, host, incarnation string) ([]pendingRealtimeDisconnect, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, account_id, session_id, reason, targets
		FROM realtime_disconnect_commands WHERE host_id = $1 AND incarnation = $2
		AND expires_at > statement_timestamp() ORDER BY issued_at, id LIMIT 16`, host, incarnation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var commands []pendingRealtimeDisconnect
	for rows.Next() {
		var command pendingRealtimeDisconnect
		var payload []byte
		if err := rows.Scan(&command.id, &command.owner.Account, &command.owner.Session, &command.reason, &payload); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(payload, &command.targets); err != nil {
			return nil, err
		}
		commands = append(commands, command)
	}
	return commands, rows.Err()
}

func (a *API) pollRealtimeDisconnects(ctx context.Context, selected map[string]struct{}) (bool, error) {
	d := a.rooms.directory
	if d == nil || !d.active() || !watchesTopic(selected, realtimeDisconnectTopic(d.node.ID)) {
		return false, nil
	}
	poll, stop := context.WithTimeout(ctx, 350*time.Millisecond)
	defer stop()
	commands, err := a.store.readRealtimeDisconnects(poll, d.node.ID, d.incarnation)
	if err != nil {
		return false, err
	}
	var failures []error
	for _, command := range commands {
		a.realtimeHTTP.disconnect(command.owner, command.targets.SSE, command.reason)
		if err := a.rooms.disconnectSessionLinks(poll, command.owner, command.targets.GNS, command.reason); err != nil {
			failures = append(failures, err)
			continue
		}
		if _, err := a.store.db.ExecContext(poll, `DELETE FROM realtime_disconnect_commands
			WHERE host_id = $1 AND incarnation = $2 AND id = $3`, d.node.ID, d.incarnation, command.id); err != nil {
			failures = append(failures, err)
		}
	}
	return len(commands) != 0, errors.Join(failures...)
}

func (s *Store) pruneRealtimeDisconnects(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM realtime_disconnect_commands WHERE (host_id, incarnation, id) IN (
		SELECT host_id, incarnation, id FROM realtime_disconnect_commands WHERE expires_at <= statement_timestamp()
		ORDER BY expires_at LIMIT 1024 FOR UPDATE SKIP LOCKED)`)
	return err
}
