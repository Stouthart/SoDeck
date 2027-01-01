package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Deck's own favorites, kept in favorites.json in the data folder: Favorites is this list, with a Sonos speaker on the
// network or none. It holds every favorite the speakers have, in its own order, and what Sonos has no link for: a
// music server's album or playlist (serverContainer). What only a Sonos room plays (keep false: Spotify, a service's
// station, the Music library's albums) is shown, but a room on its own doesn't play it.
//
// Every save and removal is made to the list, and goes to the speakers at their next read (favs.lookup reads them
// after each): a favorite saved here is saved there, one removed here is removed there; a server's album stays here.
// What the speakers had at the last read (Synced) tells those apart from a change made in the Sonos app: a favorite
// gone from the speakers that the list still has was removed there, and goes from the list; one the speakers have
// that the list never had was saved there, and comes in after the one before it on their list. A removal on either
// side wins.

const localFile = "favorites.json"

// artDir holds the covers of the list's favorites that a speaker serves, as a Music library file's, read from its
// tags: Favorites shows them with no speaker. Each is kept once, at a read of the speakers' favorites, and goes with
// its favorite; named by coverKey(sharedCover(its address)), the same whichever speaker served it.
const artDir = "favcovers"

// localID is a favorite's id in the list, FV:L/<n>: never one of the speakers', so a page read from either can't
// remove or play another's.
var localID = regexp.MustCompile(`^FV:L/\d{1,9}$`)

// localFav is a favorite in the list: as the speakers keep it, to save it there again, and its number, its id's.
type localFav struct {
	N        int    `json:"n"`
	Key      string `json:"key"` // favKey of its link
	Title    string `json:"title"`
	Line     string `json:"line,omitempty"` // the line under the name: the artist, or the service
	Art      string `json:"art,omitempty"`
	URI      string `json:"uri"`
	Protocol string `json:"protocol,omitempty"`
	Meta     string `json:"meta,omitempty"` // its resMD, the DIDL-Lite it plays with
}

// localState is what favorites.json holds: the favorites in their order, the number the next takes, and the keys of
// those the speakers had at the last read that the list has.
type localState struct {
	Next   int        `json:"next"`
	Items  []localFav `json:"items"`
	Synced []string   `json:"synced,omitempty"`
}

type localFavs struct {
	mu   sync.Mutex
	path string
	s    localState
	rev  int                   // counts the changes, as the speakers' change counter: the page follows it
	born string                // this run's mark in the counter, so a page from before a restart reads it again
	keep func(key string) bool // what a room plays with no speaker, by a favorite's key; nil keeps nothing

	idsAt   int               // the rev ids was made at: ids is made again only after a change
	idsMade map[string]string // its ids then

	refused map[string]bool // the keys of favorites the speakers refused to save or remove: not asked again this run

	// The favorites' covers a speaker serves, kept (artDir): their kinds by their names. getArt fetches one, nil for
	// none; artBusy: keepArt is under way; artAgain: it was asked for meanwhile, and runs once more.
	arts     map[string]string
	getArt   func(u string) ([]byte, string, error)
	artBusy  bool
	artAgain bool
}

// openLocal reads the list in dir. A file that isn't one is set aside as favorites.json.bad, and the list starts empty:
// the speakers fill it again. One that can't be read now, or can't be set aside, is an error that keeps Deck from
// starting, as with the settings: the next change would be written over it.
func openLocal(dir string) (*localFavs, error) {
	l := &localFavs{path: filepath.Join(dir, localFile), rev: 1, born: strconv.FormatInt(time.Now().UnixMilli(), 36),
		arts: map[string]string{}, refused: map[string]bool{}}
	if es, err := os.ReadDir(filepath.Join(dir, artDir)); err == nil {
		for _, e := range es {
			key, ext, _ := strings.Cut(e.Name(), ".")
			if _, ok := coverTypes[ext]; ok && isCoverKey(key) {
				l.arts[key] = ext
			}
		}
	}
	b, err := os.ReadFile(l.path)
	if errors.Is(err, os.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &l.s); err != nil {
		if err := setAside(l.path, err); err != nil {
			return nil, err
		}
		l.s = localState{}
	}
	return l, nil
}

// keeps: a room on its own plays a favorite of key, with no speaker.
func (l *localFavs) keeps(key string) bool { return key != "" && l.keep != nil && l.keep(key) }

// write puts s on the drive, whole or not at all, and only then makes it the list and counts the change: one that
// couldn't be kept isn't shown, nor sent to the speakers. Under mu.
func (l *localFavs) write(s localState) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFile(l.path, b); err != nil {
		return err
	}
	l.s = s
	l.rev++
	return nil
}

