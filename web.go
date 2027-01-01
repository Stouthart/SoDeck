package main

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"hash/fnv"
	"html/template"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

//go:embed web
var webFS embed.FS

const (
	pageSize  = 100 // entries per page: a speaker gives no more per Browse anyway
	firstWait = 3 * time.Second
	// pageWait is how long a page waits for a speaker, for the grouping and for what plays, before it goes on without:
	// with the grouping as it was, and, while a page follows the room, with what that page's watcher read last (nowWithin).
	pageWait = 500 * time.Millisecond
	csp      = "default-src 'self'; img-src 'self' data:; script-src 'self'; base-uri 'none'; " +
		"form-action 'self'; frame-ancestors 'none'" // the one script is Deck's own, live.js
)

type web struct {
	h         *household
	svcs      []*musicService
	scan      scanState
	favicon   []byte // the tab's icon, also at /favicon.ico
	covers    *covers
	local     *localFavs // Deck's own favorites (localfav.go)
	files     *shares    // this machine's shared folders, whose files a room on its own gets from Deck (files.go); nil: none
	st        *store
	live      *live
	tpl       *template.Template
	static    http.Handler
	assetHash string
	etags     map[string]string // each static file's own hash, by its name: its ETag
	gz        map[string][]byte // each static text file gzipped once, at the best level, by its name
	stopping  <-chan struct{}
	logo      *logoStore // nil: no logo, and no Logo card in Settings

	// sharing rereads the settings (shareFrom) on demand. shareMu guards shareRead and files.
	shareFrom []string
	shareMu   sync.Mutex
	shareRead time.Time
}

// view is what every template gets.
type view struct {
	Page      string // "browse", "now", "queue", "settings" or "rooms" (Room settings)
	Title     string
	Parent    string // the level above in the trail, "" for none
	Up        string // its address, or on a level's later page the page before; what the header's arrow and Esc open
	Above     string // the level above's address where Up is the page before, for the trail; else ""
	V         string
	Theme     string
	Here      string // this page's address, for the forms on it to come back to
	Searching bool   // the first search isn't done yet
	Update    bool   // Sonos offers a software update a room's player doesn't run yet: said in place of the version
	Rooms     []roomRow
	Move      []roomRow // rooms outside the group to move playback to: Move to…'s panel, on every page with a room (⌥⇧M)
	Sources   []sourceRow
	HasRoom   bool
	Now       nowPlaying
	// The browse pages.
	Slug      string
	Fav       bool   // the favorites: their entries play as favorites
	Level     string // the level's container id, for Play
	Start     int    // the page's first entry's place in its level
	Group     room   // the group the player controls
	Groups    string // the grouping in short (groupsKey), which live.js follows
	Entries   []entry
	Items     []item // the entries as the page draws them, worked out once (items)
	album     bool   // the level is an album's tracks (albumLevel): their numbers show before their names
	HasTracks bool   // the level has a track to play: its page has the play form, also where folders come first
	RoomID    string // the room the page shows, which its forms act on (formRoom), whatever another tab chooses
	Read      int64  // when the page's reading of what plays began, Unix ms: its stream starts with a later one only
	ActN      int    // the place in its level of the entry whose queue choices show as a page (?act=)
	Tiles     bool
	Kind      string // "tracks" or "items": which list-or-tiles choice the page follows
	Count     int    // a level's entries, in the trail
	From      int
	To        int
	Total     int
	Newer     string
	Older     string
	Err       string
	Problem   string   // why a page's contents couldn't be read; stays while that page is shown
	Found     string   // Settings: what the last search found
	UpLabel   string   // what Up does, for a screen reader: "Up a level" unless it says otherwise
	Logo      string   // the logo's address, while it shows in the sidebar; "" for none
	LogoCard  bool     // Settings: its Logo card, while there's a place for the logo
	LogoV     string   // Settings: the logo's address, shown or not
	LogoOn    bool     // Settings: it shows on this device
	LogoIs    string   // Settings: its type and size
	LogoErr   string   // Settings: what went wrong with it, said once, in its card
	Step      int      // the device's volume step, for Settings' choice: what − and + move by; a slider moves freely
	Skip      int      // the device's Quick skip: Now Playing's buttons, and Settings; 0 for off
	Ask       *ask     // a question before a room joins the group, or nil
	Pop       bool     // the rooms panel opens again, after a room was grouped from it
	Favs      string   // the favorites' page: their change counter as read, which the page's script follows
	Of        string   // after the title, in gray: Room settings' room
	Rev       string   // the queue's change counter as read, which a ⊖ sends along
	Plays     bool     // the room plays its queue: clearing it stops the music
	Covers    string   // Settings: the covers' copies, how many and how much
	CoversAre string   // its color: good while copies are kept, warn while the drive is too full for new ones
	Act       *entry   // the entry whose queue choices show as a page (?act=, without the script), or nil
	ActHeart  string   // its heart, as its ⋮'s (Hearts)
	Hearts    []string // each entry's heart, as the heart's: "on", a Sonos favorite; "off", one its ⋮ can save; "" neither
	ActBack   string   // this page without them, where those choices come back to
	Library   bool     // the Music library's top level: its Scan for new content (a header icon, or a row in the ⋮ panel)
	InLibrary bool     // any level of it: whether a scan runs
	Scanning  bool     // one runs: the scan's icon turns in the header, on every level and device
	Chain     bool     // a music service's level: its links carry its path (Trail, see Link)
	down      string   // what its links carry as their from: the pages of the levels above, and this one's (see Link)
	Sorts     bool     // the level can be put in order: its order (Custom order, Title or Artist), and whether Artist can
	Order     int
	OrderKind string // the memory the order is kept in (orderKind), which the Sort form names
	Artists   bool
	Trail     string
	Services  []serviceCard // Settings' cards of the music services
	Cards     []rsCard
}

// serviceCard is a music service's card in Settings: linked (as whom), the page of a sign-in under way (the page
// then reloads itself every few seconds until it's done), or why the last one failed.
type serviceCard struct {
	Slug, Name, Nickname, Page, Err string
	On                              bool
}

// Linking: a sign-in is under way, which Settings waits for.
func (v view) Linking() bool {
	return slices.ContainsFunc(v.Services, func(c serviceCard) bool { return c.Page != "" })
}

// roomRow is a room in the rooms lists. Chosen: the room the device's player controls; In: in its group; Circle: the
// household has more than one room to group; Only: the last of its group, which stays.
type roomRow struct {
	ID, Name, Model, Icon    string
	Chosen, In, Circle, Only bool
	Plus                     int    // the other rooms in the group this one leads, the sidebar's "+ 1"; 0 for none
	Set                      string // its Room settings, from its row in the rooms panel; on them, the way back
	SetOn                    bool   // its Room settings are open
}

type sourceRow struct {
	Path, Name, Detail, Icon, Art string
	On                            bool
}

// NearSource is the source by the lit one, in the sidebar's order: by -1 the one before (⌃⌥J), by 1 the one after
// (⌃⌥K); "" at either end, or where none is lit.
func (v view) NearSource(by int) string {
	for i, s := range v.Sources {
		if s.On {
			if j := i + by; j >= 0 && j < len(v.Sources) {
				return v.Sources[j].Path
			}
			return ""
		}
	}
	return ""
}

// NowLink opens Now Playing with a way back here.
func (v view) NowLink() string { return "/now?back=" + url.QueryEscape(v.Here) }

