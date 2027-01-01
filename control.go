package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// What Deck tells the speakers: the transport, the volume and the queue, always on a group's coordinator.

const (
	batchSize = 16  // the most AddMultipleURIsToQueue takes per call
	maxQueue  = 500 // tracks per play: an album at once, and a long list in a window from the tapped track
	restartS  = 5   // past this, Previous goes back to the track's start, as in most players
	volStep   = 2   // per press of − or +, unless the device chose another (Settings › Volume step), as the apps' buttons
	noTrack   = 711 // the speakers' answer to a step past either end of the queue
	notHere   = 714 // a room on its own's answer to a link it can't play: illegal MIME type, in the speakers' words
)

const (
	startTries = 20                     // a track just started is waited for (untilPlaying) this many times,
	startEvery = 150 * time.Millisecond // this far apart: 3 s at most
)

// pick is a random start in a list of n, for Play all while shuffle is on; a test's is fixed.
var pick = rand.IntN

// shuffleAside turns shuffle off while the queue changes, as the speaker counts queue positions in its shuffled
// order, so a track's number in the order added would play another; shuffled: it was on. back puts it as it was,
// once a track just started (started) plays: shuffle on while it's still starting may have the speaker start another
// of the queue's, as the Sonos app doesn't.
func shuffleAside(ctx context.Context, g room) (shuffled bool, back func(started bool), err error) {
	m, err := readMode(ctx, g)
	if err != nil || !m.Shuffle {
		return false, func(bool) {}, nil // a mode that can't be read is left as it is
	}
	if err := setMode(ctx, g, mode{Repeat: m.Repeat}); err != nil {
		return true, func(bool) {}, err
	}
	return true, func(started bool) {
		c := context.WithoutCancel(ctx)
		if started {
			untilPlaying(c, g)
		}
		setMode(c, g, m)
	}, nil
}

// untilPlaying waits for g to play, startTries times at most.
func untilPlaying(ctx context.Context, g room) {
	for range startTries {
		if s, err := transportState(ctx, g); err != nil || s == "PLAYING" {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(startEvery):
		}
	}
}

func avt(ctx context.Context, host, action, args string, names ...string) ([]string, error) {
	return soap(ctx, "http://"+host+"/MediaRenderer/AVTransport/Control", "AVTransport", action,
		"<InstanceID>0</InstanceID>"+args, names...)
}

// avtSlow is avt for a call the speaker answers only once it has looked things up at a service (lanLookup).
func avtSlow(ctx context.Context, host, action, args string, names ...string) ([]string, error) {
	return soapWith(ctx, lanLookup, "http://"+host+"/MediaRenderer/AVTransport/Control", "AVTransport", action,
		"<InstanceID>0</InstanceID>"+args, names...)
}

func transportState(ctx context.Context, g room) (string, error) {
	s, _, err := transportInfo(ctx, g)
	return s, err
}

// transportInfo is g's play state, such as PLAYING, and its status: ERROR_OCCURRED where its track couldn't be played,
// as a room on its own tells it, else OK, or "" from a device that doesn't say. The same request as the state alone.
func transportInfo(ctx context.Context, g room) (state, status string, err error) {
	out, err := avt(ctx, g.Host, "GetTransportInfo", "", "CurrentTransportState", "CurrentTransportStatus")
	if err != nil {
		return "", "", err
	}
	return out[0], out[1], nil
}

// toggle pauses what plays, else plays: the state is read right before, never trusted from an earlier page.
func toggle(ctx context.Context, g room) error {
	s, err := transportState(ctx, g)
	if err != nil {
		return err
	}
	if s == "PLAYING" || s == "TRANSITIONING" {
		stop := "Pause" // a stream that can't pause, stops
		if acts, err := transportActions(ctx, g); err == nil && stopOnly(acts) {
			stop = "Stop"
		}
		_, err = avt(ctx, g.Host, stop, "")
	} else {
		_, err = avt(ctx, g.Host, "Play", "<Speed>1</Speed>")
	}
	return err
}

// next goes to the next track; on the last one, with repeat off, there's none, and nothing happens.
func next(ctx context.Context, g room) error {
	if _, err := avt(ctx, g.Host, "Next", ""); upnpCode(err) != noTrack {
		return err
	}
	return nil
}

// previous goes back to the track's start once it has played more than restartS, else to the track before; on the
// first track, its start too. Only where the track has a length to seek in: a stream or the TV gets Previous as is.
func previous(ctx context.Context, g room) error {
	pos, err := avt(ctx, g.Host, "GetPositionInfo", "", "TrackDuration", "RelTime")
	if err != nil {
		return err
	}
	seeks := seconds(pos[0]) > 0
	if seeks && seconds(pos[1]) > restartS {
		return seek(ctx, g, 0)
	}
	_, err = avt(ctx, g.Host, "Previous", "")
	if seeks && upnpCode(err) == noTrack {
		return seek(ctx, g, 0)
	}
	return err
}

func seek(ctx context.Context, g room, s int) error {
	_, err := avt(ctx, g.Host, "Seek", "<Unit>REL_TIME</Unit><Target>"+hms(s)+"</Target>")
	return err
}

