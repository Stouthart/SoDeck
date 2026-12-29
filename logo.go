package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"hash/crc32"
	"image/jpeg"
	"image/png"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Deck's own data, outside the program: the logo and the settings that are the household's, not a device's, in a
// folder given at start (-data). A new build, or the move to the router, keeps them.

const maxLogo = 2 << 20 // a logo of 700px wide is far smaller; a 2 MB one is a photo, or a mistake

// logoTypes are the images a logo may be, by MIME type, with the file's extension.
var logoTypes = map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/webp": ".webp", "image/svg+xml": ".svg"}

// logoName is a logo file's name as Deck writes it, logo-<hash>.<ext>, or logo.<ext> as the first ones were: the file
// names itself. A new logo is written whole under its own name and the old one goes after, so whatever fails on the
// way, the logo shown stays whole; at a start the newest such file that's a whole image is the logo, and any other
// goes then; Remove removes them all. Its address with its hash is the one kept for good, and always has its bytes;
// any other ?v= gets the logo there is now, which a browser asks for again (no-cache). Each device shows or hides it
// for itself (a cookie, as its other choices). A file that can't be removed is said in the log.
var logoName = regexp.MustCompile(`^logo(-[0-9a-f]{16})?\.(png|jpg|webp|svg)$`)

// settings are kept in settings.json in the data folder, sealed (seal.go). (Its logo's name and Show or Hide, from
// before, are left out when it's read, and gone when it's written next.)
type settings struct {
	Spotify *serviceLogin `json:"spotify,omitempty"` // Deck's sign-ins to the music services, the household's
	Qobuz   *serviceLogin `json:"qobuz,omitempty"`   // (see service.go)
	ArtKey  string        `json:"artKey,omitempty"`  // signs the cover addresses in Deck's pages (artPath)
	// Household is Deck's own household, for a service it signs in to with no speaker (musicService.ownHousehold)
	Household string `json:"household,omitempty"`
}

// login is where s keeps the sign-in of the service slug names.
func (s *settings) login(slug string) **serviceLogin {
	if slug == "qobuz" {
		return &s.Qobuz
	}
	return &s.Spotify
}

// logoInfo is the logo as the pages show it: its file, and its type, size and hash, read from the image.
type logoInfo struct {
	File string // "" for none
	Type string
	Size int
	V    string // the image's hash, in its address, so a browser keeps it until it changes
}

// store is the data folder and the settings in it, with the logo and its image in memory.
type store struct {
	dir     string
	keyFile string // the key that seals the settings: seal.key in dir, or where -seal says
	key     []byte // read from keyFile, once there is one (under mu, after the start)
	mu      sync.RWMutex
	s       settings
	lg      logoInfo   // the logo, set with its image (under mu)
	logoImg []byte     // never changed once set
	logoMu  sync.Mutex // one logo change at a time, from start to end: an upload or Remove
}

// openStore makes the folder when it isn't there, reads the settings (a missing settings file is the defaults) and
// finds the logo. The settings are sealed with the key in keyFile ("" for seal.key in the folder), a key made when
// there is none and the settings aren't sealed already; settings from before the sealing are read as they are and
// sealed at once. A settings file that isn't one, as an empty one a power cut left, or a sealed one whose key is gone
// or isn't its key, doesn't keep Deck from starting: it's set aside as settings.json.bad, said in the log, and the
// defaults serve (a service is to be linked again, or the key put back and the file renamed). A key that can't be used
// as it is, as one others can read, does keep it: that's for its owner to put right.
func openStore(dir, keyFile string) (*store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	st := &store{dir: dir, keyFile: cmp.Or(keyFile, filepath.Join(dir, "seal.key"))}
	name := filepath.Join(dir, "settings.json")
	b, err := os.ReadFile(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		err = st.ensureKey()
	case err != nil:
		return nil, err
	case isSealed(b):
		err = st.openSealed(name, b)
	default:
		err = st.openPlain(name, b)
	}
	if err != nil {
		return nil, err
	}
	if err := st.loadLogo(); err != nil {
		return nil, err
	}
	return st, nil
}