// SettingsLink opens Settings with a way back here; on Settings itself, as it is.
func (v view) SettingsLink() string {
	if v.Page == "settings" { // a second time closes it, as Back does
		return v.Up
	}
	return "/settings?back=" + url.QueryEscape(v.Here)
}

// item is an entry as the entry template draws it: as a row or tile (Class), with its place in the level (N) and,
// for a container, the address it opens. Worked out once per page (items): the template reads fields alone, as a
// method or function it calls costs a reflected call, and a list page draws a hundred rows of them.
type item struct {
	E        *entry // in the view's Entries: a hundred copies of an entry would double the items' memory
	N        int
	Pos      int // its place from 1, as the queue's forms send it
	No       int // its track number, shown before its name on an album's level (see albumLevel); 0 for none
	Class    string
	Row      bool // drawn as a row, not a tile
	Link     string
	Eager    bool   // its cover loads at once, not lazily (see eagerCovers)
	Act      string // its ⋮'s address without the script: the page with its queue choices open
	Acts     bool   // the entry's Acts, Playable and TooHigh
	Playable bool
	TooHigh  bool
	Detail   string        // its line under the title (Detail); for a track too high, in two parts (Around):
	Before   string        // the artist and length,
	Format   string        // and the format
	Art      string        // its cover's address on Deck (artPath), "" for none
	Glyph    template.HTML // what shows under the cover: a folder, or a note
	On       bool          // the queue's track playing (Pos is Now.Index)
	Key      string        // a track in short (trackKeys), on its row or tile for the script; "" for others
	Heart    string        // its ⋮'s Add to or Remove from Favorites (view.Hearts)
	Plays    bool          // a list's track that plays in the room now (markPlaying): marked as the queue's is
}

// eagerCovers are a page's first covers, loaded at once rather than lazily: a wide
// screen's first row of tiles (six), and more than a phone's first screen; the rest as they come into view.
const eagerCovers = 6

// items are the page's entries as rows or tiles (class).
func (v view) items(class string) []item {
	out := make([]item, len(v.Entries))
	here, err := url.Parse(v.Here)
	if err != nil {
		here = &url.URL{Path: "/"}
	}
	// A row's ⋮ is this page's address with act=: the rest of it made once (act sorts first, as Encode puts it).
	query := here.Query()
	query.Del("act")
	actAt, rest := *here, query.Encode()
	actAt.RawQuery = ""
	actPrefix := actAt.RequestURI() + "?act="
	if rest != "" {
		rest = "&" + rest
	}
	queue := v.Page == "queue"
	covers := 0
	var lastThumb, lastArt string
	for i := range v.Entries {
		e := &v.Entries[i]
		at := v.Start + i
		it := item{E: e, N: at, Pos: at + 1, Class: class, Row: class == "row", Glyph: icon("music")}
		if e.Container {
			it.Glyph = icon("folder")
		}
		if e.Thumb != "" { // the first eagerCovers that have a cover
			if e.Thumb != lastThumb {
				lastThumb, lastArt = e.Thumb, artPath(e.Thumb)
			}
			it.Art, it.Eager = lastArt, covers < eagerCovers
			covers++
		}
		if queue {
			it.Detail, it.On = e.Detail(), it.Pos == v.Now.Index
			out[i] = it
			continue
		}
		it.Link, it.Acts = v.Link(*e, at), e.Acts()
		it.Playable, it.TooHigh = e.fits()
		if it.TooHigh {
			a := e.Around()
			it.Before, it.Format = a.Before, a.Format
		} else if !e.SonosOnly {
			it.Detail = e.Detail()
		}
		if e.SonosOnly {
			it.Playable, it.Detail = false, "Plays on Sonos"
		}
		if it.Acts {
			it.Act = actPrefix + url.QueryEscape(e.ID) + rest
		}
		if !e.Container && v.album {
			it.No = e.Track
		}
		if i < len(v.Hearts) {
			it.Heart = v.Hearts[i]
		}
		// A track that can't play isn't what plays: no key, as its row has none for the script, so it never counts
		// among the rows of one name (markPlaying).
		if !e.Container && e.Fav == nil && it.Playable {
			it.Key = trackKeys(e.Res.URL, e.Title, e.Artist, e.Album)
		}
		out[i] = it
	}
	markPlaying(out, v.Now.Key)
	return out
}

// markPlaying marks the track that plays in the room (key, its trackKeys) among a list's: every row with its
// address, as a playlist that has it twice; with none, the row with its title, artist and album, when one row alone
// has them, so two tracks of one name are never both marked. The script's markTracks does the same.
func markPlaying(items []item, key string) {
	addr, names, _ := strings.Cut(key, ".")
	var byAddr, byNames []int
	for i, it := range items {
		u, m, _ := strings.Cut(it.Key, ".")
		if addr != "" && u == addr {
			byAddr = append(byAddr, i)
		} else if names != "" && m == names {
			byNames = append(byNames, i)
		}
	}
	if len(byAddr) == 0 && len(byNames) == 1 {
		byAddr = byNames
	}
	for _, i := range byAddr {
		items[i].Plays = true
	}
}

// albumLevel: es are one album's tracks, whatever the server: every track has a number and the same album. A
// playlist of an album's tracks counts too; a podcast's episodes, which may all say 1, don't.
func albumLevel(es []entry) bool {
	album, tracks := "", 0
	for _, e := range es {
		if e.Container {
			continue
		}
		if e.Track <= 0 || e.Album == "" || tracks > 0 && e.Album != album {
			return false
		}
		album, tracks = e.Album, tracks+1
	}
	return tracks > 0
}

// trackNumbers numbers the tracks of level id of source s by their places from start, where neither the source nor
// their tags do: a music service's album, which sends none, and a Music library album whose tags don't tell its tracks
// apart, as a podcast's episodes, which all say 1, or nothing. Such a level is never put in another order (see
// sorts): its places are its numbers. A service's discs aren't told apart: a second one's count on. Whether the level
// is such an album, numbered here or by its tags.
func trackNumbers(s *server, id string, es []entry, start int) bool {
	service := s.Kind == kindService && s.sv.kind(id) == "album"
	library := s.Kind == kindLibrary && oneAlbum(es)
	if service || library && !numberedApart(es) {
		n := start
		for i := range es {
			if !es[i].Container {
				n++
				es[i].Track = n
			}
		}
	}
	return service || library
}

// oneAlbum: es's tracks, one at least, are all of one album, by its name.
func oneAlbum(es []entry) bool {
	album := ""
	for _, e := range es {
		if e.Container {
			continue
		}
		if e.Album == "" || album != "" && e.Album != album {
			return false
		}
		album = e.Album
	}
	return album != ""
}

// numberedApart: each of es's tracks has a number of its own on its disc, as an album's tags give them.
func numberedApart(es []entry) bool {
	seen := map[[2]int]bool{}
	for _, e := range es {
		if e.Container {
			continue
		}
		k := [2]int{e.Disc, e.Track}
		if e.Track <= 0 || seen[k] {
			return false
		}
		seen[k] = true
	}
	return true
}

// Link is a container's address; a music service's carries its path from the top (this level's, Trail, and its own
// place here), so its page finds its title and the way back also when Deck doesn't remember them. Every one carries
// the page each level above it was on (from), so its way back opens the page it was opened from.
func (v view) Link(e entry, at int) string {
	if !e.Container {
		return ""
	}
	p := levelPath(v.Slug, e.ID)
	if v.Chain {
		p += v.Trail + "&p=" + url.QueryEscape(strconv.Itoa(at)+":"+e.ID)
	}
	return p + v.down
}

