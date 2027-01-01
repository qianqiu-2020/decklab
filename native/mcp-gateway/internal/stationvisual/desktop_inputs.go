//go:build decklab_registry_slice

package stationvisual

import (
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"decklab/mcp-gateway/internal/stationpath"
)

// The site is selected at installation, never supplied by a plan, a model
// or a case step. The workstation does not fetch a URL on the user's behalf.
var videoAddress = regexp.MustCompile("^https://([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\\.)+[a-z]{2,63}/[A-Za-z0-9_./~-]+$")

func (s *Service) videoURL() string {
	const maxBytes = 256 + 2 // URL and an optional CRLF
	path := filepath.Join(s.root, "visual-video-url.txt")
	info, e := os.Lstat(path)
	if e != nil || !stationpath.Regular(info) || info.Size() > maxBytes {
		return ""
	}
	file, e := os.Open(path)
	if e != nil {
		return ""
	}
	defer file.Close()
	pinned, e := file.Stat()
	if e != nil || !os.SameFile(info, pinned) || !trustedVideoFile(file, pinned) {
		return ""
	}
	data, e := io.ReadAll(io.LimitReader(file, maxBytes+1))
	address := strings.TrimSpace(string(data))
	if e != nil || len(data) > maxBytes || len(address) > 256 || !videoAddress.MatchString(address) {
		return ""
	}
	u, e := url.Parse(address)
	if e != nil || len(u.Host) > 253 || strings.Contains(u.Path, "/../") || strings.HasSuffix(u.Path, "/..") {
		return ""
	}
	for _, suffix := range []string{".localhost", ".local", ".internal", ".lan", ".home.arpa"} {
		if strings.HasSuffix(u.Host, suffix) {
			return ""
		}
	}
	return address
}

var desktopFixtures = map[string]string{
	"release-image.png": "444582acf33f529f43b43e99fabb114b1e850ed8d79637a08ee5c2c26b8c7b27",
	"release-tone.ogg":  "cb2034fa8105085090833807c3c7fd33f6958768ed09814bd21b698639e3a205",
	"release-av.mp4":    "ede90ee0082687ad1922910533babe9d467da9d6846784ea21735e9e1ee5c6f5",
}

// Supplemental media is pinned, so a missing local file may use the
// reviewed installer copy. Legacy cases select one whole directory.
func (s *Service) desktopFile(name string) string {
	path := filepath.Join(s.mediaRoot(), name)
	if _, e := os.Lstat(path); !os.IsNotExist(e) {
		return path
	}
	// Windows keeps new samples in the rollback-managed desktop runtime.
	// An existing local override must still pass the original hash check.
	if name == "release-av.mp4" {
		bundled := filepath.Join(s.root, "desktop-runtime", "visual-fixtures", name)
		if _, e := os.Lstat(bundled); !os.IsNotExist(e) {
			return bundled
		}
	}
	return filepath.Join(s.root, "visual-fixtures", name)
}

func (s *Service) desktopSample(name string) bool {
	expected, ok := desktopFixtures[name]
	if !ok {
		return false
	}
	path := s.desktopFile(name)
	st, e := os.Lstat(path)
	if e != nil || !st.Mode().IsRegular() || st.Size() < 1 || st.Size() > mediaByteLimit {
		return false
	}
	f, e := os.Open(path)
	if e != nil {
		return false
	}
	defer f.Close()
	raw, e := io.ReadAll(io.LimitReader(f, mediaByteLimit+1))
	return e == nil && digest(raw) == expected
}
