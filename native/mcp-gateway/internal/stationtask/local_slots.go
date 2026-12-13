//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
)

type SlotAdmission = slotControlAdmission
type SlotPair = slotPairEvidence
type SlotEntities = slotPairEntities

// SlotDiagnosis reuses the public wiring classifier and its input limits.
func SlotDiagnosis(raw json.RawMessage) (json.RawMessage, error) {
	evidence, err := decodeWiringEvidence(raw)
	if err != nil {
		return nil, err
	}
	diagnosis, err := classifyWiringDiagnosis(evidence)
	if err != nil {
		return nil, err
	}
	return json.Marshal(diagnosis)
}

// Occupant is a read-only hint for the operator after refusing a slot.
// No action is granted by this lookup.
func (r *LocalRegistry) Occupant(ctx context.Context, serial string) string {
	value, _ := useLocal(ctx, r, false, func(c context.Context, db *sql.Conn) (string, error) {
		var id string
		err := db.QueryRowContext(c, `SELECT task_id FROM flash_resource_holds WHERE resource=? ORDER BY state='recovery' DESC,task_id LIMIT 1`, "board:"+serial).Scan(&id)
		if err == sql.ErrNoRows {
			return "", nil
		}
		return id, err
	})
	return value
}
