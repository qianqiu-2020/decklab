package hostnetwork

import "testing"

func TestDesktopSetupUsesOnlyLoopback(t *testing.T) {
	for _, platform := range []string{"darwin", "windows"} {
		for _, host := range []string{"0.0.0.0", "::", "192.0.2.7", "2001:db8::1", "127.0.0.1", "::1"} {
			want := "127.0.0.1"
			if host == "::1" {
				want = host
			}
			if got := StartupBind(platform, host, false); got != want {
				t.Errorf("%s first start for %q: %s", platform, host, got)
			}
			if got := StartupBind(platform, host, true); got != host {
				t.Errorf("%s ignored configured address %q", platform, host)
			}
		}
	}
}
