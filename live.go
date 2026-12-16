package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// Live: what a room plays, pushed to its open pages as it changes. A room's speaker is asked at the polling interval
// (-poll, 5 s unless told otherwise), with an earlier read a second after the playing track's estimated end;
// only while at least one page follows it (one asking for every page on it), and a change made from Deck is
// asked at once. The pages get it as server-sent events and move the progress themselves, four times a second;
// with no script, they show what was read when they loaded, as before.

const (
	pollDefault     = 5 * time.Second
	pollMin         = time.Second
	pollMax         = 10 * time.Second
	quickEvery      = 500 * time.Millisecond // a track that plays has no length yet (loading): read again this soon,
	quickReads      = 8                      // up to this many times after a change made from Deck
	liveDrift       = 2                      // seconds a position may move otherwise than by playing before the pages hear of it
	liveBeat        = 20 * time.Second       // a comment on a quiet stream, so nothing between closes it as idle
	streamWriteWait = 5 * time.Second        // a write to a stream, so a page that stopped reading can't hold it
	liveFresh       = 30 * time.Second       // what a watcher read longer ago isn't handed to a page that won't wait (known)
)

// liveState is what a page shows of what plays.
type liveState struct {
	Room     string `json:"room"`
	Failed   bool   `json:"failed"`
	Playing  bool   `json:"playing"`
	Title    string `json:"title"`
	By       string `json:"by"`
	Album    string `json:"album"`
	Cover    string `json:"cover"` // the cover's address on Deck, or ""
	Source   string `json:"source"`
	Format   string `json:"format"`
	Lossless bool   `json:"lossless"`
	PlayFail bool   `json:"playFailed"` // Format says a room on its own couldn't play its track: in the warning color
	Output   string `json:"output"`     // a room on its own: what its output does with what plays
	OutWarn  bool   `json:"outputWarn"` // and that it resamples
	OutName  string `json:"outputName"` // and the name of what it plays to
	OutDry   string `json:"outputDry"`  // and how many times it ran out of sound in this track, in the warning color
	Elapsed  int    `json:"elapsed"`
	Length   int    `json:"length"`
	Index    int    `json:"index"`
	Key      string `json:"key"`   // the track in short (trackKeys): a list of tracks marks the one that plays
	Sleep    int    `json:"sleep"` // the sleep timer's minutes to go; 0 for none, -1 unread
	Volume   int    `json:"volume"`
	Muted    bool   `json:"muted"`
	HasMode  bool   `json:"hasMode"`
	Shuffle  bool   `json:"shuffle"`
	Repeat   string `json:"repeat"`
	Heart    string `json:"heart"`
	Favs     string `json:"favs"`     // the favorites' change counter: their open page reads them again when it moves
	Groups   string `json:"groups"`   // the grouping in short (groupsKey): open pages read their room lists again when it moves
	Gone     bool   `json:"gone"`     // the room isn't in the household any more: its pages come anew, with the rooms there are
	Can      can    `json:"can"`      // what the buttons may do now, as the speaker allows it
	StopOnly bool   `json:"stopOnly"` // Play/Pause stops what plays: it shows Stop
}

func stateOf(n nowPlaying) liveState {
	return liveState{Room: n.Room, Failed: n.Failed, Playing: n.Playing, Title: n.Title, By: n.By, Album: n.Album,
		Cover: artPath(n.Cover), Source: n.Source, Format: n.Format, Lossless: n.Lossless, PlayFail: n.PlayFailed,
		Output: n.Output, OutWarn: n.OutputWarn, OutName: n.OutputName, OutDry: n.OutputDry, Elapsed: n.Elapsed,
		Length: n.Length, Index: n.Index, Key: n.Key, Sleep: n.Sleep, Volume: n.Volume, Muted: n.Muted,
		HasMode: n.HasMode, Shuffle: n.Mode.Shuffle, Repeat: n.Mode.Repeat, Heart: n.Heart, Can: n.Can,
		StopOnly: n.StopOnly}
}

// live follows rooms for their pages: a watcher per room followed.
type live struct {
	h        *household
	every    time.Duration // the polling interval
	mu       sync.Mutex
	watchers map[string]*watcher // by the room's id
}

func newLive(h *household, every time.Duration) *live {
	return &live{h: h, every: every, watchers: map[string]*watcher{}}
}

// watcher asks one room what plays while pages follow it, and tells them when that changes.
type watcher struct {
	room string
	subs map[chan []byte]bool // the pages following, each true once it was sent a state
	was  liveState            // the last state sent, to tell a change from playing on
	at   time.Time            // when it was read; zero till one is sent
	kick chan struct{}
	// latest is the last state read, sent or not (a track playing on isn't), and when: a page that starts following
	// gets it, its place moved on since (under l.mu).
	latest    liveState
	latestAt  time.Time
	latestNow nowPlaying // the same as the reader gave it, for a page that starts without waiting (known)
	latestFor [2]string  // the group it was read from, its id and host: none when the room wasn't in the household
	// kicks counts the changes made from Deck (kick, under l.mu); told, those the last state sent was read after. A
	// state read after a kick goes out whatever it is: a seek within the drift (2s) too.
	kicks, told uint64
	// kept is the play mode and the transport actions, not asked at every read (slow, sonos.go); anew counts the reads
	// that ask them whatever is kept: the one after a change made from Deck (keptFor: the kicks seen) and the next,
	// as a speaker can be a moment behind, a queue still filling. Only run uses them.
	kept    slow
	keptFor uint64
	anew    int
	quick   int // the reads in a row of a track that plays and has no length yet; only run uses it
}