func (l *localFavs) revision() string { return "L" + l.born + "." + strconv.Itoa(l.rev) }

// ids is each favorite's id by its key, and the change counter, as favs.lookup has the speakers'. The map is shared:
// not to be changed.
func (l *localFavs) ids() (map[string]string, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.idsMade == nil || l.idsAt != l.rev {
		l.idsMade = make(map[string]string, len(l.s.Items))
		for _, it := range l.s.Items {
			l.idsMade[it.Key] = "FV:L/" + strconv.Itoa(it.N)
		}
		l.idsAt = l.rev
	}
	return l.idsMade, l.revision()
}

// page is the list as Favorites lists it, whole: a cover on a service's image servers, or on a server Deck found
// (known), as parseFavorites keeps one; a speaker's where Deck keeps it (artDir), else none.
func (l *localFavs) page(known func(string) bool) page {
	l.mu.Lock()
	defer l.mu.Unlock()
	p := page{Update: l.revision(), Returned: len(l.s.Items), Total: len(l.s.Items)}
	for _, it := range l.s.Items {
		art := ""
		if u, ok := internetURL(it.Art); ok {
			art = u.String()
		} else if u, err := url.Parse(it.Art); err == nil && u.Scheme == "http" &&
			(known != nil && known(u.Host) || l.arts[speakerArt(it.Art)] != "") {
			art = u.String()
		}
		p.Entries = append(p.Entries, entry{ID: "FV:L/" + strconv.Itoa(it.N), Parent: "FV:L", Title: it.Title,
			Artist: it.Line, Art: art, Thumb: art, Class: "object.item.sonos-favorite", Count: -1,
			Fav: &favorite{URI: it.URI, Meta: it.Meta, Protocol: it.Protocol, Art: it.Art}})
	}
	return p
}

// fromEntry is a favorite as the speakers list it (parseFavorites) in the list's form; false for a shortcut to a
// service's page, which has no link. Its cover by the address it was saved with where Deck fetches that itself (a
// service's image servers, a device here); else the speaker's copy, as a station's logo on a host of its own, which
// Deck doesn't reach (internetHosts): kept, then, in artDir.
func (l *localFavs) fromEntry(e entry) (localFav, bool) {
	if e.Fav == nil || e.Fav.URI == "" {
		return localFav{}, false
	}
	art := e.Fav.Art
	if _, ok := internetURL(art); !ok {
		if u, err := url.Parse(art); err != nil || u.Scheme != "http" {
			art = e.Art
		}
	}
	return localFav{Key: favKey(e.Fav.URI), Title: e.Title, Line: e.Artist, Art: art, URI: e.Fav.URI,
		Protocol: e.Fav.Protocol, Meta: e.Fav.Meta}, true
}

// save saves didl, a favorite as saveFav takes it (favItem), in the list (do=save), at its end, as the speakers put
// one; or removes the favorite fid (do=remove). A save of one that is a favorite already, or a removal of one gone
// already, is what was asked.
func (l *localFavs) save(do, fid, didl string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch do {
	case "save":
		es := parseFavorites(didl, "http://localhost/", func(string) bool { return true })
		if len(es) != 1 {
			return errors.New("not a favorite")
		}
		it, ok := l.fromEntry(es[0])
		if !ok {
			return errors.New("not a favorite")
		}
		it.Art = es[0].Fav.Art // as it was given: there's no speaker behind this one's address
		if slices.ContainsFunc(l.s.Items, func(x localFav) bool { return x.Key == it.Key }) {
			return nil
		}
		it.N = l.s.Next + 1
		return l.write(localState{Next: it.N, Items: append(slices.Clone(l.s.Items), it), Synced: l.s.Synced})
	case "remove":
		i := slices.IndexFunc(l.s.Items, func(x localFav) bool { return localID.MatchString(fid) && "FV:L/"+strconv.Itoa(x.N) == fid })
		if i < 0 {
			return nil
		}
		return l.write(localState{Next: l.s.Next, Items: slices.Delete(slices.Clone(l.s.Items), i, i+1), Synced: l.s.Synced})
	default:
		return errors.New("bad form")
	}
}

