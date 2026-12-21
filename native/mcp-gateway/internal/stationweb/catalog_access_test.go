//go:build decklab_registry_slice

package stationweb

import (
	"net/http/httptest"
	"testing"
)

func TestAccessReportsConfiguredCatalogWithoutFetchingIt(t *testing.T) {
	t.Setenv("DECKLAB_IMAGE_INTERNAL_DOWNLOAD", "")
	for address, want := range map[string]bool{"": false, "https://repo.example.test": true, "invalid": false} {
		t.Setenv("DECKLAB_IMAGE_INTERNAL_BROWSE", address)
		base := t.TempDir()
		cfg, err := ReadConfig(base, base)
		if err != nil {
			t.Fatal(err)
		}
		s := fixture(t, nil, func(c *Config) { c.internalImageCatalog = cfg.internalImageCatalog })
		r := httptest.NewRequest("GET", "/api/access", nil)
		if got := s.access(r, principal{owner: true})["internal_image_catalog"]; got != want {
			t.Fatalf("configured flag = %v, want %v", got, want)
		}
		if s.access(r, principal{owner: true})["prefer_internal_images"] != false {
			t.Fatal("a configured address alone should not change the community default")
		}
		for _, field := range []string{"internal_image_catalog", "prefer_internal_images"} {
			if _, found := s.access(r, principal{})[field]; found {
				t.Fatal("published station catalog configuration to a non-owner")
			}
		}
	}
}
