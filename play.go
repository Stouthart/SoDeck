package main

import (
	"cmp"
	"context"
	"errors"
	"html"
	"log"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// The forms that change what plays: each acts on the group the device controls, then goes back to the page it came
// from. What went wrong shows there once (fail).

// chosenGroup is the group the device controls: its room's (kept in the room cookie), else the first room's; and
// the room's id. A page read again in place names its own room (X-Deck-Room, from live.js), whatever another tab
// chose since: that room's, or none when it's gone.
func chosenGroup(r *http.Request, snap snapshot) (room, string, bool) {
	if id := r.Header.Get("X-Deck-Room"); id != "" {
		if g, ok := snap.Topo.group(id); ok {
			return g, id, true
		}
		return room{}, "", false
	}
	chosen := ""
	if c, err := choiceOf(r, "room"); err == nil {
		chosen = c.Value
	}
	if _, known := snap.Topo.GroupOf[chosen]; !known && len(snap.Topo.Rooms) > 0 {
		chosen = snap.Topo.Rooms[0].ID
	}
	g, ok := snap.Topo.group(chosen)
	if !ok && snap.Scanned {
		// None there after a search: no room named, so a page of none doesn't follow one that is gone and come anew
		// over and over (live.js). While the first search runs, the device's own stays named: it may be found yet.
		return room{}, "", false
	}
	return g, chosen, ok
}

// fail goes back with msg as the page's note; done goes back to where the form came from, at anchor if any. A form
// the page's script sent (inPlace) stays where it is: it gets msg as text, or 204.
func fail(rw http.ResponseWriter, r *http.Request, msg string) {
	if inPlace(r) {
		http.Error(rw, msg, http.StatusBadGateway)
		return
	}
	setChoice(rw, r, "note", url.QueryEscape(msg))
	http.Redirect(rw, r, back(r), http.StatusSeeOther)
}

func done(rw http.ResponseWriter, r *http.Request, anchor string) {
	if inPlace(r) {
		rw.WriteHeader(http.StatusNoContent)
		return
	}
	to := back(r)
	if anchor != "" {
		to += "#" + url.PathEscape(anchor) // a form's card or place: never a way out of the path, as /\host
	}
	http.Redirect(rw, r, to, http.StatusSeeOther)
}

// played is done after a change to what plays: the room's pages hear of it at once.
func (w *web) played(rw http.ResponseWriter, r *http.Request, anchor string) {
	if room := formRoom(r); room != "" {
		w.live.kick(room)
	}
	done(rw, r, anchor)
}

// Why a room on its own can't play something, in plain words, by what it is: its link tells.
const (
	sonosOnly   = " plays on Sonos rooms only"
	loneSpotify = "Spotify" + sonosOnly
	loneService = "it comes from a music service, which only a Sonos room can open"
	loneShare   = "its song is on a share SoDeck can't hand out, so only a Sonos room can open it"
	loneAlbum   = "a favorite album or playlist of the Music library" + sonosOnly
	loneDSD     = "a room on its own has no reader for DSD"
	loneOther   = "only what it can fetch itself plays there: a music server's tracks, Music library songs and stations with a web address"
)

// notLone is why room g on its own can't play from source s at all: a service a Sonos room alone opens, the Music
// library where Deck can't hand its files out; "" when it can.
func (w *web) notLone(g room, s *server) string {
	switch {
	case !g.Lone:
		return ""
	case s.Kind == kindService && !s.sv.http:
		return s.Name + sonosOnly
	case s.Kind == kindLibrary && w.sharing() == nil:
		return loneShare
	}
	return ""
}

// loneWhy is why a room on its own can't play link: Spotify's, another service's (its stations too, which a
// speaker looks up at the service), a file on a share, a library album or playlist; else what it does play.
func loneWhy(link string) string {
	has := func(prefixes ...string) bool {
		return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(link, p) })
	}
	switch {
	case has("x-sonos-spotify:"), has("x-rincon-cpcontainer:") && strings.Contains(link, "spotify"):
		return loneSpotify
	case has("x-sonosapi-", "x-sonos-http:", "x-sonosprog-http:", "x-rincon-cpcontainer:"):
		return loneService
	case has(cifs) && listExts[strings.ToLower(path.Ext(link))]:
		return loneAlbum // a playlist file, which isn't a song to hand out, as the Music library's own (listFile)
	case has(cifs):
		return loneShare
	case has("x-rincon-playlist:", "file:"):
		return loneAlbum
	}
	return loneOther
}

// refused is the message for what g wouldn't do (verb: play or take; what: it, or a name): "can't" with the
// reason in plain words for what a room on its own never plays, "didn't" with the error for what went wrong.
func refused(g room, verb, what string, err error) string {
	did := " didn't "
	if _, held := errors.AsType[*heldBack](err); held || g.Lone && upnpCode(err) == notHere {
		did = " can't "
	}
	return g.Name + did + verb + " " + what + ": " + reason(g, err) + "."
}

