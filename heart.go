package main

import (
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The heart: whether what plays is a favorite, and a way to make it one or no longer. Read and saved in Deck's own
// list (localfav.go), which the speakers' favorites follow while one is found, read at the household's player:
// each player keeps its own copy, which follows a change made at another only a while later. What plays is saved as
// the Sonos app saves it, so it shows there too: a station and a Music library track with Sonos's own ids. A server's
// track has none, so the Sonos app hides it; it shows, and plays, here.

const (
	favAge    = 30 * time.Second // the favorites' change counter is read again after this: a save elsewhere shows
	maxFavs   = 500              // favorites read at most: a household keeps far fewer
	favExists = 803              // the speakers' answer to a save of what's a favorite already: what was asked
	noObject  = 701              // and to a removal of what's gone already: also what was asked
	didlNS    = `xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/" ` +
		`xmlns:r="urn:schemas-rinconnetworks-com:metadata-1-0/" xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/"`
)

// favKey is what a favorite plays, to match what plays now with: a station by itself, as its link's flags change;
// a service's track, album or playlist by its id, its escapes in small letters, as Deck queues it, or in capitals, as
// the Sonos app saves it, and its service, as two services may have the same id; a Music library album by itself,
// whichever speaker's link it is; else the link.
func favKey(uri string) string {
	switch {
	case strings.HasPrefix(uri, "x-sonosapi-stream:"):
		k, _, _ := strings.Cut(uri, "?")
		return k
	case strings.HasPrefix(uri, "x-sonos-spotify:"), strings.HasPrefix(uri, "x-sonos-http:"),
		strings.HasPrefix(uri, "x-rincon-cpcontainer:"):
		k, _, _ := strings.Cut(uri, "?")
		k = strings.ReplaceAll(k, "%3A", "%3a")
		if sid := sidOf(uri); sid != "" {
			k += "?sid=" + sid
		}
		return k
	case strings.HasPrefix(uri, "x-rincon-playlist:"):
		_, k, _ := strings.Cut(uri, "#")
		return "x-rincon-playlist:#" + k
	case strings.HasPrefix(uri, deckContainer):
		if c, ok := parseContainer(uri); ok { // by its names: its id moves as the server's list does
			return serverKey(c.udn, c.title, c.artist)
		}
	}
	return uri
}

// deckContainer starts a music server's album or playlist as Deck's favorite: Sonos has no link for one, so it's a
// favorite here alone. x-deck-container:<the server's UDN>?id=…&title=…&artist=…: by its id, as the server last listed
// it, and its title and artist, which find it again when the id has moved on (as MinimServer's, its place in a list).
const deckContainer = "x-deck-container:"

type container struct{ udn, id, title, artist string }

// serverKey is favKey of a server's album or playlist, by its names: as url.Values{artist, title}.Encode() spells
// them, made at once, as for each row's heart.
func serverKey(udn, title, artist string) string {
	return deckContainer + url.QueryEscape(udn) + "?artist=" + url.QueryEscape(artist) + "&title=" + url.QueryEscape(title)
}

func serverContainer(c container) string {
	return deckContainer + url.QueryEscape(c.udn) + "?" +
		url.Values{"artist": {c.artist}, "id": {c.id}, "title": {c.title}}.Encode()
}

func parseContainer(uri string) (container, bool) {
	rest, ok := strings.CutPrefix(uri, deckContainer)
	udn, query, _ := strings.Cut(rest, "?")
	udn, err := url.QueryUnescape(udn)
	q, err2 := url.ParseQuery(query)
	c := container{udn: udn, id: q.Get("id"), title: q.Get("title"), artist: q.Get("artist")}
	return c, ok && err == nil && err2 == nil && c.udn != "" && c.title != ""
}

// favID is a favorite's id, FV:2/<n>: DestroyObject takes anything, so nothing else goes to it.
var favID = regexp.MustCompile(`^FV:2/\d{1,9}$`)

// saveFav saves didl as a favorite (do=save) where it is none yet (fid ""), or removes the favorite fid
// (do=remove). A save of one that is a favorite already, or a removal of one gone already, is what was asked.
func saveFav(ctx context.Context, fav *server, do, fid, didl string) error {
	if fav.lf != nil {
		return fav.lf.save(do, fid, didl)
	}
	var err error
	switch {
	case do == "save" && fid == "":
		_, err = soap(ctx, fav.Control, "ContentDirectory", "CreateObject",
			"<ContainerID>FV:2</ContainerID><Elements>"+esc(didl)+"</Elements>")
	case do == "remove" && favID.MatchString(fid):
		_, err = soap(ctx, fav.Control, "ContentDirectory", "DestroyObject", "<ObjectID>"+esc(fid)+"</ObjectID>")
	}
	if c := upnpCode(err); do == "save" && c == favExists || do == "remove" && c == noObject {
		return nil
	}
	return err
}

// serviceTag is a service favorite's tag, with the household's account: SA_RINCON2311_X_#Svc2311-cc4aaf16-Token.
var serviceTag = regexp.MustCompile(`SA_RINCON(\d+)_X_#Svc(\d+)-([0-9A-Za-z]+)-Token`)

// serviceFav is a service's track from the queue, x-sonos-spotify:spotify%3atrack%3a<id>?sid=<service>… or
// x-sonos-http:track%3a<id>….mp3?sid=<service>…, as the Sonos app saves one: the link with its escapes in capitals,
// Sonos's id for the track (10032028 and its id) as its own parent, the service's tag with the household's account,
// and the service's name as its line; art, its cover. Not Spotify Connect, which has no track link. Else "".
func serviceFav(uri, title, art, account, name string) string {
	id, ok := linkID(uri)
	link, flags, hasFlags := strings.Cut(uri, "?")
	sid, err := strconv.Atoi(serviceID(uri))
	if !ok || !hasFlags || !strings.HasPrefix(strings.TrimPrefix(id, "spotify:"), "track:") || err != nil || title == "" {
		return ""
	}
	n := strconv.Itoa(sid*256 + 7) // five digits at most (see serviceID)
	id = esc("10032028" + strings.ReplaceAll(id, ":", "%3A"))
	md := `<DIDL-Lite ` + didlNS + `><item id="` + id + `" parentID="` + id + `" restricted="true"><dc:title>` + esc(title) +
		`</dc:title><upnp:class>object.item.audioItem.musicTrack</upnp:class><desc id="cdudn" ` +
		`nameSpace="urn:schemas-rinconnetworks-com:metadata-1-0/">SA_RINCON` + n + `_X_#Svc` + n + `-` + esc(account) +
		`-Token</desc></item></DIDL-Lite>`
	return favItem(title, linkProtocol(uri), strings.ReplaceAll(link, "%3a", "%3A")+"?"+flags, art, name, md)
}

// playing is what plays as the speaker described it, to save it as a favorite: its source, the track's link, its
// metadata as sent and as read, a stream's station, and the coordinator; for a Spotify track, its cover on Spotify's
// servers when known (see favorite).
type playing struct {
	kind      source
	uri, meta string
	t         track
	st        station
	host      string
	cover     string
}

// saveable is what plays as a favorite: its key and the DIDL-Lite to save; "" for what can't be one.
func (h *household) saveable(ctx context.Context, p playing) (key, didl string) {
	return h.favorite(p, func() string { return h.serviceName(ctx, p.host, serviceID(p.st.URI)) })
}

// favoriteKey is what plays as a favorite's key alone (saveable), for the heart of every read: a station's service
// isn't asked its name for it.
func (h *household) favoriteKey(p playing) string {
	key, _ := h.favorite(p, func() string { return "" })
	return key
}

// favorite is what plays as a favorite (saveable), with service, a station's service's name.
func (h *household) favorite(p playing, service func() string) (key, didl string) {
	switch p.kind {
	case srcRadio:
		key, didl = p.st.URI, stationFav(p.st, service())
	case srcLibrary:
		key, didl = p.uri, libraryFav(p.uri, p.t.Title, p.host, p.t.Protocol)
	case srcServer:
		key, didl = p.uri, serverFav(p.uri, p.t, p.meta)
	case srcSpotify, srcOther:
		// A service's track, Spotify's or one Deck queues as Qobuz's: its own cover, as the Sonos app saves one; else
		// the speaker's copy of it.
		if sv := serviceOf(h.svcs, p.uri); sv != nil {
			key, didl = p.uri, serviceFav(p.uri, p.t.Title, cmp.Or(p.cover, coverCopy(p.host, p.uri)), h.favs.account(p.uri),
				sv.name)
		}
	}
	if didl == "" {
		return "", ""
	}
	return favKey(key), didl
}

// itemFav is an album or playlist of a level of s as a favorite, as its ⋮'s Add to Favorites saves it: its key and
// the DIDL-Lite to save, as the Sonos app saves one. A service's by its own link (containerOf), with the household's
// account and its cover; the Music library's by its link, an imported playlist's file or an album's at the speaker;
// a server's by Deck's own (deckContainer), which stays in Deck's list alone. "" for anything else: a track, which
// the heart saves as it plays.
func (h *household) itemFav(s *server, e entry) (key, didl string) {
	if !e.Container || !e.Acts() {
		return "", ""
	}
	var uri string
	switch s.Kind {
	case kindService:
		var md string
		var ok bool
		if uri, md, ok = s.sv.container(e.ID, e.Title); !ok {
			return "", ""
		}
		md = strings.Replace(md, "-0-Token</desc>", "-"+esc(h.favs.account(uri))+"-Token</desc>", 1)
		art := ""
		if u, ok := internetURL(e.Art); ok {
			art = u.String()
		}
		didl = favItem(e.Title, "x-rincon-cpcontainer:*:*:*", uri, art, s.sv.name, md)
	case kindServer: // Deck's alone: Sonos has no link for it (deckContainer)
		if s.UDN == "" || e.Title == "" {
			return "", ""
		}
		uri = serverContainer(container{udn: s.UDN, id: e.ID, title: e.Title, artist: e.Artist})
		md := `<DIDL-Lite ` + didlNS + `><item id="` + esc(e.ID) + `" parentID="` + esc(e.Parent) +
			`" restricted="true"><dc:title>` + esc(e.Title) + `</dc:title><upnp:class>` + esc(e.Class) +
			`</upnp:class></item></DIDL-Lite>`
		didl = favItem(e.Title, "x-deck-container:*:*:*", uri, e.Art, e.Artist, md)
	case kindLibrary:
		if e.Res == nil || !strings.HasPrefix(e.Res.URL, cifs) && !strings.HasPrefix(e.Res.URL, "x-rincon-playlist:") {
			return "", ""
		}
		uri = e.Res.URL
		md := `<DIDL-Lite ` + didlNS + `><item id="` + esc(e.ID) + `" parentID="` + esc(e.Parent) +
			`" restricted="true"><dc:title>` + esc(e.Title) + `</dc:title><upnp:class>` + esc(e.Class) +
			`</upnp:class><desc id="cdudn" nameSpace="urn:schemas-rinconnetworks-com:metadata-1-0/">` +
			`RINCON_AssociatedZPUDN</desc></item></DIDL-Lite>`
		didl = favItem(e.Title, cmp.Or(e.Res.ProtocolInfo, "x-rincon-playlist:*:*:*"), uri, e.Art, "From Music Library", md)
	default:
		return "", ""
	}
	return favKey(uri), didl
}

// itemKey is itemFav's key alone, for a page's hearts: no DIDL-Lite made.
func (h *household) itemKey(s *server, e entry) string {
	if !e.Container || !e.Acts() {
		return ""
	}
	switch s.Kind {
	case kindService:
		if item, _, ok := s.sv.containerItem(e.ID); ok {
			if l, ok := s.sv.login(); ok && l.Service >= 1 && l.Service <= 99_999 {
				// containerItem already uses lowercase escapes and leaves out query delimiters.
				return "x-rincon-cpcontainer:" + item + "?sid=" + strconv.Itoa(l.Service)
			}
		}
	case kindLibrary:
		if e.Res != nil && (strings.HasPrefix(e.Res.URL, cifs) || strings.HasPrefix(e.Res.URL, "x-rincon-playlist:")) {
			return favKey(e.Res.URL)
		}
	case kindServer:
		if s.UDN != "" && e.Title != "" {
			return serverKey(s.UDN, e.Title, e.Artist)
		}
	}
	return ""
}

// stationFav is a service's station, x-sonosapi-stream:<station>?sid=<service>…, by its name, logo and service, as
// Sonos names them: the station behind 10092064, the service as its number × 256 + 7.
func stationFav(st station, service string) string {
	rest, ok := strings.CutPrefix(st.URI, "x-sonosapi-stream:")
	id, _, _ := strings.Cut(rest, "?")
	sid, err := strconv.Atoi(serviceID(st.URI)) // five digits at most
	if !ok || id == "" || err != nil || st.Name == "" {
		return ""
	}
	rid := esc("10092064" + id)
	md := `<DIDL-Lite ` + didlNS + `><item id="` + rid + `" parentID="` + rid + `" restricted="true"><dc:title>` +
		esc(st.Name) + `</dc:title><upnp:class>object.item.audioItem.audioBroadcast</upnp:class>` +
		`<desc id="cdudn" nameSpace="urn:schemas-rinconnetworks-com:metadata-1-0/">SA_RINCON` + strconv.Itoa(sid*256+7) +
		`_</desc></item></DIDL-Lite>`
	return favItem(st.Name, "x-sonosapi-stream:*:*:*", st.URI, st.Art, service, md)
}

// libraryFav is a Music library file, x-file-cifs://<host>/<share>/…, with its cover from the player at player
// ("ip:port"), as the Sonos app saves one: its path as written, every slash spelled out, a + staying a +.
func libraryFav(uri, title, player, protocol string) string {
	rest, ok := strings.CutPrefix(uri, "x-file-cifs:")
	if !ok || title == "" {
		return ""
	}
	path, err := url.PathUnescape(rest)
	if err != nil {
		return ""
	}
	md := `<DIDL-Lite ` + didlNS + `><item id="` + esc("S:"+strings.ReplaceAll(path, "/", "__UNENCODED_SLASH__")) +
		`" restricted="true" parentID=""><upnp:class>object.item.audioItem.musicTrack</upnp:class>` +
		`<desc id="cdudn" namespace="urn:schemas-rinconnetworks-com:metadata-1-0/">RINCON_AssociatedZPUDN</desc>` +
		`</item></DIDL-Lite>`
	art := "" // with no speaker, none: the cover is a speaker's copy
	if player != "" {
		art = "http://" + player + "/getaa?u=" + url.QueryEscape(uri) + "&v=45"
	}
	return favItem(title, cmp.Or(protocol, "x-file-cifs:*:"+mimeOf(uri)+":*"), uri, art, "From Music Library", md)
}

// serverFav is a server's track, with the metadata it plays with, its artist as the favorite's line.
func serverFav(uri string, t track, meta string) string {
	if !strings.HasPrefix(uri, "http://") || meta == "" || t.Title == "" {
		return ""
	}
	return favItem(t.Title, cmp.Or(t.Protocol, "http-get:*:"+mimeOf(uri)+":*"), uri, t.Art, t.Artist, meta)
}

func favItem(title, protocol, uri, art, line, md string) string {
	var b strings.Builder
	add := func(parts ...string) {
		for _, p := range parts {
			b.WriteString(p)
		}
	}
	add(`<DIDL-Lite `+didlNS+`><item id="" parentID="FV:2" restricted="false"><dc:title>`, esc(title),
		`</dc:title><upnp:class>object.itemobject.item.sonos-favorite</upnp:class><r:ordinal>-1</r:ordinal>`+
			`<res protocolInfo="`, esc(protocol), `">`, esc(uri), `</res>`)
	if art != "" {
		add(`<upnp:albumArtURI>`, esc(art), `</upnp:albumArtURI>`)
	}
	add(`<r:type>instantPlay</r:type>`)
	if line != "" {
		add(`<r:description>`, esc(line), `</r:description>`)
	}
	add(`<r:resMD>`, esc(md), `</r:resMD></item></DIDL-Lite>`)
	return b.String()
}

// mimeOf is a file's MIME type by its extension, for a favorite whose protocolInfo the speaker didn't give.
func mimeOf(uri string) string {
	file, _, _ := strings.Cut(uri, "?")
	switch strings.ToLower(file[strings.LastIndexByte(file, '.')+1:]) {
	case "flac":
		return "audio/flac"
	case "m4a", "mp4", "aac":
		return "audio/mp4"
	case "wav":
		return "audio/wav"
	case "ogg":
		return "audio/ogg"
	}
	return "audio/mpeg"
}

// favs is what the heart knows of the household's favorites: each one's id by its key, as read at control, and their
// change counter (UpdateID) then, which moves with every favorite saved or removed, here, elsewhere or in the Sonos
// app.
type favs struct {
	mu       sync.Mutex
	control  string
	rev      string
	ids      map[string]string // nil: to be read
	at       time.Time         // when the counter was read last
	accounts map[string]string // the household's account at a service, by its tag's number, as a favorite names it
	busy     chan struct{}     // while a read is under way: closed when it's done
	gen      uint64            // counts what makes a read under way out of date: a change told of, another player
	local    *localFavs        // Deck's own list, brought in line at each whole read (localfav.go); nil for none
	adopted  string            // the control local was last brought in line from: a read from another isn't trusted
	confirm  bool              // that read found one missing that it didn't trust: the next read is whole
}

// aside is the favorites' work that no page waits for: their reads beside a page or after a heart, and the covers
// kept (localFavs.keepArt), which those reads start. A test waits for it before its folder goes.
var aside sync.WaitGroup

// followed: es, read at most maxFavs, are all the speakers' favorites, for Deck's list to follow; with more, it
// doesn't, as it would lose the rest.
func followed(es []entry) bool {
	if len(es) < maxFavs {
		return true
	}
	log.Printf("favorites: the speakers have %d or more; Deck's list doesn't follow them", maxFavs)
	return false
}

// account is the household's account at the service of uri, a service's link, as a saved favorite of that service
// names it, learned as the favorites are read: "0" while none does, as the queue takes it.
func (f *favs) account(uri string) string {
	sid := 0
	if s := sidOf(uri); s != "" { // any service link's, an album's x-rincon-cpcontainer too
		sid, _ = strconv.Atoi(s)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return cmp.Or(f.accounts[strconv.Itoa(sid*256+7)], "0")
}

// lookup is the favorites' ids by key at s, and their change counter: as known when the counter was read less than
// favAge ago, else read again when it moved; read anew when fresh. false when they can't be read: no heart rather
// than a wrong one. One read at a time: while one is under way, the others take what was known, or wait for it
// when nothing is, or a change was told of (a fresh one, or one after a change, then reads again).
func (f *favs) lookup(ctx context.Context, s *server, fresh bool) (map[string]string, string, bool) {
	if s.lf != nil { // Deck's own, kept in step with the speakers' as they're read (localfav.go)
		if s.sonos != nil {
			f.lookup(ctx, s.sonos, fresh)
		} else {
			f.mu.Lock()
			if f.control != "" {
				f.control, f.ids = "", nil
				f.gen++
			}
			f.mu.Unlock()
		}
		ids, rev := s.lf.ids()
		return ids, rev, true
	}
	for {
		f.mu.Lock()
		if s.Control != f.control {
			f.control, f.ids = s.Control, nil
			f.gen++
		}
		if !fresh && f.ids != nil && time.Since(f.at) < favAge {
			ids, rev := f.ids, f.rev
			f.mu.Unlock()
			return ids, rev, true
		}
		if busy := f.busy; busy != nil {
			ids, rev, told := f.ids, f.rev, f.at.IsZero()
			f.mu.Unlock()
			if !fresh && !told && ids != nil {
				return ids, rev, true
			}
			select {
			case <-busy:
				continue
			case <-ctx.Done():
				return nil, "", false
			}
		}
		busy, gen, ids, rev := make(chan struct{}), f.gen, f.ids, f.rev
		f.busy = busy
		if fresh || f.confirm { // a favorite missing at a first read is looked for again, whole
			ids = nil
		}
		f.mu.Unlock()
		ids, rev, accounts, es, err := readFavsSince(ctx, s.Control, ids, rev)
		adopted, confirm := false, false
		l := f.local
		if l != nil && err == nil && es != nil && followed(es) { // read whole: Deck's own list follows
			f.mu.Lock()
			trusted := f.adopted == s.Control
			f.mu.Unlock()
			var pushed bool
			if pushed, err = l.push(ctx, s.Control, es, accounts); pushed && err == nil {
				ids, rev, accounts, es, err = readFavsSince(ctx, s.Control, nil, "")
			}
			if err == nil && followed(es) {
				if confirm, err = l.adopt(es, trusted); err == nil {
					adopted = true
					aside.Go(l.keepArt)
				}
			}
			if err != nil {
				log.Printf("favorites saved without the speakers: %v", err)
			}
		}
		f.mu.Lock()
		switch {
		case adopted:
			f.adopted, f.confirm = s.Control, confirm
		case l != nil && err == nil && len(es) >= maxFavs: // read whole, past what Deck's list follows: nothing to
			f.confirm = false // confirm, and the counter is asked again from here, until it moves
		}
		f.busy = nil
		close(busy)
		current := gen == f.gen // nothing told of meanwhile that this read may not have seen
		switch {
		case err != nil && ctx.Err() == nil && current: // a read let go (a page that went on without it) learned nothing
			f.ids = nil
		case err == nil && current:
			f.ids, f.rev, f.at = ids, rev, time.Now()
			if f.accounts == nil {
				f.accounts = map[string]string{}
			}
			maps.Copy(f.accounts, accounts)
		}
		f.mu.Unlock()
		if err != nil {
			return nil, "", false
		}
		return ids, rev, true
	}
}

// readFavsSince reads the favorites at control, unless their change counter is still rev, as when known were read:
// then es is nil.
func readFavsSince(ctx context.Context, control string, known map[string]string, rev string) (map[string]string, string,
	map[string]string, []entry, error) {
	if known != nil {
		p, err := browse(ctx, control, "FV:2", "*", 0, 1, func(string) []entry { return nil })
		if err != nil {
			return nil, "", nil, nil, err
		}
		if p.Update != "" && p.Update == rev {
			return known, rev, nil, nil, nil
		}
	}
	return readFavs(ctx, control)
}

// revision is the favorites' change counter as last read.
func (f *favs) revision() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rev
}

// forget has the favorites read again next time: one was saved or removed.
func (f *favs) forget() {
	f.mu.Lock()
	f.ids = nil
	f.gen++
	f.mu.Unlock()
}

// stale has the change counter asked again next time, whatever its age: the player told of a change (events.go),
// which may be to the favorites. They're read again only when it moved.
func (f *favs) stale() {
	f.mu.Lock()
	f.at = time.Time{}
	f.gen++
	f.mu.Unlock()
}

// readFavs reads the favorites at control whole: each one's id by its key, their change counter, the household's
// account at each service, by its tag's number, as the first of its favorites naming one has it, and the favorites.
func readFavs(ctx context.Context, control string) (ids map[string]string, rev string, accounts map[string]string,
	es []entry, err error) {
	none := func(string) bool { return false } // covers aren't wanted here
	read := browsing(control, "FV:2", "*", func(doc string) []entry { return parseFavorites(doc, control, none) })
	// Whole, or not at all: Deck's list would take one missing from a page that came short, from a list that
	// changed between its pages, or from a reply without its counts and change counter, as removed.
	var total int
	var update string
	p, err := fullPage(ctx, 0, maxFavs, func(ctx context.Context, start, count int) (page, error) {
		p, err := read(ctx, start, count)
		if err != nil {
			return p, err
		}
		if start == 0 {
			total, update = p.Total, p.Update
		}
		switch {
		case !p.Counted || p.Update == "" || p.Returned < 0 || start+p.Returned > p.Total:
			return page{}, errors.New("the favorites' reply doesn't add up")
		case p.Total != total || p.Update != update:
			return page{}, errors.New("the favorites changed while they were read")
		case p.Returned != len(p.Entries) || p.Returned <= 0 && start < min(total, maxFavs):
			return page{}, errors.New("the favorites came short")
		}
		return p, nil
	})
	if err != nil {
		return nil, "", nil, nil, err
	}
	ids, accounts = map[string]string{}, map[string]string{}
	for _, e := range p.Entries {
		if e.Fav.URI != "" {
			ids[favKey(e.Fav.URI)] = e.ID
		}
		if m := serviceTag.FindStringSubmatch(e.Fav.Meta); m != nil && m[3] != "0" && accounts[m[2]] == "" &&
			(strings.HasPrefix(e.Fav.URI, "x-sonos-spotify:") || strings.HasPrefix(e.Fav.URI, "x-sonos-http:")) {
			accounts[m[2]] = m[3]
		}
	}
	return ids, p.Update, accounts, append([]entry{}, p.Entries...), nil // none is a list read: not nil
}

// heart is the heart for what plays: "on" for a favorite, "off" for what could be one, "" for what can't be one, or
// while the favorites can't be read, so it never shows a wrong state.
func (h *household) heart(ctx context.Context, fav *server, p playing) string {
	heart, _ := h.favState(ctx, fav, p)
	return heart
}

// favState is the heart for what plays, and the favorites' change counter, which their open page follows ("" when
// unknown).
func (h *household) favState(ctx context.Context, fav *server, p playing) (heart, rev string) {
	if fav == nil {
		return "", ""
	}
	ids, rev, ok := h.favs.lookup(ctx, fav, false)
	if !ok {
		return "", ""
	}
	switch key := h.favoriteKey(p); {
	case key == "", fav.lf != nil && fav.sonos == nil && !fav.lf.keeps(key): // with no speaker, what only one plays: none
		return "", rev
	case ids[key] != "":
		return "on", rev
	}
	return "off", rev
}

// services are the music services' names by number, as the speakers list them (ListAvailableServices), for a
// station favorite's line and Now Playing's source: read once, and again for a number not on the list, a minute
// apart at most. One read at a time, the lock not held across it: a slow speaker keeps no one from the names known.
type services struct {
	mu      sync.Mutex
	names   map[string]string
	next    time.Time
	asking  chan struct{} // closed as the read under way ends; nil while none is
	learned func()        // told when a read brought the list: the pages that show a source read again (newWeb)
}

// serviceName is service sid's name, asked of the player at host when it isn't known yet, or waited for when it's
// being asked; "" when unknown.
func (h *household) serviceName(ctx context.Context, host, sid string) string {
	if sid == "" {
		return ""
	}
	s := &h.svc
	for {
		s.mu.Lock()
		if name, ok := s.names[sid]; ok || time.Now().Before(s.next) {
			s.mu.Unlock()
			return name
		}
		if busy := s.asking; busy != nil {
			s.mu.Unlock()
			select {
			case <-busy: // its answer, or its read let go: then this one asks
				continue
			case <-ctx.Done():
				return ""
			}
		}
		done := make(chan struct{})
		s.asking = done
		s.mu.Unlock()
		out, err := soap(ctx, "http://"+host+"/MusicServices/Control", "MusicServices", "ListAvailableServices", "",
			"AvailableServiceDescriptorList")
		s.mu.Lock()
		if err == nil {
			s.names = serviceNames(out[0])
		}
		if ctx.Err() == nil { // a read let go learned nothing: the next one asks
			s.next = time.Now().Add(time.Minute)
		}
		s.asking = nil
		close(done)
		name, learned := s.names[sid], s.learned
		s.mu.Unlock()
		if err == nil && learned != nil {
			learned()
		}
		return name
	}
}

// knownServiceName is service sid's name as known now, never waited for: one not known yet is asked of the player
// at host aside (serviceName), and the pages read again when it comes (services.learned); "" meanwhile.
func (h *household) knownServiceName(host, sid string) string {
	if sid == "" {
		return ""
	}
	s := &h.svc
	s.mu.Lock()
	name, ok := s.names[sid]
	due := !ok && !time.Now().Before(s.next) && s.asking == nil
	s.mu.Unlock()
	if due {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), lanDeadline)
			defer cancel()
			h.serviceName(ctx, host, sid)
		}()
	}
	return name
}

