package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/http"
	"strings"
)

const maxGuildMembers = 64

type Guild struct {
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	Owner       string        `json:"owner_id"`
	Open        bool          `json:"open"`
	Size        int           `json:"size"`
	Description string        `json:"description"`
	Language    string        `json:"language"`
	AvatarURL   string        `json:"avatar_url"`
	MaxMembers  int           `json:"max_members"`
	Revision    string        `json:"revision"`
	Members     []GuildMember `json:"members,omitempty"`
}

type GuildMember struct {
	Account string `json:"account_id"`
	Name    string `json:"display_name"`
	Role    string `json:"role"`
}

func guildRole(ctx context.Context, db rowQuery, guild, account string) (string, error) {
	var role string
	err := db.QueryRowContext(ctx, `SELECT member_role FROM guild_members WHERE guild_id = $1 AND account_id = $2`, guild, account).Scan(&role)
	if IsMissing(err) {
		return "", ErrForbidden
	}
	return role, err
}

func lockGuild(ctx context.Context, tx *sql.Tx, id string) (bool, error) {
	var open bool
	err := tx.QueryRowContext(ctx, `SELECT open_join FROM guilds WHERE id = $1 FOR UPDATE`, id).Scan(&open)
	if IsMissing(err) {
		return false, ErrNotFound
	}
	return open, err
}

const guildView = `SELECT g.id, g.name, g.owner_id, g.open_join, size.members,
	g.description, g.language, g.avatar_url, g.max_members, g.revision::text FROM guilds g
	CROSS JOIN LATERAL (SELECT COUNT(*) AS members FROM guild_members m WHERE m.guild_id = g.id) size`

func scanGuild(row rowScanner) (Guild, error) {
	var guild Guild
	err := row.Scan(&guild.ID, &guild.Name, &guild.Owner, &guild.Open, &guild.Size,
		&guild.Description, &guild.Language, &guild.AvatarURL, &guild.MaxMembers, &guild.Revision)
	if IsMissing(err) {
		return Guild{}, ErrNotFound
	}
	return guild, err
}

func (s *Store) currentGuild(ctx context.Context, account string) (*Guild, error) {
	guild, err := scanGuild(s.db.QueryRowContext(ctx, guildView+` JOIN guild_members mine ON mine.guild_id = g.id AND mine.account_id = $1`, account))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT gm.account_id, a.display_name, gm.member_role FROM guild_members gm
		JOIN accounts a ON a.id = gm.account_id WHERE gm.guild_id = $1 AND EXISTS
		(SELECT 1 FROM guild_members mine WHERE mine.guild_id = $2 AND mine.account_id = $3) ORDER BY gm.joined_at, gm.account_id`,
		guild.ID, guild.ID, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var member GuildMember
		if err := rows.Scan(&member.Account, &member.Name, &member.Role); err != nil {
			return nil, err
		}
		guild.Members = append(guild.Members, member)
	}
	return &guild, rows.Err()
}

func (s *Store) createGuild(ctx context.Context, owner, name string, open bool) (Guild, error) {
	name = strings.TrimSpace(name)
	if !validName(name) {
		return Guild{}, ErrInvalid
	}
	return InTx(ctx, s, func(tx *sql.Tx) (Guild, error) {
		if err := lockAccounts(ctx, tx, owner); err != nil {
			return Guild{}, err
		}
		id := rand.Text()
		if _, err := tx.ExecContext(ctx, `INSERT INTO guilds (id, name, owner_id, open_join) VALUES ($1, $2, $3, $4)`, id, name, owner, open); err != nil {
			return Guild{}, DuplicateRecord(err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO guild_members (guild_id, account_id, member_role) VALUES ($1, $2, 'owner')`, id, owner); err != nil {
			return Guild{}, DuplicateRecord(err)
		}
		if err := resolveGuildApplicationsOnAdmission(ctx, tx, id, owner); err != nil {
			return Guild{}, err
		}
		return scanGuild(tx.QueryRowContext(ctx, guildView+` WHERE g.id = $1`, id))
	})
}