// skip moves the track s seconds on, or back when negative, from where it is: the speaker stops at the start, and past
// the end goes on to the next track. Taps in quick succession add up, each from where the last left it.
func skip(ctx context.Context, g room, s int) error {
	sign := "+"
	if s < 0 {
		sign, s = "-", -s
	}
	_, err := avt(ctx, g.Host, "Seek", "<Unit>TIME_DELTA</Unit><Target>"+sign+hms(s)+"</Target>")
	return err
}

// hms is "H:MM:SS" for the speaker.
func hms(s int) string {
	return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
}

// rc calls RenderingControl on one player; grc GroupRenderingControl on a group's coordinator.
func rc(ctx context.Context, host, action, args string, names ...string) ([]string, error) {
	return soap(ctx, "http://"+host+"/MediaRenderer/RenderingControl/Control", "RenderingControl", action,
		"<InstanceID>0</InstanceID><Channel>Master</Channel>"+args, names...)
}

func grc(ctx context.Context, host, action, args string, names ...string) ([]string, error) {
	return soap(ctx, "http://"+host+"/MediaRenderer/GroupRenderingControl/Control", "GroupRenderingControl", action,
		"<InstanceID>0</InstanceID>"+args, names...)
}

// groupSet keeps each group's volume changes in turn, a single room too, and the level Deck just gave a group,
// by the group's id, which stands for the group's volume for groupLag.
// Every speaker of the group got that level, but the group's leader counts the others' in a moment later, and says a
// level in between meanwhile: 26 on the way from 25 to 27. Asked right after, as the page is told at once and as the
// next press of − or + counts from it, the leader's own word would show 26 and have that press end one short.
// A level stands only for the speakers that got it: a group that is joined or left meanwhile is asked. And a change
// to a group's volume takes its turn (mu), its reading and all its settings together, so two presses of + that come
// at the same moment add two steps, not one twice.
var groupSet sync.Map // group id → *groupVolume

type groupVolume struct {
	mu   sync.Mutex
	last atomic.Pointer[setLevel]
}

type setLevel struct {
	v       int
	at      time.Time
	players []string // the speakers that got it, sorted
}

var groupLag = 2 * time.Second

// justSet is the level Deck gave g's speakers within groupLag, if they are the same speakers still.
func justSet(g room) (int, bool) {
	s, ok := groupSet.Load(g.ID)
	if !ok {
		return 0, false
	}
	last := &s.(*groupVolume).last
	l := last.Load()
	if l == nil {
		return 0, false
	}
	if time.Since(l.at) >= groupLag {
		last.CompareAndSwap(l, nil)
		return 0, false
	}
	return l.v, slices.Equal(l.players, slices.Sorted(slices.Values(g.Players)))
}

// volume is the group's volume, or the room's own; -1 when unknown.
func volume(ctx context.Context, g room) int {
	var out []string
	var err error
	if g.Members > 0 {
		if v, ok := justSet(g); ok {
			return v
		}
		out, err = grc(ctx, g.Host, "GetGroupVolume", "", "CurrentVolume")
	} else {
		out, err = rc(ctx, g.Own, "GetVolume", "", "CurrentVolume")
	}
	if err != nil {
		return -1
	}
	v, err := strconv.Atoi(out[0])
	if err != nil {
		return -1
	}
	return v
}

// setVolume sets the room's volume. A group's is absolute, unlike the Sonos app's: every speaker gets v itself,
// side by side; one that doesn't answer doesn't keep the others from theirs.
func setVolume(ctx context.Context, g room, v int) error {
	return changeVolume(ctx, g, v, false)
}

// changeVolume sets the room's volume to v, or with step moves it by v from what it is. A group's change takes its
// turn among the group's (groupSet), a single room too: the level it reads is the one the change before it left.
func changeVolume(ctx context.Context, g room, v int, step bool) error {
	s, _ := groupSet.LoadOrStore(g.ID, &groupVolume{})
	gv := s.(*groupVolume)
	gv.mu.Lock()
	defer gv.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err // given up while it waited its turn
	}
	if step {
		at := volume(ctx, g)
		if at < 0 {
			return errors.New("no volume from " + g.Name)
		}
		v += at
	}
	v = min(max(v, 0), 100)
	d := "<DesiredVolume>" + strconv.Itoa(v) + "</DesiredVolume>"
	if g.Members == 0 {
		gv.last.Store(nil) // an earlier group's level no longer stands
		_, err := rc(ctx, g.Own, "SetVolume", d)
		return err
	}
	errs := make([]error, len(g.Players))
	var wg sync.WaitGroup
	for i, p := range g.Players {
		wg.Go(func() { _, errs[i] = rc(ctx, p, "SetVolume", d) })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		gv.last.Store(nil) // some speakers may have the new level, some the old: the leader is asked
		return err
	}
	// What the group has now, whatever its leader says for a moment.
	gv.last.Store(&setLevel{v: v, at: time.Now(), players: slices.Sorted(slices.Values(g.Players))})
	return nil
}