func levelPath(slug, id string) string {
	return "/" + slug + "?id=" + url.QueryEscape(id)
}

// maxAbove is the levels above whose pages an address carries at most, the nearest ones: as many as a service's path.
const maxAbove = 20

// pagesAbove are an address's from, "200.0": the first place of the page each level above was on, the one right
// above last; a level above the first given was on its first page. None for one that isn't that.
func pagesAbove(s string) []int {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ".")
	if len(parts) > maxAbove {
		return nil
	}
	out := make([]int, len(parts))
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || n > 1<<20 || strconv.Itoa(n) != p {
			return nil
		}
		out[i] = n
	}
	return out
}

// fromQuery is pages as an address's from, its first pages ahead of the others left out; "" when all are first pages,
// as nearly every link's are.
func fromQuery(pages []int) string {
	pages = pages[max(0, len(pages)-maxAbove):]
	for len(pages) > 0 && pages[0] == 0 {
		pages = pages[1:]
	}
	if len(pages) == 0 {
		return ""
	}
	parts := make([]string, len(pages))
	for i, n := range pages {
		parts[i] = strconv.Itoa(n)
	}
	return "&from=" + strings.Join(parts, ".")
}

// backTo is up, the level above's address, at the page it was on (the last of above), with the pages above it.
func backTo(up string, above []int) string {
	if len(above) == 0 {
		return up
	}
	q := fromQuery(above[:len(above)-1])
	if n := above[len(above)-1]; n > 0 {
		q = "&start=" + strconv.Itoa(n) + q
	}
	if q != "" && !strings.Contains(up, "?") {
		q = "?" + q[1:]
	}
	return up + q
}

func newWeb(h *household, st *store, poll time.Duration) *web {
	artOnce.Do(func() { artKey = loadArtKey(st) })
	tpl := template.Must(template.New("").Funcs(template.FuncMap{
		"icon": icon, "num": num, "clock": clock, "art": artPath,
		"join2":   func(a, b string) string { return join(" · ", a, b) },
		"steps":   func() []int { return []int{1, 2, 3, 4, 5} },
		"skips":   func() []int { return skipSteps },
		"version": func() string { return version },
	}).ParseFS(webFS, "web/*.html"))
	static, err := fs.Sub(webFS, "web/static")
	if err != nil {
		panic(err)
	}
	f := fnv.New32a()
	etags, gz := map[string]string{}, map[string][]byte{}
	if err := fs.WalkDir(static, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(static, path)
		f.Write([]byte(path))
		f.Write(b)
		one := fnv.New32a() // the file's own, for its ETag
		one.Write(b)
		etags[path] = fmt.Sprintf("%08x", one.Sum32())
		if err == nil && compressible(mime.TypeByExtension(filepath.Ext(path))) {
			var z bytes.Buffer
			zw, _ := gzip.NewWriterLevel(&z, gzip.BestCompression)
			zw.Write(b)
			zw.Close()
			gz[path] = z.Bytes()
		}
		return err
	}); err != nil {
		panic(err)
	}
	favicon, err := fs.ReadFile(static, "favicon.png")
	if err != nil {
		panic(err)
	}
	svcs := newServices(st)
	h.svcs = svcs
	cv, err := openCovers(filepath.Join(st.dir, "covers"), coverBytes)
	if err != nil { // covers are still sent, but not kept
		log.Printf("cover copies: %v", err)
		cv = &covers{jobs: make(chan struct{}, coverJobs), have: map[string]coverFile{}, busy: map[string]*coverFetch{},
			failed: map[string]coverMiss{}}
	}
	local := st.local
	h.favs.mu.Lock()
	h.favs.local = local
	h.favs.mu.Unlock()
	l := newLive(h, poll)
	h.svc.mu.Lock()
	h.svc.learned = func() { l.heardAll(eventPause) } // a service's name come: Now Playing shows it
	h.svc.mu.Unlock()
	w := &web{h: h, svcs: svcs, covers: cv, favicon: favicon, st: st, live: l, tpl: tpl, static: http.FileServerFS(static),
		assetHash: fmt.Sprintf("%08x", f.Sum32()), etags: etags, gz: gz}
	local.keep = w.keeps
	local.getArt = w.favArt
	w.local = local
	if w.logo, err = openLogo(st.dir, true); err != nil { // the sidebar has none, and Settings no Logo card
		log.Printf("logo: %v", err)
	}
	return w
}

func (w *web) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", w.browse) // the favorites
	mux.HandleFunc("GET /", home)        // any other address
	mux.HandleFunc("GET /{slug}", w.browse)
	mux.HandleFunc("GET /now", w.now)
	mux.HandleFunc("POST /room", w.chooseRoom)
	mux.HandleFunc("POST /move", w.move)
	mux.HandleFunc("POST /group", w.group)
	mux.HandleFunc("POST /favorite", w.favorite)
	mux.HandleFunc("POST /favorite/remove", w.unfavorite)
	mux.HandleFunc("POST /favorite/item", w.favoriteItem)
	mux.HandleFunc("GET /rooms", w.roomSettings)
	for _, sv := range w.svcs { // a music service's Settings card: /spotify/link, …
		for name, do := range map[string]func(http.ResponseWriter, *http.Request, *musicService){
			"link": w.link, "cancel": w.cancelLink, "unlink": w.unlink} {
			mux.HandleFunc("POST /"+sv.slug+"/"+name, func(rw http.ResponseWriter, r *http.Request) { do(rw, r, sv) })
		}
	}
	mux.HandleFunc("POST /rooms/set", w.setRoom)
	mux.HandleFunc("POST /view", w.setView)
	mux.HandleFunc("POST /order", w.setOrder)
	mux.HandleFunc("POST /library/scan", w.scanLibrary)
	mux.HandleFunc("POST /refresh", w.refresh)
	mux.HandleFunc("GET /settings", w.settings)
	mux.HandleFunc("POST /settings/theme", w.setTheme)
	mux.HandleFunc("POST /settings/step", w.setStep)
	mux.HandleFunc("POST /settings/skip", w.setSkip)
	if w.logo != nil {
		mux.HandleFunc("POST /settings/logo", w.uploadLogo)
		mux.HandleFunc("POST /settings/logo/show", w.showLogo)
		mux.HandleFunc("POST /settings/logo/remove", w.removeLogo)
		mux.HandleFunc("GET /logo", w.serveLogo)
	}
	mux.HandleFunc("GET /events", w.events)
	mux.HandleFunc("GET /art", w.art)
	mux.HandleFunc("GET /file", w.file)
	// The tab's icon where a browser looks for it first, as some do, before the page names it: the same PNG.
	mux.HandleFunc("GET /favicon.ico", func(rw http.ResponseWriter, r *http.Request) {
		hd := rw.Header()
		hd.Set("Content-Type", "image/png")
		hd.Set("Cache-Control", "public, max-age=86400")
		hd.Set("ETag", `"`+w.etags["favicon.png"]+`"`) // so asking whether it changed gets a 304
		http.ServeContent(rw, r, "", time.Time{}, bytes.NewReader(w.favicon))
	})
	mux.HandleFunc("POST /play", w.play)
	mux.HandleFunc("POST /play/favorite", w.playFav)
	mux.HandleFunc("POST /control", w.control)
	mux.HandleFunc("GET /queue", w.queue)
	mux.HandleFunc("POST /queue/jump", w.jumpTo)
	mux.HandleFunc("POST /queue/remove", w.unqueue)
	mux.HandleFunc("POST /queue/clear", w.clearQueue)
	mux.HandleFunc("POST /queue/add", w.queueAdd)
	mux.Handle("GET /static/{file}", http.StripPrefix("/static", http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("v") == w.assetHash {
			rw.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			rw.Header().Set("Cache-Control", "public, max-age=86400")
		}
		// The file's own hash as ETag, so a browser that asks again after its day gets a 304, also after a build that
		// changed other files: an embedded file has no time for Last-Modified. Weak, as the logo's: text is gzipped on
		// the way, so the bytes aren't always the same. A missing file gets none.
		name := strings.TrimPrefix(r.URL.Path, "/")
		if tag, ok := w.etags[name]; ok {
			rw.Header().Set("ETag", `W/"`+tag+`"`)
		}
		// A text file as gzipped at the start, rather than at every fetch; gzipped passes it on as it is.
		if z, ok := w.gz[name]; ok && r.Header.Get("Range") == "" &&
			acceptsGzip(strings.Join(r.Header.Values("Accept-Encoding"), ",")) {
			rw.Header().Set("Content-Encoding", "gzip")
			http.ServeContent(rw, r, name, time.Time{}, bytes.NewReader(z))
			return
		}
		w.static.ServeHTTP(rw, r)
	})))
	// The security headers on every answer, a refused cross-site post's too.
	return headers(http.NewCrossOriginProtection().Handler(smallForms(gzipped(mux), "/settings/logo")))
}

