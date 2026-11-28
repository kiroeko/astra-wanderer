package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"net/http"
	"time"
)

type GuildApplication struct {
	ID          string     `json:"id"`
	GuildID     string     `json:"guild_id"`
	GuildName   string     `json:"guild_name"`
	AccountID   string     `json:"account_id"`
	DisplayName string     `json:"display_name"`
	State       string     `json:"state"`
	CreatedAt   time.Time  `json:"created_at"`
	DecidedAt   *time.Time `json:"decided_at,omitempty"`
}

type GuildApplicationPage struct {
	Applications []GuildApplication `json:"applications"`
	NextCursor   string             `json:"next_cursor,omitempty"`
}

type guildApplicationReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

const guildApplicationView = `SELECT app.id, g.id, g.name, a.id, a.display_name, app.state, app.created_at, app.decided_at
	FROM guild_applications app JOIN guilds g ON g.id = app.guild_id JOIN accounts a ON a.id = app.account_id`

func scanGuildApplication(row rowScanner) (GuildApplication, error) {
	var item GuildApplication
	err := row.Scan(&item.ID, &item.GuildID, &item.GuildName, &item.AccountID, &item.DisplayName,
		&item.State, &item.CreatedAt, &item.DecidedAt)
	if IsMissing(err) {
		return GuildApplication{}, ErrNotFound
	}
	return item, err
}

func guildApplicationPageQuery(r *http.Request) (after string, limit int, err error) {
	query, limit, err := keysetPageQuery(r)
	return query.Get("after"), limit, err
}

func readGuildApplicationPage(ctx context.Context, db guildApplicationReader, guild, account, after string, limit int) (GuildApplicationPage, error) {
	if (guild == "") == (account == "") || limit < 1 || limit > 100 {
		return GuildApplicationPage{}, ErrInvalid
	}
	column, id, scope := "app.guild_id", guild, "guild-applications:guild:"+guild
	if account != "" {
		column, id, scope = "app.account_id", account, "guild-applications:account:"+account
	}
	if !ValidKey(id, 64) {
		return GuildApplicationPage{}, ErrInvalid
	}
	anchor, err := parseKeysetCursor(scope, after)
	if err != nil {
		return GuildApplicationPage{}, err
	}
	rows, err := db.QueryContext(ctx, guildApplicationView+` WHERE `+column+` = $1 AND app.state = 'pending'
		AND app.id > $2 ORDER BY app.id LIMIT $3`, id, anchor, limit+1)
	if err != nil {
		return GuildApplicationPage{}, err
	}
	defer rows.Close()
	page := GuildApplicationPage{Applications: make([]GuildApplication, 0, limit)}
	for rows.Next() {
		if len(page.Applications) == limit {
			page.NextCursor = keysetCursor(scope, page.Applications[limit-1].ID)
			break
		}
		item, err := scanGuildApplication(rows)
		if err != nil {
			return GuildApplicationPage{}, err
		}
		page.Applications = append(page.Applications, item)
	}
	return page, rows.Err()
}

func readGuildApplicationAccount(ctx context.Context, db rowQuery, guild, application string) (string, error) {
	var account string
	err := db.QueryRowContext(ctx, `SELECT account_id FROM guild_applications WHERE id = $1 AND guild_id = $2`,
		application, guild).Scan(&account)
	if IsMissing(err) {
		return "", ErrNotFound
	}
	return account, err
}

