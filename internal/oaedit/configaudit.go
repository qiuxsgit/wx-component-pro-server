package oaedit

import "database/sql"

// ConfigAudit records a successful mutation in its own SQL transaction.
type ConfigAudit func(*sql.Tx, int64) error

func recordConfigWrite(tx *sql.Tx, audit ConfigAudit, id int64) error {
	if audit != nil {
		return audit(tx, id)
	}
	return nil
}