// reason is why g refused, for a message: the error itself, or in plain words for what a room on its own can't
// play: by the link Deck held back (playsHere), or as the room itself answered (notHere).
func reason(g room, err error) string {
	if held, ok := errors.AsType[*heldBack](err); ok {
		if held.dsd {
			return loneDSD
		}
		return loneWhy(held.link)
	}
	if g.Lone && upnpCode(err) == notHere {
		return loneOther
	}
	return err.Error()
}

// formRoom is the room a form acts on: the one its page showed (the form's room, which the page's script adds to
// what it sends too), else the device's (its room cookie), as a page without either showed.
func formRoom(r *http.Request) string {
	if room := r.FormValue("room"); room != "" {
		return room
	}
	if c, err := choiceOf(r, "room"); err == nil {
		return c.Value
	}
	return ""
}

// formGroup is the group a form acts on: the group of the room its page showed (formRoom), not the one another tab
// chose since; a room that's gone is refused, not taken for another. With no room named, the first, as its page
// showed. False after it said why there's none.
func (w *web) formGroup(rw http.ResponseWriter, r *http.Request) (room, snapshot, bool) {
	snap := w.h.snapshot(r.Context(), lanDeadline)
	id := formRoom(r)
	if _, known := snap.Topo.GroupOf[id]; !known {
		if id != "" {
			fail(rw, r, "That room isn't there anymore.")
			return room{}, snap, false
		}
		if len(snap.Topo.Rooms) > 0 {
			id = snap.Topo.Rooms[0].ID
		}
	}
	g, ok := snap.Topo.group(id)
	if !ok {
		fail(rw, r, "No room to play in.")
	}
	return g, snap, ok
}

// play plays a level's tracks in the room, replacing its queue: from the track t ("place id", its place in the
// level and its id), or from the first for Play all. A level longer than maxQueue goes in as a window from t.
func (w *web) play(rw http.ResponseWriter, r *http.Request) {
	g, snap, ok := w.formGroup(rw, r)
	if !ok {
		return
	}
	s := snap.server(r.FormValue("src"))
	id := r.FormValue("id")
	if s == nil || s.Kind == kindFavorites || id == "" {
		http.Error(rw, "Bad form.", http.StatusBadRequest)
		return
	}
	// A service's a Sonos room alone opens, or the Music library's where Deck can't hand its files out: said before
	// it takes the room's turn.
	if why := w.notLone(g, s); why != "" {
		fail(rw, r, g.Name+" can't play it: "+why+".")
		return
	}
	at, track, _ := strings.Cut(r.FormValue("t"), " ")
	place, _ := strconv.Atoi(at)
	// The turn as it's asked for: a newer play or clear, while its tracks load, wins.
	wanted := takeTurn(g)
	ctx := w.forRoom(context.WithoutCancel(r.Context()), r, g) // the queue fills on after the answer
	order := orderOf(r, orderKind(s, id, "tracks"))
	if s.Kind == kindService && !g.Lone && (order == orderCustom || !sorts(s, id)) {
		// A service's album or playlist, in its own order, from its first track or the one tapped: by its own link,
		// one request however long.
		if uri, meta, ok := s.sv.container(id, r.FormValue("title")); ok {
			before := func() int { return s.sv.before(ctx, snap.Player, id, track, place) }
			if err := queueContainer(ctx, g, uri, meta, "replace", track, place, before, wanted); err != nil {
				log.Printf("play on %q: %v", g.Name, err)
				fail(rw, r, refused(g, "play", "it", err))
				return
			}
			anchor := ""
			if track != "" {
				anchor = "e" + at
			}
			w.played(rw, r, anchor)
			s.sv.relearn(ctx, g.Host) // the account, from what the speaker queued, while Deck knows none
			return
		}
	}
	read := func(start int) ([]entry, int, error) {
		if s.Kind == kindService {
			return s.sv.tracks(ctx, snap.Player, id, start)
		}
		return allTracks(ctx, s, id, start, w.h.known)
	}
	var tracks []entry
	var total int
	var err error
	if sorts(s, id) && order != orderCustom {
		// In the order shown: the level whole, put in order, then a window from the tapped track when it's long.
		var es []entry
		if es, err = s.sv.allKept(ctx, snap.Player, id, order == orderRecent); err == nil { // as its page showed it, kept a minute
			if order == orderArtist && !artists(es) {
				order = orderTitle
			}
			inOrder(es, order)
			tracks = addPlayable(tracks, es, 0)
			if i := tapped(tracks, track, place); i > 0 && len(tracks) > maxQueue {
				tracks = tracks[i:]
			}
			tracks = tracks[:min(len(tracks), maxQueue)]
		}
	} else if tracks, total, err = read(0); err == nil && total > maxQueue && track != "" && place > 0 {
		tracks, _, err = read(place)
	}
	if err != nil {
		log.Printf("play %q: %v", s.Name, err)
		fail(rw, r, sourceNoAnswer(s, id, err))
		return
	}
	k := 0
	if track != "" {
		if k = tapped(tracks, track, place); k < 0 {
			fail(rw, r, "That track can't be played here, or the list changed meanwhile.")
			return
		}
	}
	if len(tracks) == 0 {
		fail(rw, r, "Nothing here can be played.")
		return
	}
	if track == "" {
		k = -1 // Play all: the first, or with shuffle on a random one
	}
	if err := playTracks(ctx, g, tracks, k, wanted); err != nil {
		log.Printf("play on %q: %v", g.Name, err)
		fail(rw, r, refused(g, "play", "it", err))
		return
	}
	anchor := ""
	if track != "" {
		anchor = "e" + at
	}
	w.played(rw, r, anchor)
}