func (s *Store) joinGuild(ctx context.Context, guild, account string) (Guild, error) {
	return InTx(ctx, s, func(tx *sql.Tx) (Guild, error) {
		if err := lockAccounts(ctx, tx, account); err != nil {
			return Guild{}, err
		}
		open, err := lockGuild(ctx, tx, guild)
		if err != nil {
			return Guild{}, err
		}
		if _, err := guildRole(ctx, tx, guild, account); err == nil {
			return scanGuild(tx.QueryRowContext(ctx, guildView+` WHERE g.id = $1`, guild))
		} else if !errors.Is(err, ErrForbidden) {
			return Guild{}, err
		}
		if !open {
			var invited bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM guild_invites WHERE guild_id = $1 AND account_id = $2
				AND expires_at > statement_timestamp())`, guild, account).Scan(&invited); err != nil {
				return Guild{}, err
			}
			if !invited {
				return Guild{}, ErrForbidden
			}
		}
		if err := admitGuildMember(ctx, tx, guild, account); err != nil {
			return Guild{}, err
		}
		return scanGuild(tx.QueryRowContext(ctx, guildView+` WHERE g.id = $1`, guild))
	})
}

// admitGuildMember runs under the applicant's account lock and the guild lock.
func admitGuildMember(ctx context.Context, tx *sql.Tx, guild, account string) error {
	if err := requireGuildAdmissionAllowed(ctx, tx, guild, account); err != nil {
		return err
	}
	var allowed bool
	if err := tx.QueryRowContext(ctx, `SELECT banned_until IS NULL OR banned_until <= statement_timestamp()
		FROM accounts WHERE id = $1`, account).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return ErrForbidden
	}
	var size, capacity int
	if err := tx.QueryRowContext(ctx, `SELECT g.max_members, (SELECT COUNT(*) FROM guild_members gm WHERE gm.guild_id = g.id)
		FROM guilds g WHERE g.id = $1`, guild).Scan(&capacity, &size); err != nil {
		return err
	}
	if size >= capacity {
		return ErrConflict
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO guild_members (guild_id, account_id, member_role) VALUES ($1, $2, 'member')`, guild, account); err != nil {
		return DuplicateRecord(err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM guild_invites WHERE guild_id = $1 AND account_id = $2`, guild, account); err != nil {
		return err
	}
	if err := resolveGuildApplicationsOnAdmission(ctx, tx, guild, account); err != nil {
		return err
	}
	return markGuildMembershipChanged(ctx, tx, guild)
}

func resolveGuildApplicationsOnAdmission(ctx context.Context, tx *sql.Tx, guild, account string) error {
	_, err := tx.ExecContext(ctx, `UPDATE guild_applications
		SET state = CASE WHEN guild_id = $1 THEN 'approved' ELSE 'withdrawn' END, decided_at = statement_timestamp()
		WHERE account_id = $2 AND state = 'pending'`, guild, account)
	return err
}

func (s *Store) inviteGuild(ctx context.Context, guild, from, to string) error {
	if !ValidKey(to, 64) || from == to {
		return ErrInvalid
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		pair := orderedPair(from, to)
		if err := lockAccounts(ctx, tx, pair.first, pair.second); err != nil {
			return struct{}{}, err
		}
		if err := ensureUnblocked(ctx, tx, pair); err != nil {
			return struct{}{}, err
		}
		if _, err := lockGuild(ctx, tx, guild); err != nil {
			return struct{}{}, err
		}
		role, err := guildRole(ctx, tx, guild, from)
		if err != nil {
			return struct{}{}, err
		}
		if role == "member" {
			return struct{}{}, ErrForbidden
		}
		if err := requireGuildAdmissionAllowed(ctx, tx, guild, to); err != nil {
			return struct{}{}, err
		}
		var already bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM guild_members WHERE account_id = $1)`, to).Scan(&already); err != nil {
			return struct{}{}, err
		}
		if already {
			return struct{}{}, ErrConflict
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM guild_invites WHERE guild_id = $1 AND account_id = $2 AND expires_at <= statement_timestamp()`, guild, to); err != nil {
			return struct{}{}, err
		}
		id := rand.Text()
		result, err := tx.ExecContext(ctx, `INSERT INTO guild_invites (guild_id, account_id, expires_at)
			VALUES ($1, $2, statement_timestamp() + INTERVAL '2 day') ON CONFLICT (guild_id, account_id) DO NOTHING`, guild, to)
		if err != nil {
			return struct{}{}, err
		}
		changed, err := result.RowsAffected()
		if err != nil || changed == 0 {
			return struct{}{}, err
		}
		return struct{}{}, notify(ctx, tx, to, "guild/"+id, "guild_invite", map[string]string{"guild_id": guild, "from": from})
	})
	return err
}

// A role of "" removes the membership. A guild owner can disband it instead.
func (s *Store) editGuildMember(ctx context.Context, guild, actor, member, role string) error {
	if !ValidKey(member, 64) || role != "" && role != "member" && role != "officer" {
		return ErrInvalid
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if _, err := lockGuild(ctx, tx, guild); err != nil {
			return struct{}{}, err
		}
		actorRole, err := guildRole(ctx, tx, guild, actor)
		if err != nil {
			return struct{}{}, err
		}
		if actorRole != "owner" && (role != "" || actor != member) {
			return struct{}{}, ErrForbidden
		}
		memberRole, err := guildRole(ctx, tx, guild, member)
		if err != nil || memberRole == "owner" {
			if err == nil {
				err = ErrForbidden
			}
			return struct{}{}, err
		}
		if role == "" {
			_, err = tx.ExecContext(ctx, `DELETE FROM guild_members WHERE guild_id = $1 AND account_id = $2`, guild, member)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE guild_members SET member_role = $1 WHERE guild_id = $2 AND account_id = $3`, role, guild, member)
		}
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, markGuildMembershipChanged(ctx, tx, guild)
	})
	return err
}