// push makes the speakers' favorites, es as read whole from the player at control, what the list changed without
// them: a favorite saved meanwhile is saved there, one removed is removed there. A service's favorite saved without
// the household's account (0) gets it, where a favorite of the service there names it (accounts). One the speakers
// refuse stays as it is on either side, and isn't asked again this run (refused); the others go on. pushed: the
// speakers' favorites changed, to be read again. err: the speakers didn't answer, and the rest waits.
func (l *localFavs) push(ctx context.Context, control string, es []entry, accounts map[string]string) (pushed bool, err error) {
	on := map[string]string{} // the speakers' favorites' ids, by key
	for _, e := range es {
		if e.Fav != nil && e.Fav.URI != "" {
			on[favKey(e.Fav.URI)] = e.ID
		}
	}
	l.mu.Lock()
	synced := map[string]bool{}
	for _, k := range l.s.Synced {
		synced[k] = true
	}
	var saves []localFav
	have := map[string]bool{}
	for _, it := range l.s.Items {
		have[it.Key] = true
		if !synced[it.Key] && on[it.Key] == "" && !l.refused[it.Key] && !strings.HasPrefix(it.URI, deckContainer) {
			saves = append(saves, it) // a server's stays here alone
		}
	}
	var removes []string // their keys
	for _, k := range l.s.Synced {
		if !have[k] && on[k] != "" && !l.refused[k] {
			removes = append(removes, k)
		}
	}
	l.mu.Unlock()
	fav := &server{Control: control}
	send := func(key, title, do, fid, didl string) error {
		err := saveFav(ctx, fav, do, fid, didl)
		if upnpCode(err) > 0 { // refused: this one alone
			log.Printf("favorite %q not %sd at the speakers: %v", title, do, err)
			l.mu.Lock()
			l.refused[key] = true
			l.mu.Unlock()
			return nil
		}
		pushed = pushed || err == nil
		return err
	}
	for _, it := range saves {
		meta := it.Meta
		if m := serviceTag.FindStringSubmatch(meta); m != nil && m[3] == "0" && accounts[m[2]] != "" {
			meta = strings.Replace(meta, m[0], strings.Replace(m[0], "-0-Token", "-"+accounts[m[2]]+"-Token", 1), 1)
		}
		if err := send(it.Key, it.Title, "save", "", favItem(it.Title, it.Protocol, it.URI, it.Art, it.Line, meta)); err != nil {
			return pushed, err
		}
	}
	for _, k := range removes {
		if err := send(k, k, "remove", on[k], ""); err != nil {
			return pushed, err
		}
	}
	return pushed, nil
}

// adopt brings the list in step with the speakers', es as read whole, after push: a favorite they had at the last
// read and have no more was removed in the Sonos app, and goes; one they have that the list never had was saved
// there, and comes in after the one before it on their list. One removed here meanwhile stays out (push removes it
// there). Each one keeps its number and its place, with the speakers' details. Written only where that changed
// something. Unless trusted, nothing goes: the first read of a speaker, which may not have a change made at another
// yet; one it lacks is still counted as theirs, and goes at the next read if it's still missing then. confirm: one
// was missing so, and the next read is to be whole, whether their counter moved or not.
func (l *localFavs) adopt(es []entry, trusted bool) (confirm bool, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	was := map[string]bool{}
	for _, k := range l.s.Synced {
		was[k] = true
	}
	on := map[string]localFav{}
	var order []string // the speakers' keys, in their order
	for _, e := range es {
		if it, ok := l.fromEntry(e); ok && on[it.Key].Key == "" {
			on[it.Key] = it
			order = append(order, it.Key)
		}
	}
	kept := []localFav{}
	here := map[string]bool{}
	var missing []string // theirs at the last read, not now, kept while not trusted
	for _, it := range l.s.Items {
		there, ok := on[it.Key]
		switch {
		case !ok && was[it.Key] && trusted: // removed in the Sonos app
			continue
		case !ok && was[it.Key]:
			missing = append(missing, it.Key)
		case ok:
			there.N = it.N
			it = there
		}
		kept = append(kept, it)
		here[it.Key] = true
	}
	next := l.s.Next
	after := map[string][]localFav{} // the speakers' new ones, by the key of the one they come after ("" first)
	prev := ""
	synced := []string{}
	for _, k := range order {
		synced = append(synced, k)
		switch {
		case here[k]:
			prev = k
		case was[k]: // removed here: still one of theirs, for push to remove
		default:
			next++
			it := on[k]
			it.N = next
			after[prev] = append(after[prev], it) // the next new one comes after this one, in order
		}
	}
	synced = append(synced, missing...)
	items := append([]localFav{}, after[""]...)
	for _, it := range kept {
		items = append(items, it)
		items = append(items, after[it.Key]...)
	}
	if slices.Equal(items, l.s.Items) && slices.Equal(synced, l.s.Synced) && next == l.s.Next {
		return len(missing) > 0, nil
	}
	return len(missing) > 0, l.write(localState{Next: next, Items: items, Synced: synced})
}

// speakerArt is the name a cover at a speaker (/getaa) is kept by, "" for another.
func speakerArt(u string) string {
	if p, err := url.Parse(u); err == nil && p.Scheme == "http" && p.Path == "/getaa" {
		return coverKey(sharedCover(u))
	}
	return ""
}

