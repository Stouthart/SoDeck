package main

import (
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"log"
	"maps"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxDevices = 32 // per search: a device answering with endless addresses can't start endless reads
	maxRoomID  = 100
	// maxTitles: containers' titles remembered for the trail; past it, all are forgotten and learned anew.
	maxTitles = 10000
	rescanAge = 5 * time.Minute  // the rooms and servers are searched for again after this
	topoAge   = 10 * time.Second // a page reads the grouping again after this, as it may change elsewhere,
	topoSafe  = time.Minute      // or after this while the household's player tells of each change (events.go)
	// retryFirst: after a search that found no household, the next comes this soon, then each twice as late as the one
	// before, up to rescanAge (nextSearch): a router that has only just started is found within seconds.
	retryFirst = 10 * time.Second
	// sourceGrace: a source a search doesn't find stays listed this long, from the first search that missed it
	// (keepSources): one answer lost on a weak link doesn't send it, and its pages, away.
	sourceGrace = 10 * time.Minute
)

// sourceKind is what a source in the sidebar browses.
type sourceKind int

const (
	kindServer sourceKind = iota
	kindLibrary
	kindFavorites
	kindService
)

// server is a source to browse: a UPnP media server, or the household's music library or favorites, which a player
// serves. Slug is its address in Deck, as /minimserver.
type server struct {
	Slug, Name, Detail string
	Kind               sourceKind
	Host, Control      string
	Icon               string
	UDN                string
	own                string        // the name the device gives itself, which Name is numbered from (nameServers)
	sv                 *musicService // a music service's own
	lf                 *localFavs    // Deck's own favorites, which Favorites always is (localfav.go)
	sonos              *server       // with lf: the speakers' favorites it's kept in step with; nil with no speaker
}

// base is the name the device gives itself.
func (s *server) base() string { return cmp.Or(s.own, s.Name) }

// key tells a source from another from one search to the next: the library is one, a server is its device's UDN, or
// its control address without one (two servers can share an IP, each at its own port).
func (s *server) key() string {
	if s.Kind == kindLibrary {
		return "library"
	}
	return cmp.Or(s.UDN, "at "+cmp.Or(s.Control, s.Host))
}

// repoint is s at the player at host, as a copy: a page may hold s still. Every player serves the household's
// favorites and library the same way, at the same path.
func repoint(s *server, host string) *server {
	if s == nil {
		return nil
	}
	c := *s
	c.Host = host
	if u, err := url.Parse(s.Control); err == nil {
		u.Host = host
		c.Control = u.String()
	}
	return &c
}

// check is the URL check for the server's entries.
func (s *server) check() func(string) string {
	if s.Kind == kindLibrary {
		return onLibrary(s.Control)
	}
	return onHost(ipOf(s.Host))
}

// household is what Deck knows of the home network: the rooms, the servers, the players' models. A search runs at
// start, every rescanAge (sooner while none found the household, nextSearch), and on Search again; a page has the
// grouping read again when it's older than topoAge, or when the household's player told of a change (regrouped), and
// waits for that a while (snapshot).
type household struct {
	mu        sync.RWMutex
	topo      topology
	topoAt    time.Time
	topoBusy  chan struct{}        // while a read of the grouping is under way: closed when done, which others wait for
	topoTold  bool                 // the household's player told of a change since the read under way began: read again
	topoReads uint64               // the reads of the grouping begun (rereadLocked)
	update    bool                 // Sonos offers a software update a room's player doesn't run yet (readUpdate)
	updating  atomic.Bool          // while readUpdate asks
	player    string               // a player's "ip:port", to read the grouping from
	lone      []room               // the SoPlay players found: rooms beside the household's, never grouped
	silent    map[string]time.Time // a room on its own, by id → when its reads in a row that went unanswered began (heard)
	models    map[string]string    // a room's model by its id
	servers   []*server            // the UPnP servers, then the music library
	missed    map[string]time.Time // a source a search didn't find, by key → when the searches in a row that missed it began
	favorites *server              // nil without a player
	scanned   time.Time
	scanStart time.Time     // when the last search began, even if it is still running
	ready     chan struct{} // closed once the first search is done

	scanMu  sync.Mutex // one search at a time
	titleMu sync.Mutex
	titles  map[string]node // a source's slug, NUL, a container's id → what browsing has seen, for the trail (titleMu)
	favs    favs            // what the heart knows of the favorites
	svc     services        // the music services' names
	svcs    []*musicService // the music services, each a source while linked

	// moved, when set, is told when the household is read from another player (events.go follows it); evented says
	// whether that player tells of each change to the grouping, so a page needn't read it as often (topoSafe). Both
	// are called under h.mu.
	moved   func()
	evented func(player string) bool
}

// speakers are the household's rooms' own players, by address: each serves the household's library and its covers.
func (h *household) speakers() []string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]string, 0, len(h.topo.Rooms))
	for _, r := range h.topo.Rooms {
		if r.Own != "" && !slices.Contains(out, r.Own) {
			out = append(out, r.Own)
		}
	}
	return out
}

