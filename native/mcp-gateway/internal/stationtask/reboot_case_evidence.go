package stationtask

import (
	"context"
	"database/sql"
	"strings"
)

const rebootCaseID = "reboot-aging"

// Media follows the canonical identity returned by BoardCase.verify_boot.
type rebootMedia struct {
	Model    string `json:"model"`
	Firmware string `json:"firmware"`
	RootUUID string `json:"root_uuid"`
	ESP      string `json:"esp"`
	Entry    string `json:"entry"`
	Disk     string `json:"disk"`
}

func (media rebootMedia) valid() bool {
	const pico = "SpacemiT K3 Pico-ITX"
	const com260 = "SpacemiT K3 CoM260 IFX"
	return (media.Model == pico && media.Disk == "TY7B-128" || media.Model == com260 && media.Disk != "") &&
		media.Firmware != "" && rtcBootID.MatchString(media.RootUUID) && rtcBootID.MatchString(media.ESP) &&
		strings.Contains(media.Entry, "/UFS(") && (!strings.Contains(media.Entry, "/HD(") ||
		strings.Contains(strings.ToLower(media.Entry), strings.ToLower(media.ESP)))
}

type rebootBinding struct {
	BootID     string      `json:"boot_id"`
	Connection string      `json:"connection_id"`
	Media      rebootMedia `json:"media"`
	IssuedAt   float64     `json:"issued_at"`
}

func (b rebootBinding) valid() bool {
	return rtcBootID.MatchString(b.BootID) && validConnection(&b.Connection) && b.Media.valid() && b.IssuedAt > 0
}

type rebootObservation struct {
	Serial     string      `json:"serial"`
	USBPort    string      `json:"usb_port"`
	BootID     string      `json:"boot_id"`
	Media      rebootMedia `json:"media"`
	UARTBefore string      `json:"uart_before"`
	UARTAfter  string      `json:"uart_after"`
	Issued     bool        `json:"issued"`
	NOR        bool        `json:"nor"`
}

func confirmReboot(ctx context.Context, tx *sql.Tx, run *rebootBinding, report *rebootObservation,
	serial, port string, now float64) (bool, error) {
	if report == nil || report.Serial != serial || report.USBPort != port || !report.Issued || !report.NOR ||
		!rtcBootID.MatchString(report.BootID) || report.BootID == run.BootID || report.Media != run.Media ||
		report.UARTBefore != run.Connection || !validConnection(&report.UARTAfter) {
		return false, nil
	}
	if err := boardValidateTarget(ctx, tx, serial, report.UARTAfter); err != nil {
		return false, err
	}
	if report.UARTAfter != run.Connection {
		// A historical attachment of the same board cannot authorize a handoff.
		var identified float64
		if err := tx.QueryRowContext(ctx, "SELECT identified FROM connection_identities WHERE serial=? AND connection_id=?",
			serial, report.UARTAfter).Scan(&identified); err != nil {
			return false, err
		}
		if identified < run.IssuedAt || identified > now {
			return false, nil
		}
	}
	run.BootID, run.Connection = report.BootID, report.UARTAfter
	return true, nil
}
