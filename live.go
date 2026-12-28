package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// Live: what a room plays, pushed to its open pages as it changes, only while at least one page follows it (one asking
// for every page on it). A change made from Deck is asked at once, and so is one the speaker tells of (events.go), a
// moment later. A room whose speaker doesn't tell of its changes (evented) is asked at the polling interval (-poll,
// 5 s unless told otherwise) instead, with an earlier read a second after the playing track's estimated end. The pages
// get it as server-sent events and move the progress themselves, four times a second; with no script, they show what
// was read when they loaded.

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
	eventFloor      = time.Second            // a read after events comes no sooner than this after the last one began
	laterReads      = 3                      // an evented room's reads for what is still to come (readNow), qualityRetry apart
	eventSafe       = time.Minute            // an evented room and its queue's counter read this often too (due)
	// A room is read a moment after its speaker told of a change, one read for the change's events (settle):
	// eventPause after most, as a room's volume and its group's come 12 ms apart, and a volume dragged in the Sonos
	// app sends them on and on (read about four times a second then); eventSettle after what plays changed, as a
	// track change or a seek sends two, 250 to 350 ms apart, while its player opens the new track: one read, once it
	// plays, rather than two as it starts.
	eventPause  = 250 * time.Millisecond
	eventSettle = 500 * time.Millisecond
)

// liveState is what a page shows of what plays.
type liveState struct {
	Room     string `json:"room"`
	Failed   bool   `json:"failed"`
	Playing  bool   `json:"playing"`
	Starting bool   `json:"starting"` // the speaker is still opening the track: the bar waits at Elapsed
	Title    string `json:"title"`
	By       string `json:"by"`
	Album    string `json:"album"`
	Cover    string `json:"cover"` // the cover's address on Deck, or ""
	Source   string `json:"source"`
	Badge    string `json:"badge"`    // the source's icon on the cover, by name; "" for none
	BadgeArt string `json:"badgeArt"` // in its place, a music server's logo: its address on Deck
	Format   string `json:"format"`
	Lossless bool   `json:"lossless"`
	PlayFail bool   `json:"playFailed"` // Format says a room on its own couldn't play its track: in the warning color
	Output   string `json:"output"`     // a room on its own: what its output does with what plays
	OutWarn  bool   `json:"outputWarn"` // and that it resamples
	OutName  string `json:"outputName"` // and the name of what it plays to
	OutDry   string `json:"outputDry"`  // and how many times it ran out of sound in this track, in the warning color
	Elapsed  int    `json:"elapsed"`
	Ms       int    `json:"ms"` // the place to the millisecond, as the speaker tells it; -1 where it tells whole seconds alone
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
	Queue    string `json:"queue"`    // the queue's, as read after the speaker told of a change: its open page, likewise
	Groups   string `json:"groups"`   // the grouping in short (groupsKey): open pages read their room lists again when it moves
	Gone     bool   `json:"gone"`     // the room isn't in the household any more: its pages come anew, with the rooms there are
	Can      can    `json:"can"`      // what the buttons may do now, as the speaker allows it
	StopOnly bool   `json:"stopOnly"` // Play/Pause stops what plays: it shows Stop
}

func stateOf(n nowPlaying) liveState {
	return liveState{Ms: n.Ms, Room: n.Room, Failed: n.Failed, Playing: n.Playing, Title: n.Title, By: n.By, Album: n.Album,
		Cover: artPath(n.Cover), Source: n.Source, Badge: n.Badge, BadgeArt: artPath(n.BadgeArt), Format: n.Format, Lossless: n.Lossless, PlayFail: n.PlayFailed,
		Output: n.Output, OutWarn: n.OutputWarn, OutName: n.OutputName, OutDry: n.OutputDry, Elapsed: n.Elapsed,
		Length: n.Length, Index: n.Index, Key: n.Key, Sleep: n.Sleep, Volume: n.Volume, Muted: n.Muted,
		HasMode: n.HasMode, Shuffle: n.Mode.Shuffle, Repeat: n.Mode.Repeat, Heart: n.Heart, Can: n.Can,
		StopOnly: n.StopOnly, Starting: n.Starting}
}