func requireGuildApplicationReviewer(ctx context.Context, db rowQuery, guild, actor string) error {
	var authorized bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM guild_members gm JOIN accounts a ON a.id = gm.account_id
		WHERE gm.guild_id = $1 AND gm.account_id = $2 AND gm.member_role IN ('owner', 'officer')
		AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp()))`, guild, actor).Scan(&authorized)
	if err != nil {
		return err
	}
	if !authorized {
		return ErrForbidden
	}
	return nil
}

// submitGuildApplication requires the applicant and then the guild to be locked.
func submitGuildApplication(ctx context.Context, tx *sql.Tx, guild, account string) (GuildApplication, error) {
	item := GuildApplication{GuildID: guild, AccountID: account, State: "pending"}
	if err := requireGuildAdmissionAllowed(ctx, tx, guild, account); err != nil {
		return GuildApplication{}, err
	}
	var active, member bool
	err := tx.QueryRowContext(ctx, `SELECT a.display_name, g.name,
		(a.banned_until IS NULL OR a.banned_until <= statement_timestamp()),
		EXISTS (SELECT 1 FROM guild_members gm WHERE gm.account_id = a.id)
		FROM accounts a CROSS JOIN guilds g WHERE a.id = $1 AND g.id = $2`, account, guild).
		Scan(&item.DisplayName, &item.GuildName, &active, &member)
	if IsMissing(err) {
		return GuildApplication{}, ErrNotFound
	}
	if err != nil {
		return GuildApplication{}, err
	}
	if !active {
		return GuildApplication{}, ErrForbidden
	}
	if member {
		return GuildApplication{}, ErrConflict
	}
	err = tx.QueryRowContext(ctx, `SELECT id, created_at FROM guild_applications
		WHERE guild_id = $1 AND account_id = $2 AND state = 'pending'`, guild, account).Scan(&item.ID, &item.CreatedAt)
	if !IsMissing(err) {
		return item, err
	}
	item.ID = rand.Text()
	err = tx.QueryRowContext(ctx, `INSERT INTO guild_applications (id, guild_id, account_id, state)
		VALUES ($1, $2, $3, 'pending') RETURNING created_at`, item.ID, guild, account).Scan(&item.CreatedAt)
	if err != nil {
		return GuildApplication{}, DuplicateRecord(err)
	}
	return item, notifyGuildApplicationReviewers(ctx, tx, item)
}

func guildApplicationNotice(item GuildApplication) map[string]string {
	return map[string]string{
		"application_id": item.ID, "guild_id": item.GuildID, "guild_name": item.GuildName,
		"account_id": item.AccountID, "display_name": item.DisplayName, "state": item.State,
	}
}

func notifyGuildApplicationReviewers(ctx context.Context, tx *sql.Tx, item GuildApplication) error {
	rows, err := tx.QueryContext(ctx, `SELECT account_id FROM guild_members
		WHERE guild_id = $1 AND member_role IN ('owner', 'officer') ORDER BY account_id`, item.GuildID)
	if err != nil {
		return err
	}
	defer rows.Close()
	var reviewers []string
	for rows.Next() {
		var account string
		if err := rows.Scan(&account); err != nil {
			return err
		}
		reviewers = append(reviewers, account)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	notice := guildApplicationNotice(item)
	for _, reviewer := range reviewers {
		if err := notify(ctx, tx, reviewer, "guild-application/"+item.ID, "guild_application", notice); err != nil {
			return err
		}
	}
	return nil
}

// decideGuildApplication requires the applicant and then the guild to be locked.
func decideGuildApplication(ctx context.Context, tx *sql.Tx, guild, id, account, decision string) error {
	var state string
	switch decision {
	case "approve":
		state = "approved"
	case "reject":
		state = "rejected"
	default:
		return ErrInvalid
	}
	item, err := scanGuildApplication(tx.QueryRowContext(ctx, guildApplicationView+`
		WHERE app.id = $1 AND app.guild_id = $2 AND app.account_id = $3 FOR UPDATE OF app`, id, guild, account))
	if err != nil {
		return err
	}
	if item.State == state {
		return nil
	}
	if item.State != "pending" {
		return ErrConflict
	}
	if decision == "approve" {
		// Admission atomically resolves this application and the applicant's other pending attempts.
		if err := admitGuildMember(ctx, tx, guild, account); err != nil {
			return err
		}
	} else if _, err := tx.ExecContext(ctx, `UPDATE guild_applications SET state = 'rejected', decided_at = statement_timestamp()
		WHERE id = $1`, id); err != nil {
		return err
	}
	item.State = state
	return notify(ctx, tx, account, "guild-application-decision/"+id, "guild_application_"+state, guildApplicationNotice(item))
}

func (s *Store) withdrawGuildApplication(ctx context.Context, guild, id, actor string) error {
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if err := lockAccounts(ctx, tx, actor); err != nil {
			return struct{}{}, err
		}
		if _, err := lockGuild(ctx, tx, guild); err != nil {
			return struct{}{}, err
		}
		var state string
		err := tx.QueryRowContext(ctx, `SELECT state FROM guild_applications
			WHERE id = $1 AND guild_id = $2 AND account_id = $3 FOR UPDATE`, id, guild, actor).Scan(&state)
		if IsMissing(err) {
			return struct{}{}, ErrNotFound
		}
		if err != nil || state == "withdrawn" {
			return struct{}{}, err
		}
		if state != "pending" {
			return struct{}{}, ErrConflict
		}
		_, err = tx.ExecContext(ctx, `UPDATE guild_applications SET state = 'withdrawn', decided_at = statement_timestamp() WHERE id = $1`, id)
		return struct{}{}, err
	})
	return err
}

func (s *Store) reviewGuildApplication(ctx context.Context, actor, guild, id, decision string) error {
	return s.reviewGuildApplications(ctx, actor, guild, guildApplicationDecisionBatch{IDs: []string{id}, Decision: decision})
}

func (s *Store) reviewableGuildApplications(ctx context.Context, guild, actor, after string, limit int) (GuildApplicationPage, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return GuildApplicationPage{}, err
	}
	defer tx.Rollback()
	if err := requireGuildApplicationReviewer(ctx, tx, guild, actor); err != nil {
		return GuildApplicationPage{}, err
	}
	page, err := readGuildApplicationPage(ctx, tx, guild, "", after, limit)
	if err != nil {
		return GuildApplicationPage{}, err
	}
	return page, tx.Commit()
}

func (a *API) registerGuildApplicationRoutes() {
	const own = "/v1/guilds/applications"
	const collection = "/v1/guilds/{guild}/applications"
	const item = collection + "/{application}"
	a.Protect("GET "+own, func(w http.ResponseWriter, r *http.Request, user Identity) error {
		after, limit, err := guildApplicationPageQuery(r)
		if err != nil {
			return err
		}
		page, err := runGameREST(a, r, user, "guilds.applications.mine", PageHookInput{after, limit},
			func(ctx context.Context, projected PageHookInput) (GuildApplicationPage, error) {
				return readGuildApplicationPage(ctx, a.store.db, "", user.ID, projected.Cursor, projected.Limit)
			})
		return Respond(w, page, err)
	})
	a.Protect("POST "+collection, func(w http.ResponseWriter, r *http.Request, user Identity) error {
		id := r.PathValue("guild")
		if !ValidKey(id, 64) {
			return ErrInvalid
		}
		target := GuildTargetHookInput{id}
		application, err := runGameREST(a, r, user, "guilds.applications.submit", target,
			func(ctx context.Context, projected GuildTargetHookInput) (GuildApplication, error) {
				if projected != target {
					return GuildApplication{}, ErrInvalid
				}
				return a.store.submitOwnGuildApplication(ctx, id, user.ID)
			})
		return Respond(w, application, err)
	})
	a.Protect("GET "+collection, func(w http.ResponseWriter, r *http.Request, user Identity) error {
		id := r.PathValue("guild")
		if !ValidKey(id, 64) {
			return ErrInvalid
		}
		after, limit, err := guildApplicationPageQuery(r)
		if err != nil {
			return err
		}
		target := GuildTargetHookInput{id}
		page, err := runGameREST(a, r, user, "guilds.applications.list", GuildPageHookInput{target, PageHookInput{after, limit}},
			func(ctx context.Context, projected GuildPageHookInput) (GuildApplicationPage, error) {
				if projected.GuildTargetHookInput != target {
					return GuildApplicationPage{}, ErrInvalid
				}
				return a.store.reviewableGuildApplications(ctx, id, user.ID, projected.Cursor, projected.Limit)
			})
		return Respond(w, page, err)
	})
	a.Protect("PATCH "+collection, a.reviewGuildApplicationBatch)
	a.Protect("DELETE "+item, func(w http.ResponseWriter, r *http.Request, user Identity) error {
		guild, id := r.PathValue("guild"), r.PathValue("application")
		if !ValidKey(guild, 64) || !ValidKey(id, 64) {
			return ErrInvalid
		}
		target := GuildApplicationHookInput{GuildTargetHookInput{guild}, id}
		return emptyResponse(w, runGameRESTEmpty(a, r, user, "guilds.applications.withdraw", target,
			func(ctx context.Context, projected GuildApplicationHookInput) error {
				if projected != target {
					return ErrInvalid
				}
				return a.store.withdrawGuildApplication(ctx, guild, id, user.ID)
			}))
	})
	a.Protect("PATCH "+item, func(w http.ResponseWriter, r *http.Request, user Identity) error {
		guild, id := r.PathValue("guild"), r.PathValue("application")
		if !ValidKey(guild, 64) || !ValidKey(id, 64) {
			return ErrInvalid
		}
		var input struct {
			Decision string `json:"decision"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		target := GuildApplicationHookInput{GuildTargetHookInput{guild}, id}
		return emptyResponse(w, runGameRESTEmpty(a, r, user, "guilds.applications.review", GuildApplicationReviewHookInput{target, input.Decision},
			func(ctx context.Context, projected GuildApplicationReviewHookInput) error {
				if projected.GuildApplicationHookInput != target {
					return ErrInvalid
				}
				return a.store.reviewGuildApplication(ctx, user.ID, guild, id, projected.Decision)
			}))
	})
}

func (s *Store) submitOwnGuildApplication(ctx context.Context, guild, account string) (GuildApplication, error) {
	return InTx(ctx, s, func(tx *sql.Tx) (GuildApplication, error) {
		if err := lockAccounts(ctx, tx, account); err != nil {
			return GuildApplication{}, err
		}
		if _, err := lockGuild(ctx, tx, guild); err != nil {
			return GuildApplication{}, err
		}
		return submitGuildApplication(ctx, tx, guild, account)
	})
}
