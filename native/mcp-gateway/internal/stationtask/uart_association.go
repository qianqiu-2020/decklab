package stationtask

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
)

var uartAssociationNonce = regexp.MustCompile(`^[0-9a-f]{48}$`)
var staleUARTAssociation = &QueueFailure{409, "档案关联确认已失效，请重新识别"}

type uartAssociationRequest struct {
	Nonce  string `json:"nonce"`
	Serial string `json:"serial"`
	Reason string `json:"reason"`
}

type uartAssociationBinding struct {
	Offer  string `json:"offer_task_id"`
	Serial string `json:"serial"`
	Reason string `json:"reason"`
}

type uartAssociationOffer struct {
	Nonce      string  `json:"nonce"`
	Serial     string  `json:"serial"`
	Label      string  `json:"label"`
	Hostname   string  `json:"hostname"`
	LastSeen   float64 `json:"last_seen"`
	LastDevice string  `json:"last_dev"`
	LastPath   string  `json:"last_path"`
	Conflict   float64 `json:"detected_at"`
	Expires    float64 `json:"expires_at"`
	Connection string  `json:"connection_id"`
}

func (binding *uartAssociationBinding) valid() bool {
	return taskReceiptID.MatchString(binding.Offer) && validRegistrySerial(binding.Serial) &&
		validIdentityConflictReason(binding.Reason)
}

func decodeUARTAssociationOffer(raw json.RawMessage, connection string, now float64) (uartAssociationOffer, error) {
	var offer uartAssociationOffer
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if len(raw) > 16384 || d.Decode(&offer) != nil || !uartAssociationNonce.MatchString(offer.Nonce) ||
		!validRegistrySerial(offer.Serial) || offer.Connection != connection ||
		offer.Conflict <= 0 || offer.Expires <= now || offer.Expires > now+601 {
		return offer, staleUARTAssociation
	}
	return offer, nil
}

func currentUARTAssociationArchive(ctx context.Context, tx *sql.Tx, offer uartAssociationOffer) (string, error) {
	var detected float64
	err := tx.QueryRowContext(ctx, "SELECT detected FROM identity_conflicts WHERE serial=?", offer.Serial).Scan(&detected)
	if errors.Is(err, sql.ErrNoRows) || err == nil && detected != offer.Conflict {
		return "", staleUARTAssociation
	}
	if err != nil {
		return "", err
	}
	record, err := readBoardRegistryRow(ctx, tx, offer.Serial)
	if err != nil {
		return "", err
	}
	if record == nil || record.Label != offer.Label || record.LastSeen != offer.LastSeen ||
		record.LastPath != offer.LastPath || record.LastDev != offer.LastDevice {
		return "", staleUARTAssociation
	}
	var info struct {
		Hostname string `json:"hostname"`
	}
	if json.Unmarshal(record.Info, &info) != nil || info.Hostname != offer.Hostname {
		return "", staleUARTAssociation
	}
	data, err := json.Marshal(record)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:]), nil
}

func verifyUARTAssociation(ctx context.Context, tx *sql.Tx, association *uartAssociationBinding,
	attachment uartIdentifyAttachment, connection, client string, now float64) (uartAssociationOffer, error) {
	original, err := readUARTIdentify(ctx, tx, association.Offer)
	if err != nil {
		return uartAssociationOffer{}, err
	}
	if original.Connection != connection || original.Client != client || original.Serial != "" ||
		original.Kind != uartIdentifyKind || *original.Binding.Identify != attachment ||
		original.State != "failed" || string(original.Result["code"]) != `"identity-confirmation-required"` {
		return uartAssociationOffer{}, staleUARTAssociation
	}
	offer, err := decodeUARTAssociationOffer(original.Result["identity_confirmation"], connection, now)
	if err != nil || offer.Serial != association.Serial {
		return uartAssociationOffer{}, staleUARTAssociation
	}
	digest, err := currentUARTAssociationArchive(ctx, tx, offer)
	if err == nil && digest != original.Binding.AssociationSnapshot {
		err = staleUARTAssociation
	}
	return offer, err
}

func admitUARTAssociation(ctx context.Context, tx *sql.Tx, req boardAdmission, now float64) (*uartAssociationBinding, error) {
	action := req.Association
	if req.Kind != uartIdentifyKind || req.Serial != "" || req.Identify == nil ||
		!uartAssociationNonce.MatchString(action.Nonce) || !validRegistrySerial(action.Serial) ||
		!validIdentityConflictReason(action.Reason) {
		return nil, staleUARTAssociation
	}
	binding := &uartAssociationBinding{Serial: action.Serial, Reason: strings.TrimSpace(action.Reason)}
	err := tx.QueryRowContext(ctx, `SELECT t.id FROM tasks t JOIN `+boardSingleTarget+`
		WHERE t.kind=? AND t.actor='web' AND t.client_id=? AND x.connection_id=? AND t.state='failed'
		AND json_extract(t.result,'$.identity_confirmation.nonce')=?`,
		uartIdentifyKind, req.ClientID, req.ConnectionID, action.Nonce).Scan(&binding.Offer)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, staleUARTAssociation
	}
	if err != nil {
		return nil, err
	}
	if _, err := verifyUARTAssociation(ctx, tx, binding, *req.Identify, req.ConnectionID, req.ClientID, now); err != nil {
		return nil, err
	}
	if err := checkLinkPaths(ctx, tx, binding.Serial, linkMaintenance); err != nil {
		return nil, err
	}
	if err := boardLeaseIdle(ctx, tx, binding.Serial); err != nil {
		return nil, err
	}
	if err := checkControlLease(ctx, tx, binding.Serial, "web", req.ClientID, nil, now); err != nil {
		return nil, err
	}
	return binding, nil
}