// follow adds a page to room's followers, with the room's state as it is now if one was read after since (the page's
// own reading, which a reading before it would only set back): the latest, its place moved on by the time since while
// it plays (not the last one sent, which can be a track's start, minutes before); the returned function lets it go.
func (l *live) follow(room string, since time.Time) (<-chan []byte, func()) {
	ch := make(chan []byte, 1)
	l.mu.Lock()
	w, ok := l.watchers[room]
	if !ok {
		w = &watcher{room: room, subs: map[chan []byte]bool{}, kick: make(chan struct{}, 1)}
		l.watchers[room] = w
		go l.run(w)
	}
	w.subs[ch] = w.latestAt.After(since) // false: it waits for the next reading, sent to it whatever it is (poll)
	if w.subs[ch] {
		s := w.latest
		if s.Playing {
			s.Elapsed = moveOn(s.Elapsed, s.Length, time.Since(w.latestAt))
		}
		if b, err := json.Marshal(s); err == nil {
			ch <- b
		}
	}
	l.mu.Unlock()
	return ch, func() {
		l.mu.Lock()
		delete(w.subs, ch)
		l.mu.Unlock()
	}
}

// moveOn is a place elapsed seconds into a track of length seconds (0: no length), since later: a track that plays.
func moveOn(elapsed, length int, since time.Duration) int {
	elapsed += int(since.Round(time.Second) / time.Second)
	if length > 0 {
		elapsed = min(elapsed, length)
	}
	return elapsed
}

// known is what room's watcher read last, for a page that won't wait for the speaker: g's name, and the place moved on
// while it plays. Not when no page follows the room, when it was read from another group than g (the room was grouped
// anew since), longer ago than liveFresh, or when the room didn't answer then: such a page waits for its own read.
func (l *live) known(id string, g room) (nowPlaying, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	w := l.watchers[id]
	if w == nil || w.latestFor != [2]string{g.ID, g.Host} || w.latest.Failed || time.Since(w.latestAt) > liveFresh {
		return nowPlaying{}, false
	}
	n := w.latestNow
	n.Room = g.Name
	if n.Playing {
		n.Elapsed = moveOn(n.Elapsed, n.Length, time.Since(w.latestAt))
	}
	return n, true
}

// kick asks room at once, after a change made from Deck: its pages hear of it without waiting for the next second,
// even of a place moved within the drift, as a short seek's.
func (l *live) kick(room string) {
	l.mu.Lock()
	w := l.watchers[room]
	if w != nil {
		w.kicks++
	}
	l.mu.Unlock()
	if w != nil {
		select {
		case w.kick <- struct{}{}:
		default:
		}
	}
}

// loading: a track that plays and has no length yet, as a room that has only just been told to play (or a station,
// which never has one: the reads for it are few, see quickReads).
func loading(s liveState) bool { return s.Playing && s.Length == 0 && !s.Failed && !s.Gone }

// run asks w's room at the polling interval, sooner at a track's end (next), or when kicked, until no page follows it.
func (l *live) run(w *watcher) {
	t := time.NewTimer(l.every)
	defer t.Stop()
	for {
		started := time.Now()
		l.poll(w)
		t.Reset(l.next(w, started, time.Now()))
		select {
		case <-t.C:
		case <-w.kick:
		}
		l.mu.Lock()
		if len(w.subs) == 0 {
			delete(l.watchers, w.room)
			l.mu.Unlock()
			return
		}
		l.mu.Unlock()
	}
}

// next waits until the next poll is due, counting the read itself in the interval. Slow reads never overlap.
// A playing track's estimated end brings the next read forward by up to an interval; once that deadline has
// passed, polling returns to its normal cadence. Only run reads w.was and w.at.
func (l *live) next(w *watcher, started, now time.Time) time.Duration {
	d := max(time.Duration(0), l.every-now.Sub(started))
	if w.quick > 0 && w.quick <= quickReads {
		d = min(d, max(time.Duration(0), quickEvery-now.Sub(started)))
	}
	if s := w.was; s.Playing && s.Length > 0 && s.Elapsed <= s.Length {
		end := w.at.Add(time.Duration(s.Length-s.Elapsed)*time.Second + time.Second).Sub(now)
		if end > 0 && end < d {
			d = end
		}
	}
	return d
}