// serviceNames reads a speaker's list of services: <Service Id="31" Name="Qobuz" …>, by their numbers.
func serviceNames(list string) map[string]string {
	out := map[string]string{}
	if !plainText(list) {
		return out
	}
	d := newXML(strings.NewReader(list))
	for {
		tok, err := d.Token()
		if err != nil {
			return out
		}
		if e, ok := tok.(xml.StartElement); ok && e.Name.Local == "Service" {
			id, name := attr(e, "Id"), attr(e, "Name")
			if _, err := strconv.ParseUint(id, 10, 32); err == nil && name != "" {
				out[id] = name
			}
		}
	}
}

// keepFav saves didl as a favorite (do=save) or removes the favorite fid (do=remove) in Deck's list (saveFav), and
// has the speakers follow aside, while one is found: the page is answered from the list, with no speaker to wait for.
func (w *web) keepFav(fav *server, do, fid, didl string) error {
	if err := saveFav(context.Background(), fav, do, fid, didl); err != nil {
		return err
	}
	w.h.favs.forget()
	if fav.sonos != nil {
		aside.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), lanDeadline)
			defer cancel()
			w.h.favs.lookup(ctx, fav, true)
		})
	}
	return nil
}

// unfavorite removes the favorite id (FV:L/n), that one alone, as its row's ⊖ asks. Then the room's pages hear of
// it: the heart, and the favorites' page, which reads them again.
func (w *web) unfavorite(rw http.ResponseWriter, r *http.Request) {
	id := r.FormValue("id")
	snap := w.h.snapshot(r.Context(), lanDeadline)
	if !localID.MatchString(id) {
		http.Error(rw, "Bad form.", http.StatusBadRequest)
		return
	}
	if err := w.keepFav(snap.Favorites, "remove", id, ""); err != nil {
		log.Printf("remove favorite %q: %v", id, err)
		fail(rw, r, noAnswer("Favorites", err))
		return
	}
	if _, room, ok := chosenGroup(r, snap); ok {
		w.live.kick(room)
	}
	done(rw, r, "")
}