// setAside keeps a settings file that can't be used as settings.json.bad, and Deck starts with the defaults. A .bad
// there already is never replaced, as it may be the one to put back with its key: the next is .bad.2, then .bad.3.
func (st *store) setAside(name string, why any) error {
	st.s = settings{} // whatever of it was read
	to := name + ".bad"
	for n := 2; ; n++ {
		if _, err := os.Lstat(to); err != nil {
			break
		}
		to = name + ".bad." + strconv.Itoa(n)
	}
	log.Printf("%s: %v; set aside as %s, starting with the defaults", name, why, filepath.Base(to))
	return os.Rename(name, to) // else it would be read again, and fail again, at every start
}

// openSealed reads settings that are sealed. Its key is never made here: a new one wouldn't open it.
func (st *store) openSealed(name string, b []byte) error {
	key, err := readKey(st.keyFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return st.setAside(name, fmt.Errorf("it is sealed, and its key file %s isn't there", st.keyFile))
	case err != nil:
		return err
	}
	st.key = key
	plain, err := unseal(key, sealPurposeSettings, b)
	if err != nil {
		return st.setAside(name, err)
	}
	if err := json.Unmarshal(plain, &st.s); err != nil {
		return st.setAside(name, err)
	}
	return nil
}

// openPlain reads settings that aren't sealed, as 2.x kept them, and seals them. Where that can't be done they stay
// as they are, said in the log, and the next change tries again.
func (st *store) openPlain(name string, b []byte) error {
	if err := st.ensureKey(); err != nil {
		return err
	}
	if err := json.Unmarshal(b, &st.s); err != nil {
		return st.setAside(name, err)
	}
	if err := st.write(st.s); err != nil {
		log.Printf("%s: couldn't be sealed: %v; it stays as it is", name, err)
		return nil
	}
	log.Printf("%s is sealed now", name)
	return nil
}

// ensureKey reads the key, and makes the key file first when there is none.
func (st *store) ensureKey() error {
	if st.key != nil {
		return nil
	}
	if _, err := os.Stat(st.keyFile); errors.Is(err, fs.ErrNotExist) {
		if err := makeKeyFile(st.keyFile); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		log.Printf("made %s, the key that seals the settings", st.keyFile)
	}
	key, err := readKey(st.keyFile)
	if err != nil {
		return err
	}
	st.key = key
	return nil
}

// loadLogo finds the logo in the data folder: of the logo files there, newest first, the first that's an image of
// its kind. Only then do the others go: older ones, left by an upload that couldn't remove the one before, and newer
// ones that aren't images. Without one that is, nothing goes, and there's no logo till an upload.
func (st *store) loadLogo() error {
	files, err := logoFiles(st.dir)
	if err != nil {
		return err
	}
	for i, name := range files {
		b, t, err := readLogo(filepath.Join(st.dir, name))
		if err != nil {
			log.Printf("logo: %v; not the logo", err)
			continue
		}
		for j, other := range files {
			if j != i {
				dropFile(filepath.Join(st.dir, other))
			}
		}
		st.lg, st.logoImg = describeLogo(name, t, b), b
		break
	}
	return nil
}

// logoFiles are the logo files in dir, by their names, newest first.
func logoFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	type found struct {
		name string
		at   time.Time
	}
	var files []found
	for _, e := range entries {
		if !logoName.MatchString(e.Name()) {
			continue
		}
		if fi, err := e.Info(); err == nil {
			files = append(files, found{e.Name(), fi.ModTime()})
		}
	}
	slices.SortFunc(files, func(a, b found) int { return b.at.Compare(a.at) })
	names := make([]string, len(files))
	for i, f := range files {
		names[i] = f.name
	}
	return names, nil
}

// readLogo reads a logo file: a plain file of 2 MB at most, which is a PNG, JPEG, WebP or SVG; with its type.
func readLogo(path string) ([]byte, string, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, "", err
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxLogo {
		return nil, "", fmt.Errorf("%s isn't a logo file of 2 MB at most", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	t := logoType(b)
	if t == "" {
		return nil, "", fmt.Errorf("%s isn't a PNG, JPEG, WebP or SVG", path)
	}
	return b, t, nil
}

// describeLogo is what the pages show of an image of type t (logoType's, found once).
func describeLogo(file, t string, b []byte) logoInfo {
	return logoInfo{File: file, Type: t, Size: len(b), V: logoHash(b)}
}

// logoHash names an image: the first 16 hex digits of its SHA-256.
func logoHash(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:8])
}