// stepVolume moves the volume by d from what it is right now. A room on its own is asked for the step itself: a
// phone may have as few as fifteen levels, where a level d from the one it tells of is the same one again. Asked
// to move, it moves one of its own at least.
func stepVolume(ctx context.Context, g room, d int) error {
	if g.Lone {
		_, err := rc(ctx, g.Own, "SetRelativeVolume", "<Adjustment>"+strconv.Itoa(d)+"</Adjustment>")
		return err
	}
	return changeVolume(ctx, g, d, true)
}

func muted(ctx context.Context, g room) bool {
	m, err := readMute(ctx, g)
	return err == nil && m
}

// readMute is muted with its error: a state that couldn't be read isn't "not muted".
func readMute(ctx context.Context, g room) (bool, error) {
	var out []string
	var err error
	if g.Members > 0 {
		out, err = grc(ctx, g.Host, "GetGroupMute", "", "CurrentMute")
	} else {
		out, err = rc(ctx, g.Own, "GetMute", "", "CurrentMute")
	}
	if err != nil {
		return false, err
	}
	// UPnP's booleans; an answer without the state, or with another word, is as unread
	switch strings.ToLower(strings.TrimSpace(out[0])) {
	case "1", "true", "yes":
		return true, nil
	case "0", "false", "no":
		return false, nil
	}
	return false, errors.New("no mute state from " + g.Name)
}

// toggleMute mutes or unmutes, from the state read right before: nothing when it can't be read.
func toggleMute(ctx context.Context, g room) error {
	m, err := readMute(ctx, g)
	if err != nil {
		return err
	}
	d := "<DesiredMute>1</DesiredMute>"
	if m {
		d = "<DesiredMute>0</DesiredMute>"
	}
	if g.Members > 0 {
		_, err = grc(ctx, g.Host, "SetGroupMute", d)
	} else {
		_, err = rc(ctx, g.Own, "SetMute", d)
	}
	return err
}

// mode is Sonos's play mode split into its two switches; repeat is "", "all" or "one".
type mode struct {
	Shuffle bool
	Repeat  string
}

func parseMode(m string) mode {
	md := mode{Shuffle: strings.HasPrefix(m, "SHUFFLE")}
	switch m {
	case "REPEAT_ALL", "SHUFFLE":
		md.Repeat = "all"
	case "REPEAT_ONE", "SHUFFLE_REPEAT_ONE":
		md.Repeat = "one"
	}
	return md
}

func (m mode) upnp() string {
	switch {
	case m.Repeat == "all" && m.Shuffle:
		return "SHUFFLE"
	case m.Repeat == "all":
		return "REPEAT_ALL"
	case m.Repeat == "one" && m.Shuffle:
		return "SHUFFLE_REPEAT_ONE"
	case m.Repeat == "one":
		return "REPEAT_ONE"
	case m.Shuffle:
		return "SHUFFLE_NOREPEAT"
	}
	return "NORMAL"
}

func readMode(ctx context.Context, g room) (mode, error) {
	out, err := avt(ctx, g.Host, "GetTransportSettings", "", "PlayMode")
	if err != nil {
		return mode{}, err
	}
	return parseMode(out[0]), nil
}

func setMode(ctx context.Context, g room, m mode) error {
	_, err := avt(ctx, g.Host, "SetPlayMode", "<NewPlayMode>"+m.upnp()+"</NewPlayMode>")
	return err
}

// heldBack is the error for a link a room on its own can't play, which Deck doesn't send it: the error the room
// would answer (notHere), with the link or the known DSD format, for a reason in plain words (reason).
type heldBack struct {
	link string
	dsd  bool
}

func (e *heldBack) Error() string { return e.Unwrap().Error() }

func (e *heldBack) Unwrap() error {
	return &statusError{status: http.StatusInternalServerError, code: notHere}
}

// playsHere is nil when g can play every link of uris: a speaker, any; a room on its own, what it fetches itself, a
// music server's file or a station's stream. Else the error such a room would answer. Asked before a queue is
// emptied for what it would then refuse.
func playsHere(g room, uris ...string) error {
	if !g.Lone {
		return nil
	}
	for _, u := range uris {
		if !loneStream(u) {
			return &heldBack{link: u}
		}
	}
	return nil
}

// tracksPlayHere checks all batches before a lone room's queue changes.
func tracksPlayHere(g room, tracks []entry) error {
	if g.Lone {
		for _, e := range tracks {
			if err := playsHere(g, e.Res.URL); err != nil {
				return err
			}
		}
	}
	return nil
}

// queueURI is the room's own queue, as the speaker names it.
func queueURI(g room) string { return "x-rincon-queue:" + g.ID + "#0" }

// queued: the room plays its queue, rather than a station or the TV.
func queued(ctx context.Context, g room) (bool, error) {
	out, err := avt(ctx, g.Host, "GetMediaInfo", "", "CurrentURI")
	if err != nil {
		return false, err
	}
	return out[0] == queueURI(g), nil
}

// cue puts queue position n (from 1) on, switching the room to its queue first when it plays something else, without
// playing it.
func cue(ctx context.Context, g room, n int, isQueued bool) error {
	if !isQueued {
		if _, err := avt(ctx, g.Host, "SetAVTransportURI", "<CurrentURI>"+esc(queueURI(g))+
			"</CurrentURI><CurrentURIMetaData></CurrentURIMetaData>"); err != nil {
			return err
		}
	}
	_, err := avt(ctx, g.Host, "Seek", "<Unit>TRACK_NR</Unit><Target>"+strconv.Itoa(n)+"</Target>")
	return err
}

