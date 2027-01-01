//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"path"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationflash"
)

func (r *LocalRegistry) PlanImage(ctx context.Context, serial string) (*stationcases.PlanImage, error) {
	return readLocal(ctx, r, "plan-image", func(ctx context.Context, db journalReader) (*stationcases.PlanImage, error) {
		return latestPlanImage(ctx, db, serial)
	})
}

// Choose the last attempt that could have modified the board BEFORE
// checking success. Never look past a partial write, a different OS or
// a firmware replacement to reuse an obsolete system/firmware pair.
func latestPlanImage(ctx context.Context, db journalReader, serial string) (*stationcases.PlanImage, error) {
	var id, state, outcome, doc string
	err := db.QueryRowContext(ctx, `SELECT t.id,t.state,coalesce(json_extract(t.result,'$._task_outcome'),''),coalesce(f.document,'')
 FROM task_board_targets b JOIN tasks t ON t.id=b.task_id LEFT JOIN flash_details f ON f.task_id=t.id
 WHERE b.serial=? AND t.kind='flash'
 AND json_extract(f.document,'$.requested_media') IS NULL
 AND (coalesce(json_extract(f.document,'$.write_result'),'') NOT IN ('not-started','not-requested')
      OR t.state IN ('queued','running'))
 ORDER BY t.created DESC,t.id DESC LIMIT 1`, serial).Scan(&id, &state, &outcome, &doc)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if state != "completed" || (outcome != "verified" && outcome != "acknowledged") || !taskReceiptID.MatchString(id) {
		return nil, nil
	}
	var d struct {
		Serial     string                `json:"request_serial"`
		Write      string                `json:"write_result"`
		Verify     string                `json:"verify_result"`
		OK         bool                  `json:"ok"`
		Issued     bool                  `json:"dispatch_issued"`
		Cleanup    bool                  `json:"cleanup_confirmed"`
		Recovery   bool                  `json:"recovery_required"`
		OS         string                `json:"system_os"`
		Disk       string                `json:"system_disk"`
		Archive    string                `json:"archive_sha256"`
		Plan       stationflash.Document `json:"plan"`
		Components map[string]struct {
			Write  string `json:"write_result"`
			Verify string `json:"verify_result"`
		} `json:"component_results"`
	}
	raw := []byte(doc)
	if json.Unmarshal(raw, &d) != nil || d.Serial != serial || !d.OK || !d.Issued || !d.Cleanup || d.Recovery || d.Write != "completed" {
		return nil, nil
	}
	image := stationcases.PlanImage{TaskID: id}
	var stream flashStreamBinding
	if json.Unmarshal(raw, &stream) == nil && stream.valid(id) {
		if !slices.Contains(stream.Media, "system") || d.OS != "" && d.OS != "debian" || stream.Checksum != "" && d.Archive != stream.Checksum {
			return nil, nil
		}
		u, err := url.Parse(stream.Source)
		if err != nil {
			return nil, nil
		}
		image.Name, image.SHA256 = path.Base(u.Path), d.Archive
		if d.Disk != "active" && d.Disk != "auto" {
			image.SystemDisk = d.Disk
		}
		if !image.Valid() {
			return nil, nil
		}
		// Stream receipts attest to an archive, not to its installed OS version.
		return &image, nil
	}
	var b flashExecuteBinding
	p := d.Plan
	if json.Unmarshal(raw, &b) != nil || !b.valid(id) || p["board_serial"] != serial || p["plan_id"] != b.PlanID ||
		p["digest"] != b.PlanDigest || p["mode"] != "full" || p["target_id"] != b.TargetID || p["target_generation"] != b.Generation ||
		d.OS != "" && d.OS != "debian" {
		return nil, nil
	}
	source, _ := p["artifact"].(stationflash.Document)
	if disk, _ := p["physical_storage"].(string); disk != "" && disk != "active" && disk != "auto" {
		if requested, _ := p["target_storage"].(string); requested != "" && requested != "auto" && requested != "active" && requested != disk {
			return nil, nil
		}
		image.SystemDisk = disk
	}
	image.Name, _ = source["name"].(string)
	image.SHA256, _ = source["sha256"].(string)
	archiveID, _ := source["id"].(string)
	if !artifactID.MatchString(archiveID) || archiveID != p["artifact_id"] || !image.Valid() {
		return nil, nil
	}
	contents, replaced := stationflash.WrittenContents(p, p["payload_metadata"])
	if !replaced && d.OS != "debian" {
		return nil, nil
	}
	if !image.SetVersions(contents) {
		return nil, nil
	}
	if p["image_type"] == "bundle" {
		parts, _ := p["components"].([]any)
		if len(parts) != 2 || d.Components["nor"].Write != "completed" || d.Components["system"].Write != "completed" {
			return nil, nil
		}
		fw, _ := parts[0].(stationflash.Document)
		os, _ := parts[1].(stationflash.Document)
		image.FirmwareSHA256, _ = fw["sha256"].(string)
		firmwareID, _ := p["firmware_artifact_id"].(string)
		// A NOR table selected from the OS archive has no separate artifact ID.
		if table, _ := p["firmware_table"].(string); table != "" && firmwareID == "" {
			if image.FirmwareSHA256 != image.SHA256 {
				return nil, nil
			}
			firmwareID = archiveID
		}
		if !artifactID.MatchString(firmwareID) || fw["label"] != "Firmware" || fw["id"] != firmwareID || !desktopDigest.MatchString(image.FirmwareSHA256) ||
			os["label"] != "OS" || os["id"] != archiveID || os["sha256"] != image.SHA256 {
			return nil, nil
		}
		if outcome == "verified" && d.Verify == "verified" && d.Components["nor"].Verify == "verified" && d.Components["system"].Verify == "verified" {
			if err := bindVerifiedCase(ctx, db, &image, b); err != nil {
				return nil, err
			}
		}
	}
	if !image.Valid() {
		return nil, nil
	}
	return &image, nil
}