// home answers an address that leads nowhere (an old bookmark, a source that's gone) with the favorites at /,
// rather than the bare text a browser would show for it. The redirect is temporary, so a browser doesn't remember
// it for a source found later. A cover, the logo or a static file that isn't there stays a 404: no page for those.
func home(rw http.ResponseWriter, r *http.Request) {
	http.Redirect(rw, r, "/", http.StatusFound)
}

// maxForm is the most a form other than an upload may send: far more than any of them does.
const maxForm = 64 << 10

// smallForms reads every posted form but an upload whole before its handler does, 64 KB at most: FormValue would read
// a post of any size (a file part in it even onto the disk, which on the router is its memory) and leave out what it
// couldn't parse. A form too large is refused (413), and one that isn't well-formed (400); the uploads keep their own
// limits.
func smallForms(h http.Handler, uploads ...string) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && !slices.Contains(uploads, r.URL.Path) {
			r.Body = http.MaxBytesReader(rw, r.Body, maxForm)
			// A plain form first: ParseMultipartForm alone would drop its error for ErrNotMultipart. Then the rest of
			// the body, which the multipart parser leaves after the closing boundary: the whole of it counts.
			err := r.ParseForm()
			if err == nil {
				if err = r.ParseMultipartForm(maxForm); errors.Is(err, http.ErrNotMultipart) {
					err = nil
				}
			}
			if err == nil {
				_, err = io.Copy(io.Discard, r.Body)
			}
			_, tooLarge := errors.AsType[*http.MaxBytesError](err)
			switch {
			case tooLarge:
				http.Error(rw, "That form is too large.", http.StatusRequestEntityTooLarge)
				return
			case err != nil:
				http.Error(rw, "Bad form.", http.StatusBadRequest)
				return
			}
		}
		h.ServeHTTP(rw, r)
	})
}

// headers adds the security headers every response gets: Deck's own script alone, a referrer for Deck itself alone,
// and its pages, covers and files for its own pages alone: another site can't embed them, or keep a hold on a page it
// opened (Cross-Origin-Resource-Policy, Cross-Origin-Opener-Policy).
// Not no-referrer: with it a browser sends its forms with Origin: null, and over plain HTTP to an
// address on the LAN, where it sends no Sec-Fetch-Site either, the cross-origin check refuses them. Deck's pages
// lead nowhere else, so same-origin gives nothing away. Over HTTPS, the browser is told to keep to it for this name
// for a year (HSTS): an http:// address it's given goes to https:// by itself, same port. Not its subdomains.
func headers(h http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		hd := rw.Header()
		hd.Set("Content-Security-Policy", csp)
		hd.Set("Referrer-Policy", "same-origin")
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Cross-Origin-Resource-Policy", "same-origin")
		hd.Set("Cross-Origin-Opener-Policy", "same-origin")
		if r.TLS != nil {
			hd.Set("Strict-Transport-Security", "max-age=31536000")
		}
		// A page of another site may link to Deck, but not have the browser fetch from it as an image or a script
		// would, each such fetch having Deck ask a service or a speaker: browsers say where a request comes from.
		// Speakers and SoPlay send no such header, and are as before; a post from elsewhere is refused anyway.
		if r.Header.Get("Sec-Fetch-Site") == "cross-site" && r.Header.Get("Sec-Fetch-Mode") != "navigate" {
			http.Error(rw, "Not for another site's page.", http.StatusForbidden)
			return
		}
		h.ServeHTTP(rw, r)
	})
}

// ownHost answers only a request for one of Deck's own addresses (421 for any other): over HTTPS, the name its
// certificate covers, which the browser checked; over plain HTTP, an IP address or a name of the home network's
// own, which no one outside it can point anywhere. Another site can't so make itself Deck's own by pointing its
// name at Deck's address (DNS rebinding), and the file addresses a room is given (forRoom) are made from a name
// that's Deck's.
func ownHost(h http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.TLS == nil && !homeName(r.Host) {
			http.Error(rw, "Not an address of SoDeck's: open it by its IP address or its name on the home network.",
				http.StatusMisdirectedRequest)
			return
		}
		h.ServeHTTP(rw, r)
	})
}

// homeNames are the domains no one outside a home network can give an address for.
var homeNames = []string{".local", ".lan", ".home", ".home.arpa", ".internal", ".localhost"}

// homeName says whether host (a Host header, port and all) is an IP address, a name without a dot, or one in
// homeNames.
func homeName(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" {
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil || !strings.Contains(host, ".") {
		return true
	}
	for _, d := range homeNames {
		if strings.HasSuffix(host, d) {
			return true
		}
	}
	return false
}