// live follows rooms for their pages: a watcher per room followed. moved, when set, is told when the players the
// watchers read from change: one begins or ends, or its room is grouped anew (the speakers' events follow them).
type live struct {
	h     *household
	every time.Duration // the polling interval
	moved func()
	// whyPolled says why a room the player at host plays (lone: a room on its own) is polled, "" when it isn't: its
	// player tells of its changes (events.go). nil: every room is polled.
	whyPolled func(host string, lone bool) string
	// probe tries the player at host for a room no page follows: why it would be polled, "" when it wouldn't.
	probe func(ctx context.Context, host string) string
	// lost: a read of a room the player at host plays went unanswered; it may have started anew.
	lost     func(host string)
	mu       sync.Mutex
	watchers map[string]*watcher      // by the room's id
	reading  map[[2]string]*groupRead // a group's read under way, by its id and host
}

func newLive(h *household, every time.Duration) *live {
	return &live{h: h, every: every, watchers: map[string]*watcher{}, reading: map[[2]string]*groupRead{}}
}

// groupRead is a read of a group under way: the rooms of a group followed each have a watcher, which an event of
// the group's player nudges all at once, and they share it.
type groupRead struct {
	began time.Time
	done  chan struct{}
	n     nowPlaying
}

// watcher asks one room what plays while pages follow it, and tells them when that changes.
type watcher struct {
	room string
	subs map[chan []byte]time.Time // the pages following, each with when its own reading began; zero once it was sent a state
	was  liveState                 // the last state sent, to tell a change from playing on
	at   time.Time                 // when it was read; zero till one is sent
	kick chan struct{}
	// nudge has it read a moment later: the speaker told of a change (heard) at heardAt, the burst's first, which asked
	// for pause, the longest of the burst's (under l.mu).
	nudge   chan struct{}
	pause   time.Duration
	heardAt time.Time
	// readAt is when the last read began, and asked when the read to come was asked for: a read of the group begun
	// since, another watcher's, answers it (shared). Only run uses them.
	readAt, asked time.Time
	// latest is the last state read, sent or not (a track playing on isn't), and when; latestBegan is when that read
	// began, which is how new it is: a page that starts following gets it where its own reading began before that, its
	// place moved on since. Zero: a change came while it was read, or a page found it otherwise (under l.mu).
	latest      liveState
	latestAt    time.Time
	latestBegan time.Time
	latestNow   nowPlaying // the same as the reader gave it, for a page that starts without waiting (known)
	latestFor   [2]string  // the group it was read from, its id and host: none when the room wasn't in the household
	latestLone  bool       // and that group is a room on its own (SoPlay), whose player tells of fewer changes
	// evented: the room's player tells of its changes, so it isn't polled, and its latest stands however old (under
	// l.mu; written by run alone).
	evented bool
	// queueAsked: the speaker told of a change to the queue, whose counter the next read asks (under l.mu); queue is
	// the counter as last read, for the group read from, asked at queueAt, eventSafe ago at most; queueAgain: the
	// last ask failed, and the next look asks once more (only run uses these four).
	queueAsked bool
	queue      string
	queueAt    time.Time
	queueAgain bool
	// kicks counts the changes made from Deck (kick, under l.mu); told, those the last state sent was read after. A
	// state read after a kick goes out whatever it is: a seek within the drift (2s) too.
	kicks, told uint64
	// opening: the next read answers a Next or Previous (opens, under l.mu): a speaker says its track plays at 0:00 a
	// moment before it opens it, so that read holds the bar (Starting) whatever it says, as one that finds it opening.
	opening bool
	// kept is the play mode and the transport actions, not asked at every read (slow, sonos.go); anew counts the reads
	// that ask them whatever is kept: the one after a change made from Deck (keptFor: the kicks seen) and the next,
	// as a speaker can be a moment behind, a queue still filling. Only run uses them.
	kept    slow
	keptFor uint64
	anew    int
	quick   int // the reads in a row of a track that plays and has no length yet; only run uses it
	// later: the reads in a row that found something still to come, a track's quality or a station's format
	// (readNow): an evented room is read again for it, up to laterReads times (only run uses it)
	later int
}