// logo is the logo and its image, as one.
func (st *store) logo() (logoInfo, []byte) {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return st.lg, st.logoImg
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
	if err := st.write(s); err != nil {
		return err
	}
	st.s = s
	return nil
}

// write seals s and puts it on the drive, whole or not at all. The caller has mu, or is the start.
func (st *store) write(s settings) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := st.ensureKey(); err != nil {
		return err
	}
	sealed, err := seal(st.key, sealPurposeSettings, b)
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(st.dir, "settings.json"), sealed, true)
}

// setLogo makes b, of type t, the logo: its file first, whole, then the old one goes.
func (st *store) setLogo(b []byte, t string) error {
	st.logoMu.Lock()
	defer st.logoMu.Unlock()
	name := "logo-" + logoHash(b) + logoTypes[t]
	old, _ := st.logo()
	if name != old.File {
		if err := writeFile(filepath.Join(st.dir, name), b, true); err != nil {
			return err // the old logo stays
		}
	}
	st.mu.Lock()
	st.lg, st.logoImg = describeLogo(name, t, b), b
	st.mu.Unlock()
	if old.File != "" && old.File != name {
		dropFile(filepath.Join(st.dir, old.File))
	}
	return nil
}

// removeLogo forgets the logo and removes every logo file, any left behind by an upload too, the logo's own last: one
// that can't be removed is an error, as it would be the logo again at the next start, and the logo stays till then.
func (st *store) removeLogo() error {
	st.logoMu.Lock()
	defer st.logoMu.Unlock()
	files, err := logoFiles(st.dir)
	if err != nil {
		return err
	}
	old, _ := st.logo()
	files = append(slices.DeleteFunc(files, func(n string) bool { return n == old.File }), old.File)
	for _, name := range files {
		if name == "" {
			continue
		}
		if err := os.Remove(filepath.Join(st.dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	st.mu.Lock()
	st.lg, st.logoImg = logoInfo{}, nil
	st.mu.Unlock()
	return nil
}

// logoHidden is the device's Show or Hide for the logo: hidden while its cookie says so; shown, the default, without.
func logoHidden(r *http.Request) bool {
	c, err := choiceOf(r, "logo")
	return err == nil && c.Value == "hide"
}

// dropFile removes a file that's no longer needed, saying in the log when it can't: one left behind takes room, but
// the logo shown doesn't change.
func dropFile(path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Print(err) // remove <path>: why
	}
}

// writeFile writes b to name by way of a file beside it, so a crash leaves the old one or the new one, never half.
// With flush (the settings, the logo), it's on the drive before it takes the name, so a power cut right after can't
// leave the name with an empty file; then the folder is flushed too, so the name itself outlasts one. Where that last
// flush fails, the save still stands and the log says so: the new file is in place, but a power cut right then could
// bring back the one before. A cover's copy goes without: it's fetched again, and the flushes would take time.
func writeFile(name string, b []byte, flush bool) error {
	tmp, err := os.CreateTemp(filepath.Dir(name), ".tmp-*")
	if err != nil {
		return err
	}
	defer dropFile(tmp.Name()) // gone already once renamed
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if flush {
		if err := tmp.Sync(); err != nil {
			tmp.Close()
			return err
		}
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), name); err != nil || !flush {
		return err
	}
	// It has its name now: saved, whatever comes of the folder's flush. One that fails is said, not returned, or the
	// caller would keep the value before while the drive, and the next start, have the new one.
	if err := syncDir(filepath.Dir(name)); err != nil {
		log.Printf("%s is saved, but its folder couldn't be flushed to the drive: %v", name, err)
	}
	return nil
}

// syncDir has a folder's names on the drive: a file just renamed in it stays so after a power cut. A drive whose
// file system can't do that for a folder isn't an error: the rename is as safe as that drive makes it. A variable, as
// a test has it fail.
var syncDir = func(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, errors.ErrUnsupported) {
		return nil
	}
	return err
}