// start is the part of every page that the household gives: the rooms and sources, the chosen room's group, and
// what it plays, read side by side with the page's own work (work, which may be nil).
func (w *web) start(r *http.Request, page string, work func(snapshot)) (view, snapshot) {
	ctx := r.Context()
	w.h.wait(ctx, firstWait)
	snap := w.h.snapshot(ctx, pageWait)
	v := view{Page: page, Here: r.URL.RequestURI(), Searching: !snap.Scanned, Update: snap.Update, Skip: skipOf(r)}
	if w.logo != nil {
		v.LogoCard = true
		if s := w.logo.get(); s.File != "" { // the logo, unless this device hides it
			v.LogoV, v.LogoOn, v.LogoIs = "/logo?v="+s.V, !logoHidden(r), logoKind(s)
			if v.LogoOn {
				v.Logo = v.LogoV
			}
		}
	}
	g, chosen, ok := chosenGroup(r, snap)
	v.HasRoom, v.Group, v.Groups, v.RoomID = ok, g, snap.Topo.groupsKey(), chosen
	members := snap.Topo.members(g.ID)
	leads := map[string]int{} // a group's leading room, with the other rooms in it
	for _, gr := range snap.Topo.Groups {
		leads[gr.ID] = gr.Members
	}
	groupable := 0
	for _, rm := range snap.Topo.Rooms {
		if !rm.Lone {
			groupable++
		}
	}
	for _, rm := range snap.Topo.Rooms {
		model := snap.Models[rm.ID]
		v.Rooms = append(v.Rooms, roomRow{ID: rm.ID, Name: rm.Name, Model: model, Icon: product(model),
			Chosen: rm.ID == chosen, In: slices.Contains(members, rm.ID), Only: len(members) == 1, Plus: leads[rm.ID],
			// The circle groups a room with the chosen one: not for a room that plays on its own, nor with one.
			Circle: groupable > 1 && !rm.Lone && !g.Lone})
	}
	if ok {
		for _, rr := range v.Rooms {
			if !rr.In {
				v.Move = append(v.Move, rr)
			}
		}
	}
	if page != "rooms" { // Room settings makes its own, back to where they were opened from
		v.roomSetLinks("", v.Here)
	}
	v.Sources = append(v.Sources, sourceRow{Path: "/", Name: "Favorites", Icon: "heart"})
	for _, s := range snap.Servers {
		row := sourceRow{Path: "/" + s.Slug, Name: s.Name, Detail: s.Detail, Icon: "folder", Art: s.Icon}
		switch s.Kind {
		case kindLibrary:
			row.Icon = "library"
		case kindService:
			row.Icon, row.Detail = s.sv.slug, s.sv.nickname()
		}
		v.Sources = append(v.Sources, row)
	}
	var read chan nowPlaying // the room's reading, side by side with the page's work: sent once, however it ends
	var stop context.CancelFunc
	began := time.Now()
	if ok {
		v.Read = began.UnixMilli()
		var rctx context.Context
		rctx, stop = context.WithCancel(ctx)
		defer stop()
		read = make(chan nowPlaying, 1)
		aside.Go(func() { // the speakers' counter, when due, read beside the room: the heart then finds it read. Not let
			// go with the page: a read that outlives it is done for the next.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lanDeadline)
			defer cancel()
			w.h.favs.lookup(ctx, snap.Favorites, false)
		})
		go func() {
			n := readNow(rctx, g, snap.Names, snap.Models[g.ID], page == "now", nil)
			w.h.heard(g, n.err)
			w.h.source(&n, snap)
			n.Heart = w.h.heart(rctx, snap.Favorites, n.item)
			w.live.seen(chosen, g, n, page == "now")
			read <- n
		}()
	}
	if work != nil {
		work(snap)
	}
	if ok {
		v.Now = w.nowWithin(read, stop, began, chosen, g)
	}
	return v, snap
}

// nowWithin is the room's reading: the page's own, waited for until pageWait after it began. Past that, while a page
// follows the room (its watcher has read it lately, and found it answering), what the watcher read last, its place moved
// on by the time since, and the page's own read let go; else the page's own read is waited for, however long it takes,
// as no other is known to be right.
func (w *web) nowWithin(read <-chan nowPlaying, stop context.CancelFunc, began time.Time, id string, g room) nowPlaying {
	select {
	case n := <-read:
		return n
	default:
	}
	t := time.NewTimer(max(0, pageWait-time.Since(began)))
	defer t.Stop()
	select {
	case n := <-read:
		return n
	case <-t.C:
	}
	if n, ok := w.live.known(id, g); ok {
		stop()
		return n
	}
	return <-read
}

// libraryLevels are the music library's top level, as the Sonos app shows it.
var libraryLevels = func() []entry {
	es := []entry{{ID: "A:ALBUMARTIST", Title: "Artists"}, {ID: "A:ALBUM", Title: "Albums"},
		{ID: "A:COMPOSER", Title: "Composers"}, {ID: "A:GENRE", Title: "Genres"}, {ID: "A:TRACKS", Title: "Songs"},
		{ID: "A:PLAYLISTS", Title: "Imported playlists"}, {ID: "S:", Title: "Folders"}}
	for i := range es {
		es[i].Container, es[i].Count = true, -1
	}
	return es
}()

