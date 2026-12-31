//go:build decklab_registry_slice

package stationweb

import (
	"net/http/httptest"
	"testing"
)

func TestImageStorageAccessRequiresOwner(t *testing.T) {
	s := fixture(t, nil, nil)
	r := httptest.NewRequest("GET", "/api/access", nil)
	for _, owner := range []bool{true, false} {
		if got := s.access(r, principal{owner: owner})["image_storage_authorized"]; got != owner {
			t.Fatalf("image storage access = %v for owner=%v", got, owner)
		}
	}
	r.Header.Set("Authorization", "Bearer test")
	if s.access(r, principal{owner: true})["image_storage_authorized"] != false {
		t.Fatal("storage is unavailable to a bearer credential")
	}
	for _, action := range []string{"usage", "clear-cache"} {
		req := httptest.NewRequest("POST", "/api/image-workspace", nil)
		req.Header = r.Header
		if _, err := s.plan(req, principal{owner: true}, object{"action": action}); err != forbidden {
			t.Fatalf("unexpected access to %s: %v", action, err)
		}
	}
}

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
