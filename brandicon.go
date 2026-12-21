package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"html"
	"net/http"
	"regexp"
	"strings"
	"unicode"
)

// brandInitials mirrors the Logo component in web/src/App.tsx.
func brandInitials(name string) string {
	t := strings.Join(strings.Fields(name), "")
	if t == "" {
		t = "OD"
	}
	r := []rune(t)
	if r[0] < 128 && unicode.IsLetter(r[0]) {
		caps := []rune{}
		for _, c := range r {
			if c >= 'A' && c <= 'Z' {
				caps = append(caps, c)
				if len(caps) == 2 {
					break
				}
			}
		}
		if len(caps) == 0 {
			caps = r[:min(2, len(r))]
		}
		return strings.ToUpper(string(caps))
	}
	return string(r[:1])
}

// favicon returns the bytes and content type of the browser tab icon: the uploaded logo, or a generated one.
func (a *App) favicon() ([]byte, string) {
	b := a.brand()
	if i := strings.Index(b.Logo, ";base64,"); strings.HasPrefix(b.Logo, "data:") && i > 0 {
		if raw, err := base64.StdEncoding.DecodeString(b.Logo[i+8:]); err == nil {
			return raw, b.Logo[5:i]
		}
	}
	ini := html.EscapeString(brandInitials(b.Name))
	fs := "16"
	if len([]rune(ini)) == 1 {
		fs = "18"
	}
	svg := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><rect width="32" height="32" rx="7" fill="#2563eb"/>` +
		`<text x="16" y="22" font-size="` + fs + `" text-anchor="middle" fill="white" font-family="sans-serif" font-weight="bold">` + ini + `</text></svg>`
	return []byte(svg), "image/svg+xml"
}

func (a *App) hFavicon(w http.ResponseWriter, r *http.Request) {
	data, ct := a.favicon()
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-cache")
	// an uploaded SVG must never run script on the panel origin
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	w.Write(data)
}

var (
	reTitle = regexp.MustCompile(`<title>[^<]*</title>`)
	reIcon  = regexp.MustCompile(`<link rel="icon"[^>]*>`)
)

// brandIndex puts the brand name and icon into index.html, so the tab is right before any script runs.
func (a *App) brandIndex(page []byte) []byte {
	b := a.brand()
	data, _ := a.favicon()
	sum := sha256.Sum256(data)
	s := reTitle.ReplaceAllLiteralString(string(page), "<title>"+html.EscapeString(b.Name)+"</title>")
	s = reIcon.ReplaceAllLiteralString(s, `<link rel="icon" id="favicon" href="/favicon.ico?v=`+hex.EncodeToString(sum[:4])+`" />`)
	return []byte(s)
}