// listFile is the Music library's id of f where f is a playlist file of the library: a share's file (such as
// x-file-cifs://…/name.m3u) described as a playlist, by its id there (S://…/name.m3u). A room on its own can't open
// the file itself, as a speaker does, so it gets the playlist's tracks as the Music library lists them.
func listFile(f favorite) (string, bool) {
	if !strings.HasPrefix(f.URI, cifs) || !f.whole() {
		return "", false
	}
	_, rest, ok := strings.Cut(f.Meta, ` id="`)
	id, _, closed := strings.Cut(rest, `"`)
	id = html.UnescapeString(id)
	return id, ok && closed && strings.HasPrefix(id, "S://")
}

// addPlayable adds what can play of es to out, each with its place in the level, es's first at start.
func addPlayable(out, es []entry, start int) []entry {
	for i, e := range es {
		if !e.Container && e.Playable() {
			e.At = start + i
			out = append(out, e)
		}
	}
	return out
}

// tapped is where the track id, tapped at place in its level, is in es (addPlayable): there, as a list may hold one
// song twice; in a list that changed meanwhile, the last of it before that, else the first after it. -1: nowhere.
func tapped(es []entry, id string, place int) int {
	k := -1
	for i := range es {
		if es[i].ID == id && (k < 0 || es[i].At <= place) {
			k = i
		}
	}
	return k
}

// toldFavorite is e's favorite as g is to play it. A speaker looks a library file's title, artist and cover up in
// its own index, so such a favorite's details name none; a room on its own has no index: it is told what the
// favorite itself says, as Favorites shows it.
func toldFavorite(g room, e entry) favorite {
	f := *e.Fav
	if g.Lone && !strings.Contains(f.Meta, "<dc:title>") {
		kind := cmp.Or(audioTypes[strings.ToLower(path.Ext(f.URI))], "*")
		f.Meta = trackDIDL(entry{ID: e.ID, Title: e.Title, Artist: e.Artist, Art: e.Art,
			Res: &res{URL: f.URI, ProtocolInfo: "http-get:*:" + kind + ":*"}})
		if !e.Fav.song() && !strings.HasPrefix(f.URI, cifs) { // a station stays one, which leaves the queue as it is
			f.Meta = strings.Replace(f.Meta, "musicTrack</upnp:class>", "audioBroadcast</upnp:class>", 1)
		}
	}
	return f
}

