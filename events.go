package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Speaker events: while a page follows a room, SoDeck subscribes to its player's services (UPnP eventing), and the
// player tells of a change at once, in a NOTIFY over plain HTTP to SoDeck's own port (-events): a speaker can't use
// HTTPS. An event is a trigger alone: it has the room read again, as a poll does, and the pages get what that read
// gives. What an event says is never read, so one sent by anything else costs a read and nothing more; and only one
// from the player subscribed to, with the id it gave, to SoDeck's own path, is taken at all. A room whose player
// tells of its changes so isn't polled; one whose player doesn't, or whose events don't reach SoDeck, is (why).

const (
	eventsDefault = ":8789"
	eventFor      = 10 * time.Minute       // asked for, and taken at most; renewed halfway, which finds a player started anew
	eventWait     = 5 * time.Second        // for a subscription's answer: a speaker that has been idle takes a while
	eventRetry    = 30 * time.Second       // after a subscription or a renewal that got no answer: asked again this soon
	eventRefused  = 5 * time.Minute        // after one a player refused (a SoPlay that sends no events): this late
	eventCheck    = 30 * time.Second       // the subscriptions are looked over at least this often
	eventMax      = 64 << 10               // a NOTIFY's body at most: the biggest, the grouping's, is 8 KB
	sidMax        = 128                    // a subscription's id at most: a speaker's is 44 characters
	probeFor      = time.Second            // a probe's subscription, at most (probe)
	probeEvent    = 500 * time.Millisecond // and its first event, which comes within milliseconds
	probeKeep     = 10 * time.Second       // a probe's answer, for the same player: a card opened again asks none
	eventEarly    = time.Second            // a subscription's first events, taken this long after its answer too
	answerMax     = 16 << 10               // a subscription's answer at most, headers and all: a speaker's is 300 bytes
)

// service is what a subscription tells of.
type service int

const (
	svcTransport   service = iota // what plays: its play state, track and play mode, the buttons, the sleep timer
	svcVolume                     // the room's volume and mute
	svcGroupVolume                // its group's
	svcQueue                      // the queue
	svcGrouping                   // the household's grouping, and what goes with it, as a software update
	svcContent                    // the household's favorites and library, and every queue's counter
)

// eventPaths are the services' event addresses at a player.
var eventPaths = [...]string{
	svcTransport:   "/MediaRenderer/AVTransport/Event",
	svcVolume:      "/MediaRenderer/RenderingControl/Event",
	svcGroupVolume: "/MediaRenderer/GroupRenderingControl/Event",
	svcQueue:       "/MediaRenderer/Queue/Event",
	svcGrouping:    "/ZoneGroupTopology/Event",
	svcContent:     "/MediaServer/ContentDirectory/Event",
}

// subKey is a service at a player ("ip:port").
type subKey struct {
	host string
	svc  service
}

// sub is a subscription: its id, as the player gave it, when it's renewed, and when it ends unless it is; lapsing, its
// last renewal went unanswered, so the rooms it serves are polled till one is.
type sub struct {
	key          subKey
	sid          string
	renew, until time.Time
	lapsing      bool
}

// sidKey is a subscription's id at the player's address: an id is taken only from the player that gave it.
type sidKey struct {
	addr netip.Addr
	sid  string
}

// retry is when a subscription that failed is asked again, and whether the player refused it or didn't answer.
type retry struct {
	at      time.Time
	refused bool
}

// events keeps the subscriptions the rooms followed want, and takes their events.
type events struct {
	h    *household
	l    *live
	port string // where the players send to
	path string // and to what path: SoDeck's own, drawn at the start; a NOTIFY to any other is refused
	poke chan struct{}

	mu      sync.Mutex
	subs    map[subKey]*sub
	bySID   map[sidKey]*sub
	waiting map[subKey]retry // a service that couldn't be subscribed to: when it's asked again
	said    map[string]bool  // a player that refused, said once
	// asking counts the subscriptions being asked for at a player, and askedTill is a moment after the last answer:
	// a subscription's first events can come before its answer, as soon as the player has it
	asking    map[netip.Addr]int
	askedTill map[netip.Addr]time.Time
	// telling: a subscription's event being answered (told), 1, or 2 when another came meanwhile, answered after it:
	// one at a time, however many come
	telling map[subKey]int
	probes  map[string]*probeRun // the last probe of a player, by its host
	// reached: an event to SoDeck's path came from this address, a player's events reach SoDeck (a firewall on its
	// machine can let the subscriptions through and stop the events); arrived is closed, and made anew, as an address
	// is first reached.
	reached map[netip.Addr]bool
	arrived chan struct{}
}