// browse shows a level of a source: its root, or the container ?id=, a page of pageSize from ?start=.
func (w *web) browse(rw http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	q := r.URL.Query()
	start, _ := strconv.Atoi(q.Get("start"))
	start = max(start, 0)
	above := pagesAbove(q.Get("from"))
	var s *server
	var p page
	var err error
	var title, parent, parentID, level, root string
	var whole bool // the level read whole, to be put in the device's order (see order.go)
	chain := chainOf(q["p"], q.Get("id"))
	var favAt *server  // the household's favorites, for the ⋮s' hearts
	var sonosOnly bool // the favorites, for a room on its own or with no speaker: what only a Sonos room plays is marked
	v, _ := w.start(r, "browse", func(snap snapshot) {
		favAt = snap.Favorites
		s = snap.server(slug)
		if s == nil {
			return
		}
		g, _, _ := chosenGroup(r, snap)
		sonosOnly = s.Kind == kindFavorites && (g.Lone || !snap.Sonos)
		if s.Kind == kindFavorites {
			w.inStep(r.Context(), s)
		}
		ctx := w.forRoom(r.Context(), r, g) // what the chosen room plays: a room on its own, any rate, files by Deck
		root = map[sourceKind]string{kindServer: "0", kindLibrary: "0", kindFavorites: "FV:2", kindService: serviceRoot}[s.Kind]
		id := cmp.Or(q.Get("id"), root)
		level = id
		parse := parseFunc(s, w.h.known)
		var wg sync.WaitGroup
		// A music service's level Deck doesn't remember (after a restart, say), and the level above it, are asked of
		// the level each was listed in, by their place there, from the page's path (chain): Sonos's service can't name
		// a playlist by itself.
		find := func(i int) {
			at, want := chain.step(i)
			wg.Go(func() {
				if p, err := s.sv.browse(r.Context(), snap.Player, chain.parent(i), at, 1); err == nil {
					w.h.remember(s, p.Entries)
					for _, e := range p.Entries {
						if e.ID == want && i == len(chain)-1 {
							title, parentID = e.Title, e.Parent
						}
					}
				}
			})
		}
		if id != root {
			if n, ok := w.levelTitle(s, id); ok {
				title, parentID = n.title, n.parent
			} else if s.Kind == kindService {
				if len(chain) > 0 {
					find(len(chain) - 1)
				}
			} else {
				wg.Go(func() {
					if e, err := metadata(r.Context(), s.Control, id, parse); err == nil {
						title, parentID = e.Title, e.Parent
					}
				})
			}
		}
		if s.Kind == kindService && len(chain) > 1 { // the level above, for the trail's name, when not remembered
			if _, known := w.levelTitle(s, chain.parent(len(chain)-1)); !known {
				find(len(chain) - 2)
			}
		}
		if playlistLevel(s, id) { // a service playlist's songs keep their order apart from the other lists
			whole = orderOf(r, "playlist") != orderCustom
		} else {
			whole = sorts(s, id) && (orderOf(r, "tracks") != orderCustom || orderOf(r, "items") != orderCustom)
		}
		switch {
		case s.Kind == kindFavorites: // Deck's own, read whole: a page of them, unless put in order first
			p = favoritesAll(ctx, s, w.h.known)
			if !whole {
				lo := min(start, len(p.Entries))
				p.Entries = p.Entries[lo : lo+min(pageSize, len(p.Entries)-lo)]
				p.Returned = len(p.Entries)
			}
		case whole:
			var es []entry
			es, err = s.sv.allKept(r.Context(), snap.Player, id, playlistLevel(s, id) && orderOf(r, "playlist") == orderRecent)
			p = page{Entries: es, Returned: len(es), Total: len(es)}
		case s.Kind == kindLibrary && id == root:
			p = page{Entries: libraryLevels, Returned: len(libraryLevels), Total: len(libraryLevels)}
		case s.Kind == kindService:
			p, err = fullPage(r.Context(), start, pageSize, s.sv.reader(snap.Player, id))
		default:
			p, err = fullPage(ctx, start, pageSize, browsing(s.Control, id, browseFilter, parse))
		}
		wg.Wait()
		w.h.remember(s, p.Entries)
		if id == root {
			title = s.Name
			return
		}
		title = cmp.Or(title, s.Name)
		parent = s.Name
		if parentID != "" && parentID != root {
			if n, ok := w.levelTitle(s, parentID); ok {
				parent = n.title
			}
		} else {
			parentID = ""
		}
	})
	if s == nil { // a source Deck doesn't have (now): one switched off, one that missed a search, or never one
		setChoice(rw, r, "note", url.QueryEscape("SoDeck can't find that page now."))
		home(rw, r)
		return
	}
	// A page past the level's end, as a way back can ask of a level other than the one it was opened from (the Music
	// library's album names its own level above, not Albums): the level's first page.
	if err == nil && start > 0 && p.Total > 0 && start >= p.Total {
		u := *r.URL
		qq := u.Query()
		qq.Del("start")
		u.RawQuery = qq.Encode()
		http.Redirect(rw, r, u.RequestURI(), http.StatusSeeOther)
		return
	}
	v.Slug, v.Title, v.Entries, v.Start, v.Fav, v.Level = s.Slug, title, p.Entries, start, s.Kind == kindFavorites, level
	v.down = fromQuery(append(slices.Clone(above), start))
	for i := range v.Sources {
		v.Sources[i].On = v.Sources[i].Path == "/"+s.Slug
	}
	if level != root {
		v.Parent, v.Up = parent, "/"+s.Slug
		if parentID != "" {
			v.Up = levelPath(s.Slug, parentID)
			if s.Kind == kindService && len(chain) > 0 { // the level above, with its path, found again as this one is
				v.Up += chain[:len(chain)-1].query()
			}
		}
		v.Up = backTo(v.Up, above) // at the page this level was opened from
	}
	if s.Kind == kindService { // this level's path, which its links carry on (see Link)
		v.Chain, v.Trail = true, chain.query()
	}
	if err != nil {
		log.Printf("browse %q: %v", s.Name, err)
		v.Problem = sourceNoAnswer(s, level, err)
	}
	v.album = trackNumbers(s, level, p.Entries, start) || albumLevel(p.Entries)
	v.HasTracks = slices.ContainsFunc(p.Entries, func(e entry) bool { return !e.Container })
	v.Kind = "items"
	if len(p.Entries) > 0 && !p.Entries[0].Container {
		v.Kind = "tracks"
	}
	v.Tiles = tiles(r, v.Kind)
	// The scan is the whole library's, offered on its top level alone (Library): a header icon with the sidebar, a row
	// in a phone's or tablet's ⋮ panel without; a scan running shows on every level (InLibrary), as that icon turning
	// in the header, on a phone too; one that failed says so once.
	v.Library = s.Kind == kindLibrary && level == "0"
	if v.InLibrary = s.Kind == kindLibrary; v.InLibrary {
		var said string
		if v.Scanning, said = w.scan.state(); said != "" {
			v.Err = said
		}
	}
	if v.Sorts = sorts(s, level) && err == nil; v.Sorts {
		v.OrderKind = orderKind(s, level, v.Kind)
		v.Order, v.Artists = orderOf(r, v.OrderKind), artists(p.Entries)
		if v.Order == orderArtist && !v.Artists { // Artist where no row has one sorts as Title, and says so
			v.Order = orderTitle
		}
	}
	if whole { // in order, then this page of it
		inOrder(p.Entries, v.Order)
		all := p.Entries
		lo := min(start, len(all)) // first, so a start past the end can't overflow the sum below
		p.Entries = all[lo : lo+min(pageSize, len(all)-lo)]
		p.Returned, p.Total = len(p.Entries), len(all)
		v.Entries = p.Entries
	}
	if s.Kind == kindFavorites && err == nil {
		v.Favs = p.Update
	}
	v.Count, v.Total = p.Total, p.Total
	if sonosOnly {
		for i := range v.Entries {
			if f := v.Entries[i].Fav; f != nil && !w.keeps(favKey(f.URI)) {
				v.Entries[i].SonosOnly = true
			}
		}
	}
	v.Hearts = w.hearts(r.Context(), favAt, s, v.Entries)
	v.ActBack = v.Here
	if a := q.Get("act"); a != "" { // a ⋮ followed without the script: its choices open on the page
		if i := slices.IndexFunc(v.Entries, func(e entry) bool { return e.ID == a && e.Acts() }); i >= 0 {
			v.Act, v.ActN = &v.Entries[i], v.Start+i
			if i < len(v.Hearts) {
				v.ActHeart = v.Hearts[i]
			}
		}
		u := *r.URL
		qq := u.Query()
		qq.Del("act")
		u.RawQuery = qq.Encode()
		v.ActBack = u.RequestURI()
	}
	w.pager(&v, r, start, p)
	if v.Newer != "" { // on a later page, the arrow goes to the page before; the trail, by its name, to the level above
		v.Above, v.Up, v.UpLabel = v.Up, v.Newer, "Previous page"
	}
	w.render(rw, r, "browse", v)
}

// hearts is the heart of each of es that can be a Sonos favorite (itemFav), as the heart shows one: "on" when it's
// one, "off" when it can be; "" for the others, and for all where the favorites can't be read. The favorites as known
// (lookup): their change counter read at most every favAge.
func (w *web) hearts(ctx context.Context, fav, s *server, es []entry) []string {
	if s.Kind != kindService && s.Kind != kindLibrary && s.Kind != kindServer ||
		!slices.ContainsFunc(es, func(e entry) bool { return e.Container && e.Acts() }) {
		return nil
	}
	// pageWait at most: the favorites read again while the speaker is busy, as with an album going in, hold no page
	// up; its ⋮s then have no heart, and a save reads them anew anyway.
	ctx, cancel := context.WithTimeout(ctx, pageWait)
	defer cancel()
	ids, _, ok := w.h.favs.lookup(ctx, fav, false)
	if !ok {
		return nil
	}
	out := make([]string, len(es))
	for i, e := range es {
		if key := w.h.itemKey(s, e); key != "" {
			out[i] = "off"
			if ids[key] != "" {
				out[i] = "on"
			}
		}
	}
	return out
}

// inStep brings Deck's favorites in step with the speakers' before they're read, while a speaker is found: pageWait
// at most, as for the hearts; a page past it shows them as they were.
func (w *web) inStep(ctx context.Context, fav *server) {
	if fav.sonos == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, pageWait)
	defer cancel()
	w.h.favs.lookup(ctx, fav, false)
}

// pager sets the pager of a level longer than a page: where this page is in it, and the pages before and after.
func (w *web) pager(v *view, r *http.Request, start int, p page) {
	if p.Total <= len(p.Entries) && start == 0 {
		return
	}
	v.From, v.To = start+1, start+len(p.Entries)
	at := func(n int) string {
		u := *r.URL
		q := u.Query()
		if n > 0 || v.Page == "queue" { // the queue's first page by its start: without one, the track that plays
			q.Set("start", strconv.Itoa(n))
		} else {
			q.Del("start")
		}
		u.RawQuery = q.Encode()
		return u.RequestURI()
	}
	if start > 0 {
		v.Newer = at(max(start-pageSize, 0))
	}
	if p.Returned > 0 && start+p.Returned < p.Total {
		v.Older = at(start + p.Returned)
	}
}