// playFav plays the favorite id (FV:L/n), as Favorites listed it.
func (w *web) playFav(rw http.ResponseWriter, r *http.Request) {
	g, snap, ok := w.formGroup(rw, r)
	if !ok {
		return
	}
	id := r.FormValue("id")
	if !localID.MatchString(id) {
		http.Error(rw, "Bad form.", http.StatusBadRequest)
		return
	}
	wanted := takeTurn(g) // as it's asked for, before the favorites are read
	// The queue fills and plays on after the answer, as for a page that went elsewhere meanwhile.
	ctx := w.forRoom(context.WithoutCancel(r.Context()), r, g)
	p := favoritesAll(ctx, snap.Favorites, w.h.known) // all of them, as their page lists them: the 101st plays too
	i := slices.IndexFunc(p.Entries, func(e entry) bool { return e.ID == id })
	if i < 0 {
		fail(rw, r, "That favorite isn't there anymore.")
		return
	}
	e := p.Entries[i]
	if !e.Playable() {
		if e.Any && e.dsd() {
			fail(rw, r, refused(g, "play", e.Title, &heldBack{link: e.Fav.URI, dsd: true}))
			return
		}
		fail(rw, r, e.Title+" is a shortcut to a page of a service, which only the Sonos app can open.")
		return
	}
	// An album or playlist a room on its own can't be told to play as one: its tracks, from the first, as a speaker
	// queues them. none: what the source's failure says.
	var tracks []entry
	var err error
	var none func(error) string
	lib := slices.IndexFunc(snap.Servers, func(s *server) bool { return s.Kind == kindLibrary })
	if list, ok := listFile(*e.Fav); ok && g.Lone && lib >= 0 && w.sharing() != nil {
		// A Music library playlist's file: its tracks, by Deck's own address
		tracks, _, err = allTracks(ctx, snap.Servers[lib], list, 0, w.h.known)
		none = func(err error) string { return noAnswer(snap.Servers[lib].Name, err) }
	} else if c, ok := parseContainer(e.Fav.URI); ok {
		// A music server's album or playlist, Deck's own favorite: in any room
		tracks, err = w.serverTracks(ctx, snap, c)
		none = func(err error) string { return e.Title + ": " + err.Error() + "." }
	} else if sv, list, ok := serviceContainer(w.svcs, e.Fav.URI); ok && g.Lone {
		// A Qobuz album or playlist: its tracks, by Deck's own address
		tracks, _, err = sv.tracks(ctx, snap.Player, list, 0)
		none = func(err error) string {
			return sourceNoAnswer(&server{Name: sv.name, Kind: kindService, sv: sv}, list, err)
		}
	}
	switch {
	case none == nil:
		err = playFavorite(ctx, g, toldFavorite(g, e), wanted)
	case err != nil:
		log.Printf("favorite %q: %v", e.Title, err)
		fail(rw, r, none(err))
		return
	case len(tracks) == 0:
		fail(rw, r, "Nothing in "+e.Title+" can be played.")
		return
	default:
		err = playTracks(ctx, g, tracks, 0, wanted)
	}
	if err != nil {
		log.Printf("favorite on %q: %v", g.Name, err)
		fail(rw, r, refused(g, "play", e.Title, err))
		return
	}
	w.played(rw, r, "e"+strconv.Itoa(i))
}

// serverTracks is the tracks of c, a server's album or playlist as a favorite (deckContainer): at its id while the
// server still has it there under its title and artist; else found again by those (findContainer).
func (w *web) serverTracks(ctx context.Context, snap snapshot, c container) ([]entry, error) {
	i := slices.IndexFunc(snap.Servers, func(s *server) bool { return s.Kind == kindServer && s.UDN == c.udn })
	if i < 0 {
		return nil, errors.New("its music server isn't found now")
	}
	s := snap.Servers[i]
	id := c.id
	if e, err := metadata(ctx, s.Control, id, parseFunc(s, w.h.known)); err != nil || !e.Container || e.Title != c.title ||
		e.Artist != c.artist {
		if id, err = findContainer(ctx, s, c, w.h.known); err != nil {
			return nil, err
		}
	}
	tracks, _, err := allTracks(ctx, s, id, 0, w.h.known)
	return tracks, err
}

// findContainer finds c on server s by its title (UPnP Search): the one by its artist, else the only one of its title,
// when the reply holds every one that has it.
func findContainer(ctx context.Context, s *server, c container, known func(string) bool) (string, error) {
	quote := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	out, err := soap(ctx, s.Control, "ContentDirectory", "Search", "<ContainerID>0</ContainerID><SearchCriteria>"+
		esc(`upnp:class derivedfrom "object.container" and dc:title = "`+quote.Replace(c.title)+`"`)+
		"</SearchCriteria><Filter>*</Filter><StartingIndex>0</StartingIndex><RequestedCount>50</RequestedCount>"+
		"<SortCriteria></SortCriteria>", "Result", "NumberReturned", "TotalMatches")
	if err != nil {
		return "", err
	}
	if !plainText(out[0]) {
		return "", errors.New("DIDL-Lite with a DTD")
	}
	returned, errR := strconv.Atoi(out[1])
	total, errT := strconv.Atoi(out[2])
	es := parseFunc(s, known)(out[0])
	// Every album with the title was seen: as many as the server counts, and each of them read (the parser keeps what
	// came before a fault).
	whole := errR == nil && errT == nil && returned > 0 && returned == total && len(es) == returned
	var named []string
	for _, e := range es {
		if !e.Container || e.Title != c.title {
			continue
		}
		if e.Artist == c.artist {
			return e.ID, nil
		}
		named = append(named, e.ID)
	}
	if len(named) == 1 && whole {
		return named[0], nil
	}
	return "", errors.New(s.Name + " doesn't have it now")
}