// jump plays queue position n (from 1), switching the room to its queue first when it plays something else.
func jump(ctx context.Context, g room, n int, isQueued bool) error {
	if err := cue(ctx, g, n, isQueued); err != nil {
		return err
	}
	_, err := avt(ctx, g.Host, "Play", "<Speed>1</Speed>")
	return err
}

// fillState is a room's queue changes, by its coordinator: they take turns, so their batches never interleave, and a
// newer play stops a fill still going at its next batch, as those tracks are about to go anyway.
type fillState struct {
	mu   sync.Mutex
	turn atomic.Int64
}

var fills sync.Map // coordinator host → *fillState

func fillOf(g room) *fillState {
	f, _ := fills.LoadOrStore(g.Host, &fillState{})
	return f.(*fillState)
}

// takeTurn reserves g's next change of what plays (a play, Play all, a favorite, Clear queue) as it's
// asked for, before anything is read for it: one asked for after it takes over, and this one then changes nothing,
// however long its tracks take to come. The function says whether it still holds.
func takeTurn(g room) func() bool {
	f := fillOf(g)
	mine := f.turn.Add(1)
	return func() bool { return f.turn.Load() == mine }
}

// always is the turn of a change that takes none (Play next, Add to end of queue): it waits for the others, as they
// take turns, but none stops it.
func always() bool { return true }

// playTracks replaces g's queue with tracks and plays the one at index k (-1: see replace) as soon as its batch is
// in; the rest go in after it, while it plays, in a goroutine of their own (ctx must outlive the request). It returns
// once the track plays, or with the error that kept it from playing; what goes wrong after that, a later batch's, is
// said in the log, as its page has its answer by then. Only while wanted (takeTurn) holds: a newer play for the room
// stops this one before it begins, or before its next batch.
func playTracks(ctx context.Context, g room, tracks []entry, k int, wanted func() bool) error {
	return inTurn(g, wanted, func(ready func()) error { return replace(ctx, g, tracks, k, wanted, ready) })
}

// inTurn runs fill, a change to g's queue in batches, in a goroutine of its own, in the room's turn: it returns once
// fill says its first batch is in (ready), or with the error that kept it from that. An error after it is said in the
// log: the queue is short of what was asked.
func inTurn(g room, wanted func() bool, fill func(ready func()) error) error {
	f := fillOf(g)
	started := make(chan error, 1)
	go func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if !wanted() {
			started <- nil // overtaken before it began: the newer one plays
			return
		}
		began := false
		err := fill(func() { began = true; started <- nil })
		switch {
		case !began:
			started <- err
		case err != nil:
			log.Printf("queue on %q, after its first tracks: %v", g.Name, err)
		}
	}()
	return <-started
}

// replace empties the queue and fills it with tracks, ready once the one at k plays; k -1 (Play all)
// is the first, or with shuffle on a random one, as the Sonos app starts. Shuffle is off while the queue fills, and
// back on once all are in (shuffleAside).
func replace(ctx context.Context, g room, tracks []entry, k int, wanted func() bool, ready func()) error {
	return replaceWith(ctx, g, tracks, k, wanted, ready, func(n int, isQueued bool) error {
		return jump(ctx, g, n, isQueued)
	})
}

// replaceWith is replace with its own start: begin is what puts the track at queue position n on, where a play jumps
// to it (isQueued: the room plays its queue already). A move starts it from where another room left it.
func replaceWith(ctx context.Context, g room, tracks []entry, k int, wanted func() bool, ready func(),
	begin func(n int, isQueued bool) error) error {
	ownFiles(ctx, tracks) // a room on its own: a service's tracks by Deck's own address
	if err := tracksPlayHere(g, tracks); err != nil {
		return err
	}
	isQueued, err := queued(ctx, g)
	if err != nil || !wanted() {
		return err
	}
	shuffled, back, err := shuffleAside(ctx, g)
	started := false
	defer func() { back(started) }()
	if err != nil || !wanted() {
		return err
	}
	if k < 0 {
		k = 0
		if shuffled {
			k = pick(len(tracks))
		}
	}
	if _, err := avt(ctx, g.Host, "RemoveAllTracksFromQueue", ""); err != nil {
		return err
	}
	var batches [][]entry
	for i := 0; i < len(tracks); i += batchSize {
		batches = append(batches, tracks[i:min(i+batchSize, len(tracks))])
	}
	return fill(batches, k, wanted, func(n int) error {
		if err := begin(n, isQueued); err != nil {
			return err
		}
		started = true
		ready()
		return nil
	}, func(b []entry, pos int) (int, error) { return enqueue(ctx, g, b, pos, false) })
}

