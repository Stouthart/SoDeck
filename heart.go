package main

import (
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The heart: whether what plays is a Sonos favorite, and a way to make it one or no longer. Read and
// saved at the household's favorites, the player Favorites is read from, whichever room plays: each player keeps its
// own copy, which follows a change made at another only a while later. What plays is saved as the Sonos app saves it,
// so it shows there too: a station and a Music library track with Sonos's own ids. A server's track has none, so the
// Sonos app hides it; it shows, and plays, here.

const (
	favAge    = 30 * time.Second // the favorites' change counter is read again after this: a save elsewhere shows
	favPage   = 100              // favorites per Browse: Sonos sends no more
	favPages  = 5                // read at most: a household keeps far fewer
	favExists = 803              // the speakers' answer to a save of what's a favorite already: what was asked
	noObject  = 701              // and to a removal of what's gone already: also what was asked
	didlNS    = `xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/" ` +
		`xmlns:r="urn:schemas-rinconnetworks-com:metadata-1-0/" xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/"`
)

// favKey is what a favorite plays, to match what plays now with: a station by itself, as its link's flags change;
// a Spotify track by its id, its escapes in small letters, as Deck queues it, or in capitals, as the Sonos app saves
// it; else the link.
func favKey(uri string) string {
	switch {
	case strings.HasPrefix(uri, "x-sonosapi-stream:"):
		k, _, _ := strings.Cut(uri, "?")
		return k
	case strings.HasPrefix(uri, "x-sonos-spotify:"):
		k, _, _ := strings.Cut(uri, "?")
		return strings.ReplaceAll(k, "%3A", "%3a")
	}
	return uri
}

// spotifyTag is a Spotify favorite's service tag, with the household's account: SA_RINCON2311_X_#Svc2311-cc4aaf16-Token.
var spotifyTag = regexp.MustCompile(`SA_RINCON(\d+)_X_#Svc(\d+)-([0-9A-Za-z]+)-Token`)

// spotifyFav is a Spotify track from the queue, x-sonos-spotify:spotify%3atrack%3a<id>?sid=<service>…, as the Sonos
// app saves one: the link with its escapes in capitals, Sonos's id for the track (10032028 and its id) as its own
// parent, the service's tag with the household's account, and "Spotify" as its line; art, its cover. Not Spotify
// Connect, which has no track link. Else "".
func spotifyFav(uri, title, art, account string) string {
	rest, ok := strings.CutPrefix(uri, "x-sonos-spotify:")
	link, flags, hasFlags := strings.Cut(rest, "?")
	track := strings.ReplaceAll(link, "%3a", "%3A")
	sid, err := strconv.Atoi(serviceID(uri))
	if !ok || !hasFlags || !strings.HasPrefix(track, "spotify%3Atrack%3A") || err != nil || title == "" {
		return ""
	}
	n := strconv.Itoa(sid*256 + 7) // five digits at most (see serviceID)
	id := esc("10032028" + track)
	md := `<DIDL-Lite ` + didlNS + `><item id="` + id + `" parentID="` + id + `" restricted="true"><dc:title>` + esc(title) +
		`</dc:title><upnp:class>object.item.audioItem.musicTrack</upnp:class><desc id="cdudn" ` +
		`nameSpace="urn:schemas-rinconnetworks-com:metadata-1-0/">SA_RINCON` + n + `_X_#Svc` + n + `-` + esc(account) +
		`-Token</desc></item></DIDL-Lite>`
	return favItem(title, spotifyProtocol, "x-sonos-spotify:"+track+"?"+flags, art, "Spotify", md)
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
	case srcSpotify:
		// Spotify's own cover, as the Sonos app saves one; else the speaker's copy of it.
		key, didl = p.uri, spotifyFav(p.uri, p.t.Title, cmp.Or(p.cover, coverCopy(p.host, p.uri)), h.favs.spotifyAccount())
	}
	if didl == "" {
		return "", ""
	}
	return favKey(key), didl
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
	art := "http://" + player + "/getaa?u=" + url.QueryEscape(uri) + "&v=45"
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
	mu      sync.Mutex
	control string
	rev     string
	ids     map[string]string // nil: to be read
	at      time.Time         // when the counter was read last
	account string            // the household's Spotify account, as a Spotify favorite the Sonos app made names it
	busy    chan struct{}     // while a read is under way: closed when it's done
	gen     uint64            // counts what makes a read under way out of date: a change told of, another player
}

