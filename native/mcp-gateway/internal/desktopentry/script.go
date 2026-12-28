//go:build decklab_registry_slice

package desktopentry

import (
	_ "embed"
	"html/template"
)

// Script contains only the bundled code, never request data. The forms load
// it inline under their own nonce without exposing any unauthenticated assets.
//
//go:embed open.js
var Script template.JS