// node is a container's title and parent, as a Browse listed it.
type node struct{ title, parent string }

func newHousehold() *household {
	return &household{models: map[string]string{}, silent: map[string]time.Time{}, missed: map[string]time.Time{},
		ready: make(chan struct{})}
}

// loneGrace: how long a room on its own may go unanswered, its app closed or its device off the network, before it
// counts as gone: long enough to install the app on the device again and turn it on, when it is back with no search,
// and for a device that leaves Wi-Fi to sign in again, as an Android tablet does every 12 hours, off for a minute
// while its music plays on from what it holds.
const loneGrace = 3 * time.Minute

// heard notes how a read of g went, for a room on its own: err is nil, or why it didn't answer. Such a room leaves
// the rooms by itself, where a speaker's household tells of its own: after loneGrace of reads in a row that went
// unanswered, a closed port or silence alike. Meanwhile it stays, failing, and an answer ends the wait. An error it
// sent itself is an answer, and a read the page gave up says nothing. A room that went is back at the next search
// that finds it; its pages come anew, with the rooms there are (liveState.Gone).
func (h *household) heard(g room, err error) {
	if !g.Lone || errors.Is(err, context.Canceled) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !slices.ContainsFunc(h.lone, func(r room) bool { return r.ID == g.ID && r.Own == g.Own }) {
		return // A read from before the room moved or left says nothing about the room now.
	}
	if _, answered := errors.AsType[*statusError](err); err == nil || answered {
		delete(h.silent, g.ID)
		return
	}
	first, waiting := h.silent[g.ID]
	if !waiting {
		h.silent[g.ID] = time.Now()
		return
	}
	if time.Since(first) < loneGrace {
		return
	}
	delete(h.silent, g.ID)
	kept := make([]room, 0, len(h.lone)) // a new list: a page may still hold the one before
	for _, r := range h.lone {
		if r.ID != g.ID {
			kept = append(kept, r)
		}
	}
	if len(kept) < len(h.lone) {
		h.lone = kept
		log.Printf("%q is off: %v", g.Name, err)
	}
}

// withWaiting is the rooms a search found, and with them those on their own held that it didn't find, for less than
// loneGrace: their app is being installed again, and a search before it is on again must not send them away. A room
// the search is the first to miss starts its wait there, as a read of it that failed would; one that has waited
// longer than loneGrace is let go. silent is changed: it holds when each wait began.
func withWaiting(found, held []room, silent map[string]time.Time) []room {
	out := found
	for _, r := range held {
		if slices.ContainsFunc(found, func(f room) bool { return f.ID == r.ID || r.Own != "" && f.Own == r.Own }) {
			delete(silent, r.ID)
			continue
		}
		since, waiting := silent[r.ID]
		if !waiting {
			silent[r.ID] = time.Now()
		} else if time.Since(since) >= loneGrace {
			delete(silent, r.ID)
			continue
		}
		out = append(out[:len(out):len(out)], r)
	}
	return out
}

// run searches at once and then every rescanAge until ctx is done; after a search that found no household, sooner
// (nextSearch).
func (h *household) run(ctx context.Context) {
	missed := 0 // the searches in a row that found no household
	for {
		if h.scan(ctx) {
			missed = 0
		} else {
			missed++
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(nextSearch(missed)):
		}
	}
}

// hearAnnouncements lists SoPlay rooms as they announce themselves (ssdpListen), coming up or going (announced), and
// has the pages that follow a room read it then, so a page's rooms show the change at once, not at the next search.
// One announcement at a time; a few more rooms wait, the last notice for each address alone. A search still finds
// a room whose announcements didn't get through.
func hearAnnouncements(ctx context.Context, h *household, l *live) {
	notes := newNoticeInbox(8)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case key := <-notes.ready:
				if h.announced(ctx, notes.take(key)) {
					l.heardAll(eventPause)
				}
			}
		}
	}()
	ssdpListen(ctx, []string{stSoLite}, func(n ssdpNotice) {
		if n.player() != "" {
			notes.offer(n)
		}
	})
}