// levelTitle is a container's title, from browsing or the library's own levels.
func (w *web) levelTitle(s *server, id string) (node, bool) {
	if s.Kind == kindLibrary {
		for _, l := range libraryLevels {
			if l.ID == id {
				return node{l.Title, "0"}, true
			}
		}
	}
	return w.h.title(s, id)
}

// tiles: the device shows kind as tiles. Lists of tracks are a list at first, everything else tiles, as in the apps.
func tiles(r *http.Request, kind string) bool {
	c, err := choiceOf(r, kind)
	if err != nil {
		return kind != "tracks"
	}
	return c.Value == "tiles"
}

func (w *web) setView(rw http.ResponseWriter, r *http.Request) {
	kind := r.FormValue("kind")
	if kind != "tracks" && kind != "items" {
		http.Error(rw, "Bad form.", http.StatusBadRequest)
		return
	}
	value := r.FormValue("view") // the small phone's View panel says which; the header's button switches
	if value != "tiles" && value != "list" {
		value = "tiles"
		if tiles(r, kind) {
			value = "list"
		}
	}
	setChoice(rw, r, kind, value)
	http.Redirect(rw, r, back(r), http.StatusSeeOther)
}

// now shows what plays, with a way back to the page it was opened from (?back=).
func (w *web) now(rw http.ResponseWriter, r *http.Request) {
	v, _ := w.start(r, "now", nil)
	v.Title, v.Up, v.UpLabel = "Now Playing", back(r), "Back"
	if strings.HasPrefix(v.Up, "/now") { // never back to itself
		v.Up = "/"
	}
	w.render(rw, r, "now", v)
}

// chooseRoom keeps the room the player controls, per device.
func (w *web) chooseRoom(rw http.ResponseWriter, r *http.Request) {
	id := r.FormValue("id")
	if id == "" || len(id) > 100 {
		http.Error(rw, "Bad form.", http.StatusBadRequest)
		return
	}
	setChoice(rw, r, "room", id)
	http.Redirect(rw, r, back(r), http.StatusSeeOther)
}

// refresh searches the network again, then goes back. The search runs to its end also when the page that asked
// leaves meanwhile: one broken off would find half of what there is, and the rest would count as gone.
func (w *web) refresh(rw http.ResponseWriter, r *http.Request) {
	w.h.searchAsked(context.WithoutCancel(r.Context()))
	done(rw, r, "network")
}

// settings shows the device's settings, with a way back to the page it was opened from (?back=).
func (w *web) settings(rw http.ResponseWriter, r *http.Request) {
	v, snap := w.start(r, "settings", nil)
	v.Title, v.Up, v.UpLabel, v.Step = "Settings", back(r), "Back", stepOf(r)
	if strings.HasPrefix(v.Up, "/settings") { // never back to itself
		v.Up = "/"
	}
	v.Found = plural(len(snap.Topo.Rooms), "room", "rooms") + " · " + plural(len(snap.Servers), "server", "servers")
	v.Covers, v.CoversAre = w.covers.info()
	for _, sv := range w.svcs {
		if !snap.offers(sv) { // Spotify, with no Sonos speaker: no card to link it with
			continue
		}
		c := serviceCard{Slug: sv.slug, Name: sv.name, Nickname: sv.nickname(), On: sv.linked()}
		c.Page, c.Err = sv.state()
		v.Services = append(v.Services, c)
	}
	if c, err := choiceOf(r, "logo-err"); err == nil {
		v.LogoErr = logoErrs[c.Value]
		setChoice(rw, r, "logo-err", "")
	}
	w.render(rw, r, "settings", v)
}

func (w *web) setTheme(rw http.ResponseWriter, r *http.Request) {
	switch v := r.FormValue("theme"); v {
	case "light", "dark":
		setChoice(rw, r, "theme", v)
	case "system":
		setChoice(rw, r, "theme", "")
	default:
		http.Error(rw, "Bad form.", http.StatusBadRequest)
		return
	}
	done(rw, r, "appearance") // the settings page, with its own way back, at the card
}

// blank is a transparent 1×1 GIF: what /art gives for a picture the device doesn't have.
var blank = []byte("GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff!\xf9\x04\x01\x00\x00\x00\x00," +
	"\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;")

// noArt answers for a picture the device doesn't have, as a speaker's copy of the cover of a file without one, or
// couldn't give: a transparent pixel, so the glyph under it shows, as in the apps, and not the browser's
// broken-image sign. A picture the device said it doesn't have is kept an hour (one may come later); one it didn't
// answer for in time, as a speaker busy reading covers from its files, not at all, so the next page asks again.
func noArt(rw http.ResponseWriter, none bool) {
	rw.Header().Set("Content-Type", "image/gif")
	if none {
		rw.Header().Set("Cache-Control", "public, max-age=3600")
	} else {
		rw.Header().Set("Cache-Control", "no-store")
	}
	rw.Write(blank)
}

// art passes on a cover or icon from a player or server Deck found: the browser never talks to the devices, so a
// page over HTTPS can show them, and a phone on the VPN too. Images only, and no SVG, which could carry a script.
func (w *web) art(rw http.ResponseWriter, r *http.Request) {
	raw, c := r.URL.Query().Get("u"), lanSlow                              // a speaker takes seconds for a library track's cover, read from its file
	if !hmac.Equal([]byte(r.URL.Query().Get("s")), []byte(artSign(raw))) { // an address Deck didn't hand out
		http.NotFound(rw, r)
		return
	}
	if name, ext, ok := w.local.artFile(raw); ok { // a favorite's, kept: with no speaker too, and none asked
		if f, err := os.Open(name); err == nil {
			defer f.Close()
			if st, err := f.Stat(); err == nil {
				rw.Header().Set("Content-Type", coverTypes[ext])
				rw.Header().Set("Cache-Control", coverCache)
				http.ServeContent(rw, r, "", st.ModTime(), f)
				return
			}
		}
	}
	u, err := lanURL(raw)
	if err != nil || !w.h.known(u.Host) && !w.h.ownCover(u) {
		var ok bool
		if u, ok = internetURL(raw); !ok { // else a music service's covers, from its image servers alone
			http.NotFound(rw, r)
			return
		}
		c = internet
	}
	// A Music library file's cover, one file (x-file-cifs), from the index every speaker keeps: from any of them. Not
	// a service's cover, which a speaker may fetch otherwise than another.
	var from []string
	if files := u.Query()["u"]; c == lanSlow && u.Path == "/getaa" && len(files) == 1 &&
		strings.HasPrefix(files[0], "x-file-cifs://") {
		if from = w.h.speakers(); !slices.Contains(from, u.Host) {
			from = nil
		}
	}
	w.covers.serve(rw, r, u.String(), c, from) // a copy where Deck has one (cover.go)
}

// favArt is a favorite's cover at a speaker, to keep (localFavs.keepArt): Deck's copy where it has one, with no
// speaker too; else from the speaker, one Deck found.
func (w *web) favArt(u string) ([]byte, string, error) {
	for _, key := range []string{coverKey(sharedCover(u)), coverKey(u)} { // a speaker's copy, or another device's
		if b, ext, ok := w.covers.copyOf(key); ok {
			return b, ext, nil
		}
	}
	p, err := lanURL(u)
	if err != nil || !w.h.known(p.Host) {
		return nil, "", errNoCover
	}
	return getCover(u, lanSlow)
}