// control is the player's buttons: do names the one pressed.
func (w *web) control(rw http.ResponseWriter, r *http.Request) {
	g, _, ok := w.formGroup(rw, r)
	if !ok {
		return
	}
	ctx := r.Context()
	var err error
	switch r.FormValue("do") {
	case "toggle":
		err = toggle(ctx, g)
	case "next":
		if err = next(ctx, g); err == nil {
			w.live.opens(formRoom(r))
		}
	case "previous":
		if err = previous(ctx, g); err == nil {
			w.live.opens(formRoom(r))
		}
	case "down":
		err = stepVolume(ctx, g, -stepOf(r))
	case "up":
		err = stepVolume(ctx, g, stepOf(r))
	case "mute":
		err = toggleMute(ctx, g)
	case "back", "forward": // Quick skip's buttons, and the keys, which skip 5 s while it's off
		s := cmp.Or(skipOf(r), 5)
		if r.FormValue("do") == "back" {
			s = -s
		}
		err = skip(ctx, g, s)
	case "volume": // Now Playing's volume slider: a level, 0 to 100
		v, convErr := strconv.Atoi(r.FormValue("to"))
		if convErr != nil || v < 0 || v > 100 {
			http.Error(rw, "Bad form.", http.StatusBadRequest)
			return
		}
		err = setVolume(ctx, g, v)
	case "seek":
		s, convErr := strconv.Atoi(r.FormValue("to"))
		if convErr != nil || s < 0 {
			http.Error(rw, "Bad form.", http.StatusBadRequest)
			return
		}
		err = seek(ctx, g, s)
	case "shuffle", "repeat":
		var m mode
		if m, err = readMode(ctx, g); err == nil {
			if r.FormValue("do") == "shuffle" {
				m.Shuffle = !m.Shuffle
			} else {
				m.Repeat = map[string]string{"": "all", "all": "one", "one": ""}[m.Repeat]
			}
			err = setMode(ctx, g, m)
		}
	default:
		http.Error(rw, "Bad form.", http.StatusBadRequest)
		return
	}
	if err != nil {
		log.Printf("%q on %q: %v", r.FormValue("do"), g.Name, err)
		if upnpCode(err) != 0 { // it answered, and refused: as Pause on the TV (701)
			fail(rw, r, "Not supported on this source.")
			return
		}
		if _, ok := errors.AsType[*statusError](err); ok { // it answered, with an HTTP error alone
			fail(rw, r, g.Name+" refused the command: "+err.Error()+".")
			return
		}
		fail(rw, r, noAnswer(g.Name, err))
		return
	}
	w.played(rw, r, "")
}

// skipSteps are Quick skip's choices, in seconds; 0 is off.
var skipSteps = []int{0, 5, 10, 15, 30}

// skipOf is the device's Quick skip (Settings): 0 for off, as at first.
func skipOf(r *http.Request) int {
	if c, err := choiceOf(r, "skip"); err == nil {
		if n, err := strconv.Atoi(c.Value); err == nil && slices.Contains(skipSteps, n) {
			return n
		}
	}
	return 0
}

// setSkip keeps the device's Quick skip.
func (w *web) setSkip(rw http.ResponseWriter, r *http.Request) {
	n, err := strconv.Atoi(r.FormValue("skip"))
	if err != nil || !slices.Contains(skipSteps, n) {
		http.Error(rw, "Bad form.", http.StatusBadRequest)
		return
	}
	setChoice(rw, r, "skip", strconv.Itoa(n))
	done(rw, r, "skip")
}

// stepOf is the device's volume step (Settings › Volume step): 1 to 5, volStep at first.
func stepOf(r *http.Request) int {
	if c, err := choiceOf(r, "step"); err == nil {
		if n, err := strconv.Atoi(c.Value); err == nil && n >= 1 && n <= 5 {
			return n
		}
	}
	return volStep
}

// setStep keeps the device's volume step.
func (w *web) setStep(rw http.ResponseWriter, r *http.Request) {
	n, err := strconv.Atoi(r.FormValue("step"))
	if err != nil || n < 1 || n > 5 {
		http.Error(rw, "Bad form.", http.StatusBadRequest)
		return
	}
	setChoice(rw, r, "step", strconv.Itoa(n))
	done(rw, r, "volume")
}