// announced checks an arrival against the room at its own address, then applies it after any search under way.
// A goodbye applies only to that room at that address. Neither holds up a search with network reads.
func (h *household) announced(ctx context.Context, n ssdpNotice) bool {
	host := n.player()
	if host == "" || n.id == "" || ctx.Err() != nil {
		return false
	}
	var r room
	var models map[string]string
	probeAt := time.Now()
	if n.alive {
		h.mu.RLock()
		admit := h.admitRoom(n.id, host, false)
		h.mu.RUnlock()
		if !admit {
			return false
		}
		rctx, cancel := context.WithTimeout(ctx, lanDeadline)
		defer cancel()
		var err error
		r, err = readLone(rctx, host)
		if err != nil {
			log.Printf("no room from %s: %v", host, err)
			return false
		}
		if r.ID != n.id {
			return false
		}
		models = h.readModels(rctx, topology{Rooms: []room{r}})
	}
	h.scanMu.Lock()
	defer h.scanMu.Unlock()
	if ctx.Err() != nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !n.alive {
		i := slices.IndexFunc(h.lone, func(r room) bool { return r.ID == n.id && r.Own == host })
		if i < 0 {
			return false
		}
		log.Printf("%q is off: it said so", h.lone[i].Name)
		h.keepAnnounced(slices.Delete(slices.Clone(h.lone), i, i+1), nil)
		return true
	}
	if !h.admitRoom(n.id, host, h.scanStart.After(probeAt)) {
		return false
	}
	lone := make([]room, 0, len(h.lone)+1)
	for _, o := range h.lone {
		if o.ID != r.ID && o.Own != r.Own {
			lone = append(lone, o)
		}
	}
	lone = append(lone, r)
	slices.SortFunc(lone, func(a, b room) int { return cmp.Compare(a.Own, b.Own) }) // as a search orders them
	h.keepAnnounced(lone, models)
	delete(h.silent, r.ID)
	log.Printf("%q is on: it said so", r.Name)
	return true
}

// Under h.mu. A change can replace a room at capacity, but must not displace a healthy room found by a search
// that began after the announcement's probe began.
func (h *household) admitRoom(id, host string, newerSearch bool) bool {
	replaces := false
	for _, r := range h.lone {
		if r.ID != id && r.Own != host {
			continue
		}
		replaces = true
		if _, waiting := h.silent[r.ID]; !waiting && (newerSearch || r.ID == id && r.Own == host) {
			return false
		}
	}
	return replaces || len(h.lone) < maxDevices
}

// keepAnnounced puts the new room list and models in place without changing what a page may still hold. Under h.mu.
func (h *household) keepAnnounced(lone []room, learned map[string]string) {
	models := make(map[string]string, len(h.models))
	maps.Copy(models, h.models)
	for _, r := range h.lone {
		if slices.ContainsFunc(lone, func(o room) bool { return o.ID == r.ID }) {
			continue
		}
		delete(h.silent, r.ID)
		if _, inHouse := h.topo.GroupOf[r.ID]; !inHouse {
			delete(models, r.ID)
		}
	}
	maps.Copy(models, learned)
	h.lone, h.models = lone, models
}

// nextSearch is how long to wait after a search, when missed searches in a row found no household: rescanAge after one
// that did, else retryFirst, twice as long for each search more, up to rescanAge.
func nextSearch(missed int) time.Duration {
	if missed <= 0 {
		return rescanAge
	}
	d := retryFirst
	for i := 1; i < missed && d < rescanAge; i++ {
		d *= 2
	}
	return min(d, rescanAge)
}

// searched waits for the first search to end, however long it takes: false when ctx ends first. One that has ended
// counts, also with ctx ended meanwhile.
func (h *household) searched(ctx context.Context) bool {
	select {
	case <-h.ready:
		return true
	default:
	}
	select {
	case <-h.ready:
		return true
	case <-ctx.Done():
		return false
	}
}

// wait waits for the first search, up to d: a page asked for right after the start shows what it found.
func (h *household) wait(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-h.ready:
	case <-t.C:
	case <-ctx.Done():
	}
}

// scan searches for Sonos players, SoPlay rooms, and media servers, as Deck does by itself: a room on its own that
// isn't answering, and isn't found, is kept for the wait it has (loneGrace), and a source for sourceGrace. The Sonos
// household comes from the player that answers first; the independent rooms and server descriptions are read side by
// side. It tells whether a household was found.
func (h *household) scan(ctx context.Context) bool { return h.search(ctx, true) }

// searchAsked is the search a person asked for, with Search again: what it doesn't find is gone, a room on its own that
// isn't answering too, however short a time it has been silent, and a source.
func (h *household) searchAsked(ctx context.Context) { h.search(ctx, false) }