// A completed release plan can attest to a pinned check on this exact pair.
// The parent must own the flash request AND report that child, followed by
// the Debian gate and the same, still installed, three-part assertion.
// Names, catalogue order and build numbers are never matching evidence.
func bindVerifiedCase(ctx context.Context, db journalReader, image *stationcases.PlanImage, b flashExecuteBinding) error {
	var id, commands string
	var rev int64
	err := db.QueryRowContext(ctx, `SELECT c.id,c.revision,c.commands
 FROM flash_requests x JOIN tasks p ON p.id=substr(x.request_id,6,24) AND p.actor=x.actor
 JOIN task_board_targets t ON t.task_id=p.id
 JOIN board_test_cases c ON c.id=json_extract(p.result,'$.case_plan.steps[2].case_id')
 AND c.revision=json_extract(p.result,'$.case_plan.steps[2].case_revision')
 WHERE x.task_id=? AND x.request_id='case-'||p.id||'-3' AND t.serial=?
 AND p.kind='case-plan' AND p.state='completed' AND json_extract(p.result,'$._task_outcome')='verified'
 AND json_extract(p.result,'$.report[0].kind')='flash' AND json_extract(p.result,'$.report[0].plan_id')=?
 AND json_extract(p.result,'$.report[0].attempts[#-1].task_id')=x.task_id
 AND json_extract(p.result,'$.report[0].image.sha256')=?
 AND json_extract(p.result,'$.report[0].firmware.sha256')=?
 AND json_extract(p.result,'$.report[1].kind')='check' AND json_extract(p.result,'$.report[1].os_id')='debian'
 AND json_extract(p.result,'$.report[2].kind')='shell' AND json_extract(p.result,'$.report[2].case_id')=c.id
 AND json_extract(p.result,'$.report[2].revision')=c.revision
 AND json_extract(p.result,'$.case_plan.steps[2].channels')='["adb"]'`,
		image.TaskID, b.Serial, b.PlanID, image.SHA256, image.FirmwareSHA256).Scan(&id, &rev, &commands)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if imageVerifier(commands, b.Serial, image.Kernel) {
		image.CaseID, image.Revision = id, rev
	}
	return nil
}

// The approved parent and its unchanged revision above are the authority.
// Limit reuse to its three standard readbacks. A setup, readiness or other
// stage-specific script must never be run just because it checks Debian.
func imageVerifier(commands, serial, kernel string) bool {
	var rows []struct{ Command, Expected string }
	if json.Unmarshal([]byte(commands), &rows) != nil || len(rows) != 3 || rows[0].Expected != "DEBIAN_BOOT" ||
		rows[1].Expected != "DEBIAN_PACKAGES" || rows[2].Expected != "DEBIAN_FIRMWARE" {
		return false
	}
	const prelude = `set -eu; export LC_ALL=C; `
	prefix := prelude + `test "$(tr -d "\000" </proc/device-tree/serial-number)" = "` + serial + `"; test "$(tr -d "\000" </proc/device-tree/model)" = "`
	model, rest, ok := strings.Cut(strings.TrimPrefix(rows[0].Command, prefix), `"; test "$(uname -r)" = "`)
	if !ok || !strings.HasPrefix(rows[0].Command, prefix) || stationcases.BoardChip(model) == "" {
		return false
	}
	release, _, ok := strings.Cut(rest, `"; root=$(findmnt -n -o SOURCE /); `)
	return ok && release != "" && (kernel == "" || release == kernel) &&
		strings.HasPrefix(rows[1].Command, prelude+"rows=$(dpkg-query -W ") && strings.Contains(rows[1].Command, "sha256sum") &&
		strings.HasPrefix(rows[2].Command, "python3 -B -c ") && strings.Contains(rows[2].Command, "fwupdmgr")
}
