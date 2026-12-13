package oaedit

import "context"

// ToAPIsSigningSecrets reads only configured current and unexpired rotation keys.
func (r *ModelRepository) ToAPIsSigningSecrets(ctx context.Context, providerID int64) (map[int64][]string, error) {
	query := `SELECT id,webhook_secret_enc,COALESCE(CASE WHEN webhook_previous_until>NOW(3) THEN webhook_previous_secret_enc END,'')
  FROM oa_ai_provider WHERE platform='toapis' AND webhook_secret_enc<>''`
	var args []any
	if providerID != 0 {
		query += " AND id=?"
		args = append(args, providerID)
	}
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // Read-only cursor.
	secrets := make(map[int64][]string)
	for rows.Next() {
		var id int64
		var current, previous string
		if err := rows.Scan(&id, &current, &previous); err != nil {
			return nil, err
		}
		for _, encoded := range []string{current, previous} {
			if encoded == "" {
				continue
			}
			secret, err := r.box.Open(encoded)
			if err != nil {
				return nil, err
			}
			secrets[id] = append(secrets[id], secret)
		}
	}
	return secrets, rows.Err()
}