func (h *household) search(ctx context.Context, keepWaiting bool) bool {
	h.scanMu.Lock()
	defer h.scanMu.Unlock()
	start := time.Now()
	h.mu.Lock()
	h.scanStart = start
	h.mu.Unlock()
	var mu sync.Mutex
	seen := map[string]bool{}
	var players []string
	var lone []room
	var servers []*server
	var wg sync.WaitGroup
	err := ssdpSearch(ctx, ssdpWait, []string{stZonePlayer, stMediaServer, stSoLite}, func(a ssdpAnswer) {
		mu.Lock()
		defer mu.Unlock()
		key := a.st + " " + a.location // a player answers as a media server too, at the same address
		host := hostOf(a.location)
		if a.st == stSoLite {
			if !isPlayer(host) {
				return
			}
			key = a.st + " " + host // the topology query uses just this address
		}
		if seen[key] || len(seen) >= maxDevices {
			return
		}
		seen[key] = true
		if a.st == stZonePlayer {
			if isPlayer(host) {
				players = append(players, a.location)
			}
			return
		}
		if a.st == stSoLite {
			wg.Go(func() {
				r, err := readLone(ctx, host)
				if err != nil {
					log.Printf("no room from %s: %v", host, err)
					return
				}
				mu.Lock()
				lone = append(lone, r)
				mu.Unlock()
			})
			return
		}
		if strings.HasPrefix(a.usn, "uuid:RINCON_") { // a player's own library comes with the household below
			return
		}
		wg.Go(func() {
			dv, ok, err := readDevice(ctx, a.location)
			if err != nil {
				log.Printf("no server at %s: %v", a.location, err)
			}
			if !ok {
				return
			}
			mu.Lock()
			servers = append(servers, &server{Name: dv.Name, Kind: kindServer, Host: dv.Host, Control: dv.Control,
				Icon: dv.Icon, UDN: dv.UDN, Detail: ipOf(dv.Host)})
			mu.Unlock()
		})
	})
	if err != nil {
		log.Printf("search failed: %v", err)
	}
	house := h.readHouse(ctx, players)
	wg.Wait()
	slices.SortFunc(lone, func(a, b room) int { return cmp.Compare(a.Own, b.Own) }) // stable choice for duplicate ids
	models := h.readModels(ctx, house.topo.with(lone))
	if house.library != nil {
		servers = append(servers, house.library)
	}

	n := h.commit(house, lone, servers, models, keepWaiting)
	select {
	case <-h.ready:
	default:
		close(h.ready)
	}
	h.readUpdate(ctx)
	log.Printf("found %d rooms and %d sources in %v", len(house.topo.Rooms)+len(lone), n,
		time.Since(start).Round(time.Millisecond))
	return house.player != ""
}

// commit keeps what a search found, and tells how many sources are listed. Its grouping only when none newer was kept
// meanwhile (a regrouping seen through, a read for a page), as old as it is; with it the player it came from, and that
// player's favorites: a search by itself whose player's description didn't come keeps the favorites, at that player.
// One no speaker answered drops the speakers, their rooms and favorites, as a source missed (keepSources).
// The library is the one the favorites' player serves (repointLibrary).
func (h *household) commit(house houseRead, lone []room, servers []*server, models map[string]string,
	keepWaiting bool) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	took := house.player != "" && !house.at.Before(h.topoAt)
	switch {
	case house.player != "":
		delete(h.missed, favsMissed)
	case h.favorites != nil || h.player != "":
		// No speaker answered, not even the one before: the speakers go as a source does (keepSources), their rooms and
		// their favorites with them, and Favorites is Deck's own (localfav.go). A search after asks none of them, and a
		// page waits for none.
		since, waiting := h.missed[favsMissed]
		switch {
		case !keepWaiting || waiting && time.Since(since) >= sourceGrace:
			h.favorites, h.player, h.topo = nil, "", topology{}
			h.tellMoved()
			delete(h.missed, favsMissed)
		case !waiting:
			h.missed[favsMissed] = time.Now()
		}
	}
	if took {
		if keepWaiting && house.favorites == nil {
			house.favorites = repoint(h.favorites, house.player)
		}
		moved := house.player != h.player
		h.topo, h.topoAt, h.player, h.favorites = house.topo, house.at, house.player, house.favorites
		if moved {
			h.tellMoved()
		}
	}
	for _, r := range lone {
		delete(h.silent, r.ID) // found: it answered, whatever its reads said before
	}
	if keepWaiting {
		lone = withWaiting(lone, h.lone, h.silent)
	} else {
		clear(h.silent) // what a person asked to search for again starts over: nothing waits
	}
	h.lone = lone
	h.servers = keepSources(servers, h.servers, h.missed, keepWaiting)
	repointLibrary(h.servers, h.player, h.favorites)
	if !took { // the grouping kept isn't this search's: its rooms keep their models
		for _, r := range h.topo.Rooms {
			if m, ok := h.models[r.ID]; ok && models[r.ID] == "" {
				models[r.ID] = m
			}
		}
	}
	h.models = models
	h.scanned = time.Now()
	return len(h.servers)
}

// houseRead is the Sonos household as one player gave it: its grouping, when that was read, the player, and the
// household's favorites and Music library, which that player serves.
type houseRead struct {
	at        time.Time
	topo      topology
	player    string
	library   *server
	favorites *server
}