// spotifyAccount is the household's Spotify account as a saved Spotify favorite names it, learned as the favorites
// are read: "0" while none does, as the queue takes it.
func (f *favs) spotifyAccount() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return cmp.Or(f.account, "0")
}

// lookup is the favorites' ids by key at s, and their change counter: as known when the counter was read less than
// favAge ago, else read again when it moved; read anew when fresh. false when they can't be read: no heart rather
// than a wrong one. One read at a time: while one is under way, the others take what was known, or wait for it
// when nothing is, or a change was told of (a fresh one, or one after a change, then reads again).
func (f *favs) lookup(ctx context.Context, s *server, fresh bool) (map[string]string, string, bool) {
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
		if fresh {
			ids = nil
		}
		f.mu.Unlock()
		ids, rev, account, err := readFavsSince(ctx, s.Control, ids, rev)
		f.mu.Lock()
		f.busy = nil
		close(busy)
		current := gen == f.gen // nothing told of meanwhile that this read may not have seen
		switch {
		case err != nil && ctx.Err() == nil && current: // a read let go (a page that went on without it) learned nothing
			f.ids = nil
		case err == nil && current:
			f.ids, f.rev, f.at = ids, rev, time.Now()
			if account != "" {
				f.account = account
			}
		}
		f.mu.Unlock()
		if err != nil {
			return nil, "", false
		}
		return ids, rev, true
	}
}