// logoType is what b is as a logo: a PNG, JPEG or WebP by its first bytes, when it's whole (wholeImage), or an SVG:
// a well-formed document whose one root element is <svg> in SVG's namespace, without a DTD or entities, and nothing
// but white space beside it; "" for anything else.
func logoType(b []byte) string {
	switch t := http.DetectContentType(b); t {
	case "image/png", "image/jpeg", "image/webp":
		if !wholeImage(t, b) {
			return ""
		}
		return t
	}
	if !plainXML(b) {
		return ""
	}
	d := newXML(bytes.NewReader(b))
	depth, root := 0, false
	for {
		tok, err := d.Token()
		if err == io.EOF && root && depth == 0 {
			return "image/svg+xml"
		}
		if err != nil {
			return ""
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if depth == 0 {
				if root || t.Name.Local != "svg" || t.Name.Space != "http://www.w3.org/2000/svg" {
					return ""
				}
				root = true
			}
			depth++
		case xml.EndElement:
			depth--
		case xml.Directive:
			return ""
		case xml.CharData:
			if depth == 0 && len(bytes.TrimSpace(t)) > 0 {
				return ""
			}
		}
	}
}

// wholeImage says whether b, a PNG, JPEG or WebP by its first bytes, is all there, as a damaged or cut-short copy
// isn't: its header valid, and each of its parts where the one before says, up to its end. A PNG's chunks from IHDR
// by an IDAT to IEND, the checksum right of each that's needed to show it (a browser passes over one that isn't, as
// libpng does); a JPEG's markers, each segment by its length and a scan's data to the marker after it, up to its end
// (EOI) after a scan; a WebP's chunks to its RIFF length, the image among them. It reads no pixels, so a large image
// costs no memory.
func wholeImage(t string, b []byte) bool {
	switch t {
	case "image/png":
		if _, err := png.DecodeConfig(bytes.NewReader(b)); err != nil {
			return false
		}
		idat := false
		for b, first := b[8:], true; len(b) >= 12; first = false {
			n := binary.BigEndian.Uint32(b)
			if uint64(n) > uint64(len(b)-12) {
				return false
			}
			kind, needed := string(b[4:8]), b[4]&0x20 == 0 // a capital first: IHDR, PLTE, IDAT, IEND
			if needed && crc32.ChecksumIEEE(b[4:8+n]) != binary.BigEndian.Uint32(b[8+n:]) || first != (kind == "IHDR") {
				return false
			}
			switch kind {
			case "IDAT":
				idat = true
			case "IEND":
				return idat
			}
			b = b[12+n:]
		}
	case "image/jpeg":
		if _, err := jpeg.DecodeConfig(bytes.NewReader(b)); err != nil {
			return false
		}
		scan := false
		for i := 2; i+1 < len(b); {
			m := b[i+1]
			switch {
			case b[i] != 0xFF || m == 0x00: // stray bytes, 0xFF 0x00 too, which libjpeg and Go pass over
				i++
				continue
			case m == 0xFF: // a fill byte
				i++
				continue
			case m == 0xD9: // the end (EOI); anything after it is left as it is
				return scan
			case m == 0x01 || m >= 0xD0 && m <= 0xD7: // a marker on its own
				i += 2
				continue
			}
			if i+4 > len(b) {
				return false
			}
			n := int(binary.BigEndian.Uint16(b[i+2:]))
			if n < 2 || i+2+n > len(b) {
				return false
			}
			i += 2 + n
			// A scan: its data runs to the next marker, as 0xFF 0x00 is a 0xFF in it, and a restart, also after fill
			// bytes, is part of it. i stops at the marker's first 0xFF.
			if m == 0xDA {
				scan = true
				for i < len(b) {
					if b[i] != 0xFF {
						i++
						continue
					}
					j := i + 1
					for j < len(b) && b[j] == 0xFF {
						j++
					}
					if j == len(b) || b[j] != 0x00 && (b[j] < 0xD0 || b[j] > 0xD7) {
						break
					}
					i = j + 1
				}
			}
		}
	case "image/webp":
		if len(b) < 12 {
			return false
		}
		n := uint64(binary.LittleEndian.Uint32(b[4:])) + 8
		if n < 12 || n > uint64(len(b)) { // at least WEBP, and no longer than the file
			return false
		}
		img := false
		for b, first := b[12:n], true; len(b) > 0; first = false {
			if len(b) < 8 {
				return false
			}
			kind, size := string(b[:4]), uint64(binary.LittleEndian.Uint32(b[4:]))
			if size > uint64(len(b)-8) || first && kind != "VP8 " && kind != "VP8L" && kind != "VP8X" {
				return false
			}
			img = img || kind == "VP8 " || kind == "VP8L" || kind == "ANMF"
			b = b[8+size:]
			if size%2 == 1 && len(b) > 0 {
				b = b[1:] // a chunk's padding to an even length
			}
		}
		return img
	}
	return false
}