// readHouse reads the household from whichever player answers first: the one used before, alone for pageWait (a
// healthy one stays, with the favorites it keeps), then the players the search found (by their descriptions'
// addresses) and the rooms known as well; without one used before, all at once. The empty houseRead: none answered.
// The player that gave the grouping is asked for its description, and its library.
func (h *household) readHouse(ctx context.Context, found []string) houseRead {
	h.mu.RLock()
	master := h.player
	h.mu.RUnlock()
	locs := map[string]string{} // a player's description's address, by the player
	var others []string
	for _, loc := range found {
		host := hostOf(loc)
		if _, dup := locs[host]; !dup {
			locs[host] = loc
			others = append(others, host)
		}
	}
	for _, host := range h.speakers() { // an answer to the search may have been lost: its room is known
		if _, dup := locs[host]; !dup {
			locs[host] = "http://" + host + "/xml/device_description.xml"
			others = append(others, host)
		}
	}
	if master == "" && len(others) == 0 {
		return houseRead{}
	}
	asked := time.Now() // what the grouping is as old as: one kept after this, as a regrouping's, is newer
	t, host, err := fastest(ctx, master, others, pageWait)
	if err != nil {
		n := len(others)
		if master != "" && !slices.Contains(others, master) {
			n++
		}
		log.Printf("no rooms from %d players: %v", n, err)
		return houseRead{}
	}
	house := houseRead{at: asked, topo: t, player: host}
	loc := cmp.Or(locs[host], "http://"+host+"/xml/device_description.xml")
	dv, ok, err := readDevice(ctx, loc)
	if err != nil {
		log.Printf("no description from %s: %v", host, err)
	}
	if !ok {
		return house
	}
	house.favorites = &server{Slug: "", Name: "Favorites", Kind: kindFavorites, Host: dv.Host, Control: dv.Control,
		UDN: dv.UDN}
	lib := &server{Name: "Music library", Kind: kindLibrary, Host: dv.Host, Control: dv.Control, UDN: dv.UDN}
	// Listed only with a shared folder; its detail line is their names.
	if p, err := fullPage(ctx, 0, 20, browsing(lib.Control, "S:", browseFilter, parseFunc(lib, nil))); err == nil &&
		len(p.Entries) > 0 {
		names := make([]string, len(p.Entries))
		for i, e := range p.Entries {
			names[i] = e.Title
		}
		lib.Detail = strings.Join(names, " · ")
		house.library = lib
	}
	return house
}

var errNoRooms = errors.New("no rooms")

// errNotARoom: the player that answered isn't one of the rooms it names, as a Sub, a surround or a Boost: none of them
// plays, and the rooms it names may all be off. Its household is no speaker's.
var errNotARoom = errors.New("not a room")

// favsMissed is the speakers' favorites' key in household.missed, apart from any source's (server.key).
const favsMissed = "sonos favorites"

// answer is a player's grouping, as it gave it, or why it gave none.
type answer struct {
	t    topology
	host string
	err  error
}

// fastest reads the household from the player that answers first with rooms: first, alone for head; then, when head
// has passed or first didn't give rooms, with the others, all at once (maxDevices of them at most). The reads that
// are left are given up once one has answered, and the player that did comes back with its grouping.
func fastest(ctx context.Context, first string, others []string, head time.Duration) (topology, string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	asked := map[string]bool{"": true, first: true} // each player once
	others = slices.DeleteFunc(slices.Clone(others), func(h string) bool {
		dup := asked[h]
		asked[h] = true
		return dup
	})
	others = others[:min(len(others), maxDevices)]
	res := make(chan answer, len(others)+1)
	pending := 0
	ask := func(host string) {
		pending++
		go func() {
			t, err := readTopology(ctx, host)
			switch {
			case err != nil:
			case len(t.Groups) == 0:
				err = errNoRooms
			case !slices.ContainsFunc(t.Rooms, func(r room) bool { return r.Own == host }):
				err = errNotARoom
			}
			res <- answer{t, host, err}
		}()
	}
	rest := func() {
		for _, host := range others {
			ask(host)
		}
		others = nil
	}
	var late <-chan time.Time
	if first != "" {
		ask(first)
	}
	if first == "" || head <= 0 {
		rest()
	} else {
		t := time.NewTimer(head)
		defer t.Stop()
		late = t.C
	}
	err := errors.New("no player to ask")
	for pending > 0 {
		select {
		case a := <-res:
			pending--
			if a.err == nil {
				return a.t, a.host, nil
			}
			err = a.err
			rest() // the first gave none: ask the others
		case <-late:
			late = nil
			rest()
		}
	}
	return topology{}, "", err
}