// probeRun is a probe of a player: why its room would be polled, once done is closed, at at.
type probeRun struct {
	done chan struct{}
	why  string
	at   time.Time
}

// newEvents has the events of the rooms l follows sent to this machine's port.
func newEvents(h *household, l *live, port string) *events {
	b := make([]byte, 16)
	rand.Read(b)
	e := &events{h: h, l: l, port: port, path: "/events/" + hex.EncodeToString(b), poke: make(chan struct{}, 1),
		subs: map[subKey]*sub{}, bySID: map[sidKey]*sub{}, waiting: map[subKey]retry{}, said: map[string]bool{},
		asking: map[netip.Addr]int{}, askedTill: map[netip.Addr]time.Time{}, telling: map[subKey]int{},
		probes: map[string]*probeRun{}, reached: map[netip.Addr]bool{}, arrived: make(chan struct{})}
	l.moved, l.whyPolled, l.probe, l.lost = e.poked, e.why, e.probe, e.lost
	h.mu.Lock()
	h.moved, h.evented = e.poked, e.groupingLive
	h.mu.Unlock()
	return e
}

// groupingLive: the household's player tells of each change to the grouping, and its events reach SoDeck.
func (e *events) groupingLive(player string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.subs[subKey{player, svcGrouping}]
	return s != nil && !s.lapsing && time.Now().Before(s.until) && e.reached[addrOf(player)]
}

// lost: a read of a room the player at host plays went unanswered. It may have started anew, and so forgotten what
// it was to tell: its subscriptions are let go, and asked for again once it answers, the room polled till then.
func (e *events) lost(host string) {
	e.mu.Lock()
	dropped := false
	for k, s := range e.subs {
		if k.host == host {
			e.drop(s)
			dropped = true
		}
	}
	e.mu.Unlock()
	if dropped {
		e.poked()
	}
}

// why says why a room the player at host plays (lone: a room on its own, without a group's volume or a queue) is
// polled: the player isn't telling of every change to it, or the household's player of the grouping and the
// favorites. A subscription it refused ("Refused", as a SoPlay that sends no events does), one without an answer
// yet or whose renewal went unanswered ("No answer"), or events that don't reach SoDeck ("Not arriving":
// a firewall on its machine can let the subscriptions through and stop the events). "" when none: such a room isn't
// polled.
func (e *events) why(host string, lone bool) string {
	keys := append(make([]subKey, 0, 6), subKey{host, svcTransport}, subKey{host, svcVolume})
	if !lone {
		keys = append(keys, subKey{host, svcGroupVolume}, subKey{host, svcQueue})
	}
	if house := e.h.housePlayer(); house != "" {
		keys = append(keys, subKey{house, svcGrouping}, subKey{house, svcContent})
	}
	now := time.Now()
	e.mu.Lock()
	defer e.mu.Unlock()
	answered, reached := true, true
	for _, k := range keys {
		if e.waiting[k].refused {
			return "Refused"
		}
		if s := e.subs[k]; s == nil || s.lapsing || !now.Before(s.until) {
			answered = false
		}
		reached = reached && e.reached[addrOf(k.host)]
	}
	switch {
	case !answered:
		return "No answer"
	case !reached:
		return "Not arriving"
	}
	return ""
}

// probe tries the player at host for a room no page follows, and so subscribed to nothing: a subscription to what
// plays, ended at once. Why the room would be polled, as why says it; "" when the player's events reach SoDeck, its
// first one coming at once. One probe of a player at a time, its answer kept probeKeep: the cards opened meanwhile
// share it.
func (e *events) probe(ctx context.Context, host string) string {
	e.mu.Lock()
	p := e.probes[host]
	if p == nil || !p.at.IsZero() && time.Since(p.at) >= probeKeep {
		p = &probeRun{done: make(chan struct{})}
		e.probes[host] = p
		e.mu.Unlock()
		why := e.tryProbe(context.WithoutCancel(ctx), host) // its own: the card that asked may close first
		e.mu.Lock()
		p.why, p.at = why, time.Now()
		e.mu.Unlock()
		close(p.done)
		return why
	}
	e.mu.Unlock()
	select {
	case <-p.done:
		return p.why
	case <-ctx.Done():
		return "No answer"
	}
}

