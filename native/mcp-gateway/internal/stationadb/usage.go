package stationadb

import (
	"context"
	"encoding/hex"
	"io"
	"strings"

	"decklab/mcp-gateway/internal/stationuart"
)

// UsageProbe reads identity and optional resource counters on one ADB
// transport. The caller must still validate USB generation and uniqueness.
type UsageProbe func(context.Context, string, []string) (Device, string, error)

func usageProbe(run func(context.Context, ...string) (string, error)) UsageProbe {
	return func(ctx context.Context, id string, serials []string) (Device, string, error) {
		if !validTransportID(id) {
			return Device{}, "", ErrUnknown
		}
		raw, e := run(ctx, "-t", id, "shell", UsageCommand(serials, "", true))
		if e != nil {
			return Device{}, "", ErrUnknown
		}
		d, e := ParseIdentity(raw)
		return d, raw, e
	}
}

// SSHUsage uses a pinned channel and the same bounded buffer as discovery.
func SSHUsage(ctx context.Context, ch Channel, serial, boot string) (string, error) {
	var out bounded
	script := UsageCommand([]string{serial}, boot, false)
	code, e := ch.Run(ctx, script, nil, &out, io.Discard)
	if e != nil || code != 0 || ctx.Err() != nil {
		return "", ErrUnknown
	}
	return out.buffer.String(), nil
}

// UsageCommand limits counter and public-key reads to candidate boards.
// ONIE-only boards provide their raw EEPROM evidence to ParseIdentity for
// full CRC and serial verification. The shell checks the candidate first.
func UsageCommand(serials []string, boot string, readKeys bool) string {
	var serial, onie []string
	for _, sn := range serials {
		if stationuart.UsableSerial(sn) {
			serial = append(serial, shellQuote(sn))
			onie = append(onie, "*"+hex.EncodeToString([]byte(sn))+"*")
		}
	}
	if len(serial) == 0 || boot != "" && !ValidBoot(boot) {
		return identityCommand
	}
	capture := "onie=$(\n" + readONIE + "\n)\n" + `if [ -n "$onie" ]; then printf '%s\n' "$onie"; fi
`
	command := strings.Replace(identityCommand, readONIE, capture, 1) +
		`case "$serial" in
` + strings.Join(serial, "|") + `) ;;
'') case "$onie" in ` + strings.Join(onie, "|") + `) ;; *) exit 0;; esac ;;
*) exit 0;;
esac
`
	if boot != "" {
		command += `[ "$(cat /proc/sys/kernel/random/boot_id)" = ` + shellQuote(boot) + " ] || exit 1\n"
	}
	command += usageCounters + usageEthernet
	if readKeys {
		command += usagePublicKeys
	}
	return command
}

const usageCounters = `
sample_cpu() {
    awk -v tag="$1" '
      /^cpu([0-9]+)?[[:space:]]/ {
        ticks=0
        for(i=2;i<=9;i++) ticks+=$i
        if ($1=="cpu") {total=ticks; idle=$5+$6}
        else {
          cores++
          printf "%s_core_%s=%.0f %.0f\n", tag, substr($1,4), ticks, $5+$6
        }
      }
      END {if (cores>0 && total>0) printf "%s=%.0f %.0f %d\n", tag, total, idle, cores}
    ' /proc/stat 2>/dev/null
}
sample_cpu cpu_before
awk '/^MemTotal:/ {total=$2} /^MemAvailable:/ {available=$2}
     END {if(total>0 && available!="") printf "mem=%.0f %.0f\n", total, available}' /proc/meminfo 2>/dev/null
LC_ALL=C df -Pk / 2>/dev/null | awk '$NF=="/" && NF>=6 {printf "disk=%s %s\n", $2, $3}'
sleep 0.25 2>/dev/null || sleep 1
sample_cpu cpu_after
awk -F: '
    /^processor[[:space:]]*:/ { core=$2+0; have_core=1; next }
    /^(uarch|model name)[[:space:]]*:/ {
        if (!have_core) next
        value=toupper($2)
        if (value !~ /SPACEMIT/) next
        sub(/[[:space:]]+$/, "", value)
        sub(/^.*[,[:space:]]/, "", value)
        if (value !~ /^(X100|A100|X60)$/) next
        seen[core]=1
        if ($1 ~ /^uarch/) uarch[core]=value
        else model[core]=value
    }
    END {
        for (core in seen) {
            name=(core in uarch) ? uarch[core] : model[core]
            count[name]++
            printf "cpu_type_%d=%s\n", core, name
        }
        n=split("X100 A100 X60", models, " ")
        printf "cpu_models="
        for (i=1;i<=n;i++) {
            name=models[i]
            if (count[name]>0) printf "%s:%d ", name, count[name]
        }
        printf "\n"
    }
' /proc/cpuinfo 2>/dev/null
true
`

// Sample physical Ethernet interfaces, not routes, addresses or reachability.
// Keep this inside the identity guard and the existing bounded shell round trip.
// The final count lets the collector reject partial or oversized lists.
const usageEthernet = `
{
    i=0
    for n in /sys/class/net/*; do
        case "$n" in */eth*|*/en*|*/lan*) ;; *) continue;; esac
        [ -d "$n/device" ] && [ ! -d "$n/wireless" ] && [ ! -e "$n/phy80211" ] || continue
        read -r t < "$n/type" && [ "$t" = 1 ] || continue
        i=$((i+1))
        [ "$i" -le 8 ] || break
        read -r f < "$n/flags" || f=-
        read -r c < "$n/carrier" || c=-
        s=-
        if [ "$c" = 1 ]; then read -r s < "$n/speed" || s=-; fi
        printf 'lan=%s %s %s %s\n' "${n##*/}" "$f" "$c" "$s"
    done
    printf 'lan_count=%s\n' "$i"
} 2>/dev/null
`

const usagePublicKeys = `
i=0
for key in /etc/ssh/ssh_host_*_key.pub; do
    if [ -r "$key" ]; then
        i=$((i+1))
        printf 'host_key_%s=%s\n' "$i" "$(cat "$key")"
    fi
done
true
`