// keepSources is the sources after a search: those it found, and those it didn't while they've been missed for less
// than sourceGrace (missed holds when each was first), as a source whose answer was lost on a weak link: it stays
// listed, and its pages with it. One found again ends its wait, and with keepWaiting false, a search a person asked for,
// what isn't found is gone. In the order of their names, the library last, and named (nameServers): a source kept is a
// copy, which keeps its name and address as long as the same are found with it.
func keepSources(found, held []*server, missed map[string]time.Time, keepWaiting bool) []*server {
	out := slices.Clone(found)
	here := map[string]bool{}
	for _, s := range found {
		here[s.key()] = true
		delete(missed, s.key())
	}
	for _, s := range held {
		k := s.key()
		if here[k] {
			continue
		}
		if !keepWaiting {
			delete(missed, k)
			continue
		}
		if since, waiting := missed[k]; !waiting {
			missed[k] = time.Now()
		} else if time.Since(since) >= sourceGrace {
			delete(missed, k)
			continue
		}
		c := *s
		out = append(out, &c)
	}
	slices.SortFunc(out, func(a, b *server) int { // the same order each search
		return cmp.Or(cmp.Compare(boolInt(a.Kind == kindLibrary), boolInt(b.Kind == kindLibrary)),
			strings.Compare(a.base(), b.base()), strings.Compare(a.Host, b.Host))
	})
	nameServers(out)
	return out
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// readLone accepts only one room at the same address that answered the search.
func readLone(ctx context.Context, host string) (room, error) {
	t, err := readTopology(ctx, host)
	if err != nil {
		return room{}, err
	}
	if len(t.Groups) != 1 || len(t.Rooms) != 1 || t.Rooms[0].Own != host ||
		t.Rooms[0].ID == "" {
		return room{}, errors.New("expected one room with an id at its own address")
	}
	return t.Rooms[0], nil
}

// nameServers gives servers their names and addresses: two of the same name are numbered, MinimServer and
// MinimServer 2 (in the order of their addresses), so a phone's chips tell them apart; and each an address of its
// own that no page of Deck's has.
func nameServers(servers []*server) {
	slugs := map[string]bool{"": true, "now": true, "rooms": true, "settings": true, "art": true, "file": true, "static": true,
		"room": true, "refresh": true, "view": true, "queue": true, "logo": true, "events": true, "spotify": true, "qobuz": true}
	seen := map[string]int{}
	for _, s := range servers {
		s.own = s.base()
		s.Name = s.own
		if seen[s.own]++; seen[s.own] > 1 {
			s.Name += " " + strconv.Itoa(seen[s.own])
		}
		s.Slug = slug(s.Name)
		for n := 2; slugs[s.Slug]; n++ {
			s.Slug = slug(s.Name) + "-" + strconv.Itoa(n)
		}
		slugs[s.Slug] = true
	}
}

// readModels reads every room's model side by side, keeping those known already.
func (h *household) readModels(ctx context.Context, t topology) map[string]string {
	h.mu.RLock()
	known := h.models
	h.mu.RUnlock()
	out := make(map[string]string, len(t.Rooms))
	var mu sync.Mutex // out: a room read below may write while this loop still does
	var wg sync.WaitGroup
	for _, r := range t.Rooms {
		if m, ok := known[r.ID]; ok {
			mu.Lock()
			out[r.ID] = m
			mu.Unlock()
			continue
		}
		wg.Go(func() {
			m, err := readModel(ctx, r.Own)
			if err != nil {
				return
			}
			mu.Lock()
			out[r.ID] = m
			mu.Unlock()
		})
	}
	wg.Wait()
	return out
}

// setTopo keeps t, the grouping as asked for at asked, unless one asked for later was kept meanwhile.
func (h *household) setTopo(t topology, asked time.Time) {
	h.mu.Lock()
	if !asked.Before(h.topoAt) {
		h.topo, h.topoAt = t, asked
	}
	h.mu.Unlock()
}

// tellMoved tells moved, when set, that the household is read from another player. Under h.mu.
func (h *household) tellMoved() {
	if h.moved != nil {
		h.moved()
	}
}

// reread reads the grouping from the player it's read from (master) and, when that one hasn't answered within
// pageWait or gives none, from the other players too: the first that answers is the one it's read from from then on
// (switchTo). It's kept unless a grouping asked for after it was kept meanwhile, as a search's or a regrouping seen
// through: each is as old as when it was asked for. Those waiting for it (topoBusy) are let go when it's done.
func (h *household) reread(master string) {
	ctx, cancel := context.WithTimeout(context.Background(), lanDeadline)
	defer cancel()
	asked := time.Now()
	t, host, err := fastest(ctx, master, h.speakers(), pageWait)
	h.mu.Lock()
	if err == nil && !asked.Before(h.topoAt) {
		h.topo, h.topoAt = t, asked
		if host != h.player {
			h.switchTo(host)
		}
	}
	close(h.topoBusy)
	h.topoBusy = nil
	h.mu.Unlock()
}

// rereadLocked starts a read of the grouping, which those asking meanwhile wait for: done when the channel closes.
// Under h.mu, with no read under way.
func (h *household) rereadLocked() chan struct{} {
	h.topoBusy, h.topoTold = make(chan struct{}), false
	h.topoReads++
	go h.reread(h.player)
	return h.topoBusy
}

// regrouped: the household's player told of a change to the grouping, or to what goes with it (events.go). It's read
// again at once, and regrouped returns when a read begun after the change is done, or ctx ends: one under way may
// have begun before it, so another follows (topoTold), unless a page's began meanwhile.
func (h *household) regrouped(ctx context.Context) {
	h.mu.Lock()
	need := h.topoReads + 1 // a read begun from now on sees the change
	for {
		if h.player == "" {
			h.mu.Unlock()
			return
		}
		busy := h.topoBusy
		switch {
		case busy == nil && h.topoReads >= need:
			h.mu.Unlock()
			return
		case busy == nil:
			busy = h.rereadLocked()
		case h.topoReads < need:
			h.topoTold = true
		}
		h.mu.Unlock()
		select {
		case <-busy:
		case <-ctx.Done():
			return
		}
		h.mu.Lock()
	}
}

// groupsKey is the grouping as kept now, in short (topology.groupsKey).
func (h *household) groupsKey() string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.topo.groupsKey()
}