// queue shows the room's queue, a page of pageSize from ?start=, with the track that plays marked; a tap plays one.
// Without ?start=, the page that holds the track that plays (its row is #now, which the links here go to), else the
// first; the pager names the first page's start, 0, so it stays the first.
func (w *web) queue(rw http.ResponseWriter, r *http.Request) {
	start, _ := strconv.Atoi(r.URL.Query().Get("start"))
	start = max(start, 0)
	var p page
	var err error
	var isQueued bool
	var read func(int) // a page of the queue from the given start, into p and err
	// settle: the queue got shorter than where the page was (a removal elsewhere, from 101 tracks to 100): its last
	// page, rather than "The queue is empty"; read again while it shrinks on between reads, three times at most.
	settle := func() {
		for range 3 {
			if err != nil || start == 0 || start < p.Total {
				break
			}
			if start = max(p.Total-1, 0) / pageSize * pageSize; p.Total == 0 {
				break
			}
			read(start)
		}
	}
	v, _ := w.start(r, "queue", func(snap snapshot) {
		g, _, ok := chosenGroup(r, snap)
		if !ok {
			return
		}
		ctx := w.forRoom(r.Context(), r, g)
		control := "http://" + g.Host + "/MediaServer/ContentDirectory/Control"
		check := queueCheck(g, w.h.known)
		if g.Lone { // a room on its own's tracks by Deck's own address too, which no Sonos room's queue holds
			check = moveCheck(check)
		}
		read = func(from int) {
			// A room may send fewer tracks than asked: SoPlay, with long descriptions.
			p, err = fullPage(ctx, from, pageSize, browsing(control, "Q:0", browseFilter,
				func(doc string) []entry { return parseDIDL(doc, check) }))
		}
		var wg sync.WaitGroup
		wg.Go(func() { isQueued, _ = queued(ctx, g) }) // beside the page: the one doesn't need the other
		read(start)
		wg.Wait()
		settle()
	})
	// The track that plays past the first page: its page, read once the room's reading told where it is, as that
	// reading goes beside the page's own. A read that fails says so, as the first page's would; one that finds the
	// queue shorter by then, its last page (settle).
	if i := v.Now.Index - 1; read != nil && !r.URL.Query().Has("start") && isQueued {
		if err == nil && i >= pageSize && i < p.Total {
			start = i / pageSize * pageSize
			read(start)
		}
		settle()
	}
	// Up a level, Now Playing, with its own way back if it had one; opened from another page (⌥⇧Q), back to that,
	// as Now Playing and Settings go.
	v.Title, v.Parent, v.Up = "Queue", "Now Playing", "/now"
	switch b := r.URL.Query().Get("back"); {
	case strings.HasPrefix(b, "/now"):
		v.Up = back(r)
	case b != "" && !strings.HasPrefix(b, "/queue"): // never back to itself
		v.Parent, v.Up, v.UpLabel = "", back(r), "Back"
	}
	v.Entries, v.Start, v.Count, v.Total, v.Rev = p.Entries, start, p.Total, p.Total, p.Update
	if err != nil {
		v.Problem = noAnswer(v.Group.Name, err)
	}
	if v.Plays = isQueued; !isQueued {
		v.Now.Index = 0 // it plays something else: no track of the queue is the one playing
	}
	w.pager(&v, r, start, p)
	w.render(rw, r, "queue", v)
}

// queueCheck vets the URLs in a queue: covers on the room's player or a device Deck found; a track's link as it is,
// as only the speaker plays it (a server's file, a shared folder's, a service's).
func queueCheck(g room, known func(string) bool) func(string) string {
	base := &url.URL{Scheme: "http", Host: g.Host, Path: "/"}
	return func(raw string) string {
		if !strings.HasPrefix(raw, "http") && !strings.HasPrefix(raw, "/") {
			return raw
		}
		if u := onDevice(base, raw); u != "" {
			return u
		}
		if u, err := url.Parse(raw); err == nil && u.Scheme == "http" && known(u.Host) {
			return u.String()
		}
		return ""
	}
}

