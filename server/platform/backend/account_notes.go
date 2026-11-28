package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type AccountNote struct {
	ID        uint64    `json:"id"`
	Account   string    `json:"account_id"`
	Author    string    `json:"author_id"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
}

const noteColumns = `id, account_id, author_id, body, created_at`

func scanNote(row rowScanner) (AccountNote, error) {
	var note AccountNote
	err := row.Scan(&note.ID, &note.Account, &note.Author, &note.Body, &note.CreatedAt)
	return note, err
}

func (s *Store) accountNotes(ctx context.Context, account string, before uint64) ([]AccountNote, error) {
	if !ValidKey(account, 64) {
		return nil, ErrInvalid
	}
	query := `SELECT ` + noteColumns + ` FROM account_notes WHERE account_id = ? AND deleted_at IS NULL`
	args := []any{account}
	if before != 0 {
		query += " AND id < ?"
		args = append(args, before)
	}
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY id DESC LIMIT 100", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	notes := make([]AccountNote, 0)
	for rows.Next() {
		note, err := scanNote(rows)
		if err != nil {
			return nil, err
		}
		notes = append(notes, note)
	}
	return notes, rows.Err()
}

func (s *Store) addAccountNote(ctx context.Context, actor Identity, account, request, body string) (AccountNote, error) {
	body = strings.TrimSpace(body)
	if !ValidKey(account, 64) || !ValidKey(request, 96) || body == "" || !utf8.ValidString(body) ||
		utf8.RuneCountInString(body) > 2048 || strings.ContainsRune(body, 0) {
		return AccountNote{}, ErrInvalid
	}
	return InTx(ctx, s, func(tx *sql.Tx) (AccountNote, error) {
		if err := checkNoteOperator(ctx, tx, actor, account); err != nil {
			return AccountNote{}, err
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO account_notes (account_id, author_id, request_id, body)
			VALUES (?, ?, ?, ?)`, account, actor.ID, request, body)
		if errors.Is(DuplicateRecord(err), ErrConflict) {
			note, findErr := scanNote(tx.QueryRowContext(ctx, `SELECT `+noteColumns+` FROM account_notes
				WHERE author_id = ? AND request_id = ? AND deleted_at IS NULL`, actor.ID, request))
			if IsMissing(findErr) || findErr == nil && (note.Account != account || note.Body != body) {
				return AccountNote{}, ErrConflict
			}
			return note, findErr
		}
		if err != nil {
			return AccountNote{}, err
		}
		id, err := result.LastInsertId()
		if err != nil {
			return AccountNote{}, err
		}
		note, err := scanNote(tx.QueryRowContext(ctx, `SELECT `+noteColumns+` FROM account_notes WHERE id = ?`, id))
		if err != nil {
			return AccountNote{}, err
		}
		return note, insertNoteAudit(ctx, tx, actor.ID, "add_account_note", account, note.ID)
	})
}

func (s *Store) deleteAccountNote(ctx context.Context, actor Identity, account string, id uint64) error {
	if !ValidKey(account, 64) || id == 0 {
		return ErrInvalid
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if err := checkNoteOperator(ctx, tx, actor, account); err != nil {
			return struct{}{}, err
		}
		result, err := tx.ExecContext(ctx, `UPDATE account_notes SET body = '', deleted_at = UTC_TIMESTAMP(6)
			WHERE account_id = ? AND id = ? AND deleted_at IS NULL`, account, id)
		if err != nil {
			return struct{}{}, err
		}
		changed, err := result.RowsAffected()
		if err != nil || changed == 0 {
			return struct{}{}, err
		}
		return struct{}{}, insertNoteAudit(ctx, tx, actor.ID, "remove_account_note", account, id)
	})
	return err
}

func checkNoteOperator(ctx context.Context, tx *sql.Tx, actor Identity, account string) error {
	pair := orderedPair(actor.ID, account)
	if err := lockAccounts(ctx, tx, pair.first, pair.second); err != nil {
		return err
	}
	var role Role
	if err := tx.QueryRowContext(ctx, "SELECT role FROM accounts WHERE id = ?", actor.ID).Scan(&role); err != nil {
		return err
	}
	if actor.Scope != "operator" || roleLevel(role) < roleLevel(Operator) {
		return ErrForbidden
	}
	return nil
}

func insertNoteAudit(ctx context.Context, tx *sql.Tx, actor, action, account string, id uint64) error {
	details, err := json.Marshal(map[string]uint64{"note_id": id})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO audit_log (actor_id, action, target, outcome, details, completed_at)
		VALUES (?, ?, ?, 'success', ?, UTC_TIMESTAMP(6))`, actor, action, account, details)
	return err
}

func (a *API) registerAccountNoteRoutes() {
	a.operator("GET /v1/admin/accounts/{account}/notes", "notes.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		var before uint64
		if value := r.URL.Query().Get("before"); value != "" {
			var err error
			if before, err = strconv.ParseUint(value, 10, 64); err != nil {
				return ErrInvalid
			}
		}
		notes, err := a.store.accountNotes(r.Context(), r.PathValue("account"), before)
		return Respond(w, notes, err)
	})
	a.operator("POST /v1/admin/accounts/{account}/notes", "notes.write", func(w http.ResponseWriter, r *http.Request, actor Identity) error {
		var input struct {
			Body string `json:"body"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		note, err := a.store.addAccountNote(r.Context(), actor, r.PathValue("account"), r.Header.Get("Idempotency-Key"), input.Body)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, note)
		return nil
	})
	a.operator("DELETE /v1/admin/accounts/{account}/notes/{note}", "notes.delete", func(w http.ResponseWriter, r *http.Request, actor Identity) error {
		id, err := strconv.ParseUint(r.PathValue("note"), 10, 64)
		if err != nil {
			return ErrInvalid
		}
		return emptyResponse(w, a.store.deleteAccountNote(r.Context(), actor, r.PathValue("account"), id))
	})
}
