//go:build decklab_registry_slice

package stationcore

import (
	"crypto/sha256"
	"encoding/hex"
	"runtime"
	"time"
)

// The report is suitable for a support ticket. Never include a board serial,
// user-supplied label, raw log error, listener address or login profile.
func (s *Station) settingsDiagnostics() object {
	rows, _ := s.views()
	boards := make([]object, 0, len(rows))
	for _, v := range rows {
		id, identity := v.serial(), "unidentified"
		if id == "" {
			id = v.key()
		}
		var info object
		if v.b != nil {
			info = v.b.info
		}
		ssh, adb, sshErrors, adbErrors := 0, 0, 0, 0
		logOK := true
		if v.a != nil {
			if m := v.a.metadata.Load(); m != nil {
				info = *m
			}
			logOK = v.a.log.snapshot().Error == ""
			for _, session := range v.a.shells.all() {
				failed := session.log.snapshot().Error != ""
				switch session.kind {
				case "ssh":
					ssh++
					if failed {
						sshErrors++
					}
				case "adb":
					adb++
					if failed {
						adbErrors++
					}
				}
			}
		}
		if status := text(info, "identity_status"); status == "confirmed" || status == "provisional" {
			identity = status
		}
		digest := sha256.Sum256([]byte(id))
		boards = append(boards, object{"id": hex.EncodeToString(digest[:8]), "online": v.live(), "identified": v.serial() != "", "identity_status": identity, "serial_logging_ok": logOK, "ssh_sessions": ssh, "adb_sessions": adb, "ssh_log_errors": sshErrors, "adb_log_errors": adbErrors})
	}
	platform := runtime.GOOS
	if platform == "windows" {
		platform = "win32"
	}
	return object{"format_version": 1, "version": s.config.Version, "platform": platform, "go": runtime.Version(), "uptime": time.Since(s.started).Seconds(), "storage": s.storage(), "retention": s.retentionStatus(), "boards": boards, "management": s.managementDiagnostics(), "registry_slow": s.registry.SlowOperations()}
}
