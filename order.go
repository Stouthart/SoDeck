package main

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"unicode"
)

// A level's order: Custom order (as the service sends it), Title (then artist) or Artist (then
// title), A to Z by letters alone, so Café sorts as cafe. For a music service's levels, its top too, but not an
// album's own tracks, whose order is the album's; and for the Favorites, where Artist sorts by the line under the
// name, the service. A Spotify playlist's songs also have Recently added: the playlist's own order the other way
// round, which is newest first where nothing was moved, as Spotify puts a song added at the end and Sonos sends no
// dates (appends). Chosen per device, once for lists of tracks (the Favorites too), once for such a playlist's songs
// and once for lists of items.

const (
	orderCustom = iota
	orderTitle
	orderArtist
	orderRecent        // a service playlist's songs alone
	maxLevel    = 2000 // a sorted level is read whole, up to this many: Spotify's Songs can be longer
)

var orderNames = []string{"custom", "title", "artist", "recent"}

// orderOf is the device's order for lists of kind ("tracks", "playlist" or "items", see orderKind). Recently added is
// kept for a playlist's songs alone: on any other it reads as Custom.
func orderOf(r *http.Request, kind string) int {
	if c, err := choiceOf(r, "order-"+kind); err == nil {
		if i := slices.Index(orderNames, c.Value); i >= 0 && (i != orderRecent || kind == "playlist") {
			return i
		}
	}
	return orderCustom
}

// playlistLevel: the level id of source s is the songs of a playlist of a service whose playlists grow at their end
// (appends), which have Recently added.
func playlistLevel(s *server, id string) bool {
	return s.Kind == kindService && s.sv.appends && s.sv.kind(id) == "playlist"
}

// orderKind is the kind of memory a list of kind ("tracks" or "items") at level id of source s keeps its order in: a
// service playlist's songs have one of their own, apart from the other lists of tracks.
func orderKind(s *server, id, kind string) string {
	if kind == "tracks" && playlistLevel(s, id) {
		return "playlist"
	}
	return kind
}

// sorts: the level id of source s can be put in order.
func sorts(s *server, id string) bool {
	return s.Kind == kindFavorites || s.Kind == kindService && s.sv.kind(id) != "album"
}

// setOrder keeps the device's order for a kind of list, and goes back to the level, from its top.
func (w *web) setOrder(rw http.ResponseWriter, r *http.Request) {
	kind, order := r.FormValue("kind"), r.FormValue("order")
	if !slices.Contains([]string{"tracks", "playlist", "items"}, kind) || !slices.Contains(orderNames, order) ||
		order == "recent" && kind != "playlist" {
		http.Error(rw, "Bad form.", http.StatusBadRequest)
		return
	}
	setChoice(rw, r, "order-"+kind, order)
	to := back(r)
	if u, q, ok := strings.Cut(to, "?"); ok { // a new order starts at its first page
		var keep []string
		for p := range strings.SplitSeq(q, "&") {
			if !strings.HasPrefix(p, "start=") {
				keep = append(keep, p)
			}
		}
		to = u + "?" + strings.Join(keep, "&")
	}
	http.Redirect(rw, r, to, http.StatusSeeOther)
}

