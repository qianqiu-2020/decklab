//go:build decklab_registry_slice

package stationcore

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationshell"
)

// Only this short-lived shell runs on the board. The station owns all round
// decisions. Check identity both in the ADB shell and in the transient unit,
// since a queued systemd job is not proof of execution on the selected boot.
func caseIdentity(d stationadb.Device) string {
	return d.IdentityScript() + `[ "$serial" = ` + stationshell.Quote(d.Serial) + ` ] && [ "$(cat /proc/sys/kernel/random/boot_id)" = ` + stationshell.Quote(d.BootID) + ` ] && [ "$(id -u)" = 0 ] || exit 125
`
}
func casePayload(d stationadb.Device, id, uart, unit, tag, command string, seconds int) string {
	quote := stationshell.Quote
	serial, _ := json.Marshal(d.Serial)
	boot, _ := json.Marshal(d.BootID)
	identity := caseIdentity(d)
	header := "verify() {\n" + identity + "}\nverify\ntag=" + quote(tag) + "\nidentity=" + quote(fmt.Sprintf(`"serial":%s,"boot_id":%s`, serial, boot)) + "\n"
	body := `emit() { printf '\n%s %s\n' "$tag" "$1"; }
finish() {
 verify
 printf '\n%s RESULT {%s,"status":"%s","reason":"%s"%s}\n' "$tag" "$identity" "$1" "$2" "$3"
 exit 0
}
emit '开始'
emit "BOARD $serial BOOT $(cat /proc/sys/kernel/random/boot_id)"
`
	switch id {
	case rtcCase:
		body += rtcTarget
	case rebootCase:
		body += `emit 'CMD systemctl --no-block reboot'
emit ISSUED
timeout -s KILL 12 systemctl --no-block reboot || finish failed '软件重启命令失败'
`
	default:
		body += "emit ISSUED\nemit OUTPUT\ntimeout -s KILL " + strconv.Itoa(seconds) + " /bin/sh -c " + quote(command) + `
code=$?
emit OUTPUT-END
emit "EXIT $code"
if [ "$code" = 0 ]; then finish passed 'Shell 命令退出码 0'; fi
finish failed "Shell 命令退出码 $code"
`
	}
	// Keep systemd's environment expansion and the ADB login shell away
	// from user text. The compound command is parsed before stdin is closed.
	script := header + "{\n" + body + "} </dev/null >" + quote(uart) + " 2>&1\n"
	encoded := base64.StdEncoding.EncodeToString([]byte(script))
	return identity + "LC_ALL=C systemd-run --no-block --collect --unit=" + unit + " --property=RuntimeMaxSec=230s /bin/sh -c " + quote("printf %s "+encoded+" | base64 -d | /bin/sh")
}