// fill puts batches into an empty queue. The batch holding the item at index play goes in first and plays at once
// (ready, with its position); then the next batch, so Next finds the tapped track's successor at once; then the
// earlier batches before it and the rest after, each at its own place, so the queue ends in the list's order. A track
// far down a long list doesn't wait for the batches before it. enqueue puts a batch at a position (0 for the end)
// and gives the position its first item took.
func fill[T any](batches [][]T, play int, wanted func() bool, ready func(int) error,
	enqueue func([]T, int) (int, error)) error {
	offsets := make([]int, len(batches)+1) // where each batch starts in the list
	for i, b := range batches {
		offsets[i+1] = offsets[i] + len(b)
	}
	k := 0
	for k < len(batches)-1 && play >= offsets[k+1] {
		k++
	}
	if len(batches) == 0 || !wanted() {
		return nil
	}
	start, err := enqueue(batches[k], 0)
	if err != nil {
		return err
	}
	if !wanted() {
		return nil
	}
	if err := ready(start + play - offsets[k]); err != nil {
		return err
	}
	order := make([]int, 0, len(batches))
	if k+1 < len(batches) {
		order = append(order, k+1)
	}
	for j := range k {
		order = append(order, j)
	}
	for j := k + 2; j < len(batches); j++ {
		order = append(order, j)
	}
	inside := make([]bool, len(batches))
	inside[k] = true
	for _, j := range order {
		if !wanted() {
			return nil
		}
		pos := start // after those in so far that come before it in the list
		for i := range j {
			if inside[i] {
				pos += len(batches[i])
			}
		}
		n, err := enqueue(batches[j], pos)
		if err != nil {
			return err
		}
		if n != pos {
			return fmt.Errorf("queued at %d, not %d", n, pos)
		}
		inside[j] = true
	}
	return nil
}

// enqueue puts batch at queue position pos (0 for the end): the position its first track took.
func enqueue(ctx context.Context, g room, batch []entry, pos int, next bool) (int, error) {
	uris := make([]string, len(batch))
	metas := make([]string, len(batch))
	for i, e := range batch {
		uris[i] = strings.ReplaceAll(e.Res.URL, " ", "%20") // the lists are space-separated
		metas[i] = trackDIDL(e)
	}
	call := avt
	before := -1 // the queue's length before a batch of a service's goes in, to tell afterwards whether it did
	if slices.ContainsFunc(batch, func(e entry) bool { return serviceRes(e.Res) }) {
		call = avtSlow // the speaker looks a service's tracks up before it answers
		if n, err := queueTotal(ctx, g); err == nil {
			before = n
		}
	}
	out, err := call(ctx, g.Host, "AddMultipleURIsToQueue", "<UpdateID>0</UpdateID><NumberOfURIs>"+
		strconv.Itoa(len(batch))+"</NumberOfURIs><EnqueuedURIs>"+esc(strings.Join(uris, " "))+
		"</EnqueuedURIs><EnqueuedURIsMetaData>"+esc(strings.Join(metas, " "))+"</EnqueuedURIsMetaData><ContainerURI>"+
		"</ContainerURI><ContainerMetaData></ContainerMetaData><DesiredFirstTrackNumberEnqueued>"+strconv.Itoa(pos)+
		"</DesiredFirstTrackNumberEnqueued><EnqueueAsNext>"+map[bool]string{true: "1", false: "0"}[next]+"</EnqueueAsNext>",
		"FirstTrackNumberEnqueued")
	if err != nil {
		if n, ok := landed(ctx, g, err, before, uris, pos); ok {
			return n, nil
		}
		return 0, err
	}
	n, err := strconv.Atoi(out[0])
	if err != nil {
		return 0, errors.New("no queue position")
	}
	return n, nil
}

// queueTotal is how many tracks g's queue holds.
func queueTotal(ctx context.Context, g room) (int, error) {
	p, err := browse(ctx, "http://"+g.Host+"/MediaServer/ContentDirectory/Control", "Q:0", browseFilter, 0, 1,
		func(string) []entry { return nil })
	return p.Total, err
}

var (
	landTries = 5           // after a batch's answer didn't come in time, reads of the queue's length,
	landEvery = time.Second // this far apart, to see whether it was queued all the same
)

// landed verifies the timed-out batch at its intended place. Length alone can't distinguish it from someone else's
// queue edit. A batch that can't be confirmed is not sent again: it may only be slow.
func landed(ctx context.Context, g room, err error, before int, uris []string, pos int) (first int, ok bool) {
	if ne, isNet := errors.AsType[net.Error](err); before < 0 || !isNet || !ne.Timeout() {
		return 0, false
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(landTries)*landEvery+lanWait)
	defer cancel()
	first = cmp.Or(pos, before+1)
	control := "http://" + g.Host + "/MediaServer/ContentDirectory/Control"
	for range landTries {
		select {
		case <-ctx.Done():
			return 0, false
		case <-time.After(landEvery):
		}
		p, err := browse(ctx, control, "Q:0", "res", first-1, len(uris), func(doc string) []entry {
			return parseDIDL(doc, func(uri string) string { return uri })
		})
		if err != nil || p.Total == before {
			continue
		}
		if p.Total != before+len(uris) || len(p.Entries) != len(uris) {
			return 0, false
		}
		for i, e := range p.Entries {
			if e.Res == nil || !sameQueuedTrack(uris[i], e.Res.URL) {
				return 0, false
			}
		}
		return first, true
	}
	return 0, false
}