// follow adds a page to room's followers, with the room's state as it is now if its read began after since (the page's
// own reading, which one begun before it would only set back): the latest, its place moved on by the time since while
// it plays (not the last one sent, which can be a track's start, minutes before); the returned function lets it go.
func (l *live) follow(room string, since time.Time) (<-chan []byte, func()) {
	ch := make(chan []byte, 1)
	l.mu.Lock()
	w, ok := l.watchers[room]
	if !ok {
		w = &watcher{room: room, subs: map[chan []byte]time.Time{}, kick: make(chan struct{}, 1),
			nudge: make(chan struct{}, 1)}
		l.watchers[room] = w
		go l.run(w)
	}
	fresh := w.latestBegan.After(since)
	if w.subs[ch] = since; fresh { // else it waits for the next reading begun after its own, whatever it is (poll)
		w.subs[ch] = time.Time{}
	}
	switch {
	case fresh:
		s := w.latest
		if s.Playing && !s.Starting { // a track still being opened hasn't moved, as poll counts it
			since := time.Since(w.latestAt)
			s.Elapsed, s.Ms = moveOn(s.Elapsed, s.Length, since), moveOnMs(s.Ms, s.Length, since)
		}
		if b, err := json.Marshal(s); err == nil {
			ch <- b
		}
	case w.evented: // an evented room is read on a change alone: this page's reading comes from a read now
		select {
		case w.nudge <- struct{}{}:
		default:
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

// moveOnMs is moveOn for an exact place, ms into the track; -1 (none) stays.
func moveOnMs(ms, length int, since time.Duration) int {
	if ms < 0 {
		return ms
	}
	ms += int(since / time.Millisecond)
	if length > 0 {
		ms = min(ms, length*1000)
	}
	return ms
}

// known is what room's watcher read last, for a page that won't wait for the speaker: g's name, and the place moved on
// while it plays. Not when no page follows the room, when it was read from another group than g (the room was grouped
// anew since), longer ago than liveFresh while the room is polled, or when the room didn't answer then: such a page
// waits for its own read.
func (l *live) known(id string, g room) (nowPlaying, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.last(id, g)
}

// last is known, under l.mu.
func (l *live) last(id string, g room) (nowPlaying, bool) {
	w := l.watchers[id]
	if w == nil || w.latestFor != [2]string{g.ID, g.Host} || w.latest.Failed ||
		!w.evented && time.Since(w.latestAt) > liveFresh {
		return nowPlaying{}, false
	}
	n := w.latestNow
	n.Room = g.Name
	if n.Playing && !n.Starting {
		since := time.Since(w.latestAt)
		n.Elapsed, n.Ms = moveOn(n.Elapsed, n.Length, since), moveOnMs(n.Ms, n.Length, since)
	}
	return n, true
}

// seen: a page has just read room id itself (n; full: as its stream does, readNow). Where that is what its watcher has,
// its place but for the drift, and the room's player tells of its changes, and told of none since, the watcher's latest
// is as new as n, so the page that follows gets it, with no read of the watcher's own (follow). A page that isn't full
// asked no play mode, sleep timer or service's format, and shows none of them: the watcher's stand. Where the page found
// something else, that latest is no page's to start from, and the next read keeps nothing (stale).
func (l *live) seen(id string, g room, n nowPlaying, full bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	k, ok := l.last(id, g)
	if !ok || n.Failed {
		return
	}
	w, got, has, d := l.watchers[id], stateOf(n), stateOf(k), n.Elapsed-k.Elapsed
	got.Elapsed, got.Ms = has.Elapsed, has.Ms
	if !full {
		got.HasMode, got.Shuffle, got.Repeat, got.Sleep = has.HasMode, has.Shuffle, has.Repeat, has.Sleep
		got.Format, got.Lossless = has.Format, has.Lossless
	}
	switch same := got == has && d <= liveDrift && d >= -liveDrift; {
	case !same:
		w.stale()
	case same && w.evented && w.heardAt.IsZero() && w.kicks == w.told:
		w.latest.Elapsed, w.latest.Ms, w.latestNow.Elapsed, w.latestNow.Ms = k.Elapsed, k.Ms, k.Elapsed, k.Ms
		w.latestAt = time.Now()
		w.latestBegan = w.latestAt
	}
}

// timed: Room settings has just read room id's sleep timer, minutes to go; as seen, where its watcher has another.
func (l *live) timed(id string, minutes int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if w := l.watchers[id]; w != nil && w.latest.Sleep != minutes {
		w.stale()
	}
}

// stale: a page found w's room otherwise than latest has it, with no word of a change. No page starts from it, nor from
// a read under way, and the next asks the play mode, the buttons and the sleep timer too, which w keeps for a while
// (slow). That one comes at once: a page may wait for the read under way, and no event tells of this. Under l.mu.
func (w *watcher) stale() {
	w.kicks++
	w.latestBegan = time.Time{}
	select {
	case w.nudge <- struct{}{}:
	default:
	}
}

// heard: the player at host told of a change (events.go). Each room read from it is read pause later (settle), to
// answer every event of the change at once: played, what plays changed (its play state, its track, its play mode),
// which is read as one made from Deck is, the play mode and the buttons anew, and sent whatever it is (kick); queue,
// its queue, whose counter that read asks. A room on its own (SoPlay) has no queue's event: its event of what plays
// tells of a change to its queue too, as a track taken out or the queue cleared there, so that read asks the counter.
func (l *live) heard(host string, played, queue bool, pause time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, w := range l.watchers {
		if w.latestFor[1] != host {
			continue
		}
		if played {
			w.kicks++
		}
		w.queueAsked, w.pause = w.queueAsked || queue || played && w.latestLone, max(w.pause, pause)
		if w.heardAt.IsZero() {
			w.heardAt = time.Now()
		}
		select {
		case w.nudge <- struct{}{}:
		default:
		}
	}
}

// heardAll has every room followed read pause later: the household's player told of a change that may be any
// room's, as to the grouping or the favorites.
func (l *live) heardAll(pause time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, w := range l.watchers {
		w.pause = max(w.pause, pause)
		if w.heardAt.IsZero() {
			w.heardAt = time.Now()
		}
		select {
		case w.nudge <- struct{}{}:
		default:
		}
	}
}

// players are the players the rooms followed are read from, each with whether it's a room on its own's.
func (l *live) players() map[string]bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make(map[string]bool, len(l.watchers))
	for _, w := range l.watchers {
		if host := w.latestFor[1]; host != "" {
			out[host] = w.latestLone
		}
	}
	return out
}

// opens has room's next read hold the bar of the track it finds at 0:00 (opening): a Next or Previous was made.
func (l *live) opens(room string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if w := l.watchers[room]; w != nil {
		w.opening = true
	}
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

// loading: a track that plays and has no length yet, or is still opening, as a room that has only just been told to
// play (or a station, which never has a length: the reads for it are few, see quickReads).
func loading(s liveState) bool {
	return s.Playing && (s.Length == 0 || s.Starting) && !s.Failed && !s.Gone
}

// run asks w's room when kicked or nudged, and while its player doesn't tell of its changes (evented), at the
// polling interval too, sooner at a track's end (next), until no page follows it. For an evented room the interval is
// a look without a read (due): whether it's still evented, and still followed.
func (l *live) run(w *watcher) {
	t := time.NewTimer(l.every)
	defer t.Stop()
	read := true
	w.asked = time.Now()
	for {
		started := time.Now()
		if read {
			w.readAt = started
			l.poll(w)
		}
		t.Reset(l.next(w, started, time.Now()))
		ticked := false
		select {
		case <-t.C:
			ticked = true
			w.asked = time.Now()
		case <-w.kick:
			w.asked = time.Now()
		case <-w.nudge:
			w.asked = l.settle(w)
		}
		evented := l.evented(w)
		l.mu.Lock()
		read = due(w, ticked, evented, time.Now())
		w.evented, w.pause, w.heardAt = evented, 0, time.Time{}
		if len(w.subs) == 0 {
			delete(l.watchers, w.room)
			l.mu.Unlock()
			l.told()
			return
		}
		l.mu.Unlock()
	}
}

// due tells whether run reads w's room after a wait its timer ended (ticked) or not: after a kick or a nudge always;
// at the interval, a room that isn't evented, and an evented one for what's still to come (later), or once its last
// read or its queue's counter is eventSafe old, as an event lost on the way would leave it stale till the next: each
// on its own, as a read for an event asks no counter. (An evented room's last read found its group, so it asked the
// counter if it was due: queueAt is set.) A counter that couldn't be read is asked once more at the next look. Nor does
// a page that still waits for its first state wait longer than the interval. Under l.mu.
func due(w *watcher, ticked, evented bool, now time.Time) bool { // a track being opened too (stillOpening)
	for _, since := range w.subs {
		if !since.IsZero() {
			return true
		}
	}
	return !ticked || !evented || stillOpening(w) || w.later > 0 && w.later <= laterReads || w.queueAgain ||
		now.Sub(w.readAt) >= eventSafe || now.Sub(w.queueAt) >= eventSafe
}

// stillOpening: the last read found the room's track being opened (Starting), and it was read so up to quickReads
// times in a row: it's read again soon, whether its player tells of it or not. Only run uses it.
func stillOpening(w *watcher) bool { return w.latest.Starting && w.quick > 0 && w.quick <= quickReads }

// settle waits for the change a nudge told of to settle before w's room is read: one read for a burst of events, the
// longest pause one of them asked for after the first came (the burst's later events can raise it, not put it off),
// and no sooner than eventFloor after the last read began, so a volume dragged elsewhere is read once a second, but
// for a track being opened (stillOpening), read eventPause after the last read, its bar held till it plays; a
// change made from Deck (kick) ends the wait at once, and a nudge without an event (a page joining) waits for
// nothing. When the read was asked for: as the first event came, or the kick. Only run calls it.
func (l *live) settle(w *watcher) time.Time {
	asked := time.Now()
	var t *time.Timer
wait:
	for {
		l.mu.Lock()
		first := w.heardAt
		due := first.Add(w.pause)
		if !first.IsZero() {
			asked = first
			if floor := w.readAt.Add(eventFloor); floor.After(due) {
				due = floor
			}
		}
		if stillOpening(w) { // a track being opened: read eventPause after the last read, whatever its events say
			due = w.readAt.Add(eventPause)
		}
		l.mu.Unlock()
		rest := time.Until(due)
		if rest <= 0 {
			break
		}
		if t == nil {
			t = time.NewTimer(rest)
			defer t.Stop()
		} else {
			t.Reset(rest)
		}
		select {
		case <-t.C:
		case <-w.kick:
			asked = time.Now()
			break wait
		}
	}
	for _, c := range [...]chan struct{}{w.kick, w.nudge} { // what came meanwhile, this read answers (kicks)
		select {
		case <-c:
			if c == w.kick {
				asked = time.Now()
			}
		default:
		}
	}
	return asked
}

// evented: w's room's player tells of its changes (whyPolled), and answered the last read. Only run calls it.
func (l *live) evented(w *watcher) bool {
	host := w.latestFor[1]
	return l.whyPolled != nil && host != "" && !w.latest.Failed && l.whyPolled(host, w.latestLone) == ""
}

// eventState is room x's events, as its About card says them: "Enabled · live" when its player tells of its changes,
// else why not and the polling instead, as "Refused · polling every 5 seconds". A room a page follows, as its watcher
// has them; another, as its group's player answers a probe.
func (l *live) eventState(ctx context.Context, x room) string {
	l.mu.Lock()
	var host string
	var lone, failed bool
	w := l.watchers[x.ID]
	for _, o := range l.watchers { // another room's, of the group this one leads: its player is followed already
		if w == nil && o.latestFor[1] == x.Host {
			w = o
		}
	}
	if w != nil {
		host, lone, failed = w.latestFor[1], w.latestLone, w.latest.Failed
	}
	l.mu.Unlock()
	var why string
	switch {
	case l.whyPolled == nil:
		why = "Disabled" // no events hooked up, as in a test: SoDeck itself doesn't start without its event port
	case host == "":
		why = l.probe(ctx, x.Host)
	case failed:
		why = "No answer" // the room's own, at its last read
	default:
		why = l.whyPolled(host, lone)
	}
	if why == "" {
		return "Enabled · live"
	}
	every := "every second"
	if l.every != time.Second {
		every = "every " + strconv.FormatFloat(l.every.Seconds(), 'f', -1, 64) + " seconds"
	}
	return why + " · polling " + every
}

// told tells moved, when set, that the players followed changed.
func (l *live) told() {
	if l.moved != nil {
		l.moved()
	}
}

// next waits until the next poll is due, counting the read itself in the interval. Slow reads never overlap.
// A playing track's estimated end brings the next read forward by up to an interval; once that deadline has
// passed, polling returns to its normal cadence. An evented room has the interval alone: its player tells of a
// track's end, and of a length found, too. Only run reads w.was, w.at and w.evented. A track being opened is read
// again eventPause after, evented or not (stillOpening), so its bar moves as it plays.
func (l *live) next(w *watcher, started, now time.Time) time.Duration {
	d := max(time.Duration(0), l.every-now.Sub(started))
	if stillOpening(w) {
		return max(0, eventPause-now.Sub(started))
	}
	if w.evented {
		if w.later > 0 && w.later <= laterReads { // read again for what's still to come, as nothing tells of it
			return max(0, qualityRetry-now.Sub(started))
		}
		return d
	}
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
	opening := w.opening
	w.opening = false
	queue := w.queueAsked
	w.queueAsked = false
	l.mu.Unlock()
	again := w.queueAgain // this read is the one more ask after a failed one
	w.queueAgain = false
	began := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), lanDeadline)
	defer cancel()
	snap := l.h.snapshot(ctx, pageWait)
	var s liveState
	var read nowPlaying
	var from [2]string
	var lone bool
	if g, ok := snap.Topo.group(w.room); ok {
		if kicks != w.keptFor {
			w.keptFor, w.anew, w.quick = kicks, 2, 0
		}
		if w.anew > 0 {
			w.anew--
			w.kept = slow{}
		}
		from, lone = [2]string{g.ID, g.Host}, g.Lone
		if from != w.latestFor {
			w.queue, w.queueAt, again = "", time.Time{}, false // another group's queue: its counter asked now
		}
		var rev uint64
		var revErr error
		var wg sync.WaitGroup
		if queue = queue || again || time.Since(w.queueAt) >= eventSafe; queue {
			w.queueAt = time.Now()
			wg.Go(func() { rev, revErr = queueRev(ctx, g) })
		}
		n := l.shared(from, w.asked, func() nowPlaying {
			n := readNow(ctx, g, snap.Names, snap.Models[g.ID], true, &w.kept)
			l.h.source(&n, snap)
			return n
		})
		began = n.began // maybe another watcher's read
		wg.Wait()
		switch {
		case queue && revErr == nil:
			w.queue = strconv.FormatUint(rev, 10)
		case queue:
			w.queueAgain = !again // once more, not on and on: then eventSafe, as before
		}
		l.h.heard(g, n.err)
		if _, answered := errors.AsType[*statusError](n.err); n.Failed && !answered && l.lost != nil {
			l.lost(g.Host)
		}
		var favs string
		n.Heart, favs = l.h.favState(ctx, snap.Favorites, n.item)
		n.Starting = n.Starting || opening && n.Playing && n.Elapsed == 0 // the page's copy too (known)
		s = stateOf(n)
		s.Favs, s.Queue = favs, w.queue
		read = n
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
	if read.pending {
		w.later++
	} else {
		w.later = 0
	}
	now := time.Now()
	l.mu.Lock()
	repointed := from[1] != w.latestFor[1]
	if w.kicks != kicks {
		began = time.Time{} // a change came meanwhile: the next read answers it, and the pages that wait
	}
	w.latest, w.latestAt, w.latestBegan, w.latestNow, w.latestFor, w.latestLone = s, now, began, read, from, lone
	l.mu.Unlock()
	if repointed {
		l.told()
	}
	moved := s.Elapsed - w.was.Elapsed
	if w.was.Playing && !w.was.Starting {
		moved -= int(now.Sub(w.at).Round(time.Second) / time.Second)
	}
	same := s
	same.Elapsed, same.Ms = w.was.Elapsed, w.was.Ms
	told := !w.at.IsZero() && kicks == w.told && same == w.was && moved <= liveDrift && moved >= -liveDrift
	l.mu.Lock()
	defer l.mu.Unlock()
	waiting := false // a page that joined after a reading older than its own (follow): this one is its first
	for _, since := range w.subs {
		waiting = waiting || !since.IsZero() && began.After(since)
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
	for ch, since := range w.subs {
		if told && since.IsZero() || !since.IsZero() && !began.After(since) {
			continue // a page that has it: nothing new; or one whose own reading is newer: it waits for the next
		}
		select { // the newest only: one a page hasn't taken yet gives way
		case <-ch:
		default:
		}
		ch <- b
		w.subs[ch] = time.Time{}
	}
}

// shared is a read of the group from (its id and host) by read, or the one of another watcher of the group's rooms
// under way that began after this one was asked for (asked), and so answers it too.
func (l *live) shared(from [2]string, asked time.Time, read func() nowPlaying) nowPlaying {
	l.mu.Lock()
	if r := l.reading[from]; r != nil && !r.began.Before(asked) {
		l.mu.Unlock()
		<-r.done
		return r.n
	}
	r := &groupRead{began: time.Now(), done: make(chan struct{})}
	l.reading[from] = r
	l.mu.Unlock()
	defer close(r.done)
	r.n = read()
	r.n.began = r.began
	l.mu.Lock()
	if l.reading[from] == r {
		delete(l.reading, from)
	}
	l.mu.Unlock()
	return r.n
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