// favoritesMoved: the household's player told of a change that may be to the favorites (events.go). Their change
// counter is asked again, and they're read again when it moved: whether it did, or couldn't be asked.
func (h *household) favoritesMoved(ctx context.Context) bool {
	h.mu.RLock()
	s := h.favorites
	h.mu.RUnlock()
	if s == nil {
		return false
	}
	before := h.favs.revision()
	h.favs.stale()
	_, rev, ok := h.favs.lookup(ctx, s, false)
	return !ok || rev != before
}

// readUpdate asks the household's player whether Sonos offers a software update that a room's player doesn't run
// yet, from what the player knows already (CachedOnly: it asks Sonos nothing for this): after every search, and when
// the player tells of a change (events.go). One read at a time; one that fails keeps what was known.
func (h *household) readUpdate(ctx context.Context) {
	if !h.updating.CompareAndSwap(false, true) {
		return
	}
	defer h.updating.Store(false)
	h.mu.RLock()
	player, rooms := h.player, h.topo.Rooms
	h.mu.RUnlock()
	own := "" // the player's own version: the call wants one
	for _, r := range rooms {
		if r.Own == player {
			own = r.Version
		}
	}
	if own == "" {
		return
	}
	out, err := soap(ctx, "http://"+player+"/ZoneGroupTopology/Control", "ZoneGroupTopology", "CheckForUpdate",
		"<UpdateType>Software</UpdateType><CachedOnly>1</CachedOnly><Version>"+esc(own)+"</Version>", "UpdateItem")
	if err != nil {
		return
	}
	offered, ok := updateVersion(out[0])
	if !ok {
		return
	}
	waiting := offered != "" && slices.ContainsFunc(rooms, func(r room) bool { return r.Version != "" && r.Version != offered })
	h.mu.Lock()
	h.update = waiting
	h.mu.Unlock()
}

// updateVersion is the version an UpdateItem offers, as <UpdateItem … Version="98.1-83231" …/>: "" for none.
func updateVersion(item string) (string, bool) {
	if item == "" {
		return "", true
	}
	if !plainText(item) {
		return "", false
	}
	d := newXML(strings.NewReader(item))
	for {
		tok, err := d.Token()
		if err != nil {
			return "", err == io.EOF
		}
		if e, ok := tok.(xml.StartElement); ok && e.Name.Local == "UpdateItem" {
			return attr(e, "Version"), true
		}
	}
}

// switchTo reads the household from the player at host from now on: its favorites and library are that player's,
// as copies (a page may hold the others still). Under h.mu.
func (h *household) switchTo(host string) {
	log.Printf("reading the household from %s now: %s didn't answer first", host, h.player)
	h.player, h.favorites = host, repoint(h.favorites, host)
	servers := slices.Clone(h.servers)
	repointLibrary(servers, host, h.favorites)
	h.servers = servers
	h.tellMoved()
}

// repointLibrary has the library among servers served by the player the favorites are read from (fav; without them,
// the player at host), as a copy where it was another's: a search's player may not be that one, nor a library kept
// from before. In place: servers is a list of the household's own, no page's.
func repointLibrary(servers []*server, host string, fav *server) {
	i := slices.IndexFunc(servers, func(s *server) bool { return s.Kind == kindLibrary })
	if i < 0 {
		return
	}
	switch s := servers[i]; {
	case fav != nil && (s.Host != fav.Host || s.Control != fav.Control):
		c := *s
		c.Host, c.Control, c.UDN = fav.Host, fav.Control, fav.UDN
		servers[i] = &c
	case fav == nil && host != "" && s.Host != host:
		servers[i] = repoint(s, host)
	}
}

// snapshot is the household as a page shows it: a grouping older than topoAge (topoSafe while the household's player
// tells of each change to it), or one that player told of a change to, is read again; by a page, waited for only
// when told of, by an action always, up to the caller's wait.
type snapshot struct {
	Topo      topology
	Models    map[string]string
	Servers   []*server
	Favorites *server
	Names     map[string]string // the servers' names by address
	Scanned   bool
	Player    string // the household's player, "ip:port": a service learns the household's account there
	Update    bool   // a software update waits (readUpdate)
	Sonos     bool   // a Sonos speaker answered (or is waited for): the speakers' favorites are the household's
}

// offers: the service is there to link and play, Qobuz always, and one only a Sonos speaker opens (Spotify) with one.
func (s snapshot) offers(sv *musicService) bool {
	return sv.uri != "" || s.Sonos
}

