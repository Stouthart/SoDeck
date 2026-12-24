package main

import (
	"bytes"
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// A level's order: Custom order (as the service sends it), Title (then artist) or Artist (then
// title), A to Z by letters and numbers alone, as Spotify's app sorts (sortKey). For a music service's levels, its top too, but not an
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

// sortKey is a name as A to Z compares it, as Spotify's app does, by Unicode's collation (UTS 10, shifted): without the
// The, A or An and the plain space it starts with, its letters and numbers alone ("...Nothing" as nothing, "Don't" as
// dont), numbers first, digit by digit. Names equal so far go by their accents, then their capitals, then the rest of
// their characters. An accent counts the same in one character with its letter and in one of its own after it.
func sortKey(s string) string {
	for _, article := range [...]string{"the ", "a ", "an "} {
		if n := len(article); len(s) >= n && strings.EqualFold(s[:n], article) {
			s = s[n:]
			break
		}
	}
	rs := make([]rune, 0, len(s)+8)
	for _, r := range s {
		rs = takeApart(rs, r)
	}
	name, marks, forms, rest := make([]byte, 0, 4*len(s)+3), []byte(nil), []byte(nil), []byte(nil)
	for _, r := range rs {
		as, ok := letters[r]
		form := byte('0')
		switch {
		case ok:
		case unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Mc, r) && strings.ContainsRune(moving, r):
			if b, own := bytes.CutSuffix(name, []byte("и")); own && r == '\u0306' {
				name = append(b, "й"...)
				continue
			}
			marks = append(marks, cmp.Or(accents[r], 254))
			continue
		case unicode.Is(unicode.Sc, r):
			as = "$" // before the numbers, whichever currency
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			if n := digit(r); n >= 0 {
				as = string('0' + n)
			} else if r > 0xFF00 && r < 0xFF5F { // full width
				as = string(unicode.ToLower(r - 0xFEE0))
			} else {
				as = string(unicode.ToLower(r))
			}
			if r > 0x7F && as[0] < 0x80 {
				form = '1'
			}
		default:
			rest = utf8.AppendRune(rest, r)
			continue
		}
		if unicode.IsUpper(r) {
			form += 2
		}
		name = append(name, as...)
		marks = append(marks, 1) // each letter's accents after a 1
		if ok {                  // a stroke or a form apart: as one more accent
			marks = append(marks, 255)
		}
		forms = append(forms, form)
		rest = append(rest, "\uFFFF"...) // after any of the others: "di Silva" before "disilva"
	}
	for m := range bytes.SplitSeq(marks, []byte{1}) {
		lastFirst(m)
	}
	return string(slices.Concat(name, []byte{0}, marks, []byte{0}, forms, []byte{0}, rest))
}

// digit is the number a digit of any script stands for, -1 for none: Unicode has each script's in a row, from zero.
func digit(r rune) rune {
	for _, t := range unicode.Nd.R16 {
		if r <= rune(t.Hi) {
			if r < rune(t.Lo) {
				return -1
			}
			return (r - rune(t.Lo)) % 10
		}
	}
	for _, t := range unicode.Nd.R32 {
		if r >= rune(t.Lo) && r <= rune(t.Hi) {
			return (r - rune(t.Lo)) % 10
		}
	}
	return -1
}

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
	read := sv.reader(host, id)
	first, err := fullPage(ctx, 0, pageSize, read)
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
			p, err := fullPage(ctx, start+i*step, step, read)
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

// favoritesAll reads the household's favorites whole, with their change counter, which their page follows.
func favoritesAll(ctx context.Context, s *server, known func(string) bool) (page, error) {
	p, err := fullPage(ctx, 0, maxFavs, browsing(s.Control, "FV:2", "*", parseFunc(s, known)))
	p.Returned, p.Total = len(p.Entries), len(p.Entries)
	return p, err
}
