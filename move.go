package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Move to…: what a room plays goes to another room, which plays on from where the first left. Deck reads the first
// room's queue, puts it in the other's, and stops the first at the moment the second starts, from its place in the
// track: nothing in either room is changed for it, and the first keeps its queue, stopped, to be played again.
//
// Only what Deck can write to another queue moves: tracks of music servers, shared folders and the Music library, and
// Spotify's, which it queues as the Sonos app does. A track of another music service carries a token Deck has no
// way to write, so such a queue stays where it is, and is said to.

const spotifyScheme = "x-sonos-spotify:"

func queueSpotifyID(rest string) (string, error) {
	id, _, _ := strings.Cut(rest, "?")
	return url.PathUnescape(id)
}

// serviceTrack is a link a speaker opens through a music service other than Spotify.
func serviceTrack(link string) bool {
	return strings.HasPrefix(link, "x-sonos") && !strings.HasPrefix(link, spotifyScheme)
}

// moveCheck is check for a queue to move: it also lets Deck's own file addresses through, which a room on its own holds
// the files of a shared folder by (requeue turns them back).
func moveCheck(check func(string) string) func(string) string {
	return func(raw string) string {
		if _, ok := shareLink(raw); ok {
			return raw
		}
		return check(raw)
	}
}

// readQueue reads g's queue as it lists it: whole up to maxQueue tracks, else a window of maxQueue tracks around queue
// place around (from 1). first is the queue place of its first track (from 0).
func readQueue(ctx context.Context, g room, check func(string) string, around int) (es []entry, first int, err error) {
	control := "http://" + g.Host + "/MediaServer/ContentDirectory/Control"
	parse := func(doc string) []entry { return parseDIDL(doc, check) }
	seen := false
	for len(es) < maxQueue {
		p, err := browse(ctx, control, "Q:0", browseFilter, first+len(es), min(pageSize, maxQueue-len(es)), parse)
		if err != nil {
			return nil, 0, err
		}
		if !seen && p.Total > maxQueue && around > 0 {
			seen = true
			if from := min(max(around-1-pageSize/2, 0), p.Total-maxQueue); from > 0 {
				first = from // the window's start: read again from there
				continue
			}
		}
		seen = true
		es = append(es, p.Entries...)
		if len(p.Entries) == 0 || first+len(es) >= p.Total {
			break
		}
	}
	return es, first, nil
}

// sameLink: two links of a track, as the speakers write them, are one.
func sameLink(a, b string) bool {
	return a != "" && strings.ReplaceAll(a, " ", "%20") == strings.ReplaceAll(b, " ", "%20")
}

// slot is a track of the first room's queue: its link, and its place there (from 0). A queue made for another room can
// hold fewer tracks than the first room's (requeue leaves some out), so a track's number in that list isn't its place.
type slot struct {
	link  string
	place int
}

