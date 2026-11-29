package guilds

import (
	"context"
	"database/sql"
)

func (s Repository) OperatorApplications(ctx context.Context, guild, after string, limit int) (ApplicationPage, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return ApplicationPage{}, err
	}
	defer tx.Rollback()
	var id string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM guilds WHERE id = $1`, guild).Scan(&id); err != nil {
		if isMissing(err) {
			return ApplicationPage{}, ErrNotFound
		}
		return ApplicationPage{}, err
	}
	page, err := readGuildApplicationPage(ctx, tx, guild, "", after, limit)
	if err != nil {
		return ApplicationPage{}, err
	}
	return page, tx.Commit()
}
