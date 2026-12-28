package storage

import (
	"context"
	"encoding/json"

	"github.com/tomatemozzarella/spoolman-connect/internal/booking"
)

const jobBackfill = "connect-jobs-v1/"

// Imported positions may still have no printer identity. The caller can
// recover those from the position key and the current fleet.
func (s *Store) JobBackfillPositions(ctx context.Context, scope string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key,device_id FROM spoolman_positions p
		WHERE (scope_id=$1 OR device_id='') AND NOT EXISTS
		(SELECT 1 FROM spoolman_metadata WHERE key=$2 || p.key)`, scope, jobBackfill)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pending := make(map[string]string)
	for rows.Next() {
		var key, printer string
		if err := rows.Scan(&key, &printer); err != nil {
			return nil, err
		}
		pending[key] = printer
	}
	return pending, rows.Err()
}

// LegacyBookings reads only history with a local print key. Different
// spools on one print can have different names or debit timestamps.
func (s *Snapshot) LegacyBookings(key string) (map[int64]booking.Entry, error) {
	rows, err := s.tx.QueryContext(s.ctx, "SELECT id,body FROM spoolman_history WHERE position=$1 AND job LIKE '%/%'", key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := make(map[int64]booking.Entry)
	for rows.Next() {
		var id int64
		var raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		var entry booking.Entry
		if err := json.Unmarshal([]byte(raw), &entry); err != nil {
			return nil, err
		}
		entries[id] = entry
	}
	return entries, rows.Err()
}

func (w *Write) FinishJobBackfill(key string) error {
	return w.SetMetadata(jobBackfill+key, "1")
}

func (w *Write) ResetJobBackfill(key string) error {
	_, err := w.tx.ExecContext(w.ctx, "DELETE FROM spoolman_metadata WHERE key=$1", jobBackfill+key)
	return err
}
