package stationshell

import (
	"strconv"
	"strings"
)

// TurnData is the printable part of a fixed-size packet. Neither data nor
// the commit packet has a line terminator. Both start with a shell comment
// character, in case the receiver timed out before a delayed write.
const TurnData = 256

// A 24-hex-digit frame nonce makes this 32 bytes. A pair of tags
// identifies a readback (in place of a digest) on a minimal console.
func TurnTag(nonce string) string { return "__SD_T_" + nonce + ":" }

// TurnReceiver is the only line typed into the interactive editor. Its
// caller checks the echo before submitting the line. The foreground
// subshell restores the board's own settings on EOF (including VTIME),
// malformed input or failure. dd stops on a tty read timeout even when
// the shell's "read" builtin polls indefinitely before doing a read.
//
// The first digest is for the empty string. Once the sender has seen all
// cumulative digests it may send a different packet type, bound to the
// entire payload. Four copies fill the same read as one data packet.
// Match the actual byte count on the board as well, including in the
// portable mode where all acknowledgements share one tag.
// Restore and verify the terminal *before* executing any user command.
func TurnReceiver(nonce string, size, idleSeconds int) string {
	packet := strconv.Itoa(TurnData + 2)
	return ` (n=` + strconv.Itoa(size) + ` t=` + TurnTag(nonce) + ` p= x= s=$(stty -g)&&command -v dd>/dev/null&&trap 'stty "$s"' 0&&` +
		`stty raw -echo -echonl min 0 time ` + strconv.Itoa(idleSeconds*10) + `&&` +
		`while if command -v sha256sum>/dev/null;then h=$(printf %s "$p"|sha256sum);` +
		`else [ ${#p} = $n ]&&x=$p;h="$t$t ${#p}:$x";fi&&printf "\n$t%s\n" "$h"&&` +
		`x=$(dd bs=1 count=` + packet + ` 2>/dev/null)&&[ ${#x} = ` + packet + ` ];do g=${h%% *};` +
		`case $x:${#p} in \#.*)p=$p${x#??};;"#=$g$g$g$g:$n")` +
		`stty "$s"&&[ "$(stty -g)" = "$s" ]&&trap - 0&&eval "$(printf %b "$p")";break;;*)break;esac;done)`
}

func TurnPayload(command, nonce string) string {
	p := ProbePayload(command, nonce)
	// Spaces after the final printf are inert and covered by the digest.
	return p + strings.Repeat(" ", (TurnData-len(p)%TurnData)%TurnData)
}

func TurnCommit(digest string) string {
	return "#=" + strings.Repeat(digest, 4)
}