// playingAt is the number in slots (from 0) of the track at uri, the one whose place is nearest to queue place n (from
// 1) where more than one is that link; else the one at the place n names; -1 for neither.
func playingAt(slots []slot, n int, uri string) int {
	want := n - 1
	best := -1
	for i, s := range slots {
		if sameLink(s.link, uri) && (best < 0 || abs(s.place-want) < abs(slots[best].place-want)) {
			best = i
		}
	}
	if best < 0 {
		for i, s := range slots {
			if s.place == want {
				return i
			}
		}
	}
	return best
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// unshared is r, a track's resource, as the share's link when it is by Deck's own address: a room on its own holds a
// shared file that way. It is opened on the share again, as it was before Deck handed it out.
func unshared(r *res) *res {
	if r == nil {
		return nil
	}
	link, ok := shareLink(r.URL)
	if !ok {
		return r
	}
	n := *r
	n.URL = link
	if _, kind, ok := strings.Cut(n.ProtocolInfo, ":"); ok {
		n.ProtocolInfo = "x-file-cifs:" + kind
	}
	return &n
}

// errNoService says why a queue stays: it holds a track of a music service Deck can't queue again.
var errNoService = errors.New("the queue has tracks of a music service other than Spotify, which only the Sonos app can queue")

// errDeviceFile says why a queue stays: the track playing is a file of the device that plays it.
var errDeviceFile = errors.New("the track playing is a song on the device itself")

// deviceOnly is a link only the device that holds the file can open: the address Android gives a file in its library
// (content:), or a path on it (file:). Another room has nothing to fetch there, and a room on its own would open
// another file of its own with that number.
func deviceOnly(link string) bool {
	u, err := url.Parse(link)
	return err == nil && (u.Scheme == "content" || u.Scheme == "file")
}

// requeue makes the tracks of a queue read in one room the tracks to queue in tgt, whose context ctx is: a room on its
// own gets each in the form it fetches (anyRate) and a file of Deck's shared folders by Deck's address (ownFiles); a
// Spotify track is written as the Sonos app queues one. A track with no link Deck vouches for (a server it doesn't
// know), or that is a file of the device itself (deviceOnly), is left out, but the one playing (k) may not be. slots
// are the kept tracks' links as the first room has them, each with its place there (first is the place of es[0]), and
// at is the new number of k.
func requeue(ctx context.Context, es []entry, first, k int) (out []entry, slots []slot, at int, err error) {
	at = -1
	for i, e := range es {
		own := e.Res != nil && deviceOnly(e.Res.URL)
		if e.Container || e.Res == nil || e.Res.URL == "" || own {
			if i == k {
				if own {
					return nil, nil, -1, errDeviceFile
				}
				return nil, nil, -1, errors.New("the track playing has no link SoDeck can hand on")
			}
			continue
		}
		if serviceTrack(e.Res.URL) {
			return nil, nil, -1, errNoService
		}
		held := e.Res.URL                                                // as the first room has it
		e.Res, e.Top = unshared(e.Res), unshared(e.Top)                  // Top is what anyRate gives a room on its own: not the old address back
		if rest, ok := strings.CutPrefix(e.Res.URL, spotifyScheme); ok { // its id: the link's, unescaped
			id, err := queueSpotifyID(rest)
			if err != nil || id == "" {
				return nil, nil, -1, errors.New("a Spotify track with no id")
			}
			r := *e.Res
			r.ProtocolInfo = spotifyProtocol
			e.Res, e.ID = &r, id
		}
		if i == k {
			at = len(out)
		}
		slots = append(slots, slot{held, first + i})
		out = append(out, e)
	}
	anyRate(ctx, out)
	ownFiles(ctx, out)
	return out, slots, at, nil
}

// moveMusic puts es, the first room's queue made for tgt (requeue), in tgt's queue and plays track k of it there from
// where src has it: src stops (pause, or stop where it can't pause) once the queue is in, right before tgt plays, so
// the music is in one room at a time. slots are the tracks' links as src has them, with their places there. m is src's
// play mode, which tgt takes over once all the queue is in; nil for none. It returns once the track
// plays, or with the error that kept it from playing, src then playing again if it was stopped. Only while wanted
// (takeTurn) holds. The rest of the queue goes in after, as for a play (inTurn).
func moveMusic(ctx context.Context, src, tgt room, es []entry, slots []slot, k int, m *mode,
	wanted func() bool) error {
	superseded := errors.New("a newer request took the destination's turn")
	stopped := false // src was playing, and was stopped here
	begin := func(n int, isQueued bool) (err error) {
		defer func() {
			if err != nil && stopped { // it didn't start over there: back where it was
				if _, resumeErr := avt(context.WithoutCancel(ctx), src.Host, "Play", "<Speed>1</Speed>"); resumeErr != nil {
					log.Printf("move from %s: couldn't resume: %v", src.Name, resumeErr)
				}
			}
		}()
		if err := cue(ctx, tgt, n, isQueued); err != nil {
			return err
		}
		state, err := transportState(ctx, src)
		if err != nil {
			return fmt.Errorf("%s didn't report its playback state: %w", src.Name, err)
		}
		if !wanted() {
			return superseded
		}
		if state == "PLAYING" || state == "TRANSITIONING" {
			stop := "Pause"
			if acts, err := transportActions(ctx, src); err == nil && stopOnly(acts) {
				stop = "Stop"
			}
			if !wanted() { // the lookup took time too: not stopped for a request that's been overtaken
				return superseded
			}
			if _, err := avt(ctx, src.Host, stop, ""); err != nil {
				return err
			}
			stopped = true
		}
		pos, err := avt(ctx, src.Host, "GetPositionInfo", "", "Track", "RelTime", "TrackURI")
		if err != nil {
			return err
		}
		rel := seconds(pos[1])
		num, _ := strconv.Atoi(pos[0])
		switch i := playingAt(slots, num, pos[2]); {
		case i < 0:
			rel = 0 // it plays something else now: no place to take over
		case i != k && i/batchSize == k/batchSize:
			// It went on to another track while the queue went in, one of the batch that is in: that one.
			n += i - k
			if err := cue(ctx, tgt, n, true); err != nil {
				return err
			}
		case i != k:
			rel = 0 // one that isn't in yet: this one from its start
		}
		late := false // a track not yet playing may not take a seek: it does once it plays
		if rel > 0 && seek(ctx, tgt, rel) != nil {
			late = true
		}
		if !wanted() { // overtaken while the place was read: the source plays on from where it stopped (the defer)
			return superseded
		}
		if _, err := avt(ctx, tgt.Host, "Play", "<Speed>1</Speed>"); err != nil {
			return err
		}
		if late {
			untilPlaying(ctx, tgt)
			if err := seek(ctx, tgt, rel); err != nil {
				log.Printf("move to %s: not at %s: %v", tgt.Name, hms(rel), err)
			}
		}
		return nil
	}
	began := false // set before ready signals the waiting request
	err := inTurn(tgt, wanted, func(ready func()) error {
		fillErr := replaceWith(ctx, tgt, es, k, wanted, func() { began = true; ready() }, begin)
		if !began || !wanted() {
			return fillErr
		}
		// The play mode comes over also when the queue stopped short: the music plays, and plays as it did.
		var modeErr error
		if m != nil {
			modeErr = setMode(ctx, tgt, *m)
		}
		if fillErr != nil {
			lateNote(tgt, shortQueue(ctx, tgt, len(es), fillErr))
			return fillErr
		}
		return modeErr
	})
	if err == nil && !began {
		return superseded
	}
	return err
}

// lateNotes are what went wrong with a queue filling after its page had its answer, by the room's coordinator: the
// room's next page says it once.
var lateNotes sync.Map

func lateNote(g room, msg string) { lateNotes.Store(g.Host, msg) }

// takeLateNote is the note for g, once.
func takeLateNote(g room) string {
	msg, _ := lateNotes.LoadAndDelete(g.Host)
	s, _ := msg.(string)
	return s
}

// shortQueue says how far a queue got when it stopped (of n tracks) and why, in plain words.
func shortQueue(ctx context.Context, g room, n int, err error) string {
	why := err.Error()
	if ne, ok := errors.AsType[net.Error](err); ok && ne.Timeout() {
		why = "a batch of tracks took too long to answer"
	}
	have, qerr := queueTotal(context.WithoutCancel(ctx), g)
	if qerr != nil {
		return g.Name + "'s queue stopped short of the " + strconv.Itoa(n) + " tracks: " + why + "."
	}
	return g.Name + " has " + strconv.Itoa(have) + " of " + strconv.Itoa(n) + " tracks in its queue: " + why + "."
}

// move is Move to…: the music of the room the page showed goes to the room to, which the device then controls. The
// room it came from goes quiet and, when it was in a group, leaves it.
func (w *web) move(rw http.ResponseWriter, r *http.Request) {
	src, snap, ok := w.formGroup(rw, r)
	if !ok {
		return
	}
	to := r.FormValue("to")
	tgt, known := snap.Topo.group(to)
	if _, in := snap.Topo.GroupOf[to]; !in || !known {
		fail(rw, r, "That room isn't there any more.")
		return
	}
	if tgt.ID == src.ID {
		fail(rw, r, "That room is in the group already.")
		return
	}
	wanted := takeTurn(tgt) // as a play: a newer one for the room, while the queue is read, wins
	ctxS := w.forRoom(r.Context(), r, src)
	isQueued, err := queued(ctxS, src)
	if err != nil {
		fail(rw, r, src.Name+" didn't answer: "+err.Error()+".")
		return
	}
	if !isQueued {
		fail(rw, r, src.Name+" plays no queue, so there is nothing to move.")
		return
	}
	pos, err := avt(ctxS, src.Host, "GetPositionInfo", "", "Track", "TrackURI")
	if err != nil {
		fail(rw, r, src.Name+" didn't answer: "+err.Error()+".")
		return
	}
	num, _ := strconv.Atoi(pos[0])
	es, first, err := readQueue(ctxS, src, moveCheck(queueCheck(src, w.h.known)), num)
	if err != nil {
		fail(rw, r, src.Name+" didn't answer: "+err.Error()+".")
		return
	}
	slots := make([]slot, len(es))
	for i, e := range es {
		slots[i].place = first + i
		if e.Res != nil {
			slots[i].link = e.Res.URL
		}
	}
	k := playingAt(slots, num, pos[1])
	if k < 0 {
		fail(rw, r, src.Name+" has no track playing from its queue, so there is nothing to move.")
		return
	}
	ctx := w.forRoom(context.WithoutCancel(r.Context()), r, tgt) // the queue fills on after the answer
	moved, slots, k, err := requeue(ctx, es, first, k)
	if errors.Is(err, errDeviceFile) {
		fail(rw, r, "Not moved: that song is only available on "+src.Name+".")
		return
	}
	if err != nil {
		fail(rw, r, "Not moved: "+err.Error()+".")
		return
	}
	if !tgt.Lone && moved[k].Res.Hz > maxHz { // a speaker takes up to maxHz
		fail(rw, r, "Not moved: "+tgt.Name+" plays up to "+khz(maxHz)+", and this track is higher.")
		return
	}
	if err := tracksPlayHere(tgt, moved); err != nil {
		fail(rw, r, refused(tgt, "take", "it", err))
		return
	}
	var m *mode
	if md, err := readMode(ctxS, src); err == nil {
		m = &md
	}
	if err := moveMusic(ctx, src, tgt, moved, slots, k, m, wanted); err != nil {
		log.Printf("move from %s to %s: %v", src.Name, tgt.Name, err)
		fail(rw, r, refused(tgt, "take", "it", err))
		return
	}
	if left := len(es) - len(moved); left > 0 { // tracks that had no link another room can reach stayed behind
		lateNote(tgt, tgt.Name+" has "+strconv.Itoa(len(moved))+" of "+strconv.Itoa(len(es))+
			" tracks in its queue: the others can't be moved.")
	}
	// The room that gave the music up leaves a group it was in, and the device follows the music.
	chosen := formRoom(r)
	if members := snap.Topo.members(src.ID); len(members) > 1 && slices.Contains(members, chosen) {
		if i := slices.IndexFunc(snap.Topo.Rooms, func(x room) bool { return x.ID == chosen }); i >= 0 {
			x := snap.Topo.Rooms[i]
			if err := leave(ctx, x); err != nil {
				log.Printf("move from %s: leaving the group: %v", src.Name, err)
			} else {
				w.h.settle(ctx, x.Own, x.ID, []string{x.ID})
			}
		}
	}
	setChoice(rw, r, "room", to)
	w.live.kick(tgt.ID)
	w.played(rw, r, "")
}