const rtcTarget = `rtc=/sys/class/rtc/rtc0
preflight() { finish uncertain "$1" ',"rtc_preflight":true'; }
alarm_clear() {
 alarm=$(cat "$rtc/wakealarm") && { [ -z "$alarm" ] || [ "$alarm" = 0 ]; }
}
pmic() {
 awk '!/,/ && / rtc@pmic[[:space:]]*$/ && $1 ~ /^[0-9]+:$/ {
  rows++
  for(i=2;i<=NF && $i ~ /^[0-9]+$/;i++){total+=$i;found=1}
 } END { if(rows!=1 || !found) exit 1; printf "%.0f\n",total }' /proc/interrupts
}
event_count() {
 set -- "$rtc"/device/wakeup/wakeup*/event_count
 [ "$#" = 1 ] && cat "$1"
}
count() {
 case "$source" in
  'RTC 专用中断') pmic ;;
  *) event_count ;;
 esac
}
valid() { case "$1" in ''|*[!0-9]*) return 1 ;; esac; }
emit 'CMD RTC preflight'
grep -Fq '[deep]' /sys/power/mem_sleep &&
 grep -Fq '[none]' /sys/power/pm_test &&
 [ "$(cat /sys/module/printk/parameters/console_suspend)" = Y ] &&
 alarm_clear || preflight '深度挂起或 RTC 预检未通过'
journal=$(timeout -s KILL 12 journalctl -k -b -n 1 --show-cursor -o cat --no-pager) || preflight '内核日志预检未通过'
cursor=$(printf '%s\n' "$journal" | sed -n 's/^-- cursor: \([0-9a-zA-Z;=]*\)$/\1/p')
[ -n "$cursor" ] || preflight '内核日志预检未通过'
source='RTC 专用中断'
if grep -qi rpmi "$rtc/name" || ! before=$(pmic); then
 source='RTC 设备唤醒事件'
 before=$(event_count)
fi
valid "$before" || preflight '没有找到 RTC 专用中断或设备级唤醒计数'
emit "$source $before"
emit 'CMD rtcwake -m no -s 35 -d rtc0'
timeout -s KILL 12 rtcwake -m no -s 35 -d rtc0 || finish failed '设置 RTC 闹钟失败'
emit ARMED
emit 'CMD systemctl suspend'
timeout -s KILL 200 systemctl suspend || finish failed 'systemctl suspend 未成功退出'
attempt=0
while [ "$attempt" -lt 13 ]; do
 verify
 trace=$(timeout -s KILL 12 journalctl -k -b --after-cursor="$cursor" -o cat --no-pager) || trace=''
 after=$(count) || after=''
 result=$(timeout -s KILL 12 systemctl show systemd-suspend.service -p Result -p ExecMainStatus) || result=''
 if printf '%s\n' "$trace" | grep -Fq 'Failed to suspend' || printf '%s\n' "$result" | grep -Eq '^Result=(exit-code|signal|timeout)$'; then
  finish failed '内核或挂起服务报告失败'
 fi
 entries=$(printf '%s\n' "$trace" | grep -oF 'PM: suspend entry (deep)' | wc -l)
 exits=$(printf '%s\n' "$trace" | grep -oF 'PM: suspend exit' | wc -l)
 if [ "$entries" = 1 ] && [ "$exits" = 1 ] && valid "$after" && [ "$after" -gt "$before" ] &&
    printf '%s\n' "$result" | grep -qx 'Result=success' && printf '%s\n' "$result" | grep -qx 'ExecMainStatus=0' && alarm_clear; then
  evidence=$(printf ',"rtc_wake":{"counter_source":"%s","counter_before":%s,"counter_after":%s,"deep_entries":1,"deep_exits":1,"service_result":"success","service_exit_code":0,"alarm_cleared":true}' "$source" "$before" "$after")
  finish passed "同一次启动恢复，$source $before → $after" "$evidence"
 fi
 attempt=$((attempt+1))
 sleep 2
done
finish uncertain 'RTC 唤醒或同一次启动的证据不足'
`

const bootMediaFacts = `printf 'model='; tr -d '\000' </proc/device-tree/model; printf '\n'
printf 'firmware='; cat /sys/class/dmi/id/bios_version
printf 'distribution='; sed -n 's/^ID=//p' /etc/os-release
printf 'multi_user='; systemctl is-active multi-user.target
printf 'root='; findmnt -n -o UUID,FSTYPE,OPTIONS /
rootdev=$(lsblk -no PKNAME "$(findmnt -n -o SOURCE /)")
printf 'root_path='; readlink -f "/sys/class/block/$rootdev/device"
printf 'disk_model='; cat "/sys/class/block/$rootdev/device/model"
printf 'esp_partuuid='; lsblk -no PARTUUID "$(findmnt -n -o SOURCE /boot/efi)"
efi=$(efibootmgr -v)
current=$(printf '%s\n' "$efi" | sed -n 's/^BootCurrent: //p')
printf '%s\n' "$efi" | sed -n "s/^Boot${current}[* ]/entry=/p"
`
