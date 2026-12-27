package stationtitanx

import (
	"encoding/hex"
	"testing"
)

func TestMacPlatformProperty(t *testing.T) {
	const mock = `   "name" = "sample"
        "IOPlatformUUID" = "12345678-ABCD-4023-9910-112233445566"
        "other" = "unused"`
	if hex.EncodeToString(platformUUID([]byte(mock))) != "12345678abcd40239910112233445566" {
		t.Fatal("missing fixture identity")
	}
	for _, value := range []string{
		`"other" = "12345678-ABCD-4023-9910-112233445566"`,
		`"IOPlatformUUID" = "00000000-0000-0000-0000-000000000000"`,
		`"IOPlatformUUID" = "12345678-ABCD-4023-9910-1122334455zz"`,
		`"IOPlatformUUID" = "12345678"`,
	} {
		if platformUUID([]byte(value)) != nil {
			t.Fatal("unexpected identity")
		}
	}
}