// artKey signs the cover addresses Deck puts in its pages, so /art fetches those alone, never another address a
// request makes up on a device Deck knows. Kept in the settings, so the addresses, and the browsers' copies of the
// covers, outlive a restart. Set once, by the first newWeb (artOnce): artPath is called where no web is at hand.
var (
	artKey  []byte
	artOnce sync.Once
)

// loadArtKey is the settings' key, or a new one, kept there; if it can't be kept, it serves until the next start.
func loadArtKey(st *store) []byte {
	if k, err := hex.DecodeString(st.get().ArtKey); err == nil && len(k) == 32 {
		return k
	}
	k := make([]byte, 32)
	rand.Read(k)
	if err := st.update(func(s *settings) { s.ArtKey = hex.EncodeToString(k) }); err != nil {
		log.Printf("cover key not kept: %v", err)
	}
	return k
}

// artSigner is a keyed HMAC, made once and Reset between uses (keying one costs two SHA-256 blocks and its
// allocations, at every cover of a page), with room for what it signs and its sum: an HMAC takes bytes alone.
type artSigner struct {
	mac hash.Hash
	buf []byte
}

var artSigners = sync.Pool{New: func() any { return &artSigner{mac: hmac.New(sha256.New, artKey)} }}

// artSignTo puts u's signature, as its address has it, in sig.
func artSignTo(sig *[32]byte, u string) {
	s := artSigners.Get().(*artSigner)
	s.mac.Reset()
	s.buf = append(s.buf[:0], u...)
	s.mac.Write(s.buf)
	s.buf = s.mac.Sum(s.buf[:0])
	hex.Encode(sig[:], s.buf[:16])
	artSigners.Put(s)
}

// artSign is u's signature in its address.
func artSign(u string) string {
	var sig [32]byte
	artSignTo(&sig, u)
	return string(sig[:])
}

// artPath is a device's image as the pages ask for it, signed.
func artPath(u string) string {
	if u == "" {
		return ""
	}
	var sig [32]byte
	artSignTo(&sig, u)
	return "/art?u=" + url.QueryEscape(u) + "&s=" + string(sig[:])
}

func (w *web) render(rw http.ResponseWriter, r *http.Request, name string, v view) {
	v.V, v.Theme = w.assetHash, theme(r)
	if c, err := choiceOf(r, "note"); err == nil { // what went wrong with the form just sent, shown once
		if msg, err := url.QueryUnescape(c.Value); err == nil {
			v.Err = cmp.Or(v.Err, msg)
		}
		setChoice(rw, r, "note", "")
	}
	if r.Method == http.MethodGet && v.HasRoom && v.Err == "" && v.Problem == "" { // a queue that stopped filling: said once, on the room's next page
		v.Err = takeLateNote(v.Group) // not while another message shows: it waits for the next page
	}
	v.Ask = askOf(rw, r, v)
	if _, err := choiceOf(r, "pop"); err == nil {
		v.Pop = v.Ask == nil // the question first; its answer opens the panel again
		setChoice(rw, r, "pop", "")
	}
	if len(v.Entries) > 0 {
		class := "row"
		if name == "browse" && v.Tiles {
			class = "tile"
		}
		v.Items = v.items(class)
	}
	var buf *bytes.Buffer
	select {
	case buf = <-pageBufs:
		buf.Reset()
	default:
		buf = new(bytes.Buffer)
	}
	defer func() {
		select {
		case pageBufs <- buf:
		default:
		}
	}()
	if err := w.tpl.ExecuteTemplate(buf, name, v); err != nil {
		log.Print(err)
		http.Error(rw, "Something went wrong; the log has the details.", http.StatusInternalServerError)
		return
	}
	rw.Header().Set("Content-Type", "text/html; charset=utf-8")
	rw.Header().Set("Cache-Control", "no-store") // Back shows what plays now, not a snapshot
	rw.Write(buf.Bytes())
}

// pageBufs keeps a few pages' buffers, grown to a page's size, for the next pages.
var pageBufs = make(chan *bytes.Buffer, 4)

// setChoice keeps a device's setting in a cookie for ten years; an empty value forgets it. A note and the rooms panel
// to open again (flash) are said once, on the next page: they last the browser's session, not ten years.
func setChoice(rw http.ResponseWriter, r *http.Request, name, value string) {
	c := &http.Cookie{Name: cookieName(r, name), Value: value, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: r.TLS != nil, MaxAge: 10 * 365 * 24 * 60 * 60}
	if name == "note" || name == "pop" || name == "logo-err" {
		c.MaxAge = 0
	}
	if value == "" {
		c.MaxAge = -1
	}
	http.SetCookie(rw, c)
}

// cookieName is the name a setting's cookie has: over HTTPS with the __Host- prefix, which a browser lets only this
// very site set, so another site of the same domain (Deck's sibling at home.example.com, or any of its pages) can't
// set Deck's choices, or a note it shows as its own.
func cookieName(r *http.Request, name string) string {
	if r.TLS != nil {
		return "__Host-" + name
	}
	return name
}

// choiceOf is r's cookie of a setting (setChoice).
func choiceOf(r *http.Request, name string) (*http.Cookie, error) {
	return r.Cookie(cookieName(r, name))
}

// What logo.go, the same in Cahier, Courant, SoDeck and Vigil, asks of each app: the device's choice, Show or Hide (hidden
// while its cookie says so; shown, the default, without), and the way back to Settings after a logo's form, with the
// code of what went wrong (logoErrs), or "".
func (w *web) setChoice(rw http.ResponseWriter, r *http.Request, name, value string) {
	setChoice(rw, r, name, value)
}

func logoHidden(r *http.Request) bool {
	c, err := choiceOf(r, "logo")
	return err == nil && c.Value == "hide"
}

func (w *web) logoDone(rw http.ResponseWriter, r *http.Request, code string) {
	switch {
	case code != "" && inPlace(r): // the script says it in the card
		fail(rw, r, logoErrs[code])
		return
	case code != "":
		setChoice(rw, r, "logo-err", code)
	}
	done(rw, r, "logo")
}

func theme(r *http.Request) string {
	if c, err := choiceOf(r, "theme"); err == nil && (c.Value == "light" || c.Value == "dark") {
		return c.Value
	}
	return ""
}

// back is where a form comes back to: a path on this site, or the favorites.
func back(r *http.Request) string {
	v := r.FormValue("back")
	if !strings.HasPrefix(v, "/") || strings.HasPrefix(v, "//") || strings.ContainsAny(v, "\\\t\r\n") {
		return "/"
	}
	return v
}

// slug is a name as an address: lower case, its words joined by hyphens.
func slug(name string) string {
	var b strings.Builder
	gap := false
	for _, c := range strings.ToLower(name) {
		if !unicode.IsLetter(c) && !unicode.IsDigit(c) {
			gap = true
			continue
		}
		if gap && b.Len() > 0 {
			b.WriteByte('-')
		}
		b.WriteRune(c)
		gap = false
	}
	return cmp.Or(b.String(), "server")
}

func num(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// size writes a number of bytes as the disk's maker counts them, in thousands: 512 bytes, 18 kB, 9.5 MB, 1.8 GB.
func size(n int64) string {
	if n < 1000 {
		return strconv.FormatInt(n, 10) + " bytes"
	}
	v, unit := float64(n)/1000, "kB"
	for _, u := range []string{"MB", "GB", "TB"} {
		if v < 999.5 {
			break
		}
		v, unit = v/1000, u
	}
	if v < 9.95 {
		return strconv.FormatFloat(v, 'f', 1, 64) + " " + unit
	}
	return strconv.FormatFloat(v, 'f', 0, 64) + " " + unit
}