// Pages asking together share one read: the first starts it, the others wait for it. A read is the household's own,
// with its own limit (lanDeadline): a caller waits for it up to wait, then goes on with the grouping as it was, and the
// read ends for the next one. A caller's ctx ending ends its wait alone.
func (h *household) snapshot(ctx context.Context, wait time.Duration) snapshot {
	var linked []*musicService // before h.mu: a service's lock is held across a write of the settings
	for _, sv := range h.svcs {
		if sv.linked() {
			linked = append(linked, sv)
		}
	}
	h.mu.Lock()
	age := topoAge
	if h.evented != nil && h.player != "" && h.evented(h.player) {
		age = topoSafe
	}
	// A page waits only for a change told of, or for a first grouping; one merely aged is read again aside, for the
	// next page, as nothing says it changed. An action (a wait past a page's) wants the grouping as it is.
	told := h.topoTold || h.topoAt.IsZero() || wait > pageWait
	stale, player, busy := told || time.Since(h.topoAt) > age, h.player, h.topoBusy
	if stale && player != "" && busy == nil {
		busy = h.rereadLocked()
	}
	h.mu.Unlock()
	if told && busy != nil {
		t := time.NewTimer(wait)
		select {
		case <-busy:
		case <-t.C:
		case <-ctx.Done():
		}
		t.Stop()
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	s := snapshot{Topo: h.topo.with(h.lone), Models: h.models, Servers: h.servers, Favorites: h.favorites,
		Names: map[string]string{}, Scanned: !h.scanned.IsZero(), Player: h.player, Update: h.update,
		Sonos: h.favorites != nil}
	if h.favs.local != nil { // Deck's own, kept in step with the speakers' while one is found (localfav.go)
		s.Favorites = &server{Name: "Favorites", Kind: kindFavorites, lf: h.favs.local, sonos: h.favorites}
	}
	s.Servers = s.Servers[:len(s.Servers):len(s.Servers)] // the services after the servers and the music library
	for _, sv := range linked {
		if !s.offers(sv) {
			continue
		}
		s.Servers = append(s.Servers, &server{Slug: sv.slug, Name: sv.name, Kind: kindService, sv: sv})
	}
	for _, sv := range h.servers {
		if sv.Kind == kindServer {
			s.Names[ipOf(sv.Host)] = sv.Name
		}
	}
	return s
}

// known: host ("ip:port", or the ip alone) is a player's or server's address Deck found, at any port; the cover proxy
// fetches from those alone.
func (h *household) known(host string) bool {
	ip := ipOf(host)
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, g := range h.topo.Rooms {
		if ipOf(g.Own) == ip {
			return true
		}
	}
	for _, s := range h.servers {
		if ipOf(s.Host) == ip {
			return true
		}
	}
	return false
}

// ownCover: u is the cover of a file on the device of a room on its own, at that room's address: all the cover proxy
// fetches from such a room, found by a search or checked after an announcement.
func (h *household) ownCover(u *url.URL) bool {
	if !deviceFile(u) {
		return false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, g := range h.lone {
		if g.Own == u.Host {
			return true
		}
	}
	return false
}

// server is the source at slug; "" is the favorites.
func (s snapshot) server(slug string) *server {
	if slug == "" {
		return s.Favorites
	}
	for _, sv := range s.Servers {
		if sv.Slug == slug {
			return sv
		}
	}
	return nil
}

// parseFunc is how a source's Browse replies become entries.
func parseFunc(s *server, known func(string) bool) func(string) []entry {
	if s.Kind == kindFavorites {
		return func(doc string) []entry { return parseFavorites(doc, s.Control, known) }
	}
	check := s.check()
	return func(doc string) []entry { return parseDIDL(doc, check) }
}

// remember keeps the titles of a page's containers, for the trail of the pages below them: maxTitles at most, past
// which they're all forgotten, as a page finds a title it needs again (browse).
func (h *household) remember(s *server, es []entry) {
	h.titleMu.Lock()
	defer h.titleMu.Unlock()
	for _, e := range es {
		if !e.Container || len(e.ID)+len(e.Parent) > maxLabel { // one past it is read again as it's needed
			continue
		}
		if h.titles == nil || len(h.titles) >= maxTitles {
			h.titles = map[string]node{}
		}
		h.titles[s.Slug+"\x00"+e.ID] = node{e.Title, e.Parent}
	}
}

// title is a container's title and parent as browsing saw them.
func (h *household) title(s *server, id string) (node, bool) {
	h.titleMu.Lock()
	defer h.titleMu.Unlock()
	n, ok := h.titles[s.Slug+"\x00"+id]
	return n, ok
}

// ipOf is the address in "ip:port", or host itself when it has no port.
func ipOf(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	return host
}

// housePlayer is the player the household is read from, "ip:port", or "".
func (h *household) housePlayer() string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.player
}