// poll reads what w's room plays and sends it to the pages when it changed: anything but the position, or the
// position otherwise than by playing, as after a seek; and whatever it is when read after a kick, which a read under
// way then doesn't stand for. A room that left the household (Gone) is said once.
func (l *live) poll(w *watcher) {
	l.mu.Lock()
	kicks := w.kicks // the kicks before this read: it answers them
	l.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), lanDeadline)
	defer cancel()
	snap := l.h.snapshot(ctx, pageWait)
	var s liveState
	var read nowPlaying
	var from [2]string
	if g, ok := snap.Topo.group(w.room); ok {
		if kicks != w.keptFor {
			w.keptFor, w.anew, w.quick = kicks, 2, 0
		}
		if w.anew > 0 {
			w.anew--
			w.kept = slow{}
		}
		n := readNow(ctx, g, snap.Names, snap.Models[g.ID], true, &w.kept)
		l.h.heard(g, n.err)
		var favs string
		n.Heart, favs = l.h.favState(ctx, snap.Favorites, n.item)
		s = stateOf(n)
		s.Favs = favs
		read, from = n, [2]string{g.ID, g.Host}
	} else {
		s.Gone = true
	}
	s.Groups = snap.Topo.groupsKey()
	// A track that plays and has no length yet is loading, as a room that has only just been told to play: read again
	// soon, a few times, for its length (the page has no bar without it), rather than at the next interval.
	if loading(s) {
		w.quick++
	} else {
		w.quick = 0
	}
	now := time.Now()
	l.mu.Lock()
	w.latest, w.latestAt, w.latestNow, w.latestFor = s, now, read, from
	l.mu.Unlock()
	moved := s.Elapsed - w.was.Elapsed
	if w.was.Playing {
		moved -= int(now.Sub(w.at).Round(time.Second) / time.Second)
	}
	same := s
	same.Elapsed = w.was.Elapsed
	told := !w.at.IsZero() && kicks == w.told && same == w.was && moved <= liveDrift && moved >= -liveDrift
	l.mu.Lock()
	defer l.mu.Unlock()
	waiting := false // a page that joined after a reading older than its own (follow): this one is its first
	for _, has := range w.subs {
		waiting = waiting || !has
	}
	if told && !waiting {
		return
	}
	b, err := json.Marshal(s)
	if err != nil {
		return
	}
	if !told {
		w.was, w.at, w.told = s, now, kicks
	}
	for ch, has := range w.subs {
		if told && has {
			continue // a page that has it: nothing new
		}
		select { // the newest only: one a page hasn't taken yet gives way
		case <-ch:
		default:
		}
		ch <- b
		w.subs[ch] = true
	}
}

// events streams what a room plays to its page, as it changes (server-sent events): the page's own room (?room=),
// whatever another tab chose since; without one, the device's.
func (w *web) events(rw http.ResponseWriter, r *http.Request) {
	// Right after a start (an update), its page asking again: the first search ends first, however long it takes,
	// so a room not found yet isn't told gone; after it, none means none is there.
	if !w.h.searched(r.Context()) {
		return
	}
	snap := w.h.snapshot(r.Context(), pageWait)
	room, ok := r.URL.Query().Get("room"), false
	if room == "" {
		_, room, ok = chosenGroup(r, snap)
	} else {
		_, ok = snap.Topo.group(room)
	}
	if !ok {
		rw.WriteHeader(http.StatusNoContent) // no such room: the page stops asking, and comes anew (live.js)
		return
	}
	rc := http.NewResponseController(rw)
	hd := rw.Header()
	hd.Set("Content-Type", "text/event-stream")
	hd.Set("Cache-Control", "no-store")
	rc.SetWriteDeadline(time.Now().Add(streamWriteWait))
	rw.WriteHeader(http.StatusOK)
	if err := rc.Flush(); err != nil {
		return
	}
	rc.SetWriteDeadline(time.Time{}) // idle streams have no deadline
	// When the page's own reading began, Unix ms: the stream starts with a reading after it only.
	since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	ch, done := w.live.follow(room, time.UnixMilli(since))
	defer done()
	beat := time.NewTicker(liveBeat)
	defer beat.Stop()
	var buf bytes.Buffer
	for {
		var b []byte
		select {
		case <-r.Context().Done():
			return
		case <-w.stopping:
			return
		case b = <-ch:
		case <-beat.C:
		}
		rc.SetWriteDeadline(time.Now().Add(streamWriteWait))
		if b != nil {
			buf.Reset()
			buf.WriteString("data: ")
			buf.Write(b)
			buf.WriteString("\n\n")
			if _, err := rw.Write(buf.Bytes()); err != nil {
				return
			}
		} else {
			if _, err := io.WriteString(rw, ": \n\n"); err != nil {
				return
			}
		}
		if err := rc.Flush(); err != nil {
			return
		}
		rc.SetWriteDeadline(time.Time{})
	}
}

// inPlace: the form was sent by the page's script, which stays on the page: it gets 204, or the error's text, not a
// new page.
func inPlace(r *http.Request) bool { return r.Header.Get("X-Deck") == "1" }
