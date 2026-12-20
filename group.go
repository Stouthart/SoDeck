package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"
)

// Grouping: each room's circle in the rooms lists (the sidebar's and the panel's) puts it in the group
// the device's player controls (✓), or takes it out (○). A room that joins plays what the group plays, at the group's
// volume; one that leaves goes quiet, and when it led the group, it first hands the music to the next room, which plays
// on from the same place. The last room of the group stays in it. A room that plays something of its own, as the TV,
// is asked about first: joining stops that.

const (
	resumeTries = 10                     // after a hand-over, tries to put the music back where it was,
	resumeEvery = 300 * time.Millisecond // this far apart: the new leader takes a moment to have the queue
	endS        = 2                      // a hand-over's place is put back at most this short of the track's end
	settleTries = 10                     // reads of the grouping after a change, until the speakers report it: up to
	settleEvery = 350 * time.Millisecond // 3.5 s, as a hand-over with Spotify playing takes 4 s, the call most of it
	groupFor    = time.Minute            // a grouping, all of it, at most: far more than any takes
)

// joinGroup puts x in group g. It takes the group's volume first, before it sounds, as a group's volume is absolute
// here; not at all when that can't be read, as it might join far louder.
func joinGroup(ctx context.Context, x, g room) error {
	v := volume(ctx, g)
	if v < 0 || v > 100 {
		return errors.New("no volume from " + g.Name)
	}
	if _, err := rc(ctx, x.Own, "SetVolume", "<DesiredVolume>"+strconv.Itoa(v)+"</DesiredVolume>"); err != nil {
		return err
	}
	_, err := avt(ctx, x.Own, "SetAVTransportURI", "<CurrentURI>x-rincon:"+esc(g.ID)+
		"</CurrentURI><CurrentURIMetaData></CurrentURIMetaData>")
	return err
}

// leave takes x out of its group: it goes quiet, the others play on.
func leave(ctx context.Context, x room) error {
	_, err := avt(ctx, x.Own, "BecomeCoordinatorOfStandaloneGroup", "")
	return err
}

// handOver: g's leader hands the music to to, a room in g, and leaves. Sonos starts the track over on the new leader,
// so it's put back where it was: the same queue track, as far in as it had got by then. What has no place, as the TV
// or a stream, just carries on.
func handOver(ctx context.Context, g, to room) error {
	pos, posErr := avt(ctx, g.Host, "GetPositionInfo", "", "Track", "TrackDuration", "RelTime")
	state, _ := transportState(ctx, g) // paused, the place stays where it was
	t0 := time.Now()
	if _, err := avtSlow(ctx, g.Host, "DelegateGroupCoordinationTo", "<NewCoordinator>"+esc(to.ID)+
		"</NewCoordinator><RejoinGroup>0</RejoinGroup><ClearSource>0</ClearSource>"); err != nil {
		return err
	}
	if posErr != nil {
		return nil
	}
	index, _ := strconv.Atoi(pos[0])
	length, elapsed := seconds(pos[1]), seconds(pos[2])
	if index <= 0 || length <= 0 {
		return nil
	}
	s := elapsed
	for range resumeTries {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(resumeEvery):
		}
		gone := 0
		if state == "PLAYING" {
			gone = int(time.Since(t0) / time.Second)
		}
		s = max(min(elapsed+gone, length-endS), 0) // never past the track's end
		if ok, _ := resumeAt(ctx, to.Own, index, s); ok {
			return nil
		}
	}
	log.Printf("hand-over to %s: not back at track %d, %s", to.Name, index, hms(s))
	return nil
}

// resumeAt puts the player at host at queue track index, s seconds in, unless it's there already, as when the
// hand-over kept its place; true once it reports being there.
func resumeAt(ctx context.Context, host string, index, s int) (bool, error) {
	at := func() (bool, bool, error) { // on the track, and near s on it
		p, err := avt(ctx, host, "GetPositionInfo", "", "Track", "RelTime")
		if err != nil {
			return false, false, err
		}
		n, _ := strconv.Atoi(p[0])
		d := seconds(p[1]) - s
		return n == index, n == index && d <= 3 && d >= -3, nil
	}
	onTrack, there, err := at()
	if err != nil || there {
		return there, err
	}
	if !onTrack {
		if _, err := avt(ctx, host, "Seek", "<Unit>TRACK_NR</Unit><Target>"+strconv.Itoa(index)+"</Target>"); err != nil {
			return false, err
		}
	}
	if err := seek(ctx, room{Host: host}, s); err != nil {
		return false, err
	}
	_, there, err = at()
	return there, err
}

// settle reads the grouping from the player at host until the group led by leader is want (the rooms' ids, sorted),
// as the speakers report a change a moment later; the household keeps each read.
func (h *household) settle(ctx context.Context, host, leader string, want []string) {
	for range settleTries {
		select {
		case <-ctx.Done():
			return
		case <-time.After(settleEvery):
		}
		asked := time.Now()
		t, err := readTopology(ctx, host)
		if err != nil || len(t.Groups) == 0 {
			continue
		}
		h.setTopo(t, asked)
		if slices.Equal(t.members(leader), want) {
			return
		}
	}
}

// ask is a question before a room joins the group: what it plays stops.
type ask struct {
	ID, Name string // the room
	With     string // the group's leader, as asked
	Group    string // the group's name
	Pop      bool   // asked from the rooms panel, which opens again after
}

