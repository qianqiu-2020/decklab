package stationshell

import (
	"regexp"
	"strings"
)

// Fixed, board-side scripts shared by all transports. The read-only probe
// never creates a marker or enables a service.
const SSHState = `if ! command -v systemctl >/dev/null 2>&1; ` +
	`then if command -v pidof >/dev/null 2>&1 && { pidof sshd >/dev/null 2>&1 || pidof dropbear >/dev/null 2>&1; }; ` +
	`then echo SSHD=active; ` +
	`else echo SSHD=unsupported-systemd; fi; ` +
	`elif command -v timeout >/dev/null 2>&1 && timeout 5 systemctl is-active --quiet ssh 2>/dev/null; ` +
	`then echo SSHD=active; ` +
	`elif command -v timeout >/dev/null 2>&1 && timeout 5 systemctl is-active --quiet sshd 2>/dev/null; ` +
	`then echo SSHD=active; ` +
	`elif ! command -v timeout >/dev/null 2>&1 && systemctl is-active --quiet ssh 2>/dev/null; ` +
	`then echo SSHD=active; ` +
	`elif ! command -v timeout >/dev/null 2>&1 && systemctl is-active --quiet sshd 2>/dev/null; ` +
	`then echo SSHD=active; ` +
	`else echo SSHD=inactive; fi`

const Probe = `printf 'OS_ID=%s\n' "$(sed -n 's/^ID=//p' /etc/os-release /usr/lib/os-release 2>/dev/null | head -n 1)"; ` +
	`printf 'HOST=%s\n' "$(hostname 2>/dev/null | tr '\r\n' '  ')"; ` +
	`printf 'SERIAL=%s\n' "$(cat /proc/device-tree/serial-number 2>/dev/null | tr -d '\0' | tr '\r\n' '  ')"; ` +
	`printf 'SOC_SERIAL=%s\n' "$(cat /sys/devices/soc0/serial_number 2>/dev/null | tr '\r\n' '  ')"; ` +
	`printf 'SOC_FAMILY=%s\n' "$(cat /sys/devices/soc0/family 2>/dev/null | tr '\r\n' '  ')"; ` +
	`printf 'SOC_ID=%s\n' "$(cat /sys/devices/soc0/soc_id 2>/dev/null | tr '\r\n' '  ')"; es=''; ` +
	`for ep in /sys/bus/nvmem/devices/*/cells/serial-number@*; ` +
	`do [ -r "$ep" ] || continue; es=$(head -c 100 "$ep" 2>/dev/null | tr '\r\n' '  '); [ -n "$es" ] && break; done; ` +
	`printf 'EEPROM_SERIAL=%s\n' "$es"; eh=''; ` +
	`if [ -z "$es" ]; ` +
	`then for ed in /sys/bus/nvmem/devices/*; ` +
	`do [ -r "$ed/nvmem" ] && [ -r "$ed/of_node/compatible" ] || continue; ec=$(tr -d '\0' < "$ed/of_node/compatible" 2>/dev/null); ` +
	`case "$ec" in *24c*) [ "$(head -c 7 "$ed/nvmem" 2>/dev/null)" = TlvInfo ] || continue; eh=$(head -c 256 "$ed/nvmem" 2>/dev/null | od -An -v -tx1 | tr -d ' \n'); break;; esac; done; fi; ` +
	`printf 'EEPROM_HEX=%s\n' "$eh"; ` +
	`printf 'BOOT_MARKER=%s\n' "$(p=/boot/decklab-id;[ -e $p ]||[ -L $p ]||p=/boot/seriald-id;if [ -f $p ]&&[ ! -L $p ];then head -c80 $p 2>/dev/null|tr '\r\n' '  '; fi)"; ` +
	`printf 'MODEL=%s\n' "$(cat /proc/device-tree/model 2>/dev/null | tr -d '\0' | tr '\r\n' '  ')"; ` +
	`printf 'UBOOT_VERSION=%s\n' "$(cat /proc/device-tree/chosen/u-boot,version 2>/dev/null | tr -d '\0' | tr '\r\n' '  ')"; ` +
	`ip -4 -o addr show 2>/dev/null | awk '{print "IP="$2" "$4}'; ` + SSHState