func sameQueuedTrack(want, got string) bool {
	a, aOK := linkID(want)
	b, bOK := linkID(got)
	if aOK && bOK {
		return a == b
	}
	return sameLink(want, got)
}

// trackDIDL is a track's metadata as the speaker shows it, and hands its rate, bit depth and bit rate back for Now
// Playing.
func trackDIDL(e entry) string {
	r := e.Res
	attrs := ""
	if r.Duration != "" {
		attrs += ` duration="` + esc(r.Duration) + `"`
	}
	if r.Hz > 0 {
		attrs += ` sampleFrequency="` + strconv.Itoa(r.Hz) + `"`
	}
	if r.Bits > 0 {
		attrs += ` bitsPerSample="` + strconv.Itoa(r.Bits) + `"`
	}
	if r.Kbps > 0 {
		attrs += ` bitrate="` + strconv.Itoa(r.Kbps*125) + `"` // bytes a second, as a server writes it
	}
	art := ""
	if e.Art != "" {
		art = "<upnp:albumArtURI>" + esc(e.Art) + "</upnp:albumArtURI>"
	}
	id, desc := e.ID, ""
	if serviceRes(r) { // as the Sonos app queues a service's track: Sonos's id, the service's tag
		id, desc = serviceItem(e.ID), serviceDesc(r.URL)
	}
	return `<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/" ` +
		`xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/"><item id="` + esc(id) + `" parentID="-1" restricted="1">` +
		"<dc:title>" + esc(cmp.Or(e.File, e.Title)) + "</dc:title><dc:creator>" + esc(e.Artist) +
		"</dc:creator><upnp:album>" + esc(e.Album) + "</upnp:album>" + art +
		"<upnp:class>object.item.audioItem.musicTrack</upnp:class>" +
		`<res protocolInfo="` + esc(r.ProtocolInfo) + `"` + attrs + ">" + esc(r.URL) + "</res>" + desc + "</item></DIDL-Lite>"
}

// queueTracks puts tracks in the room's queue as the ⋮'s choices say (how): "next", right after the track playing;
// "end", at the queue's end. While the room plays something else (the radio, the TV), it has no track playing: they
// go at the end. Neither plays them; both pass always (wanted). It returns once the first batch is in, the rest
// following.
func queueTracks(ctx context.Context, g room, tracks []entry, how string, wanted func() bool) error {
	return inTurn(g, wanted, func(ready func()) error { return insert(ctx, g, tracks, how, wanted, ready) })
}

// afterPlaying is the queue place right after the track playing; 0, the end, while none is.
func afterPlaying(ctx context.Context, g room) (int, error) {
	out, err := avt(ctx, g.Host, "GetPositionInfo", "", "Track")
	if err != nil {
		return 0, err
	}
	if n, _ := strconv.Atoi(out[0]); n > 0 {
		return n + 1, nil
	}
	return 0, nil
}

func insert(ctx context.Context, g room, tracks []entry, how string, wanted func() bool, ready func()) error {
	ownFiles(ctx, tracks) // a room on its own: a service's tracks by Deck's own address
	if err := tracksPlayHere(g, tracks); err != nil {
		return err
	}
	isQueued, err := queued(ctx, g)
	if err != nil {
		return err
	}
	pos := 0 // at the end
	if how != "end" && isQueued {
		if pos, err = afterPlaying(ctx, g); err != nil {
			return err
		}
	}
	next := pos > 0
	for i := 0; i < len(tracks); i += batchSize {
		if !wanted() {
			return nil
		}
		b := tracks[i:min(i+batchSize, len(tracks))]
		n, err := enqueue(ctx, g, b, pos, next)
		if err != nil {
			return err
		}
		if i == 0 {
			ready()
		}
		if pos > 0 {
			pos = n + len(b)
		}
	}
	return nil
}

// playFavorite plays a Sonos favorite: a playlist, an album or a track replaces the queue and plays from its first
// track; anything else, as a station, plays at once. As a play, only while it holds the room's turn (wanted, from
// takeTurn).
func playFavorite(ctx context.Context, g room, f favorite, wanted func() bool) error {
	fs := fillOf(g)
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if !wanted() {
		return nil // overtaken: the newer one plays
	}
	if g.Lone && f.dsd() {
		return &heldBack{link: f.URI, dsd: true}
	}
	link := f.URI
	if own, ok := ownFile(ctx, link); ok { // a file here, for a room on its own: by Deck's own address
		link = own
	}
	if err := playsHere(g, link); err != nil {
		return err
	}
	uri, md := esc(link), esc(f.Meta)
	container := false
	for _, p := range []string{"x-rincon-cpcontainer:", "x-rincon-playlist:", "file:"} {
		container = container || strings.HasPrefix(f.URI, p)
	}
	container = container || !g.Lone && f.whole() // a library playlist's file: its tracks in the queue, as the Sonos app's
	if !container && !f.song() {
		if _, err := avt(ctx, g.Host, "SetAVTransportURI", "<CurrentURI>"+uri+"</CurrentURI><CurrentURIMetaData>"+md+
			"</CurrentURIMetaData>"); err != nil {
			return err
		}
		_, err := avt(ctx, g.Host, "Play", "<Speed>1</Speed>")
		return err
	}
	isQueued, err := queued(ctx, g)
	if err != nil || !wanted() {
		return err
	}
	if _, err := avt(ctx, g.Host, "RemoveAllTracksFromQueue", ""); err != nil {
		return err
	}
	first, _, err := addContainer(ctx, g, link, f.Meta, 0, false, -1)
	if err != nil || !wanted() {
		return err
	}
	return jump(ctx, g, first, isQueued) // from where the speaker put it: another controller may have queued since
}