// group puts the room id in the group the device's player controls, or takes it out (see above), then comes back
// with the rooms as the speakers report them. A room that plays is asked about first, unless the form is the
// answer (sure), for the group it asked about (with): the rooms may have been grouped anew meanwhile.
//
// It acts on the room its page showed (formRoom), whatever another tab chose since, and on the group the page showed
// (with): grouped anew meanwhile, it refuses rather than group or ungroup against another room. It does what the
// circle meant (do: join or leave), not the other: a room already so is left as it is.
//
// Once begun it's seen through, also when its page leaves meanwhile (within groupFor): a hand-over cut short would
// leave the music at the track's start on the new leader.
func (w *web) group(rw http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), groupFor)
	defer cancel()
	snap := w.h.snapshot(ctx, lanDeadline)
	chosen := formRoom(r)
	if _, known := snap.Topo.GroupOf[chosen]; !known {
		if r.FormValue("room") != "" {
			fail(rw, r, "That room isn't there any more.")
			return
		}
		_, chosen, _ = chosenGroup(r, snap) // a page from before forms named their room: the device's, as it showed
	}
	g, ok := snap.Topo.group(chosen)
	id := r.FormValue("id")
	i := slices.IndexFunc(snap.Topo.Rooms, func(x room) bool { return x.ID == id })
	if !ok || i < 0 {
		fail(rw, r, "That room isn't there any more.")
		return
	}
	if with := r.FormValue("with"); with != "" && with != g.ID {
		fail(rw, r, "The rooms were grouped anew meanwhile; here they are as they are now.")
		return
	}
	x, pop := snap.Topo.Rooms[i], r.FormValue("pop") == "1"
	if x.Lone || g.Lone { // no circle offers it; a page from before the room was found may
		who := g.Name
		if x.Lone {
			who = x.Name
		}
		fail(rw, r, who+" plays on its own: it can't be grouped.")
		return
	}
	members := snap.Topo.members(g.ID)
	in := slices.Contains(members, id)
	// What the circle meant (do), as its page showed the room: a room grouped or let go elsewhere meanwhile is left
	// as it is now. The last room stays.
	do := r.FormValue("do")
	if do == "join" && in || do == "leave" && !in || in && len(members) == 1 {
		w.grouped(rw, r, pop)
		return
	}
	var next []string
	var lead room // the group's leader afterwards
	var err error
	switch {
	case !in:
		if r.FormValue("sure") != "1" {
			state, err := transportState(ctx, x) // its group's, at its coordinator
			if err != nil {
				fail(rw, r, x.Name+" didn't answer.")
				return
			}
			if state == "PLAYING" || state == "TRANSITIONING" {
				q := url.Values{"id": {id}, "with": {g.ID}}
				if pop {
					q.Set("pop", "1")
				}
				setChoice(rw, r, "ask", q.Encode())
				http.Redirect(rw, r, back(r), http.StatusSeeOther)
				return
			}
		}
		next, lead = append(members, id), g
		slices.Sort(next)
		err = joinGroup(ctx, x, g)
	case id == g.ID: // the leader leaves: the next room in the group, by name, takes over
		k := snap.Topo.Rooms[slices.IndexFunc(snap.Topo.Rooms, func(y room) bool {
			return y.ID != id && slices.Contains(members, y.ID)
		})]
		next, lead = slices.DeleteFunc(members, func(m string) bool { return m == id }), k
		err = handOver(ctx, g, k)
	default:
		next, lead = slices.DeleteFunc(members, func(m string) bool { return m == id }), g
		err = leave(ctx, x)
	}
	// The device stays on its room while that's in the group, else it follows the group's leader.
	if !slices.Contains(next, chosen) {
		setChoice(rw, r, "room", lead.ID)
	}
	if err != nil {
		log.Printf("grouping %s: %v", x.Name, err)
		setChoice(rw, r, "note", url.QueryEscape(x.Name+" didn't answer: "+err.Error()+"."))
	}
	w.h.settle(ctx, lead.Own, lead.ID, next)
	w.live.kick(chosen)
	w.live.kick(lead.ID)
	w.grouped(rw, r, pop)
}

// grouped goes back to the page the rooms were on, with the rooms panel open again when they were in it.
func (w *web) grouped(rw http.ResponseWriter, r *http.Request, pop bool) {
	if pop {
		setChoice(rw, r, "pop", "1")
	}
	http.Redirect(rw, r, back(r), http.StatusSeeOther)
}

// askOf is the question the last form left (the ask cookie), for a room still outside the device's group; nil for
// none. It's asked once.
func askOf(rw http.ResponseWriter, r *http.Request, v view) *ask {
	c, err := r.Cookie("ask")
	if err != nil {
		return nil
	}
	setChoice(rw, r, "ask", "")
	q, err := url.ParseQuery(c.Value)
	if err != nil || q.Get("with") != v.Group.ID {
		return nil
	}
	for _, rm := range v.Rooms {
		if rm.ID == q.Get("id") && !rm.In {
			return &ask{ID: rm.ID, Name: rm.Name, With: v.Group.ID, Group: v.Group.Name, Pop: q.Get("pop") == "1"}
		}
	}
	return nil
}
