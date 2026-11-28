package backend

import "context"

const maxDefinitionLookup = 64

const requestedDefinitions = `WITH requested AS (
	SELECT id AS target_id, min(position) AS position
	FROM unnest($1::varchar[]) WITH ORDINALITY AS input(id, position)
	GROUP BY id
) `

// LookupScoreboards reads standalone board definitions by their instance IDs.
func (s *Store) LookupScoreboards(ctx context.Context, ids []string) ([]Scoreboard, error) {
	return lookupDefinitions(ctx, s, ids, validScoreboardID, `SELECT `+scoreboardColumns+`
		FROM requested JOIN scoreboards ON id = target_id`, scanScoreboard)
}

// LookupTournaments reads tournament instances, including historical and canceled instances.
func (s *Store) LookupTournaments(ctx context.Context, ids []string) ([]Tournament, error) {
	return lookupDefinitions(ctx, s, ids, validDefinitionID, `SELECT `+tournamentColumns+`
		FROM requested JOIN tournaments ON id = target_id`, scanTournament)
}

// LookupGuilds reads the public guild projection, including current member counts.
func (s *Store) LookupGuilds(ctx context.Context, ids []string) ([]Guild, error) {
	return lookupDefinitions(ctx, s, ids, validDefinitionID, guildView+`
		JOIN requested ON g.id = target_id`, scanGuild)
}

func validDefinitionID(id string) bool { return ValidKey(id, 64) }

// Lookup batches preserve first-requested order and omit missing definitions.
func lookupDefinitions[T any](ctx context.Context, s *Store, ids []string, validID func(string) bool,
	query string, scan func(rowScanner) (T, error),
) ([]T, error) {
	if len(ids) > maxDefinitionLookup {
		return nil, ErrInvalid
	}
	for _, id := range ids {
		if !validID(id) {
			return nil, ErrInvalid
		}
	}
	definitions := make([]T, 0, len(ids))
	if len(ids) == 0 {
		return definitions, nil
	}
	rows, err := s.db.QueryContext(ctx, requestedDefinitions+query+` ORDER BY requested.position`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		definition, err := scan(rows)
		if err != nil {
			return nil, err
		}
		definitions = append(definitions, definition)
	}
	return definitions, rows.Err()
}
