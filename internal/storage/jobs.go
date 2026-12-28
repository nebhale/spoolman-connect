package storage

import (
	"fmt"
	"strings"
)

// JobPositions reads outstanding usage and matching bookings from the same
// snapshot. Include tools that are no longer present in live telemetry.
func (s *Snapshot) JobPositions(scope, device string, jobs []string, legacyLimit int) ([]Position, error) {
	rows, err := s.tx.QueryContext(s.ctx, `SELECT key,tool_id,body FROM spoolman_positions
		WHERE scope_id=$1 AND device_id=$2 ORDER BY tool_id`, scope, device)
	if err != nil {
		return nil, err
	}
	var positions []Position
	index := make(map[string]int)
	for rows.Next() {
		p := Position{ScopeID: scope, DeviceID: device}
		var key string
		if err := rows.Scan(&key, &p.ToolID, &p.Body); err != nil {
			rows.Close()
			return nil, err
		}
		index[key] = len(positions)
		positions = append(positions, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(positions) == 0 {
		return nil, err
	}

	// Old job keys contain a slash. Bound the number of legacy aggregates
	// considered alongside the requested UUIDs without cutting a key in half.
	args := []any{scope, device, legacyLimit}
	params := make([]string, len(jobs))
	for i, id := range jobs {
		args = append(args, id)
		params[i] = fmt.Sprintf("$%d", len(args))
	}
	rows, err = s.tx.QueryContext(s.ctx, `WITH legacy AS (
		SELECT h.job FROM spoolman_positions p JOIN spoolman_history h ON h.position=p.key
		WHERE p.scope_id=$1 AND p.device_id=$2 AND h.job LIKE '%/%'
		GROUP BY h.job ORDER BY MAX(h.at_epoch) DESC,h.job LIMIT $3
	)
	SELECT h.position,h.body FROM spoolman_positions p JOIN spoolman_history h ON h.position=p.key
	WHERE p.scope_id=$1 AND p.device_id=$2 AND (h.job IN (SELECT job FROM legacy)
		OR h.job IN (`+strings.Join(params, ",")+`)) ORDER BY h.position,h.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			return nil, err
		}
		p := &positions[index[key]]
		p.History = append(p.History, raw)
	}
	return positions, rows.Err()
}