// favoriteItem saves an album or playlist as a favorite (do=save), or removes it (do=remove), as its ⋮'s Add to or
// Remove from Favorites asks: the one at place n of level, as its row showed it (entryAt), saved as itemFav has it.
// Then the room's pages hear of it, as of the heart.
func (w *web) favoriteItem(rw http.ResponseWriter, r *http.Request) {
	do, id, level := r.FormValue("do"), r.FormValue("id"), r.FormValue("level")
	snap := w.h.snapshot(r.Context(), lanDeadline)
	s := snap.server(r.FormValue("src"))
	if do != "save" && do != "remove" || s == nil || s.Kind != kindService && s.Kind != kindLibrary &&
		s.Kind != kindServer || id == "" || level == "" {
		http.Error(rw, "Bad form.", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	n, _ := strconv.Atoi(r.FormValue("n"))
	order := orderOf(r, orderKind(s, level, "items"))
	e, err := w.entryAt(ctx, s, snap.Player, level, id, n, sorts(s, level) && order != orderCustom, order == orderRecent)
	if err != nil {
		log.Printf("favorite %q: %v", s.Name, err)
		fail(rw, r, sourceNoAnswer(s, id, err))
		return
	}
	key, didl := "", ""
	if e != nil {
		key, didl = w.h.itemFav(s, *e)
	}
	if key == "" {
		fail(rw, r, "That can't be added to Favorites, or the list changed meanwhile.")
		return
	}
	ids, _ := snap.Favorites.lf.ids()
	if err := w.keepFav(snap.Favorites, do, ids[key], didl); err != nil {
		log.Printf("favorite %s: %v", do, err)
		fail(rw, r, noAnswer("Favorites", err))
		return
	}
	if _, room, ok := chosenGroup(r, snap); ok {
		w.live.kick(room)
	}
	done(rw, r, "")
}

// sameTrack: keys a and b (trackKeys) name one track, by its address where either has one (a station's stays as its
// songs change), else by its names.
func sameTrack(a, b string) bool {
	aa, _, _ := strings.Cut(a, ".")
	ba, _, _ := strings.Cut(b, ".")
	if aa != "" || ba != "" {
		return aa == ba
	}
	return a == b
}

// favorite saves what plays in the device's room as a favorite (do=save), or removes it (do=remove): what the heart
// showed, so a change made elsewhere meanwhile isn't undone. Then the room's pages hear of it; the page's script gets
// the heart as Deck's list is after it, "on" or "off" (keepFav).
func (w *web) favorite(rw http.ResponseWriter, r *http.Request) {
	do := r.FormValue("do")
	if do != "save" && do != "remove" {
		http.Error(rw, "Bad form.", http.StatusBadRequest)
		return
	}
	g, snap, ok := w.formGroup(rw, r)
	if !ok {
		return
	}
	fav := snap.Favorites
	ctx := r.Context()
	now := readNow(ctx, g, snap.Names, snap.Models[g.ID], false, nil)
	// The track the heart was for (key, as its page or stream named it): another playing by now is neither saved nor
	// removed in its place, as the next track, a favorite too, would lose its favorite to a heart tapped for the last.
	if r.Form.Has("key") && !sameTrack(r.Form.Get("key"), now.Key) {
		fail(rw, r, "Another track plays now; its heart shows whether it's a favorite.")
		return
	}
	if g.Lone {
		now.item.host = snap.Player // a saved cover comes from a speaker: a room on its own keeps none
	}
	if sv := w.trackOf(now.item.uri); sv != nil && do == "save" {
		// Its cover on the service's servers, as the Sonos app saves one: from the speaker (quality.go), which has it only
		// for some queues, as the Sonos app's; else from the service, as for one Deck queued.
		if q, ok, _ := trackQuality.of(ctx, g, now.item.uri); ok {
			now.item.cover = q.cover
		}
		if id, ok := linkID(now.item.uri); now.item.cover == "" && ok { // the service's id, as /file asks with
			now.item.cover = sv.cover(ctx, id)
		}
	}
	key, didl := w.h.saveable(ctx, now.item)
	if now.Failed || key == "" {
		fail(rw, r, "What plays can't be added to Favorites.")
		return
	}
	ids, _ := fav.lf.ids()
	if err := w.keepFav(fav, do, ids[key], didl); err != nil {
		log.Printf("favorite %s: %v", do, err)
		fail(rw, r, noAnswer("Favorites", err))
		return
	}
	if !inPlace(r) {
		w.played(rw, r, "")
		return
	}
	ids, _ = fav.lf.ids()
	heart := map[bool]string{true: "on", false: "off"}[ids[key] != ""]
	if _, room, ok := chosenGroup(r, snap); ok {
		w.live.kick(room)
	}
	rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
	rw.Header().Set("Cache-Control", "no-store")
	io.WriteString(rw, heart)
}
