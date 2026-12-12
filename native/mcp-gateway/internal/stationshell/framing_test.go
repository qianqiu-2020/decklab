package stationshell

import (
	"os/exec"
	"strings"
	"testing"
)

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