// tryProbe is a probe itself (probe).
func (e *events) tryProbe(ctx context.Context, host string) string {
	ctx, cancel := context.WithTimeout(ctx, probeFor)
	defer cancel()
	k := subKey{host, svcTransport}
	answered := e.ask(host)
	sid, _, err := subscribeAt(ctx, k, "", e.port, e.path)
	answered()
	if err != nil {
		if _, refused := errors.AsType[*statusError](err); refused {
			return "Refused"
		}
		return "No answer"
	}
	go func() { // ended beside the card, which doesn't wait for it
		ctx, cancel := context.WithTimeout(context.Background(), eventWait)
		defer cancel()
		unsubscribe(ctx, &sub{key: k, sid: sid})
	}()
	ip, t := addrOf(host), time.NewTimer(probeEvent)
	defer t.Stop()
	for {
		e.mu.Lock()
		reached, arrived := e.reached[ip], e.arrived
		e.mu.Unlock()
		if reached {
			return ""
		}
		select {
		case <-arrived:
		case <-t.C:
			return "Not arriving"
		case <-ctx.Done():
			return "Not arriving"
		}
	}
}

// addrOf is the address of host ("ip:port", or an IP alone), an IPv4 one as itself rather than within IPv6.
func addrOf(host string) netip.Addr {
	a, _ := netip.ParseAddr(ipOf(host))
	return a.Unmap()
}

// poked has the subscriptions looked over at once: the players followed changed.
func (e *events) poked() {
	select {
	case e.poke <- struct{}{}:
	default:
	}
}

// serve takes the players' events on ln, and keeps the subscriptions, until ctx ends; then it ends them all.
func (e *events) serve(ctx context.Context, ln net.Listener) {
	srv := &http.Server{Handler: e, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 10 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 8 << 10}
	go srv.Serve(ln)
	t := time.NewTimer(0)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			e.end()
			sctx, cancel := context.WithTimeout(context.Background(), time.Second)
			srv.Shutdown(sctx)
			cancel()
			return
		case <-e.poke:
		case <-t.C:
		}
		t.Reset(time.Until(e.keep(ctx)))
	}
}

// keep subscribes to what the rooms followed want, renews what's due and ends what none wants any more, side by side;
// it gives when to look again. A room's player is asked for what plays, its volume, its group's volume and its queue
// (a room on its own, a SoPlay, for what plays and its volume alone), and while any room is followed, the household's
// player for the grouping and the favorites.
func (e *events) keep(ctx context.Context) time.Time {
	want := map[subKey]bool{}
	for host, lone := range e.l.players() {
		want[subKey{host, svcTransport}], want[subKey{host, svcVolume}] = true, true
		if !lone {
			want[subKey{host, svcGroupVolume}], want[subKey{host, svcQueue}] = true, true
		}
	}
	if p := e.h.housePlayer(); p != "" && len(want) > 0 {
		want[subKey{p, svcGrouping}], want[subKey{p, svcContent}] = true, true
	}
	now := time.Now()
	var wg sync.WaitGroup
	e.mu.Lock()
	for k, w := range e.waiting {
		if !now.Before(w.at) {
			delete(e.waiting, k)
		}
	}
	for k := range want {
		switch s := e.subs[k]; {
		case s == nil && e.waiting[k].at.IsZero():
			wg.Go(func() { e.subscribe(ctx, k) })
		case s != nil && !now.Before(s.renew):
			wg.Go(func() { e.renew(ctx, s) })
		}
	}
	for k, s := range e.subs {
		if !want[k] {
			e.drop(s)
			wg.Go(func() { unsubscribe(ctx, s) })
		}
	}
	e.mu.Unlock()
	wg.Wait()
	next := time.Now().Add(eventCheck)
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, s := range e.subs {
		next = minTime(next, s.renew)
	}
	for _, w := range e.waiting {
		next = minTime(next, w.at)
	}
	return next
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// subscribe asks the player at k.host for k's events, to be sent to SoDeck as the player reaches it.
func (e *events) subscribe(ctx context.Context, k subKey) {
	defer e.ask(k.host)()
	sid, d, err := subscribeAt(ctx, k, "", e.port, e.path)
	e.mu.Lock()
	defer e.mu.Unlock()
	if err != nil {
		e.wait(k, err)
		return
	}
	e.add(k, sid, d)
}

// ask notes a subscription being asked for at host, whose first events are taken from then on; the returned
// function, called once it's answered, takes them for eventEarly more.
func (e *events) ask(host string) func() {
	a := addrOf(host)
	e.mu.Lock()
	e.asking[a]++
	e.mu.Unlock()
	return func() {
		e.mu.Lock()
		if e.asking[a]--; e.asking[a] <= 0 {
			delete(e.asking, a)
		}
		e.askedTill[a] = time.Now().Add(eventEarly)
		e.mu.Unlock()
	}
}

// renew renews s, halfway through its time. A player that doesn't know it any more (412: it started anew, or let it
// lapse) is asked for a new one at once, and what s was for is read again, as changes meanwhile told nothing; one that
// doesn't answer, again after eventRetry while s still holds, and so too once it no longer would.
func (e *events) renew(ctx context.Context, s *sub) {
	sid, d, err := subscribeAt(ctx, s.key, s.sid, e.port, e.path)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.subs[s.key] != s {
		return // let go meanwhile
	}
	now := time.Now()
	switch se, refused := errors.AsType[*statusError](err); {
	case err == nil:
		e.drop(s)
		e.add(s.key, sid, d)
	case refused && se.status == http.StatusPreconditionFailed, now.Add(eventRetry).After(s.until):
		e.drop(s)
		e.poked()
		e.tell(s.key)
	default:
		s.renew, s.lapsing = now.Add(eventRetry), true
	}
}

// add keeps k's subscription sid, which holds for d. Under e.mu.
func (e *events) add(k subKey, sid string, d time.Duration) {
	now := time.Now()
	s := &sub{key: k, sid: sid, renew: now.Add(d / 2), until: now.Add(d)}
	e.subs[k], e.bySID[sidKey{addrOf(k.host), sid}] = s, s
}

// drop forgets s. Under e.mu.
func (e *events) drop(s *sub) {
	if e.subs[s.key] == s {
		delete(e.subs, s.key)
	}
	if id := (sidKey{addrOf(s.key.host), s.sid}); e.bySID[id] == s {
		delete(e.bySID, id)
	}
}

// wait notes a subscription to k that failed: asked again after eventRetry, or after eventRefused when the player
// refused it, as a SoPlay that sends no events does, which is said once per player. Under e.mu.
func (e *events) wait(k subKey, err error) {
	d := eventRetry
	_, refused := errors.AsType[*statusError](err)
	if refused {
		d = eventRefused
		if !e.said[k.host] {
			e.said[k.host] = true
			log.Printf("no events from %s: %v", k.host, err)
		}
	}
	e.waiting[k] = retry{time.Now().Add(d), refused}
}

// end ends every subscription at shutdown, side by side: the players stop sending at once, rather than when each
// would have lapsed.
func (e *events) end() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	e.mu.Lock()
	subs := slices.Collect(maps.Values(e.subs))
	clear(e.subs)
	clear(e.bySID)
	e.mu.Unlock()
	var wg sync.WaitGroup
	for _, s := range subs {
		wg.Go(func() { unsubscribe(ctx, s) })
	}
	wg.Wait()
}

