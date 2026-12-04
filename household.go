package main

import (
	"cmp"
	"context"
	"errors"
	"log"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	maxDevices = 32 // per search: a device answering with endless addresses can't start endless reads
	// maxTitles: containers' titles remembered for the trail; past it, all are forgotten and learned anew.
	maxTitles = 10000
	rescanAge = 5 * time.Minute  // the rooms and servers are searched for again after this
	topoAge   = 10 * time.Second // a page reads the grouping again after this, as it may change elsewhere
)

// sourceKind is what a source in the sidebar browses.
type sourceKind int

const (
	kindServer sourceKind = iota
	kindLibrary
	kindFavorites
	kindSpotify
)

// server is a source to browse: a UPnP media server, or the household's music library or favorites, which a player
// serves. Slug is its address in Deck, as /minimserver.
type server struct {
	Slug, Name, Detail string
	Kind               sourceKind
	Host, Control      string
	Icon               string
	UDN                string
}

// check is the URL check for the server's entries.
func (s *server) check() func(string) string {
	if s.Kind == kindLibrary {
		return onLibrary(s.Control)
	}
	return onHost(ipOf(s.Host))
}

// household is what Deck knows of the home network: the rooms, the servers, the players' models. A search runs at
// start, every rescanAge, and on Refresh; a page reads the grouping again when it's older than topoAge.
type household struct {
	mu        sync.RWMutex
	topo      topology
	topoAt    time.Time
	topoBusy  chan struct{}        // while a read of the grouping is under way: closed when done, which others wait for
	player    string               // a player's "ip:port", to read the grouping from
	lone      []room               // the SoLite players found: rooms beside the household's, never grouped
	silent    map[string]time.Time // a room on its own, by id → when its reads in a row that went unanswered began (heard)
	models    map[string]string    // a room's model by its id
	servers   []*server            // the UPnP servers, then the music library
	favorites *server              // nil without a player
	scanned   time.Time
	ready     chan struct{} // closed once the first search is done

	scanMu  sync.Mutex // one search at a time
	titleMu sync.Mutex
	titles  map[string]node // a source's slug, NUL, a container's id → what browsing has seen, for the trail (titleMu)
	favs    favs            // what the heart knows of the favorites
	svc     services        // the music services' names
	sp      *spotify        // Spotify, a source while linked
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
	return &household{models: map[string]string{}, silent: map[string]time.Time{}, ready: make(chan struct{})}
}

// loneGrace: how long a room on its own may go unanswered, its app closed or its device off the network, before it
// counts as gone: long enough to install the app on the device again and turn it on, when it is back with no search.
const loneGrace = 60 * time.Second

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
		log.Printf("%s is off: %v", g.Name, err)
	}
}

