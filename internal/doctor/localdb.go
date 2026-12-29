package doctor

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/djalmajr/soho/internal/localdb"
	"github.com/djalmajr/soho/internal/platform"
)

// doctorLocalDB checks the local database read-only: silent when the file
// is absent or unmigrated, one ok line when it is healthy, one warning for
// each error. It never creates, migrates or repairs anything.
func doctorLocalDB(env platform.Env, s *Say) {
	path, err := localdb.Path(env)
	if err != nil {
		s.Warning(err.Error())
		return
	}
	damaged := fmt.Errorf("local database: %s: quick_check failed; keep a copy of the file first, then move it away and run soho again", path)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = localdb.Read(ctx, env, func(ctx context.Context, tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, "PRAGMA quick_check")
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		healthy := true
		for rows.Next() {
			var result string
			if err := rows.Scan(&result); err != nil {
				return err
			}
			if result != "ok" {
				healthy = false
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if !healthy {
			return damaged
		}
		return nil
	})
	if errors.Is(err, localdb.ErrAbsent) {
		return
	}
	if errors.Is(err, localdb.ErrCorrupt) {
		err = damaged
	}
	if err != nil {
		s.Warning(err.Error())
		return
	}
	s.Ok("local database: ok: " + path)
}