// ServeHTTP takes a player's event: a NOTIFY to SoDeck's path, from the home network, for a subscription SoDeck holds
// at the player it comes from. It has what the event may have changed read again (told), and nothing more: what it
// says isn't read.
func (e *events) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	from := addrOf(r.RemoteAddr)
	if r.Method != "NOTIFY" || r.URL.Path != e.path || !onLAN(from) {
		rw.WriteHeader(http.StatusNotFound)
		return
	}
	io.Copy(io.Discard, http.MaxBytesReader(rw, r.Body, eventMax))
	e.mu.Lock()
	s := e.bySID[sidKey{from, r.Header.Get("SID")}]
	// A subscription's first events can come before its answer, and tell nothing new; from a player SoDeck is asking
	// for one this moment, they are taken all the same, and show that its events reach SoDeck.
	early := s == nil && (e.asking[from] > 0 || time.Now().Before(e.askedTill[from]))
	if (s != nil || early) && !e.reached[from] {
		e.reached[from] = true
		close(e.arrived)
		e.arrived = make(chan struct{})
	}
	if s != nil {
		e.tell(s.key)
	}
	e.mu.Unlock()
	if s == nil && !early {
		rw.WriteHeader(http.StatusPreconditionFailed) // a subscription SoDeck doesn't hold: the player ends it
		return
	}
	rw.WriteHeader(http.StatusOK)
}

// tell has k's event answered (told): at once, or after the one being answered, which can take a read of the
// grouping; however many come meanwhile, one more answers them all. Under e.mu.
func (e *events) tell(k subKey) {
	if e.telling[k] > 0 {
		e.telling[k] = 2
		return
	}
	e.telling[k] = 1
	go func() {
		for {
			e.told(k)
			e.mu.Lock()
			again := e.telling[k] == 2
			if again {
				e.telling[k] = 1
			} else {
				delete(e.telling, k)
			}
			e.mu.Unlock()
			if !again {
				return
			}
		}
	}()
}