// uploadLogo takes the logo sent with Settings' form, shows it on this device, and goes back.
func (w *web) uploadLogo(rw http.ResponseWriter, r *http.Request) {
	// The form is read no further than a logo may be, and not at all while another is on its way.
	r.Body = http.MaxBytesReader(rw, r.Body, maxLogo+64<<10) // the form around it
	if !w.uploading.TryLock() {
		r.Form = r.URL.Query() // its way back is in the address (the form's action): the upload isn't read at all
		fail(rw, r, "Another logo is on its way: try again in a moment.")
		return
	}
	defer w.uploading.Unlock()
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
	if err := w.st.setLogo(b, t); err != nil {
		log.Print(err)
		fail(rw, r, "The logo couldn't be saved: "+err.Error()+".")
		return
	}
	setChoice(rw, r, "logo", "")
	done(rw, r, "logo")
}

// showLogo shows or hides the logo on this device; Show, the default, forgets the choice.
func (w *web) showLogo(rw http.ResponseWriter, r *http.Request) {
	switch r.FormValue("logo") {
	case "show":
		setChoice(rw, r, "logo", "")
	case "hide":
		setChoice(rw, r, "logo", "hide")
	default:
		http.Error(rw, "Bad form.", http.StatusBadRequest)
		return
	}
	done(rw, r, "logo")
}

// removeLogo forgets the logo and removes its file.
func (w *web) removeLogo(rw http.ResponseWriter, r *http.Request) {
	if err := w.st.removeLogo(); err != nil {
		log.Print(err)
		fail(rw, r, "The logo couldn't be removed: "+err.Error()+".")
		return
	}
	done(rw, r, "logo")
}

// logo serves the logo from memory, kept for good under the address that carries its hash, and answers a browser
// that asks whether it changed (ETag). An SVG gets a sandbox, so a script in one never runs, also when it's opened on
// its own.
func (w *web) logo(rw http.ResponseWriter, r *http.Request) {
	s, b := w.st.logo()
	if b == nil {
		http.NotFound(rw, r)
		return
	}
	hd := rw.Header()
	hd.Set("Content-Type", s.Type)
	etag := `"` + s.V + `"`
	if s.Type == "image/svg+xml" {
		// Weak: an SVG is gzipped on the way, and a range is of the plain bytes, so a download resumed with If-Range
		// gets the whole logo rather than plain bytes after compressed ones. A 304 takes a weak ETag as well.
		etag = "W/" + etag
		hd.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox; frame-ancestors 'none'")
	}
	hd.Set("ETag", etag)
	if r.URL.Query().Get("v") == s.V {
		hd.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		hd.Set("Cache-Control", "no-cache")
	}
	http.ServeContent(rw, r, "", time.Time{}, bytes.NewReader(b))
}

// logoKind is the logo's type as Settings names it, with its size.
func logoKind(s logoInfo) string {
	kind := strings.ToUpper(strings.TrimPrefix(logoTypes[s.Type], "."))
	if kind == "JPG" {
		kind = "JPEG"
	}
	return kind + " · " + size(s.Size)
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
