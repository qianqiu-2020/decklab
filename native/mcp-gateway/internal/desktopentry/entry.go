// Package desktopentry marks requests made by a local desktop launcher.
package desktopentry

// URL is for opening a validated station root or setup URL only. Keep the
// printed and copied address unmarked. Fragments survive the HTTP redirects
// to the preferred HTTPS origin and sign-in page without going to the server.
func URL(target string) string {
	if target == "" {
		return ""
	}
	return target + "#decklab-open"
}