// told has what k's event may have changed read again: a room's play state, volume and queue are its player's own;
// the grouping, and the favorites, every room's. After what plays changed, once it settled (eventSettle: the new track
// opened); after another change, a moment later (eventPause).
func (e *events) told(k subKey) {
	switch k.svc {
	case svcTransport:
		e.l.heard(k.host, true, false, eventSettle)
	case svcVolume, svcGroupVolume:
		e.l.heard(k.host, false, false, eventPause)
	case svcQueue:
		e.l.heard(k.host, false, true, eventPause)
	case svcGrouping: // also told of a speaker idle a while, or of an update: the rooms are read when it regrouped
		ctx, cancel := context.WithTimeout(context.Background(), lanDeadline)
		defer cancel()
		before := e.h.groupsKey()
		e.h.regrouped(ctx)
		if e.h.groupsKey() != before {
			e.l.heardAll(eventPause)
		}
		e.h.readUpdate(ctx)
	case svcContent: // also told of the library, and of a queue's counter: the rooms are read when a favorite changed
		ctx, cancel := context.WithTimeout(context.Background(), lanDeadline)
		defer cancel()
		if e.h.favoritesMoved(ctx) {
			e.l.heardAll(eventPause)
		}
	}
}

// subscribeAt sends a SUBSCRIBE for k to its player: a new subscription, to be sent to port and path at this machine's
// address as the player reaches it (the connection's own end), or with sid, the renewal of that one. It gives the
// subscription's id and how long it holds.
func subscribeAt(ctx context.Context, k subKey, sid, port, path string) (string, time.Duration, error) {
	status, hd, err := gena(ctx, k.host, "SUBSCRIBE", eventPaths[k.svc], func(local string) http.Header {
		h := http.Header{"TIMEOUT": {"Second-" + strconv.Itoa(int(eventFor/time.Second))}}
		if sid != "" {
			h["SID"] = []string{sid}
		} else {
			h["CALLBACK"] = []string{"<http://" + net.JoinHostPort(local, port) + path + ">"}
			h["NT"] = []string{"upnp:event"}
		}
		return h
	})
	if err != nil {
		return "", 0, err
	}
	if status != http.StatusOK {
		return "", 0, &statusError{status: status}
	}
	got := hd.Get("SID")
	if sid != "" && got == "" {
		got = sid // a renewal may leave it out
	}
	if !strings.HasPrefix(got, "uuid:") || len(got) > sidMax || !plainSID(got) {
		return "", 0, errors.New("no valid subscription id")
	}
	return got, holds(hd.Get("TIMEOUT")), nil
}

// plainSID: s has printable ASCII alone, no space.
func plainSID(s string) bool {
	for i := range len(s) {
		if s[i] <= ' ' || s[i] > '~' {
			return false
		}
	}
	return true
}

// holds is how long a subscription holds, from its TIMEOUT header ("Second-3600"): eventFor for one without a number.
func holds(v string) time.Duration {
	n, err := strconv.Atoi(strings.TrimPrefix(v, "Second-"))
	if err != nil || n <= 0 || n > int(eventFor/time.Second) {
		return eventFor
	}
	return time.Duration(n) * time.Second
}

// unsubscribe ends s at its player; an answer isn't waited for longer than ctx allows, and changes nothing.
func unsubscribe(ctx context.Context, s *sub) {
	gena(ctx, s.key.host, "UNSUBSCRIBE", eventPaths[s.key.svc], func(string) http.Header {
		return http.Header{"SID": {s.sid}}
	})
}

// gena sends a request of UPnP eventing (method, such as SUBSCRIBE) to the player at host, on a connection of its own,
// within eventWait: headers gives its headers, knowing this machine's address as the player reaches it. It gives the
// reply's status and headers.
func gena(ctx context.Context, host, method, path string, headers func(local string) http.Header) (int, http.Header, error) {
	ctx, cancel := context.WithTimeout(ctx, eventWait)
	defer cancel()
	conn, err := dialLAN(ctx, "tcp", host)
	if err != nil {
		return 0, nil, err
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	defer context.AfterFunc(ctx, func() { conn.SetDeadline(time.Now()) })() // ended early, as at shutdown
	local, _, _ := net.SplitHostPort(conn.LocalAddr().String())
	req, err := http.NewRequestWithContext(ctx, method, "http://"+host+path, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header, req.Close = headers(local), true // as the speakers spell them: written as they are, not canonicalized
	req.Header.Set("User-Agent", userAgent)
	if err := req.Write(conn); err != nil {
		return 0, nil, err
	}
	resp, err := http.ReadResponse(bufio.NewReader(io.LimitReader(conn, answerMax)), req)
	if err != nil {
		return 0, nil, err
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	resp.Body.Close()
	return resp.StatusCode, resp.Header, nil
}