// readFavsSince reads the favorites at control, unless their change counter is still rev, as when known were read.
func readFavsSince(ctx context.Context, control string, known map[string]string, rev string) (map[string]string, string, string, error) {
	if known != nil {
		out, err := soap(ctx, control, "ContentDirectory", "Browse", favBrowse(0, 1), "UpdateID")
		if err != nil {
			return nil, "", "", err
		}
		if out[0] != "" && out[0] == rev {
			return known, rev, "", nil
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

func favBrowse(start, count int) string {
	return "<ObjectID>FV:2</ObjectID><BrowseFlag>BrowseDirectChildren</BrowseFlag><Filter>*</Filter><StartingIndex>" +
		strconv.Itoa(start) + "</StartingIndex><RequestedCount>" + strconv.Itoa(count) +
		"</RequestedCount><SortCriteria></SortCriteria>"
}

// readFavs reads the favorites at control over their pages, only forward: each one's id by its key, the change
// counter of the first page, and the household's Spotify account as the first Spotify favorite naming one has it.
func readFavs(ctx context.Context, control string) (ids map[string]string, rev, account string, err error) {
	ids = map[string]string{}
	none := func(string) bool { return false } // covers aren't wanted here
	for n := range favPages {
		out, err := soap(ctx, control, "ContentDirectory", "Browse", favBrowse(n*favPage, favPage),
			"Result", "NumberReturned", "TotalMatches", "UpdateID")
		if err != nil {
			return nil, "", "", err
		}
		if !plainText(out[0]) {
			return nil, "", "", errors.New("DIDL-Lite with a DTD")
		}
		if n == 0 {
			rev = out[3]
		}
		for _, e := range parseFavorites(out[0], control, none) {
			if e.Fav.URI != "" {
				ids[favKey(e.Fav.URI)] = e.ID
			}
			if m := spotifyTag.FindStringSubmatch(e.Fav.Meta); account == "" && m != nil && m[3] != "0" &&
				strings.HasPrefix(e.Fav.URI, "x-sonos-spotify:") {
				account = m[3]
			}
		}
		returned, _ := strconv.Atoi(out[1])
		total, _ := strconv.Atoi(out[2])
		if returned <= 0 || (n+1)*favPage >= total {
			break
		}
	}
	return ids, rev, account, nil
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
	case key == "":
		return "", rev
	case ids[key] != "":
		return "on", rev
	}
	return "off", rev
}

// services are the music services' names by number, as the speakers list them (ListAvailableServices), for a
// station favorite's line: read once, and again for a number not on the list, a minute apart at most.
type services struct {
	mu    sync.Mutex
	names map[string]string
	next  time.Time
}

// serviceName is service sid's name, asked of the player at host when it isn't known yet; "" when unknown.
func (h *household) serviceName(ctx context.Context, host, sid string) string {
	if sid == "" {
		return ""
	}
	s := &h.svc
	s.mu.Lock()
	defer s.mu.Unlock()
	if name, ok := s.names[sid]; ok || time.Now().Before(s.next) {
		return name
	}
	out, err := soap(ctx, "http://"+host+"/MusicServices/Control", "MusicServices", "ListAvailableServices", "",
		"AvailableServiceDescriptorList")
	if err == nil {
		s.names = serviceNames(out[0])
	}
	if ctx.Err() == nil { // a read let go learned nothing: the next one asks
		s.next = time.Now().Add(time.Minute)
	}
	return s.names[sid]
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

// unfavorite removes the favorite id (FV:2/n), that one alone, as its row's ⊖ asks. Then the room's pages hear of
// it: the heart, and the favorites' page, which reads them again.
func (w *web) unfavorite(rw http.ResponseWriter, r *http.Request) {
	id := r.FormValue("id")
	snap := w.h.snapshot(r.Context(), lanDeadline)
	fav := snap.Favorites
	if fav == nil || !strings.HasPrefix(id, "FV:2/") || len(id) > 100 { // DestroyObject takes anything
		http.Error(rw, "Bad form.", http.StatusBadRequest)
		return
	}
	_, err := soap(r.Context(), fav.Control, "ContentDirectory", "DestroyObject", "<ObjectID>"+esc(id)+"</ObjectID>")
	w.h.favs.forget()
	if err != nil && upnpCode(err) != noObject {
		log.Printf("remove favorite %q: %v", id, err)
		fail(rw, r, "Favorites didn't answer: "+err.Error()+".")
		return
	}
	if _, room, ok := chosenGroup(r, snap); ok {
		w.live.kick(room)
	}
	done(rw, r, "")
}

// favorite saves what plays in the device's room as a favorite (do=save), or removes it (do=remove): what the heart
// showed, so a change made elsewhere meanwhile isn't undone. Then the room's pages hear of it; the page's script gets
// the heart as the favorites are after it ("on", "off", or "" when they can't be read), so its heart is never one
// the speakers don't have.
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
	if fav == nil {
		fail(rw, r, "There are no Sonos favorites to save to.")
		return
	}
	ctx := r.Context()
	now := readNow(ctx, g, snap.Names, snap.Models[g.ID], false, nil)
	if now.item.kind == srcSpotify && do == "save" {
		// Its cover on Spotify's servers, as the Sonos app saves one: from the speaker (quality.go), which has it only
		// for some queues, as the Sonos app's; else from the service, as for one Deck queued.
		if q, ok, _ := trackQuality.of(ctx, g, now.item.uri); ok {
			now.item.cover = q.cover
		}
		if ids := qualityIDs(now.item.uri); now.item.cover == "" && len(ids) > 0 {
			now.item.cover = w.sp.cover(ctx, ids[0])
		}
	}
	key, didl := w.h.saveable(ctx, now.item)
	if now.Failed || key == "" {
		fail(rw, r, "What plays can't be saved as a favorite.")
		return
	}
	ids, _, ok := w.h.favs.lookup(ctx, fav, true)
	if !ok {
		fail(rw, r, "Favorites didn't answer.")
		return
	}
	var err error
	switch id := ids[key]; {
	case do == "save" && id == "":
		_, err = soap(ctx, fav.Control, "ContentDirectory", "CreateObject",
			"<ContainerID>FV:2</ContainerID><Elements>"+esc(didl)+"</Elements>")
		if upnpCode(err) == favExists {
			err = nil
		}
	case do == "remove" && strings.HasPrefix(id, "FV:2/"): // only ever a favorite: DestroyObject takes anything
		_, err = soap(ctx, fav.Control, "ContentDirectory", "DestroyObject", "<ObjectID>"+esc(id)+"</ObjectID>")
	}
	w.h.favs.forget()
	if err != nil {
		log.Printf("favorite %s: %v", do, err)
		fail(rw, r, "Favorites didn't answer: "+err.Error()+".")
		return
	}
	if !inPlace(r) {
		w.played(rw, r, "")
		return
	}
	heart := ""
	if ids, _, ok := w.h.favs.lookup(ctx, fav, true); ok {
		heart = map[bool]string{true: "on", false: "off"}[ids[key] != ""]
	}
	if _, room, ok := chosenGroup(r, snap); ok {
		w.live.kick(room)
	}
	rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
	rw.Header().Set("Cache-Control", "no-store")
	io.WriteString(rw, heart)
}