// addContainer puts a whole album or playlist in the queue by its own link, at position pos (0 for the end): one
// request, and the speaker queues its tracks itself. The position its first track took, and how many it took: at
// least want+1 of them, the place (from 0) the caller needs, where the list has it (loadContainer).
func addContainer(ctx context.Context, g room, uri, meta string, pos int, next bool, want int) (int, int, error) {
	if first, n, ok, err := loadContainer(ctx, g, uri, pos, next, want); ok {
		return first, n, err
	}
	out, err := avtSlow(ctx, g.Host, "AddURIToQueue", "<EnqueuedURI>"+esc(uri)+"</EnqueuedURI><EnqueuedURIMetaData>"+
		esc(meta)+"</EnqueuedURIMetaData><DesiredFirstTrackNumberEnqueued>"+strconv.Itoa(pos)+
		"</DesiredFirstTrackNumberEnqueued><EnqueueAsNext>"+map[bool]string{true: "1", false: "0"}[next]+"</EnqueueAsNext>",
		"FirstTrackNumberEnqueued", "NumTracksAdded") // slow: a service's, as Spotify's, the speaker reads from it first
	if err != nil {
		return 0, 0, err
	}
	first, err := strconv.Atoi(out[0])
	if err != nil || first <= 0 {
		return 0, 0, errors.New("no queue position")
	}
	n, _ := strconv.Atoi(out[1])
	return first, max(n, 1), nil
}

// queuedAt is the queue place (from 1) of the track id among the n put in from first, tapped at place in the list (from
// 0). The speaker queues a list in its order and leaves out a track it can't play, however many, so the track is
// anywhere up to its place: looked for in all of that, else (the list changed since its page was read) after it. Where
// the queue has it more than once, it's the one with as many before it as the list has (before, which reads the list).
// first itself where it isn't there: the list plays from its start.
func queuedAt(ctx context.Context, g room, first, n, place int, id string, before func() int) int {
	control := "http://" + g.Host + "/MediaServer/ContentDirectory/Control"
	parse := func(doc string) []entry { return parseDIDL(doc, func(u string) string { return u }) }
	find := func(from, to int) (at []int) {
		for from < to { // on from what came: a room may send fewer than asked
			p, err := browse(ctx, control, "Q:0", browseFilter, first-1+from, min(pageSize, to-from), parse)
			if err != nil || len(p.Entries) == 0 {
				break
			}
			for i, e := range p.Entries {
				if e.Res == nil {
					continue
				}
				if got, ok := linkID(e.Res.URL); ok && got == id {
					at = append(at, from+i)
				}
			}
			from += len(p.Entries)
		}
		return at
	}
	to := max(0, min(place+1, n))
	at := find(0, to)
	if len(at) == 0 {
		at = find(to, n)
	}
	switch len(at) {
	case 0:
		log.Printf("%q: the tapped track isn't in the queue; from the first", g.Name)
		return first
	case 1:
		return first + at[0]
	}
	return first + at[min(before(), len(at)-1)]
}

// loadEvery is how often loadContainer reads the queue's length while the speaker fills it; loadSettle, how long it
// grows no more before a place it hasn't got counts as not there.
var loadEvery, loadSettle = 150 * time.Millisecond, time.Second