// withWaiting is the rooms a search found, and with them those on their own held that it didn't find, for less than
// loneGrace: their app is being installed again, and a search before it is on again must not send them away. A room
// the search is the first to miss starts its wait there, as a read of it that failed would; one that has waited
// longer than loneGrace is let go. silent is changed: it holds when each wait began.
func withWaiting(found, held []room, silent map[string]time.Time) []room {
	out := found
	for _, r := range held {
		if slices.ContainsFunc(found, func(f room) bool { return f.ID == r.ID }) {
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

// run searches at once and then every rescanAge until ctx is done.
func (h *household) run(ctx context.Context) {
	for {
		h.scan(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(rescanAge):
		}
	}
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

// scan searches for Sonos players, SoLite rooms, and media servers, as Deck does by itself: a room on its own that
// isn't answering, and isn't found, is kept for the wait it has (loneGrace). The Sonos household comes from the first
// player that answers; the independent rooms and server descriptions are read side by side.
func (h *household) scan(ctx context.Context) { h.search(ctx, true) }

// searchAsked is the search a person asked for, with Search again: what it doesn't find is gone, a room on its own that
// isn't answering too, however short a time it has been silent.
func (h *household) searchAsked(ctx context.Context) { h.search(ctx, false) }

func (h *household) search(ctx context.Context, keepWaiting bool) {
	h.scanMu.Lock()
	defer h.scanMu.Unlock()
	start := time.Now()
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
	// The players known before, then those that answered: the first that gives a household is the one.
	if h.player != "" {
		players = append([]string{"http://" + h.player + "/xml/device_description.xml"}, players...)
	}
	var house struct {
		topo      topology
		player    string
		library   *server
		favorites *server
	}
	for _, loc := range players {
		host := hostOf(loc)
		t, err := readTopology(ctx, host)
		if err != nil || len(t.Groups) == 0 {
			log.Printf("no rooms from %s: %v", host, err)
			continue
		}
		house.topo, house.player = t, host
		dv, ok, err := readDevice(ctx, loc)
		if err != nil || !ok {
			break
		}
		house.favorites = &server{Slug: "", Name: "Favorites", Kind: kindFavorites, Host: dv.Host, Control: dv.Control,
			UDN: dv.UDN}
		lib := &server{Name: "Music library", Kind: kindLibrary, Host: dv.Host, Control: dv.Control, UDN: dv.UDN}
		// Listed only with a shared folder; its detail line is their names.
		if p, err := browse(ctx, lib.Control, "S:", browseFilter, 0, 20, parseFunc(lib, nil)); err == nil &&
			len(p.Entries) > 0 {
			names := make([]string, len(p.Entries))
			for i, e := range p.Entries {
				names[i] = e.Title
			}
			lib.Detail = strings.Join(names, " · ")
			house.library = lib
		}
		break
	}
	wg.Wait()
	slices.SortFunc(lone, func(a, b room) int { return cmp.Compare(a.Own, b.Own) }) // stable choice for duplicate ids
	models := h.readModels(ctx, house.topo.with(lone))

	slices.SortFunc(servers, func(a, b *server) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.Host, b.Host)) // the same order each search
	})
	if house.library != nil {
		servers = append(servers, house.library)
	}
	nameServers(servers)

	h.mu.Lock()
	if house.player != "" {
		h.topo, h.topoAt, h.player, h.favorites = house.topo, time.Now(), house.player, house.favorites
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
	h.servers = servers
	h.models = models
	h.scanned = time.Now()
	h.mu.Unlock()
	select {
	case <-h.ready:
	default:
		close(h.ready)
	}
	log.Printf("found %d rooms and %d sources in %v", len(house.topo.Rooms)+len(lone), len(servers),
		time.Since(start).Round(time.Millisecond))
}

// readLone accepts only one room at the same address that answered the search.
func readLone(ctx context.Context, host string) (room, error) {
	t, err := readTopology(ctx, host)
	if err != nil {
		return room{}, err
	}
	if len(t.Groups) != 1 || len(t.Rooms) != 1 || t.Rooms[0].Own != host ||
		t.Rooms[0].ID == "" || len(t.Rooms[0].ID) > 100 {
		return room{}, errors.New("expected one room with an id at its own address")
	}
	return t.Rooms[0], nil
}

// nameServers gives servers their names and addresses: two of the same name are numbered, MinimServer and
// MinimServer 2 (in the order of their addresses), so a phone's chips tell them apart; and each an address of its
// own that no page of Deck's has.
func nameServers(servers []*server) {
	slugs := map[string]bool{"": true, "now": true, "rooms": true, "settings": true, "art": true, "file": true, "static": true,
		"room": true, "refresh": true, "view": true, "queue": true, "logo": true, "events": true, "spotify": true}
	seen := map[string]int{}
	for _, s := range servers {
		if seen[s.Name]++; seen[s.Name] > 1 {
			s.Name += " " + itoa(seen[s.Name])
		}
		s.Slug = slug(s.Name)
		for n := 2; slugs[s.Slug]; n++ {
			s.Slug = slug(s.Name) + "-" + itoa(n)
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

// setTopo keeps t, the grouping as just read.
func (h *household) setTopo(t topology) {
	h.mu.Lock()
	h.topo, h.topoAt = t, time.Now()
	h.mu.Unlock()
}

// snapshot is the household as a page shows it, read again first when the grouping is older than topoAge.
type snapshot struct {
	Topo      topology
	Models    map[string]string
	Servers   []*server
	Favorites *server
	Names     map[string]string // the servers' names by address
	Scanned   bool
	Player    string // the household's player, "ip:port": Spotify learns the household's account there
}

// Pages asking together share one read: the first reads, the others wait for it.
func (h *household) snapshot(ctx context.Context) snapshot {
	h.mu.Lock()
	stale, player, busy := time.Since(h.topoAt) > topoAge, h.player, h.topoBusy
	mine := stale && player != "" && busy == nil
	if mine {
		h.topoBusy = make(chan struct{})
	}
	h.mu.Unlock()
	switch {
	case mine:
		t, err := readTopology(ctx, player)
		h.mu.Lock()
		if err == nil && len(t.Groups) > 0 {
			h.topo, h.topoAt = t, time.Now()
		}
		close(h.topoBusy)
		h.topoBusy = nil
		h.mu.Unlock()
	case stale && busy != nil:
		select {
		case <-busy:
		case <-ctx.Done():
		}
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	s := snapshot{Topo: h.topo.with(h.lone), Models: h.models, Servers: h.servers, Favorites: h.favorites,
		Names: map[string]string{}, Scanned: !h.scanned.IsZero(), Player: h.player}
	if h.sp != nil && h.sp.linked() { // after the servers and the music library
		s.Servers = append(s.Servers[:len(s.Servers):len(s.Servers)], &server{Slug: "spotify", Name: spotifyName, Kind: kindSpotify})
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
// fetches from such a room, which is found by its answer to a search alone.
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
		if !e.Container {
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