func markGuildMembershipChanged(ctx context.Context, tx *sql.Tx, guild string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE guilds SET revision = revision + 1 WHERE id = $1`, guild); err != nil {
		return err
	}
	return markLive(ctx, tx, chatTopic(chatChannel{scope: "guild", key: guild}))
}

func deleteGuild(ctx context.Context, tx *sql.Tx, guild string) error {
	var deleted string
	err := tx.QueryRowContext(ctx, `DELETE FROM guilds WHERE id = $1 RETURNING id`, guild).Scan(&deleted)
	if IsMissing(err) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return markLive(ctx, tx, chatTopic(chatChannel{scope: "guild", key: guild}))
}

func (a *API) registerGuildRoutes() {
	a.registerGuildApplicationRoutes()
	a.registerGuildBanRoutes()
	a.Protect("GET /v1/guilds", a.readGuildDirectory)
	a.Protect("PATCH /v1/guilds/{guild}", a.patchGuildProfile)
	a.Protect("GET /v1/guilds/current", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		guild, err := runGameREST(a, r, user, "guilds.current", EmptyOperationInput{},
			func(ctx context.Context, _ EmptyOperationInput) (*Guild, error) {
				return a.store.currentGuild(ctx, user.ID)
			})
		return Respond(w, struct {
			Guild *Guild `json:"guild"`
		}{guild}, err)
	})
	a.Protect("POST /v1/guilds", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input GuildCreateHookInput
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		guild, err := runGameREST(a, r, user, "guilds.create", input, func(ctx context.Context, projected GuildCreateHookInput) (Guild, error) {
			return a.store.createGuild(ctx, user.ID, projected.Name, projected.Open)
		})
		return Respond(w, guild, err)
	})
	a.Protect("POST /v1/guilds/{guild}/join", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		target := GuildTargetHookInput{r.PathValue("guild")}
		guild, err := runGameREST(a, r, user, "guilds.join", target, func(ctx context.Context, projected GuildTargetHookInput) (Guild, error) {
			if projected != target {
				return Guild{}, ErrInvalid
			}
			return a.store.joinGuild(ctx, target.GuildID, user.ID)
		})
		return Respond(w, guild, err)
	})
	a.Protect("POST /v1/guilds/{guild}/invites", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input struct {
			Account string `json:"account_id"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		target := GuildMemberHookInput{GuildTargetHookInput{r.PathValue("guild")}, input.Account}
		return emptyResponse(w, runGameRESTEmpty(a, r, user, "guilds.invite", target,
			func(ctx context.Context, projected GuildMemberHookInput) error {
				if projected != target {
					return ErrInvalid
				}
				return a.store.inviteGuild(ctx, target.GuildID, user.ID, target.AccountID)
			}))
	})
	a.Protect("PATCH /v1/guilds/{guild}/members/{account}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input struct {
			Role string `json:"role"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		if input.Role == "" {
			return ErrInvalid
		}
		target := GuildMemberHookInput{GuildTargetHookInput{r.PathValue("guild")}, r.PathValue("account")}
		return emptyResponse(w, runGameRESTEmpty(a, r, user, "guilds.change_member_role", GuildRoleHookInput{target, input.Role},
			func(ctx context.Context, projected GuildRoleHookInput) error {
				if projected.GuildMemberHookInput != target || projected.Role == "" {
					return ErrInvalid
				}
				return a.store.editGuildMember(ctx, target.GuildID, user.ID, target.AccountID, projected.Role)
			}))
	})
	a.Protect("DELETE /v1/guilds/{guild}/members/{account}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		target := GuildMemberHookInput{GuildTargetHookInput{r.PathValue("guild")}, r.PathValue("account")}
		return emptyResponse(w, runGameRESTEmpty(a, r, user, "guilds.remove_member", target,
			func(ctx context.Context, projected GuildMemberHookInput) error {
				if projected != target {
					return ErrInvalid
				}
				return a.store.editGuildMember(ctx, target.GuildID, user.ID, target.AccountID, "")
			}))
	})
	a.Protect("DELETE /v1/guilds/{guild}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		target := GuildTargetHookInput{r.PathValue("guild")}
		return emptyResponse(w, runGameRESTEmpty(a, r, user, "guilds.delete", target,
			func(ctx context.Context, projected GuildTargetHookInput) error {
				if projected != target {
					return ErrInvalid
				}
				return a.store.deleteOwnGuild(ctx, target.GuildID, user.ID)
			}))
	})
}

func (s *Store) deleteOwnGuild(ctx context.Context, guild, actor string) error {
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		var owner string
		err := tx.QueryRowContext(ctx, `SELECT owner_id FROM guilds WHERE id = $1 FOR UPDATE`, guild).Scan(&owner)
		if IsMissing(err) || err == nil && owner != actor {
			return struct{}{}, ErrForbidden
		}
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, deleteGuild(ctx, tx, guild)
	})
	return err
}