// loadContainer is addContainer for a service's album or playlist by the speakers' newer local API on port 1400
// (playback/content), as the Sonos app adds one: the speaker answers at once and queues the tracks itself within a
// second or two, where AddURIToQueue keeps the caller waiting up to eight with a Qobuz playlist. At the end, or after
// the track playing (next, at pos); it waits until they're in, by the queue's length. ok is false where the speaker
// doesn't take it (another link, no such API, refused): AddURIToQueue goes on as before. So does a link with the
// account Deck uses while it knows none (accountFallback): this API takes any number and then loads nothing, where
// AddURIToQueue puts the household's own in.
func loadContainer(ctx context.Context, g room, uri string, pos int, next bool, want int) (first, n int, ok bool, err error) {
	rest, isContainer := strings.CutPrefix(uri, "x-rincon-cpcontainer:")
	item, query, _ := strings.Cut(rest, "?")
	q, _ := url.ParseQuery(query)
	kind := map[string]string{"1004206c": "album", "1006206c": "playlist"}[item[:min(len(item), 8)]] // see containerOf
	if !isContainer || kind == "" || len(item) == 8 || q.Get("sid") == "" || q.Get("sn") == "" ||
		q.Get("sn") == strconv.Itoa(accountFallback) {
		return 0, 0, false, nil
	}
	group, err := zoneGroupID(ctx, g.Host)
	if err != nil {
		return 0, 0, false, nil
	}
	before, err := queueTotal(ctx, g)
	if err != nil {
		return 0, 0, false, nil
	}
	action, first := "APPEND", before+1
	if next {
		action, first = "INSERT_NEXT", pos
	}
	body, _ := json.Marshal(map[string]any{"type": kind, "queueAction": action,
		"id": map[string]string{"objectId": unescape(item[8:]), "serviceId": q.Get("sid"), "accountId": "sn_" + q.Get("sn")}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+g.Host+"/api/v1/groups/"+group+
		"/playback/content", bytes.NewReader(body))
	if err != nil {
		return 0, 0, false, nil
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("X-Sonos-Api-Key", apiKey)
	req.Header.Set("Content-Type", "application/json")
	if err := busy.wait(ctx, g.Host); err != nil {
		return 0, 0, false, nil
	}
	status, _, postErr := fetch(lan, req)
	if postErr == nil && status != http.StatusOK {
		return 0, 0, false, nil
	}
	// No answer in time: the speaker may be taking it in all the same, so it's watched for, never asked again the
	// older way, which would queue it twice.
	wait, cancel := context.WithTimeout(ctx, lookupWait)
	defer cancel()
	last, grew := before, time.Time{}
loading:
	for {
		select {
		case <-wait.Done():
			break loading
		case <-time.After(loadEvery):
		}
		// The first sign of it; unless the caller needs a place past what came (want), as a speaker may take a long
		// list in steps: then until that place is in, or the queue grew no more for loadSettle.
		if total, err := queueTotal(wait, g); err == nil && total > before {
			if total > last {
				last, grew = total, time.Now()
			}
			if total-before > want || time.Since(grew) >= loadSettle {
				return first, total - before, true, nil
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return 0, 0, true, err
	}
	if last > before {
		return first, last - before, true, nil
	}
	if postErr != nil {
		return 0, 0, true, fmt.Errorf("the speaker didn't answer, and nothing came in: %w", postErr)
	}
	return 0, 0, true, errors.New("the speaker took it, but nothing came in")
}

// queueContainer puts a whole album or playlist of a service in the room's queue by its own link (containerOf), as
// the ⋮'s choices say (how, as queueTracks's, and "replace"): one request, however long it is. Play all (replace) holds
// the room's turn (wanted, from takeTurn; the others pass always), empties the queue first and plays its first track
// (with shuffle on, a random one, as the Sonos app starts), with shuffle off while it goes in; from a tapped track,
// that track (its id, its place in the list, from 0, and before, how many times the list has it before that).
func queueContainer(ctx context.Context, g room, uri, meta, how, track string, place int, before func() int, wanted func() bool) error {
	f := fillOf(g)
	plays := how == "replace"
	f.mu.Lock()
	defer f.mu.Unlock()
	if !wanted() {
		return nil // overtaken before it began: the newer one plays
	}
	if err := playsHere(g, uri); err != nil {
		return err
	}
	isQueued, err := queued(ctx, g)
	if err != nil || !wanted() {
		return err
	}
	shuffled, started := false, false
	if plays {
		var back func(bool)
		shuffled, back, err = shuffleAside(ctx, g)
		defer func() { back(started) }()
		if err != nil || !wanted() {
			return err
		}
	}
	pos := 0 // at the end
	switch {
	case plays:
		if _, err := avt(ctx, g.Host, "RemoveAllTracksFromQueue", ""); err != nil {
			return err
		}
	case how != "end" && isQueued: // after the track playing; while the room plays something else, there's none
		if pos, err = afterPlaying(ctx, g); err != nil {
			return err
		}
	}
	if !wanted() {
		return nil
	}
	want := -1 // the place it starts from, which has to be in: a tapped track's
	if plays && track != "" {
		want = place
	}
	first, n, err := addContainer(ctx, g, uri, meta, pos, pos > 0, want)
	if err != nil || !plays || !wanted() {
		return err
	}
	switch {
	case track != "":
		first = queuedAt(ctx, g, first, n, place, track, before)
	case shuffled:
		first += pick(n)
	}
	if !wanted() { // a newer Play or Clear, while the tapped track was looked for
		return nil
	}
	if err := jump(ctx, g, first, isQueued); err != nil {
		return err
	}
	started = true
	return nil
}

// allTracks reads a container's playable tracks over its pages from start, up to maxQueue, only forward and a
// bounded number of pages: a server can't keep it going, or send it back. total is the container's size.
func allTracks(ctx context.Context, s *server, id string, start int, known func(string) bool) ([]entry, int, error) {
	parse := parseFunc(s, known)
	var out []entry
	total := 0
	for pages := 0; len(out) < maxQueue && pages < 50; pages++ {
		p, err := browse(ctx, s.Control, id, browseFilter, start, 100, parse)
		if err != nil {
			return nil, 0, err
		}
		total = p.Total
		out = addPlayable(out, p.Entries, start)
		if p.Returned <= 0 {
			break
		}
		start += p.Returned
		if start >= p.Total {
			break
		}
	}
	return out[:min(len(out), maxQueue)], total, nil
}
