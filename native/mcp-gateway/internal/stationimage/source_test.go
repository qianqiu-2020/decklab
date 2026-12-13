package stationimage

import "testing"

func TestConfiguredSources(t *testing.T) {
	for _, u := range []string{"https://repo.example.test", "https://repo.example.test/service/rest/repository/browse/image/"} {
		sources, e := Sources(u, "")
		if e != nil {
			t.Fatal(e)
		}
		s := sources["internal"]
		root := "https://repo.example.test/repository/image/"
		if s.Download != root || !s.Contains(root+"k3/system%20test.tar") || !s.Contains("https://repo.example.test:443/repository/image/k1/a.tgz") {
			t.Fatal(s)
		}
		for _, bad := range []string{root + "k2/system.tar", root + "k1/a/", root + "k1/%2e%2e/secret", root + "k1/x%252fy", root + "k1//x", "https://user@repo.example.test/repository/image/k1/a.tgz", "https://repo.example.test:8443/repository/image/k1/a.tgz", "http://repo.example.test/repository/image/k1/a.tgz", "https://repo.example.test.invalid/repository/image/k3/a.tar"} {
			if s.Contains(bad) {
				t.Error("not in configured repository", bad)
			}
		}
	}
	for _, bad := range []string{"http://example.test", "https://example.test//", "https://example.test/a/", "https://example.test/../", "https://example.test/%2e/", "https://example.test/?x"} {
		if _, e := Sources(bad, ""); e == nil {
			t.Error("accepted invalid source", bad)
		}
	}
}