// artFile is the kept cover of a favorite whose cover is at u, and its kind.
func (l *localFavs) artFile(u string) (string, string, bool) {
	key := speakerArt(u)
	if l == nil || key == "" {
		return "", "", false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	ext := l.arts[key]
	if key == "" || ext == "" {
		return "", "", false
	}
	return filepath.Join(filepath.Dir(l.path), artDir, key+"."+ext), ext, true
}

// keepArt keeps the covers of the favorites a speaker serves that aren't kept yet, one at a time, and drops those of
// favorites gone. One that can't be fetched now is tried at the next read. One run at a time: one asked for
// meanwhile runs after it, for favorites come since.
func (l *localFavs) keepArt() {
	l.mu.Lock()
	if l.getArt == nil {
		l.mu.Unlock()
		return
	}
	if l.artBusy {
		l.artAgain = true
		l.mu.Unlock()
		return
	}
	l.artBusy = true
	l.mu.Unlock()
	for again := true; again; {
		l.keepArtOnce()
		l.mu.Lock()
		again, l.artAgain = l.artAgain, false
		l.artBusy = again
		l.mu.Unlock()
	}
}

// keepArtOnce is a run of keepArt.
func (l *localFavs) keepArtOnce() {
	l.mu.Lock()
	want := map[string]string{} // the addresses to fetch, by name
	used := map[string]bool{}
	for _, it := range l.s.Items {
		if key := speakerArt(it.Art); key != "" {
			used[key] = true
			if l.arts[key] == "" {
				want[key] = it.Art
			}
		}
	}
	var drop []string
	for key, ext := range l.arts {
		if !used[key] {
			drop = append(drop, key+"."+ext)
			delete(l.arts, key)
		}
	}
	l.mu.Unlock()
	dir := filepath.Join(filepath.Dir(l.path), artDir)
	for _, name := range drop {
		dropFile(filepath.Join(dir, name))
	}
	if len(want) > 0 {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			log.Printf("favorites' covers: %v", err)
			return
		}
	}
	kept := false
	for key, u := range want {
		b, ext, err := l.getArt(u)
		if err != nil {
			continue
		}
		if err := writeTo(filepath.Join(dir, key+"."+ext), b, false); err != nil {
			log.Printf("favorites' covers: %v", err)
			continue
		}
		l.mu.Lock()
		l.arts[key] = ext
		l.mu.Unlock()
		kept = true
	}
	if kept {
		l.mu.Lock()
		l.rev++ // Favorites lists the covers: once, after them all
		l.mu.Unlock()
	}
}

// keeps is what a room plays with no Sonos speaker, by a favorite's key (localFavs.keep): a file of a share Deck hands
// out, while it does; a track, album or playlist of a service Deck signs in to on its own (Qobuz), which such a room
// fetches by Deck's address; a server's track or a station's stream, at a web address.
func (w *web) keeps(key string) bool {
	switch {
	case strings.HasPrefix(key, deckContainer): // a server's tracks
		return true
	case strings.HasPrefix(key, cifs):
		return w.sharing() != nil
	case strings.HasPrefix(key, "x-sonos-http:"):
		return ownService(w.svcs, key) != nil
	case strings.HasPrefix(key, "x-rincon-cpcontainer:"):
		_, _, ok := serviceContainer(w.svcs, key)
		return ok
	}
	return loneStream(key)
}

// ownService is the service of svcs a link of names by its number (sid=), where Deck signs in to it on its own.
func ownService(svcs []*musicService, link string) *musicService {
	sid := sidOf(link)
	for _, sv := range svcs {
		if sv.sid > 0 && sv.http && strconv.Itoa(sv.sid) == sid {
			return sv
		}
	}
	return nil
}

// serviceContainer is the service and its own id of an album's or playlist's link, x-rincon-cpcontainer:1004206c
// album%3a…?sid=31…, as containerOf makes it, for a service Deck signs in to on its own (ownService).
func serviceContainer(svcs []*musicService, link string) (*musicService, string, bool) {
	rest, ok := strings.CutPrefix(link, "x-rincon-cpcontainer:")
	sv := ownService(svcs, link)
	if !ok || sv == nil {
		return nil, "", false
	}
	item, _, _ := strings.Cut(rest, "?")
	for _, p := range []string{"1004206c", "1006206c"} {
		if esc, ok := strings.CutPrefix(item, p); ok {
			id, err := url.PathUnescape(esc)
			if k := sv.kind(id); err == nil && (k == "album" || k == "playlist") {
				return sv, id, true
			}
		}
	}
	return nil, "", false
}