const EnableSSH = `if [ "$(id -u)" != 0 ]; ` +
	`then echo SSHD=requires-root; ` +
	`elif ! command -v systemctl >/dev/null 2>&1; ` +
	`then echo SSHD=unsupported-systemd; ` +
	`elif ! command -v sshd >/dev/null 2>&1 && ! command -v apt-get >/dev/null 2>&1; ` +
	`then echo SSHD=unsupported-package-manager; ` +
	`else if ! command -v sshd >/dev/null 2>&1; ` +
	`then apt-get update -qq >/dev/null 2>&1 && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq openssh-server >/dev/null 2>&1; fi; ` +
	`if ! command -v sshd >/dev/null 2>&1; ` +
	`then echo SSHD=install-failed; ` +
	`else systemctl enable --now ssh >/dev/null 2>&1 || systemctl enable --now sshd >/dev/null 2>&1; ` + SSHState + `; fi; fi`

const bootMarkerNew = `( p=/boot/decklab-id; l=/boot/seriald-id;[ -e $p ]||[ -L $p ]||{ [ ! -e $l ]&&[ ! -L $l ];}||p=$l; state=retained; ` +
	`if [ -L "$p" ] || { [ -e "$p" ] && [ ! -f "$p" ]; }; ` +
	`then echo BOOT_MARKER_ERROR=not-a-regular-file; ` +
	`exit 1; fi; ` +
	`if [ ! -e "$p" ]; ` +
	`then u=boot-00000000-0000-4000-8000-000000000000; (umask 022; ` +
	`set -C; ` +
	`printf "%s\n" "$u" > "$p") 2>/dev/null || { echo BOOT_MARKER_ERROR=create-failed; ` +
	`exit 1; }; ` +
	`sync "$p" 2>/dev/null || { echo BOOT_MARKER_ERROR=sync-failed; ` +
	`exit 1; }; state=created; fi; v=$(head -c 80 "$p" 2>/dev/null); ` +
	`if [ "${#v}" -ne 41 ] || ! printf "%s\n" "$v" | LC_ALL=C grep -Eq '^boot-[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'; ` +
	`then if [ "$state" = created ]; ` +
	`then echo BOOT_MARKER_ERROR=created-marker-readback-failed; ` +
	`else echo BOOT_MARKER_ERROR=invalid-existing-marker; fi; ` +
	`exit 1; fi; ` +
	`printf "BOOT_MARKER_STATUS=%s\nBOOT_MARKER_RECEIPT=%s\n" "$state" "$v" )`

const BootMarkerExisting = `( p=/boot/decklab-id; l=/boot/seriald-id;[ -e $p ]||[ -L $p ]||{ [ ! -e $l ]&&[ ! -L $l ];}||p=$l; state=retained; ` +
	`if [ -L "$p" ] || { [ -e "$p" ] && [ ! -f "$p" ]; }; ` +
	`then echo BOOT_MARKER_ERROR=not-a-regular-file; ` +
	`exit 1; fi; ` +
	`if [ ! -e "$p" ]; ` +
	`then echo BOOT_MARKER_ERROR=registered-marker-missing; ` +
	`exit 1; fi; v=$(head -c 80 "$p" 2>/dev/null); ` +
	`if [ "${#v}" -ne 41 ] || ! printf "%s\n" "$v" | LC_ALL=C grep -Eq '^boot-[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'; ` +
	`then if [ "$state" = created ]; ` +
	`then echo BOOT_MARKER_ERROR=created-marker-readback-failed; ` +
	`else echo BOOT_MARKER_ERROR=invalid-existing-marker; fi; ` +
	`exit 1; fi; ` +
	`printf "BOOT_MARKER_STATUS=%s\nBOOT_MARKER_RECEIPT=%s\n" "$state" "$v" )`

// CreateMarker accepts only a canonical version-four value. The marker
// remains associated with the original journaled attempt.
func CreateMarker(marker string) (string, bool) {
	if !markerID.MatchString(marker) {
		return "", false
	}
	return strings.ReplaceAll(bootMarkerNew, "boot-00000000-0000-4000-8000-000000000000", marker), true
}

var markerID = regexp.MustCompile(`^boot-[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func Marker(s string) string {
	if markerID.MatchString(s) {
		return s
	}
	return ""
}
