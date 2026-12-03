#!/bin/bash
# decklab 串口自愈脚本 —— 供 decklab 通过 `sudo -n` 调用。
#
# 为什么做成独立脚本 + sudoers 白名单,而不是给 decklab 通用 sudo:
#   web 服务不该持有通用提权能力。白名单只放行这个 USB 重新绑定脚本。
#
# 为什么必须装在 root 拥有的目录(如 /usr/local/sbin):
#   若脚本对调用者可写,ta 改一行内容就等于拿到完整 root,sudoers 白名单形同虚设。
#   安装时务必 root:root 0755,且所在目录不可被服务使用者写。
#
# 用法(参数受控,不做任何别的事):
#   decklab-rescue.sh <usb设备名> [rebind]  软拔插(内核层 unbind/bind,设备名可能变)
#   decklab-rescue.sh <usb设备名> rebind <tty设备> <tty标识> <USB标识>
#   TTY 标识为 device:inode:major:minor（后两项十六进制），USB 标识为 device:inode:devnum。
#   已绑定模式下退出 4 表示未写，退出 5 表示前一步已写而后续无法确认。
set -u

DEV="${1:-}"
MODE="${2:-rebind}"

# shell 的 glob 中 * 能吞掉斜杠;旧写法会放行 3-4/../../... 并以 root 写任意路径。
# 必须对整个参数做锚定校验,只接受内核的 USB 设备名(形如 3-4.2.2)。
USB_PATTERN='^[0-9]+-[0-9]+(\.[0-9]+)*$'
if { [ "$#" -ne 1 ] && [ "$#" -ne 2 ] && [ "$#" -ne 5 ]; } || ! [[ "$DEV" =~ $USB_PATTERN ]]; then
  echo "拒绝:设备名不合法 '$DEV'" >&2
  exit 2
fi
case "$MODE" in rebind) ;; *) echo "拒绝:模式只能是 rebind" >&2; exit 2 ;; esac

D="/sys/bus/usb/devices/$DEV"

if [ "$#" -eq 5 ]; then
  PATH=/usr/bin:/bin
  TTY="$3"
  TTY_ID="$4"
  USB_ID="$5"
  TTY_IDENTIFIER='^[0-9]+:[0-9]+:[0-9a-f]+:[0-9a-f]+$'
  USB_IDENTIFIER='^[0-9]+:[0-9]+:[0-9]+$'
  if ! [[ "$TTY" =~ ^/dev/tty[a-zA-Z0-9_-]{1,64}$ &&
          "$TTY_ID" =~ $TTY_IDENTIFIER && "$USB_ID" =~ $USB_IDENTIFIER ]]; then
    echo "拒绝:串口恢复标识不合法" >&2
    exit 2
  fi

  matching_usb() {
    local node_id device_number
    node_id="$(stat -Lc '%d:%i' "$D")" || return 1
    IFS= read -r device_number < "$D/devnum" || return 1
    # sysfs renders devnum with padding on some kernels.
    device_number="${device_number//[[:space:]]/}"
    [[ "$node_id:$device_number" = "$USB_ID" &&
       "$(stat -Lc '%d:%i' "$D")" = "$node_id" ]]
  }

  matching_tty() {
    local usb_node tty_node
    [[ -c "$TTY" && "$(stat -Lc '%d:%i:%t:%T' "$TTY")" = "$TTY_ID" ]] || return 1
    usb_node="$(realpath -e "$D")" || return 1
    tty_node="$(realpath -e "/sys/class/tty/${TTY##*/}/device")" || return 1
    while ! [[ "${tty_node##*/}" =~ $USB_PATTERN ]]; do
      [[ -n "$tty_node" && "$tty_node" != / ]] || return 1
      tty_node="${tty_node%/*}"
    done
    [[ "$tty_node" = "$usb_node" && "$(stat -Lc '%d:%i:%t:%T' "$TTY")" = "$TTY_ID" ]]
  }

  if ! matching_tty || ! matching_usb; then
    echo "拒绝:串口或 USB 设备已变化，未执行重连" >&2
    exit 4
  fi
  if ! printf '%s\n' "$DEV" > /sys/bus/usb/drivers/usb/unbind; then
    echo "unbind: 失败" >&2
    exit 1
  fi
  echo "unbind: ok"
  sleep 1 || exit 5
  # Unbind is expected to remove the TTY. Only the original USB device may be bound again.
  if ! matching_usb; then
    echo "拒绝:原 USB 设备已变化，未执行 bind" >&2
    exit 5
  fi
  if ! printf '%s\n' "$DEV" > /sys/bus/usb/drivers/usb/bind; then
    echo "bind: 失败" >&2
    exit 5
  fi
  echo "bind: ok"
  exit 0
fi

[ -d "$D" ] || { echo "不存在:$D" >&2; exit 3; }

rc=0
if echo "$DEV" > /sys/bus/usb/drivers/usb/unbind 2>/dev/null; then
  echo "unbind: ok"
else
  echo "unbind: 失败" >&2; rc=1
fi
sleep 1
if echo "$DEV" > /sys/bus/usb/drivers/usb/bind 2>/dev/null; then
  echo "bind: ok"
else
  echo "bind: 失败" >&2; rc=1
fi
exit $rc
