package stationshell

import (
	"regexp"
	"strings"
)

// LoginOS limits a single identification to known console login families.
// No username, password or arbitrary profile name comes from this selector.
func LoginOS(id string) bool {
	return id == "bianbu" || id == "debian" || id == "ubuntu" || id == "buildroot"
}

// ReadOSID is the single read-only command used by plan OS checks. The
// demo recognizes this exact request without interpreting arbitrary awk.
const ReadOSID = `awk -F= '$1=="ID" {gsub(/["\047]/,"",$2); print $2; exit}' /etc/os-release`

// Keep helper variables inside a subshell. One is-active call succeeds if
// either service is up, with one timeout for both service names.
const SSHState = `(if command -v systemctl >/dev/null; then ` +
	`set --; command -v timeout >/dev/null && set -- timeout 5; ` +
	`if "$@" systemctl is-active --quiet ssh sshd; then echo SSHD=active; else echo SSHD=inactive; fi; ` +
	`elif pidof sshd >/dev/null || pidof dropbear >/dev/null; then echo SSHD=active; ` +
	`else echo SSHD=unsupported-systemd; fi) 2>/dev/null`

// Probe reads identity first, without creating a marker or starting services.
// Never trust a path alone or skip the EEPROM check
// when the kernel supplies a serial. Keep metadata on one line per field.
const Probe = `(
dt=/proc/device-tree soc=/sys/devices/soc0 nv=/sys/bus/nvmem/devices
clean(){ tr -d '\0' | tr '\r\n' '  '; }
field(){ printf '%s=%s\n' "$1" "$(clean <"$2")"; }
field SERIAL $dt/serial-number
field SOC_SERIAL $soc/serial_number
field SOC_FAMILY $soc/family
field SOC_ID $soc/soc_id
es= eh=
for p in $nv/*/cells/serial-number@*; do
  [ -r "$p" ] || continue
  es=$(head -c100 "$p" | clean)
  [ -n "$es" ] && break
done
if [ -z "$es" ]; then
  for p in $nv/*; do
    f=$p/nvmem
    [ -r "$f" ] && [ -r "$p/of_node/compatible" ] || continue
    case "$(clean <"$p/of_node/compatible")" in
      *24c*) [ "$(head -c7 "$f")" = TlvInfo ] || continue
        eh=$(head -c256 "$f" | od -An -v -tx1 | tr -d ' \n')
        break;;
    esac
  done
fi
printf 'EEPROM_SERIAL=%s\nEEPROM_HEX=%s\n' "$es" "$eh"
p=/boot/decklab-id
[ -e "$p" ] || [ -L "$p" ] || p=/boot/seriald-id
printf 'BOOT_MARKER=%s\n' "$([ -f "$p" ] && [ ! -L "$p" ] && head -c80 "$p" | clean)"
field MODEL $dt/model
field UBOOT_VERSION $dt/chosen/u-boot,version
printf 'OS_ID=%s\nHOST=%s\n' "$(sed -n 's/^ID=//p' /etc/os-release /usr/lib/os-release | head -n1)" "$(hostname | clean)"
ip -4 -o addr show | awk '{print "IP="$2" "$4}'
` + SSHState + `
) 2>/dev/null`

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
