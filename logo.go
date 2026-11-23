package main

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Deck's own data, outside the program: the logo and the settings that are the household's, not a device's, in a
// folder given at start (-data). A new build, or the move to the router, keeps them.

const maxLogo = 2 << 20 // a logo of 700px wide is far smaller; a 2 MB one is a photo, or a mistake

// logoTypes are the images a logo may be, by MIME type, with the file's extension.
var logoTypes = map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/webp": ".webp", "image/svg+xml": ".svg"}

// settings are kept in settings.json in the data folder.
type settings struct {
	Logo     string        `json:"logo,omitempty"`     // the logo's file name in the data folder, "" for none
	LogoType string        `json:"logoType,omitempty"` // its MIME type
	LogoSize int           `json:"logoSize,omitempty"`
	LogoV    string        `json:"logoV,omitempty"` // its content's hash, in its address, so a browser keeps it until it changes
	HideLogo bool          `json:"hideLogo,omitempty"`
	Spotify  *spotifyLogin `json:"spotify,omitempty"` // Deck's Spotify sign-in, the household's (see spotify.go)
	ArtKey   string        `json:"artKey,omitempty"`  // signs the cover addresses in Deck's pages (artPath)
}

// store is the data folder and the settings in it.
type store struct {
	dir string
	mu  sync.RWMutex
	s   settings
}

// openStore makes the folder when it isn't there and reads the settings; a missing settings file is the defaults.
func openStore(dir string) (*store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	st := &store{dir: dir}
	b, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return st, nil
	case err != nil:
		return nil, err
	}
	if err := json.Unmarshal(b, &st.s); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, "settings.json"), err)
	}
	return st, nil
}

func (st *store) get() settings {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return st.s
}

// update changes the settings with f and writes them, whole or not at all.
func (st *store) update(f func(*settings)) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	s := st.s
	f(&s)
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFile(filepath.Join(st.dir, "settings.json"), b); err != nil {
		return err
	}
	st.s = s
	return nil
}

// writeFile writes b to name by way of a file beside it, so a crash leaves the old one or the new one, never half.
func writeFile(name string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(name), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // gone already once renamed
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), name)
}

// logoType is what b is as a logo: a PNG, JPEG or WebP by its first bytes, or an SVG whose first element is <svg>,
// without a DTD; "" for anything else.
func logoType(b []byte) string {
	if t := http.DetectContentType(b); t == "image/png" || t == "image/jpeg" || t == "image/webp" {
		return t
	}
	if !plainXML(b) {
		return ""
	}
	d := xml.NewDecoder(bytes.NewReader(b))
	for {
		tok, err := d.Token()
		if err != nil {
			return ""
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "svg" {
				return "image/svg+xml"
			}
			return ""
		case xml.CharData:
			if len(bytes.TrimSpace(t)) > 0 {
				return ""
			}
		}
	}
}

// uploadLogo takes the logo sent with Settings' form, shows it, and goes back.
func (w *web) uploadLogo(rw http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(rw, r.Body, maxLogo+64<<10) // the form around it
	f, _, err := r.FormFile("logo")
	if err != nil {
		fail(rw, r, "No logo came with the form, or it's bigger than 2 MB.")
		return
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxLogo+1))
	if err != nil || len(b) > maxLogo {
		fail(rw, r, "The logo is bigger than 2 MB.")
		return
	}
	t := logoType(b)
	if t == "" {
		fail(rw, r, "That isn't a PNG, JPEG, WebP or SVG.")
		return
	}
	name := "logo" + logoTypes[t]
	if err := writeFile(filepath.Join(w.st.dir, name), b); err != nil {
		log.Print(err)
		fail(rw, r, "The logo couldn't be saved: "+err.Error()+".")
		return
	}
	h := fnv.New64a()
	h.Write(b)
	old := w.st.get().Logo
	if err := w.st.update(func(s *settings) {
		s.Logo, s.LogoType, s.LogoSize, s.LogoV, s.HideLogo = name, t, len(b), fmt.Sprintf("%016x", h.Sum64()), false
	}); err != nil {
		log.Print(err)
		fail(rw, r, "The logo couldn't be saved: "+err.Error()+".")
		return
	}
	if old != "" && old != name {
		os.Remove(filepath.Join(w.st.dir, old)) // the one before, of another type
	}
	done(rw, r, "logo")
}

// showLogo shows or hides the logo.
func (w *web) showLogo(rw http.ResponseWriter, r *http.Request) {
	v := r.FormValue("logo")
	if v != "show" && v != "hide" {
		http.Error(rw, "Bad form.", http.StatusBadRequest)
		return
	}
	if err := w.st.update(func(s *settings) { s.HideLogo = v == "hide" }); err != nil {
		fail(rw, r, "The setting couldn't be saved: "+err.Error()+".")
		return
	}
	done(rw, r, "logo")
}

// removeLogo forgets the logo and removes its file.
func (w *web) removeLogo(rw http.ResponseWriter, r *http.Request) {
	old := w.st.get().Logo
	if err := w.st.update(func(s *settings) { s.Logo, s.LogoType, s.LogoSize, s.LogoV, s.HideLogo = "", "", 0, "", false }); err != nil {
		fail(rw, r, "The setting couldn't be saved: "+err.Error()+".")
		return
	}
	if old != "" {
		os.Remove(filepath.Join(w.st.dir, old))
	}
	done(rw, r, "logo")
}

// logo serves the logo, kept for good under the address that carries its hash. An SVG gets a sandbox, so a script in
// one never runs, also when it's opened on its own.
func (w *web) logo(rw http.ResponseWriter, r *http.Request) {
	s := w.st.get()
	if s.Logo == "" {
		http.NotFound(rw, r)
		return
	}
	b, err := os.ReadFile(filepath.Join(w.st.dir, s.Logo))
	if err != nil {
		http.NotFound(rw, r)
		return
	}
	hd := rw.Header()
	hd.Set("Content-Type", s.LogoType)
	if s.LogoType == "image/svg+xml" {
		hd.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	}
	if r.URL.Query().Get("v") == s.LogoV {
		hd.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		hd.Set("Cache-Control", "no-cache")
	}
	rw.Write(b)
}

// logoKind is the logo's type as Settings names it, with its size.
func logoKind(s settings) string {
	kind := strings.ToUpper(strings.TrimPrefix(logoTypes[s.LogoType], "."))
	if kind == "JPG" {
		kind = "JPEG"
	}
	return kind + " · " + size(s.LogoSize)
}

// size is a file's size, as "34 kB".
func size(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d kB", (n+512)>>10)
	}
	return fmt.Sprintf("%d bytes", n)
}
