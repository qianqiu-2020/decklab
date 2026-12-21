package stationshell

import (
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

func TestProbePayloadRoundTrip(t *testing.T) {
	prefix := "中文 '$()\\n'\nline two\n" + strings.Repeat("%s", 600) + " 0 '1\"2$3!4%5&6(7 8 9\\042\t123"
	value := prefix + "\r456"
	script := "printf '%s' " + Quote(value)
	encoded := ProbePayload(script, "fixture")
	if !regexp.MustCompile(`^[a-zA-Z0-9_=/.:\\-]+$`).MatchString(encoded) {
		t.Fatal("payload contains shell syntax")
	}
	for _, shell := range []string{"sh", "bash"} {
		t.Run(shell, func(t *testing.T) {
			if _, e := exec.LookPath(shell); e != nil {
				t.Skip("shell not installed")
			}
			// Verify all encoded bytes before command substitution. MSYS
			// shells discard literal CRs in $(...), even inside quotes.
			decode := exec.Command(shell)
			decode.Stdin = strings.NewReader("printf '%b' '" + encoded + "'\n")
			begin, end := frameParts(script, "fixture")
			if got, err := decode.Output(); err != nil || string(got) != begin+"\n"+end {
				t.Fatalf("probe decode: %v, got %d bytes", err, len(got))
			}
			// Emit the CR from printf in the executed script on every OS.
			run := ProbePayload("printf '%s\\r456' "+Quote(prefix), "fixture")
			c := exec.Command(shell)
			c.Stdin = strings.NewReader("__decklab_command='" + run + "'\n" + RunProbe + "\n")
			got, err := c.Output()
			raw, ok := Response(got, "fixture")
			if err != nil || !ok || !strings.Contains(string(got), value) || raw != Clean([]byte(value))+"\n" {
				t.Fatal("probe did not round trip", err, len(raw))
			}
		})
	}
}

func TestFrameExactValues(t *testing.T) {
	if _, e := exec.LookPath("sh"); e != nil {
		t.Skip("no sh")
	}
	for _, input := range []string{"", "中文\n123'\"$!", "x\n" + strings.Repeat("😃'", 333) + "\n"} {
		for _, transfer := range []bool{true, false} {
			cmd := Command("printf %s "+Quote(input)+"; exit 13", "status")
			wire := Frame(cmd, "reply", "\n", transfer)
			for l := range strings.SplitSeq(wire, "\n") {
				if len(l) > 512 {
					t.Fatalf("physical line %d", len(l))
				}
			}
			c := exec.Command("sh")
			c.Stdin = strings.NewReader(wire)
			got, e := c.Output()
			if e != nil {
				t.Fatal(e)
			}
			if _, ok := Response(got, "stale"); ok {
				t.Fatal("wrong marker")
			}
			msg, ok := Response(got, "reply")
			if !ok {
				t.Fatal("missing markers")
			}
			out, rc, ok := Exit(msg, "status")
			if !ok || rc != 13 || out != input {
				t.Fatal("invalid reply", len(input), len(out), rc)
			}
		}
	}
}
func TestFrameMalformedStatus(t *testing.T) {
	for _, v := range []string{"256", "1!", "+1", "-1", "0000", ""} {
		if _, _, ok := Exit("ok\n__DECKLAB_SERIAL_RC_nonce__:"+v+"\n", "nonce"); ok {
			t.Fatal(v)
		}
	}
}