// sortKey is a title as A to Z compares it: no capitals, no accents.
func sortKey(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r >= 0xC0 && r <= 0x17F {
			if base, ok := unaccented[r]; ok {
				r = base
			}
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// unaccented are the accented Latin letters by their base letter: the Latin-1 and Latin Extended-A ones, as a
// library's titles have them.
var unaccented = func() map[rune]rune {
	m := map[rune]rune{}
	for base, all := range map[rune]string{
		'a': "àáâãäåāăą", 'A': "ÀÁÂÃÄÅĀĂĄ", 'c': "çćĉċč", 'C': "ÇĆĈĊČ", 'd': "ďđ", 'D': "ĎĐ",
		'e': "èéêëēĕėęě", 'E': "ÈÉÊËĒĔĖĘĚ", 'g': "ĝğġģ", 'G': "ĜĞĠĢ", 'h': "ĥħ", 'H': "ĤĦ",
		'i': "ìíîïĩīĭįı", 'I': "ÌÍÎÏĨĪĬĮİ", 'j': "ĵ", 'J': "Ĵ", 'k': "ķ", 'K': "Ķ", 'l': "ĺļľŀł", 'L': "ĹĻĽĿŁ",
		'n': "ñńņňŉ", 'N': "ÑŃŅŇ", 'o': "òóôõöøōŏő", 'O': "ÒÓÔÕÖØŌŎŐ", 'r': "ŕŗř", 'R': "ŔŖŘ",
		's': "śŝşš", 'S': "ŚŜŞŠ", 't': "ţťŧ", 'T': "ŢŤŦ", 'u': "ùúûüũūŭůűų", 'U': "ÙÚÛÜŨŪŬŮŰŲ",
		'w': "ŵ", 'W': "Ŵ", 'y': "ýÿŷ", 'Y': "ÝŶŸ", 'z': "źżž", 'Z': "ŹŻŽ",
	} {
		for _, r := range all {
			m[r] = base
		}
	}
	return m
}()

// inOrder puts es in order by (Title or Artist): by title then artist, or artist then title; equal ones as they came;
// Recently added turns them round. Custom order leaves them as they are.
func inOrder(es []entry, by int) {
	if by == orderCustom || len(es) < 2 {
		return
	}
	if by == orderRecent {
		slices.Reverse(es)
		return
	}
	type keyed struct {
		first, second string
		e             entry
	}
	k := make([]keyed, len(es))
	for i, e := range es {
		t, a := sortKey(e.Title), sortKey(e.Artist)
		if by == orderArtist {
			t, a = a, t
		}
		k[i] = keyed{t, a, e}
	}
	slices.SortStableFunc(k, func(x, y keyed) int {
		return cmp.Or(strings.Compare(x.first, y.first), strings.Compare(x.second, y.second))
	})
	for i := range k {
		es[i] = k[i].e
	}
}

// artists: a row has an artist (the Favorites' line under the name), so Artist can sort them.
func artists(es []entry) bool {
	return slices.ContainsFunc(es, func(e entry) bool { return e.Artist != "" })
}

// all reads a whole level, up to maxLevel: its first page, then the rest side by side, a few at a time. A level
// longer than that is read from its start, or, with tail, from its end: the last maxLevel of it, which is what Recently
// added shows first (a playlist's newest songs are its last).
func (sv *musicService) all(ctx context.Context, host, id string, tail bool) ([]entry, error) {
	first, err := sv.browse(ctx, host, id, 0, 100)
	if err != nil {
		return nil, err
	}
	from := 0 // the first entry wanted
	if tail {
		from = max(first.Total-maxLevel, 0)
	}
	total := min(first.Total, from+maxLevel) // and the end of those wanted
	if first.Returned <= 0 || from == 0 && total <= len(first.Entries) {
		return first.Entries, nil
	}
	step := first.Returned
	var out []entry
	start := from // where the pages still to read begin
	if from == 0 {
		out, start = first.Entries, step // the first page is read
	}
	n := (total - start + step - 1) / step
	pages, errs := make([][]entry, n), make([]error, n)
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			p, err := sv.browse(ctx, host, id, start+i*step, 100)
			pages[i], errs[i] = p.Entries, err
		})
	}
	wg.Wait()
	for i := range n {
		if errs[i] != nil {
			return nil, errs[i]
		}
		out = append(out, pages[i]...)
	}
	return out[:min(len(out), total-from)], nil
}

// favoritesAll reads the household's favorites whole, over their pages, only forward; with the first page's change
// counter, which their page follows.
func favoritesAll(ctx context.Context, s *server, known func(string) bool) (page, error) {
	var out page
	for n := range favPages {
		p, err := browse(ctx, s.Control, "FV:2", "*", n*favPage, favPage, parseFunc(s, known))
		if err != nil {
			return page{}, err
		}
		if n == 0 {
			out.Update = p.Update
		}
		out.Entries = append(out.Entries, p.Entries...)
		if p.Returned <= 0 || (n+1)*favPage >= p.Total {
			break
		}
	}
	out.Returned, out.Total = len(out.Entries), len(out.Entries)
	return out, nil
}
