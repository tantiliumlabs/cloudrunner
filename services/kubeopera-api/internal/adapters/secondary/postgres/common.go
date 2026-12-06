package postgres

import (
	"database/sql"
	"fmt"
)

// checkRowsAffected turns a tenant-scoped UPDATE/DELETE that matched zero
// rows into an explicit not-found error. Without this, a request scoped to
// the wrong tenant (or a nonexistent ID) would report success while
// silently affecting nothing.
func checkRowsAffected(result sql.Result) error {
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return fmt.Errorf("not found")
	}
	return nil
}