// queueAdd puts an album's or playlist's tracks (id), or one track (id, in level, with track), in the room's queue
// as the ⋮ menu's choice says (how): Play all (replace: the queue emptied first), Play next, or Add to end of queue.
// A track's Play all is a tap on its row: its list (level, named list) plays, from it (its place n and id).
func (w *web) queueAdd(rw http.ResponseWriter, r *http.Request) {
	g, snap, ok := w.formGroup(rw, r)
	if !ok {
		return
	}
	how, id, level, title := r.FormValue("how"), r.FormValue("id"), r.FormValue("level"), r.FormValue("title")
	s := snap.server(r.FormValue("src"))
	if s == nil || s.Kind == kindFavorites || id == "" || !slices.Contains([]string{"next", "end", "replace"}, how) {
		http.Error(rw, "Bad form.", http.StatusBadRequest)
		return
	}
	if why := w.notLone(g, s); why != "" { // as a play: before its turn
		fail(rw, r, g.Name+" can't take it: "+why+".")
		return
	}
	if how == "replace" && r.FormValue("track") == "1" {
		r.Form.Set("id", level)
		r.Form.Set("t", r.FormValue("n")+" "+id)
		r.Form.Set("title", r.FormValue("list"))
		w.play(rw, r)
		return
	}
	wanted := always // Play next, Add to end of queue: in turn, but nothing stops them
	if how == "replace" {
		wanted = takeTurn(g) // as a play, as it's asked for: a newer one while the tracks load wins
	}
	ctx := w.forRoom(context.WithoutCancel(r.Context()), r, g) // the queue fills on after the answer
	if s.Kind == kindService && !g.Lone && r.FormValue("track") != "1" {
		// A service's album or playlist whole: by its own link, one request however long (containerOf).
		if uri, meta, ok := s.sv.container(id, title); ok {
			if err := queueContainer(ctx, g, uri, meta, how, "", 0, nil, wanted); err != nil {
				log.Printf("queue on %q: %v", g.Name, err)
				fail(rw, r, refused(g, "take", "it", err))
				return
			}
			w.played(rw, r, "")
			s.sv.relearn(ctx, g.Host)
			return
		}
	}
	read := func(container string) ([]entry, error) {
		if s.Kind == kindService {
			es, _, err := s.sv.tracks(ctx, snap.Player, container, 0)
			return es, err
		}
		es, _, err := allTracks(ctx, s, container, 0, w.h.known)
		return es, err
	}
	var tracks []entry
	var err error
	if r.FormValue("track") == "1" { // one track: as its level lists it, with its link and metadata
		n, _ := strconv.Atoi(r.FormValue("n"))
		order := orderOf(r, orderKind(s, level, "tracks"))
		tracks, err = w.oneTrack(ctx, s, snap.Player, level, id, n, sorts(s, level) && order != orderCustom, order == orderRecent)
		if err == nil && len(tracks) == 0 { // not where its row was (the level changed): among its first maxQueue
			var es []entry
			if es, err = read(level); err == nil {
				if i := slices.IndexFunc(es, func(e entry) bool { return e.ID == id }); i >= 0 {
					tracks = es[i : i+1]
				}
			}
		}
	} else {
		tracks, err = read(id)
	}
	if err != nil {
		log.Printf("queue %q: %v", s.Name, err)
		fail(rw, r, sourceNoAnswer(s, id, err))
		return
	}
	if len(tracks) == 0 {
		fail(rw, r, "Couldn't play "+cmp.Or(title, "that")+".")
		return
	}
	if how == "replace" {
		err = playTracks(ctx, g, tracks, -1, wanted) // the first, or with shuffle on a random one
	} else {
		err = queueTracks(ctx, g, tracks, how, wanted)
	}
	if err != nil {
		log.Printf("queue on %q: %v", g.Name, err)
		fail(rw, r, refused(g, "take", "it", err))
		return
	}
	w.played(rw, r, "")
}

// clearQueue empties the room's queue, as Clear queue asks once confirmed. As a play, it takes the room's turn: a
// queue still filling stops, and a play or clear made elsewhere meanwhile, arriving first, isn't undone by this one.
func (w *web) clearQueue(rw http.ResponseWriter, r *http.Request) {
	g, _, ok := w.formGroup(rw, r)
	if !ok {
		return
	}
	if !w.queueAsShown(rw, r, g) { // before its turn: refused, it stops no fill under way
		return
	}
	wanted := takeTurn(g)
	fs := fillOf(g)
	fs.mu.Lock()
	var err error
	// Again under the queue's lock, right before: a change of Deck's own meanwhile is caught too, and a speaker that
	// doesn't answer refuses it, as before its turn. A play asked for after it goes instead, also one that took its
	// turn during that read.
	if wanted() && !w.queueAsShown(rw, r, g) {
		fs.mu.Unlock()
		return
	}
	if wanted() {
		_, err = avt(r.Context(), g.Host, "RemoveAllTracksFromQueue", "")
	}
	fs.mu.Unlock()
	if err != nil {
		log.Printf("clear queue on %q: %v", g.Name, err)
		fail(rw, r, g.Name+" didn't clear the queue: "+err.Error()+".")
		return
	}
	w.played(rw, r, "")
}

// unqueue removes queue track n (from 1), that one alone, as its row's ⊖ asks: by its place, with the queue's change
// counter (rev) as the page read it, so the speaker refuses it when the queue changed meanwhile and another track
// is at that place now, rather than taking that one.
func (w *web) unqueue(rw http.ResponseWriter, r *http.Request) {
	g, _, ok := w.formGroup(rw, r)
	if !ok {
		return
	}
	n, err := strconv.Atoi(r.FormValue("n"))
	rev, revErr := strconv.ParseUint(r.FormValue("rev"), 10, 32)
	if err != nil || n < 1 || revErr != nil || rev < 1 {
		http.Error(rw, "Bad form.", http.StatusBadRequest)
		return
	}
	// A room on its own (SoPlay) removes by the place alone, its UpdateID passed over: Deck checks the queue first.
	if g.Lone && !w.queueAsShown(rw, r, g) {
		return
	}
	if _, err := avt(r.Context(), g.Host, "RemoveTrackFromQueue", "<ObjectID>Q:0/"+strconv.Itoa(n)+
		"</ObjectID><UpdateID>"+strconv.FormatUint(rev, 10)+"</UpdateID>"); err != nil {
		log.Printf("remove queue track %d on %q: %v", n, g.Name, err)
		msg := noAnswer(g.Name, err)
		if upnpCode(err) > 0 {
			msg = "The queue changed meanwhile; here it is as it is now."
		}
		fail(rw, r, msg)
		return
	}
	w.played(rw, r, "")
}

