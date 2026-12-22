// Package flags provides bundled flag artwork for browsers whose system emoji
// font does not render a regional flag. Subscription payloads remain plain text.
package flags

import (
	"embed"
	"html/template"
	"strings"
)

//go:embed taiwan.svg
var taiwanSVG string

// Taiwan returns trusted, bundled SVG markup, with no external image request.
func Taiwan() template.HTML { return template.HTML(taiwanSVG) }

// Text escapes untrusted display text before replacing the Taiwan flag emoji.
// Use only in HTML element contents, never in attributes, URLs or scripts.
func Text(text string) template.HTML {
	return template.HTML(strings.ReplaceAll(template.HTMLEscapeString(text), "🇹🇼", taiwanSVG))
}

//go:embed svg/*.svg
var svgFS embed.FS

// SVG returns the bundled 3x2 flag artwork (country-flag-icons, MIT,
// see svg/LICENSE) for an ISO code, so platforms without flag emoji
// (Windows) still show a real flag instead of two letters.
func SVG(code string) ([]byte, bool) {
	if len(code) != 2 {
		return nil, false
	}
	for _, c := range code {
		if c < 'A' || c > 'Z' {
			return nil, false
		}
	}
	b, err := svgFS.ReadFile("svg/" + code + ".svg")
	return b, err == nil
}