// jumpTo plays queue position n (from 1), as long as the queue is as its page showed it (queueAsShown).
func (w *web) jumpTo(rw http.ResponseWriter, r *http.Request) {
	g, _, ok := w.formGroup(rw, r)
	if !ok {
		return
	}
	n, err := strconv.Atoi(r.FormValue("n"))
	if err != nil || n < 1 {
		http.Error(rw, "Bad form.", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	var isQueued bool
	var queuedErr error
	var wg sync.WaitGroup
	wg.Go(func() { isQueued, queuedErr = queued(ctx, g) }) // beside the check: the one doesn't need the other
	shown := w.queueAsShown(rw, r, g)
	wg.Wait()
	if !shown {
		return
	}
	err = queuedErr
	if err == nil {
		err = jump(ctx, g, n, isQueued)
	}
	if err != nil {
		fail(rw, r, noAnswer(g.Name, err))
		return
	}
	w.played(rw, r, "e"+strconv.Itoa(n-1))
}

// queueAsShown: the room's queue is as the form's page showed it, by its change counter (rev), so a jump or a clear
// acts on the queue the page showed, not one changed since; else it says so, and its page shows the queue as it is.
// A form without it, or with one that isn't a number, is refused: every page sends it. Checked right before the
// command: no check can be one with it, as another controller may change the queue between them. A jump doesn't
// wait for a fill under way (the queue's lock): it changes nothing in the queue, and would wait seconds for a long
// list.
func (w *web) queueAsShown(rw http.ResponseWriter, r *http.Request, g room) bool {
	rev, err := strconv.ParseUint(r.FormValue("rev"), 10, 32)
	if err != nil {
		fail(rw, r, "The queue couldn't be checked; here it is as it is now.")
		return false
	}
	now, err := queueRev(r.Context(), g)
	switch {
	case err != nil:
		fail(rw, r, noAnswer(g.Name, err))
		return false
	case now != rev:
		fail(rw, r, "The queue changed meanwhile; here it is as it is now.")
		return false
	}
	return true
}

// queueRev is the room's queue's change counter (its UpdateID) as the speaker has it now.
func queueRev(ctx context.Context, g room) (uint64, error) {
	p, err := browse(ctx, "http://"+g.Host+"/MediaServer/ContentDirectory/Control", "Q:0", browseFilter, 0, 1,
		func(string) []entry { return nil })
	if err != nil {
		return 0, err
	}
	rev, err := strconv.ParseUint(p.Update, 10, 32)
	if err != nil {
		return 0, errors.New("no valid queue version in the speaker's reply")
	}
	return rev, nil
}

// oneTrack is track id of level where its row showed it (entryAt). None when it isn't there now, or can't play.
func (w *web) oneTrack(ctx context.Context, s *server, host, level, id string, n int, sorted, recent bool) ([]entry, error) {
	e, err := w.entryAt(ctx, s, host, level, id, n, sorted, recent)
	if err != nil || e == nil || !e.Playable() {
		return nil, err
	}
	return []entry{*e}, nil
}

// entryAt is entry id of level where its row showed it, at place n of the level: read there, one entry, or, for a
// level in another order than the service's (a sorted service level, sorted), found in the whole level, in its last
// part where it is Recently added (recent). nil when it isn't there now.
func (w *web) entryAt(ctx context.Context, s *server, host, level, id string, n int, sorted, recent bool) (*entry, error) {
	var es []entry
	var err error
	switch {
	case s.Kind == kindService && sorted:
		es, err = s.sv.allKept(ctx, host, level, recent)
	case s.Kind == kindService:
		var p page
		p, err = s.sv.browse(ctx, host, level, max(n, 0), 1)
		es = p.Entries
	default:
		var p page
		p, err = browse(ctx, s.Control, level, browseFilter, max(n, 0), 1, parseFunc(s, w.h.known))
		es = p.Entries
	}
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(es, func(e entry) bool { return e.ID == id }); i >= 0 {
		return &es[i], nil
	}
	return nil, nil
}
