package main

import (
	"context"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeHouse is two rooms, Kitchen (K) and Living Room (L), on one fake player: what grouping asks and does, in order,
// with the grouping as it reports it after each change, and a queue track and place for a hand-over.
type fakeHouse struct {
	mu      sync.Mutex
	host    string
	grouped bool   // K plays with L, L leading
	state   string // K's play state while on its own
	track   int
	rel     int
	actions []string
	favs    map[string]string // FV:2: id → res
	most    int               // favorites a reply has at most, in their numbers' order, named by them; 0: all of them
	rev     int
	uri     string // what plays, and its metadata
	meta    string
}

func (f *fakeHouse) topo() string {
	m := func(id, name string) string {
		return `<ZoneGroupMember UUID="` + id + `" Location="http://` + f.host + `/xml/device_description.xml" ZoneName="` +
			name + `"/>`
	}
	if f.grouped {
		return `<ZoneGroupState><ZoneGroups><ZoneGroup Coordinator="RINCON_L" ID="L:1">` + m("RINCON_L", "Living Room") +
			m("RINCON_K", "Kitchen") + `</ZoneGroup></ZoneGroups></ZoneGroupState>`
	}
	return `<ZoneGroupState><ZoneGroups><ZoneGroup Coordinator="RINCON_K" ID="K:1">` + m("RINCON_K", "Kitchen") +
		`</ZoneGroup><ZoneGroup Coordinator="RINCON_L" ID="L:1">` + m("RINCON_L", "Living Room") +
		`</ZoneGroup></ZoneGroups></ZoneGroupState>`
}

func (f *fakeHouse) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	soapAction := strings.Trim(r.Header.Get("SOAPACTION"), `"`)
	service, action, ok := strings.Cut(soapAction, "#")
	if !ok || action == "" { // a page or a cover the speaker doesn't serve
		http.NotFound(rw, r)
		return
	}
	args := map[string]string{}
	for _, m := range tagRE.FindAllStringSubmatch(string(b), -1) {
		args[m[1]] = m[2]
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := ""
	switch action {
	case "GetZoneGroupState":
		out = "<ZoneGroupState>" + esc(f.topo()) + "</ZoneGroupState>"
	case "GetTransportInfo":
		out = "<CurrentTransportState>" + f.state + "</CurrentTransportState>"
	case "GetVolume", "GetGroupVolume":
		out = "<CurrentVolume>23</CurrentVolume>"
	case "GetPositionInfo":
		out = "<Track>" + strconv.Itoa(f.track) + "</Track><TrackDuration>0:05:00</TrackDuration><RelTime>" + hms(f.rel) +
			"</RelTime><TrackURI>" + esc(f.uri) + "</TrackURI><TrackMetaData>" + esc(f.meta) + "</TrackMetaData>"
	case "SetVolume":
		action += " " + args["DesiredVolume"]
	case "SetAVTransportURI":
		action += " " + args["CurrentURI"]
		f.grouped = args["CurrentURI"] == "x-rincon:RINCON_L"
	case "BecomeCoordinatorOfStandaloneGroup":
		f.grouped = false
	case "DelegateGroupCoordinationTo":
		action += " " + args["NewCoordinator"]
		f.grouped, f.track, f.rel = false, 1, 0 // Sonos starts over on the new leader
	case "Seek":
		action += " " + args["Target"]
		if args["Unit"] == "TRACK_NR" {
			f.track, _ = strconv.Atoi(args["Target"])
		} else {
			f.rel = seconds(args["Target"])
		}
	case "Browse":
		var items strings.Builder
		if f.most > 0 {
			shortQueueBrowse(rw, string(b), len(f.favs), f.most, func(i int) string {
				id := "FV:2/" + strconv.Itoa(i+1)
				return fmt.Sprintf(`<item id="%s" parentID="FV:2"><dc:title>Favorite %03d</dc:title><res>%s</res></item>`, id, i+1,
					esc(f.favs[id]))
			})
			return
		}
		for id, res := range f.favs {
			fmt.Fprintf(&items, `<item id="%s" parentID="FV:2"><dc:title>F</dc:title><res>%s</res></item>`, id,
				esc(res))
		}
		out = "<Result>" + esc(`<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/">`+items.String()+`</DIDL-Lite>`) +
			"</Result><NumberReturned>" + strconv.Itoa(len(f.favs)) + "</NumberReturned><TotalMatches>" +
			strconv.Itoa(len(f.favs)) + "</TotalMatches><UpdateID>" + strconv.Itoa(f.rev) + "</UpdateID>"
	case "CreateObject":
		var d struct {
			Res string `xml:"item>res"`
		}
		xml.Unmarshal([]byte(html.UnescapeString(args["Elements"])), &d)
		f.rev++
		f.favs["FV:2/"+strconv.Itoa(f.rev)] = d.Res
		action += " " + d.Res
	case "DestroyObject":
		f.rev++
		delete(f.favs, args["ObjectID"])
		action += " " + args["ObjectID"]
	}
	if !strings.HasPrefix(action, "Get") && action != "Browse" {
		f.actions = append(f.actions, action)
	}
	rw.Write([]byte(envelope + "<u:" + strings.Fields(action)[0] + `Response xmlns:u="` + service + `">` + out + "</u:" +
		strings.Fields(action)[0] + "Response></s:Body></s:Envelope>"))
}

// took is what was done since the last call, in order.
func (f *fakeHouse) took() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := strings.Join(f.actions, ", ")
	f.actions = nil
	return s
}

func newFakeHouse(t *testing.T) (*fakeHouse, http.Handler, *household) {
	t.Helper()
	f := &fakeHouse{state: "STOPPED", favs: map[string]string{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	f.host = srv.Listener.Addr().String()
	_, port, _ := net.SplitHostPort(f.host)
	old := playerPort
	playerPort = port
	t.Cleanup(func() { playerPort = old })
	restore := swapLAN(func(netip.Addr) bool { return true })
	t.Cleanup(restore)
	h := newHousehold()
	close(h.ready)
	h.player = f.host
	topo, err := readTopology(t.Context(), f.host)
	if err != nil {
		t.Fatal(err)
	}
	h.setTopo(topo, time.Now())
	return f, newWeb(h, testStore(t), pollDefault).routes(), h
}

// post sends a form as from the device whose room is room, as a browser would from Deck's own page.
func post(app http.Handler, path, room string, form url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "http://192.168.8.147:8788"+path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://192.168.8.147:8788")
	r.AddCookie(&http.Cookie{Name: "room", Value: room})
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, r)
	return rec
}

func cookie(rec *httptest.ResponseRecorder, name string) (string, bool) {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c.Value, true
		}
	}
	return "", false
}

// TestGroup: from the Living Room, the Kitchen joins at the group's volume, once asked when it plays; the leader
// leaving hands over to the Kitchen and puts the track back where it was, and the device follows the Kitchen.
func TestGroup(t *testing.T) {
	f, app, h := newFakeHouse(t)

	// The Kitchen plays something of its own: asked first, nothing done.
	f.state = "PLAYING"
	rec := post(app, "/group", "RINCON_L", url.Values{"id": {"RINCON_K"}, "back": {"/"}, "pop": {"1"}})
	if q, _ := cookie(rec, "ask"); rec.Code != http.StatusSeeOther || !strings.Contains(q, "id=RINCON_K") ||
		!strings.Contains(q, "with=RINCON_L") {
		t.Fatalf("asked: %d, ask %q", rec.Code, q)
	}
	if got := f.took(); got != "" {
		t.Errorf("before the answer: %s", got)
	}
	// The answer, for the group it asked about: the Kitchen takes the group's volume, then joins.
	rec = post(app, "/group", "RINCON_L", url.Values{"id": {"RINCON_K"}, "back": {"/"}, "sure": {"1"},
		"with": {"RINCON_L"}, "pop": {"1"}})
	if got := f.took(); got != "SetVolume 23, SetAVTransportURI x-rincon:RINCON_L" {
		t.Errorf("join: %s", got)
	}
	if p, _ := cookie(rec, "pop"); rec.Code != http.StatusSeeOther || p != "1" {
		t.Errorf("join: %d, pop %q", rec.Code, p)
	}
	if m := h.snapshot(t.Context(), lanDeadline).Topo.members("RINCON_L"); len(m) != 2 {
		t.Errorf("settled on %v", m)
	}

	// The Living Room leads and leaves: the Kitchen takes over, back at track 3, a minute in.
	f.mu.Lock()
	f.track, f.rel = 3, 60
	f.mu.Unlock()
	start := time.Now()
	rec = post(app, "/group", "RINCON_L", url.Values{"id": {"RINCON_L"}, "back": {"/"}})
	if got := f.took(); !strings.HasPrefix(got, "DelegateGroupCoordinationTo RINCON_K, Seek 3, Seek 0:01:0") {
		t.Errorf("hand-over: %s", got)
	}
	if r, _ := cookie(rec, "room"); r != "RINCON_K" {
		t.Errorf("the device's room after: %q, want the Kitchen", r)
	}
	if time.Since(start) > 3*time.Second {
		t.Errorf("hand-over took %v", time.Since(start))
	}

	// On its own, the last room of a group stays in it.
	if post(app, "/group", "RINCON_K", url.Values{"id": {"RINCON_K"}, "back": {"/"}}); f.took() != "" {
		t.Error("the last room left its group")
	}
}

// TestGroupSeenThrough: a grouping whose page left meanwhile is still seen through: the Living Room joins the
// Kitchen though the request was given up.
func TestGroupSeenThrough(t *testing.T) {
	f, app, _ := newFakeHouse(t)
	form := url.Values{"id": {"RINCON_L"}, "back": {"/"}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // the page left
	body := strings.NewReader(form.Encode())
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "http://192.168.8.147:8788/group", body)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://192.168.8.147:8788")
	r.AddCookie(&http.Cookie{Name: "room", Value: "RINCON_K"})
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, r)
	if got := f.took(); got != "SetVolume 23, SetAVTransportURI x-rincon:RINCON_K" {
		t.Errorf("a grouping whose page left: %q", got)
	}
	if n, _ := cookie(rec, "note"); n != "" {
		t.Errorf("it says %q", n)
	}
}

// TestGroupNamed: in the sidebar, the room leading a group says how many more are in it, "Living Room + 1"; the room
// that follows has its own name alone. The panel's rows carry the same "+ 1", which only the sidebar shows.
func TestGroupNamed(t *testing.T) {
	f, app, h := newFakeHouse(t)
	f.mu.Lock()
	f.grouped = true
	f.mu.Unlock()
	topo, err := readTopology(t.Context(), f.host)
	if err != nil {
		t.Fatal(err)
	}
	h.setTopo(topo, time.Now())
	r := httptest.NewRequest(http.MethodGet, "http://192.168.8.147:8788/settings", nil)
	r.AddCookie(&http.Cookie{Name: "room", Value: "RINCON_L"})
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, r)
	side, _, ok := strings.Cut(rec.Body.String(), "</aside>")
	if !ok || !strings.Contains(side, `<span class="t">Living Room<span class="plus"> + 1</span></span>`) ||
		!strings.Contains(side, `<span class="t">Kitchen</span>`) {
		t.Errorf("the sidebar doesn't name the group as Living Room + 1, with the Kitchen alone")
	}
	css, _ := webFS.ReadFile("web/static/style.css")
	if !strings.Contains(string(css), ".plus { display: none; }") || !strings.Contains(string(css), ".side .plus { display: inline; }") {
		t.Error("the + 1 isn't the sidebar's alone")
	}
}

// TestRoomsButtonLitWhilePanelOpen: a phone's rooms button stays lit, as a chosen icon is, while its panel is open. The style
// names the button by the panel it opens, so the two ends (the button's popovertarget, the panel's id) must stay one name.
func TestRoomsButtonLitWhilePanelOpen(t *testing.T) {
	_, app, _ := newFakeHouse(t)
	r := httptest.NewRequest(http.MethodGet, "http://192.168.8.147:8788/", nil)
	r.AddCookie(&http.Cookie{Name: "room", Value: "RINCON_L"})
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, r)
	page := rec.Body.String()
	if !strings.Contains(page, `<button class="pill where phone" popovertarget="rooms"`) || !strings.Contains(page, `id="rooms" popover`) {
		t.Fatal("the rooms button and its panel no longer share the name rooms")
	}
	css, _ := webFS.ReadFile("web/static/style.css")
	if !strings.Contains(string(css), `body:has(#rooms:popover-open) .pill[popovertarget="rooms"],`) {
		t.Error("no style lights the rooms button while its panel is open")
	}
}

// TestClearButtonLitWhilePanelOpen: the Queue's Clear stays lit, as the rooms and the view buttons do, while its panel is open;
// the style names the Clear of the header by the panel it opens, not the Cancel in the panel, which has the same target.
func TestClearButtonLitWhilePanelOpen(t *testing.T) {
	tpl := newWeb(newHousehold(), testStore(t), pollDefault).tpl
	var bar, panel strings.Builder
	v := view{Page: "queue", Entries: []entry{{}}}
	if err := tpl.ExecuteTemplate(&bar, "bar", v); err != nil {
		t.Fatal(err)
	}
	if err := tpl.ExecuteTemplate(&panel, "clear-panel", v); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(bar.String(), `<button class="pill" popovertarget="clear"`) || !strings.Contains(panel.String(), `id="clear" popover`) ||
		!strings.Contains(panel.String(), `<button class="pill" popovertarget="clear" popovertargetaction="hide">Cancel</button>`) {
		t.Fatal("the Clear button and its panel no longer share the name clear, or the Cancel is gone")
	}
	css, _ := webFS.ReadFile("web/static/style.css")
	if !strings.Contains(string(css), `body:has(#clear:popover-open) .bar .pill[popovertarget="clear"] {`) {
		t.Error("no style lights the header's Clear while its panel is open")
	}
}

// TestRoomsButtonNotInSettings: the rooms button of a phone's header is on the pages that are about the rooms and what plays
// (the list, the Queue, Now Playing, Room settings) and not on Settings, which is the device's own.
func TestRoomsButtonNotInSettings(t *testing.T) {
	_, app, _ := newFakeHouse(t)
	pill := `<button class="pill where phone" popovertarget="rooms"`
	for target, want := range map[string]bool{"/": true, "/queue": true, "/now": true, "/rooms?room=RINCON_K&back=%2Fsettings": true, "/settings": false} {
		r := httptest.NewRequest(http.MethodGet, "http://192.168.8.147:8788"+target, nil)
		r.AddCookie(&http.Cookie{Name: "room", Value: "RINCON_L"})
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK {
			t.Errorf("%s: %d", target, rec.Code)
			continue
		}
		if got := strings.Contains(rec.Body.String(), pill); got != want {
			t.Errorf("%s: the rooms button is there: %v, want %v", target, got, want)
		}
	}
}

// TestMoveEverywhere: Move to…'s panel is on every page with a room, for ⌥⇧M; its button, on Now Playing's header
// alone. Off (data-off) while there's nothing to move: the fake room plays no queue.
func TestMoveEverywhere(t *testing.T) {
	_, app, _ := newFakeHouse(t)
	for _, target := range []string{"/", "/queue", "/now", "/settings", "/rooms?room=RINCON_K&back=%2F"} {
		r := httptest.NewRequest(http.MethodGet, "http://192.168.8.147:8788"+target, nil)
		r.AddCookie(&http.Cookie{Name: "room", Value: "RINCON_L"})
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, r)
		b := rec.Body.String()
		if !strings.Contains(b, `<div class="pop" id="move" popover role="dialog" aria-labelledby="move-title" data-off>`) ||
			!strings.Contains(b, `<button class="pick" name="to" value="RINCON_K">`) {
			t.Errorf("%s: no Move to… panel, off, with the Kitchen to move to", target)
		}
		if got := strings.Contains(b, `<button class="icon" popovertarget="move"`); got != (target == "/now") {
			t.Errorf("%s: Move to…'s button there: %v", target, got)
		}
	}
}

// TestMiniPlayerVolumeIsACapsule: Mute, −, the level and + are one capsule in the mini player, as the buttons that sit together
// in a header are, and no margin "by what's drawn" is left to set them apart from the buttons beside it.
func TestMiniPlayerVolumeIsACapsule(t *testing.T) {
	css, _ := webFS.ReadFile("web/static/style.css")
	for _, want := range []string{".dock .vol { gap: 0; border-radius: 999px; background: var(--panel); }", ".dock .vol .mute { margin-right: 0; }"} {
		if !strings.Contains(string(css), want) {
			t.Errorf("the style sheet lacks %s", want)
		}
	}
	for _, gone := range []string{".ctl .vol {", ".dock .step > .icon:last-child", ".dock .fave { margin-left", ".dock .vol + .fave"} {
		if strings.Contains(string(css), gone) {
			t.Errorf("the style sheet still has %s, a margin that set the volume apart", gone)
		}
	}
}

// TestMiniPlayerPreviousNextBreakpoints: with the capsule and no margins to set controls apart, Previous and Next fit in more
// widths: without the sidebar from 680px (the title keeps 245px), with it from four tiles (1029px), not only from five.
func TestMiniPlayerPreviousNextBreakpoints(t *testing.T) {
	css, _ := webFS.ReadFile("web/static/style.css")
	prevNext := `.dock .roomy:is([value="previous"], [value="next"]) { display: inline-grid; }`
	for _, want := range []string{
		"@container (min-width: 680px) and (max-width: 862.98px) {\n  " + prevNext,
		"@container (min-width: 1029px) {\n  " + prevNext,
	} {
		if !strings.Contains(string(css), want) {
			t.Errorf("the style sheet lacks %s", want)
		}
	}
	for _, old := range []string{"(min-width: 763px) and (max-width: 862.98px) {\n  .dock .roomy", "(min-width: 1195px) {\n  .dock .roomy"} {
		if strings.Contains(string(css), old) {
			t.Errorf("the style sheet still starts Previous and Next at five tiles: %s", old)
		}
	}
}

// TestRoomPanel: the rooms panel has its name and a ✕ in its head, and each room its Room settings before its circle;
// those open that room's, whatever room the device plays in, and from them its own goes back where they were opened.
func TestRoomPanel(t *testing.T) {
	_, app, _ := newFakeHouse(t)
	get := func(target string) string {
		r := httptest.NewRequest(http.MethodGet, "http://192.168.8.147:8788"+target, nil)
		r.AddCookie(&http.Cookie{Name: "room", Value: "RINCON_L"})
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, r)
		return rec.Body.String()
	}
	page := get("/settings")
	_, panel, _ := strings.Cut(page, `id="rooms"`)
	for _, want := range []string{
		`<div class="pop-head"><h2 id="rooms-title" tabindex="-1" autofocus>Rooms</h2><button class="close" popovertarget="rooms" popovertargetaction="hide"`,
		`<a class="opts" href="/rooms?room=RINCON_K&amp;back=%2Fsettings" title="Room settings" aria-label="Room settings of Kitchen">`,
	} {
		if !strings.Contains(panel, want) {
			t.Errorf("the rooms panel lacks %s", want)
		}
	}
	// The Kitchen's settings, from the Living Room's device: the Kitchen's, and its tune closes them.
	page = get("/rooms?room=RINCON_K&back=%2Fsettings")
	if !strings.Contains(page, `<span class="count">Kitchen</span>`) {
		t.Error("Room settings with ?room=RINCON_K aren't the Kitchen's")
	}
	_, panel, _ = strings.Cut(page, `id="rooms"`)
	if !strings.Contains(panel, `<a class="opts on up" href="/settings" title="Close Room settings"`) ||
		!strings.Contains(panel, `href="/rooms?room=RINCON_L&amp;back=%2Fsettings"`) {
		t.Error("on the Kitchen's settings, its tune doesn't close them, or the Living Room's doesn't go back to /settings")
	}
	// Without a room asked for, the device's; a room asked for that's gone (or none named): never another's.
	if page := get("/rooms"); !strings.Contains(page, `<span class="count">Living Room</span>`) {
		t.Error("Room settings without ?room= aren't the device's room's")
	}
	for _, target := range []string{"/rooms?room=RINCON_GONE", "/rooms?room="} {
		page := get(target)
		if !strings.Contains(html.UnescapeString(page), "That room isn't there anymore.") ||
			strings.Contains(page, `<span class="count">Living Room</span>`) || strings.Contains(page, `action="/rooms/set"`) {
			t.Errorf("%s: a room that's gone opens another's settings, or says nothing", target)
		}
	}
}

// TestNowCloses: on a phone or tablet, only the browse pages have the chips and Settings' gear; Now Playing, the
// Queue, Settings and Room settings end their header on a ✕ back to where they were opened from (the Queue to Now
// Playing by default), Settings' with its key (⌃⌥,), the others' key on a link seen only when focused.
func TestNowCloses(t *testing.T) {
	_, app, _ := newFakeHouse(t)
	header := func(target string) string {
		r := httptest.NewRequest(http.MethodGet, "http://192.168.8.147:8788"+target, nil)
		r.AddCookie(&http.Cookie{Name: "room", Value: "RINCON_L"})
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, r)
		_, h, _ := strings.Cut(rec.Body.String(), `<header class="bar">`)
		h, _, _ = strings.Cut(h, "</header>")
		return h
	}
	for target, back := range map[string]string{"/now?back=%2Fminimserver": "/minimserver", "/queue": "/now",
		"/queue?back=%2Fnow%3Fback%3D%252Fminimserver": "/now?back=%2Fminimserver", "/queue?back=%2Fminimserver": "/minimserver",
		"/rooms?back=%2Fminimserver": "/minimserver"} {
		h := header(target)
		if !strings.Contains(h, `<a class="icon phone up" href="`+back+`" title="Close · Esc" aria-label="Close" aria-keyshortcuts="Escape">`) ||
			strings.Contains(h, `title="Settings`) || strings.Contains(h, `class="chips`) {
			t.Errorf("%s: no ✕ back to %s, or still Settings' gear or the chips", target, back)
		}
		// Settings' key on the link seen only when focused, coming back to this page as it is.
		if want := `<a class="phone shortcut" href="/settings?back=` + url.QueryEscape(target) + `" accesskey="," tabindex="-1">Settings</a>`; !strings.Contains(h, want) {
			t.Errorf("%s: Settings' key (⌃⌥,) isn't on %s", target, want)
		}
	}
	if h := header("/settings?back=%2Fminimserver"); !strings.Contains(h,
		`<a class="icon phone up" href="/minimserver" accesskey="," title="Close Settings · ⌃⌥," aria-label="Close Settings">`) {
		t.Error("Settings has no ✕ back, with its key")
	}
	// The chips, with a source to show (the fake house has none): the browse pages' alone.
	tpl := newWeb(newHousehold(), testStore(t), pollDefault).tpl
	for page, chips := range map[string]bool{"now": false, "queue": false, "browse": true, "settings": false, "rooms": false} {
		var b strings.Builder
		if err := tpl.ExecuteTemplate(&b, "bar", view{Page: page, Up: "/minimserver",
			Sources: []sourceRow{{Path: "/", Name: "Favorites", Icon: "heart"}}}); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(b.String(), `class="chips phone"`); got != chips {
			t.Errorf("%s: chips %v, want %v", page, got, chips)
		}
	}
	// ⌃⌥J and ⌃⌥K: the source before and after the lit one, in the sidebar's order, on a link never seen; none past
	// either end, none where no source is lit, and none off the browse pages.
	keys := func(page string, lit int) (j, k string) {
		srcs := []sourceRow{{Path: "/", Name: "Favorites", Icon: "heart"}, {Path: "/minimserver", Name: "MinimServer"}, {Path: "/spotify", Name: "Spotify"}}
		if lit >= 0 {
			srcs[lit].On = true
		}
		var b strings.Builder
		if err := tpl.ExecuteTemplate(&b, "bar", view{Page: page, Sources: srcs}); err != nil {
			t.Fatal(err)
		}
		at := func(key string) string {
			m := regexp.MustCompile(`<a class="shortcut" href="([^"]*)" accesskey="` + key + `" tabindex="-1">`).FindStringSubmatch(b.String())
			if m == nil {
				return ""
			}
			return m[1]
		}
		return at("j"), at("k")
	}
	for _, c := range []struct {
		page string
		lit  int
		j, k string
	}{{"browse", 1, "/", "/spotify"}, {"browse", 0, "", "/minimserver"}, {"browse", 2, "/minimserver", ""}, {"browse", -1, "", ""},
		{"now", 1, "", ""}, {"settings", 1, "", ""}} {
		if j, k := keys(c.page, c.lit); j != c.j || k != c.k {
			t.Errorf("%s, source %d lit: J %q K %q, want %q %q", c.page, c.lit, j, k, c.j, c.k)
		}
	}
}

// TestOrderPanel: View and sort as the Queue's panel: its head the first section's name and the ✕, rows with glyphs,
// Tiles before List, the chosen ones in the accent, the Music library's scan on its top level alone, and Sort's three.
func TestOrderPanel(t *testing.T) {
	tpl := newWeb(newHousehold(), testStore(t), pollDefault).tpl
	var b strings.Builder
	if err := tpl.ExecuteTemplate(&b, "order-panel", view{Page: "browse", Entries: []entry{{}}, Tiles: true, Kind: "items",
		Library: true, InLibrary: true, Sorts: true, Artists: true, Order: 1}); err != nil {
		t.Fatal(err)
	}
	page := b.String()
	for _, want := range []string{
		`<div class="pop-head"><h2 id="order-head" tabindex="-1" autofocus><span class="phone">View</span><span class="desk">Sort</span></h2><button class="close" popovertarget="order"`,
		`<button class="row on" name="view" value="tiles" aria-pressed="true">`,
		`<button class="row" name="view" value="list" aria-pressed="false">`,
		`<span class="t">Scan for new content</span>`,
		`<button class="row" name="order" value="custom" aria-pressed="false">`,
		`<button class="row on" name="order" value="title" aria-pressed="true">`,
		`<button class="row" name="order" value="artist" aria-pressed="false">`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the panel lacks %s", want)
		}
	}
	if strings.Index(page, `value="tiles"`) > strings.Index(page, `value="list"`) {
		t.Error("List comes before Tiles")
	}
	if strings.Contains(page, `class="segs"`) || strings.Contains(page, "View and sort") {
		t.Error("the panel still has its buttons in a row, or its own title")
	}
	// Below the Music library's top level: no scan, as with the sidebar.
	b.Reset()
	if err := tpl.ExecuteTemplate(&b, "order-panel", view{Page: "browse", Entries: []entry{{}}, InLibrary: true}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), "Scan for new content") {
		t.Error("a level below the Music library's top offers the scan")
	}
}

// TestHeaderCapsule: Play all, Sort and View (with the sidebar), or Play all and the ⋮ View (without it), are one capsule
// in the header of a browse page, in that order, and the buttons around it stand alone: the library's scan before it, the
// Clear of the Queue, the room's pill and the gear after it. The View of the sidebar's layout sends a form of its own,
// out of the capsule.
func TestHeaderCapsule(t *testing.T) {
	tpl := newWeb(newHousehold(), testStore(t), pollDefault).tpl
	bar := func(v view) string {
		var b strings.Builder
		if err := tpl.ExecuteTemplate(&b, "bar", v); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	page := bar(view{Page: "browse", Entries: []entry{{}}, Kind: "tracks", HasTracks: true, Sorts: true, Library: true, InLibrary: true, HasRoom: true,
		Rooms: []roomRow{{ID: "A", Icon: "heart"}}, Group: room{ID: "A"}})
	open := strings.Index(page, `<div class="capsule">`)
	if open < 0 {
		t.Fatal("no capsule in the header of a browse page")
	}
	capsule := page[open:]
	capsule = capsule[:strings.Index(capsule, "</div>")]
	at := func(s, sub string) int { return strings.Index(s, sub) }
	if a, so, v, d := at(capsule, `aria-label="Play all"`), at(capsule, `aria-label="Sort"`), at(capsule, `aria-label="View and sort"`), at(capsule, `aria-label="Show as `); a < 0 || a > so || so > v || v > d {
		t.Errorf("the capsule is not Play all, Sort, View, Show as (%d %d %d %d):\n%s", a, so, v, d, capsule)
	}
	if !strings.Contains(capsule, `<button class="icon desk" popovertarget="order" aria-haspopup="dialog" title="Sort · ⌥⇧S" aria-label="Sort" aria-keyshortcuts="Alt+Shift+S">`) ||
		!strings.Contains(capsule, `title="View and sort · ⌥⇧S" aria-label="View and sort" aria-keyshortcuts="Alt+Shift+S">`) {
		t.Error("Sort, or View and sort, doesn't name its key (⌥⇧S)")
	}
	if !strings.Contains(capsule, `<button class="icon" form="play" accesskey="p" title="Play all · ⌃⌥P"`) {
		t.Error("Play all has no access key, or its tooltip doesn't name it")
	}
	if !strings.Contains(capsule, `<button class="icon desk" form="view" accesskey="v"`) || !strings.Contains(page, `<form id="view" method="post" action="/view" hidden>`) ||
		strings.Contains(capsule, "<form") {
		t.Error("the sidebar's View does not send the page's own form, or a form is left in the capsule")
	}
	if scan := at(page, "/library/scan"); scan < 0 || scan > open || strings.Contains(capsule, "Scan for new content") {
		t.Error("the library's scan is not a button of its own before the capsule")
	}
	if pill := at(page, `popovertarget="rooms"`); pill < open+len(capsule) {
		t.Error("the room's pill is inside the capsule or before it")
	}
	if strings.Contains(bar(view{Page: "browse", Entries: []entry{{}}, Kind: "items"}), `aria-label="Play all"`) ||
		strings.Contains(bar(view{Page: "browse", Entries: []entry{{}}, Kind: "tracks", Fav: true}), `aria-label="Play all"`) ||
		strings.Contains(bar(view{Page: "browse", Entries: []entry{{}}, Kind: "tracks"}), `aria-label="Sort"`) {
		t.Error("Play all or Sort is in the capsule where there is none")
	}
	if q := bar(view{Page: "queue", Entries: []entry{{}}}); strings.Contains(q, "capsule") || !strings.Contains(q, `<button class="pill" popovertarget="clear"`) {
		t.Error("the Queue's header has a capsule, or lost its Clear")
	}
	css, _ := webFS.ReadFile("web/static/style.css")
	if !strings.Contains(string(css), ".capsule { display: flex; align-items: center; border-radius: 999px; background: var(--panel); }") ||
		!strings.Contains(string(css), ".capsule .icon { background: none; }") {
		t.Error("the style sheet lacks the capsule")
	}
}

// TestScanIcon: the header has the Music library's scan on its top level, beside the sidebar alone; while one runs
// it's there on every level, turning and not to press, still beside the sidebar alone. Without the sidebar the
// panel's row turns its icon.
func TestScanIcon(t *testing.T) {
	tpl := newWeb(newHousehold(), testStore(t), pollDefault).tpl
	bar := func(v view) string {
		var b strings.Builder
		if err := tpl.ExecuteTemplate(&b, "bar", v); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	idle := `<form class="desk" method="post" action="/library/scan">`
	if page := bar(view{Page: "browse", Library: true, InLibrary: true}); !strings.Contains(page, idle) ||
		!strings.Contains(page, `<button class="icon" title="Scan for new content"`) {
		t.Error("the library's top level lacks its scan, or it shows without the sidebar")
	}
	if page := bar(view{Page: "browse", InLibrary: true}); strings.Contains(page, "/library/scan") {
		t.Error("a level below the top offers the scan while none runs")
	}
	for _, top := range []bool{true, false} {
		page := bar(view{Page: "browse", Library: top, InLibrary: true, Scanning: true})
		if !strings.Contains(page, idle) ||
			!strings.Contains(page, `<button class="icon spin" title="Scanning for new content…"`) ||
			!strings.Contains(page, `aria-label="Scanning for new content…" disabled>`) {
			t.Errorf("scanning, top level %v: no turning icon beside the sidebar", top)
		}
	}
	var b strings.Builder
	if err := tpl.ExecuteTemplate(&b, "order-panel", view{Page: "browse", Entries: []entry{{}}, Kind: "items",
		Library: true, InLibrary: true, Scanning: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), `<button class="row spin" disabled><span class="art">`) {
		t.Error("scanning: the panel's row doesn't turn its icon")
	}
}

// TestHeart: a server's track is saved with its link and metadata, the heart then shows filled, and a removal
// removes that favorite alone; what can't be a favorite has no heart.
func TestHeart(t *testing.T) {
	f, _, h := newFakeHouse(t)
	fav := &server{Name: "Favorites", Kind: kindFavorites, Control: "http://" + f.host + "/MediaServer/ContentDirectory/Control"}
	uri := "http://192.168.8.2:9790/minimserver/a%20b.flac"
	p := playing{kind: srcServer, uri: uri, meta: "<DIDL-Lite/>", host: f.host,
		t: track{Title: "Song & dance", Artist: "Band", Protocol: "http-get:*:audio/flac:*"}}
	if got := h.heart(t.Context(), fav, p); got != "off" {
		t.Fatalf("heart before: %q, want off", got)
	}
	key, didl := h.saveable(t.Context(), p)
	var d struct {
		Class string `xml:"item>class"`
		Res   string `xml:"item>res"`
		Line  string `xml:"item>description"`
		MD    string `xml:"item>resMD"`
	}
	if err := xml.Unmarshal([]byte(didl), &d); err != nil || key != uri || d.Res != uri || d.Line != "Band" ||
		d.MD != "<DIDL-Lite/>" || d.Class != "object.itemobject.item.sonos-favorite" {
		t.Fatalf("saved as %q: %+v, %v", key, d, err)
	}
	f.favs["FV:2/9"] = "x-sonosapi-stream:s1?sid=254&flags=8224"
	f.rev++
	h.favs.forget()
	if got := h.heart(t.Context(), fav, p); got != "off" {
		t.Errorf("heart with another favorite: %q", got)
	}
	f.favs["FV:2/10"] = uri
	f.rev++
	h.favs.mu.Lock()
	h.favs.at = time.Time{} // as favAge later: the counter is read again, it moved, so the favorites are read again
	h.favs.mu.Unlock()
	if got := h.heart(t.Context(), fav, p); got != "on" {
		t.Errorf("heart once saved elsewhere: %q, want on", got)
	}
	// A read let go, as a page's that went on without it, with the counter due: the favorites stay known.
	h.favs.mu.Lock()
	h.favs.at = time.Time{}
	h.favs.mu.Unlock()
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	h.heart(gone, fav, p)
	h.favs.mu.Lock()
	kept := h.favs.ids != nil
	h.favs.mu.Unlock()
	if !kept {
		t.Error("a read let go forgot the favorites")
	}
	// A station by itself, whatever its flags; a TV input can't be one.
	st := playing{kind: srcRadio, host: f.host, st: station{Name: "Radio 1", URI: "x-sonosapi-stream:s1?sid=254&flags=32"}}
	if got := h.heart(t.Context(), fav, st); got != "on" {
		t.Errorf("station heart: %q, want on", got)
	}
	if got := h.heart(t.Context(), fav, playing{kind: srcHDMI, uri: "x-sonos-htastream:RINCON_L:spdif"}); got != "" {
		t.Errorf("TV heart: %q, want none", got)
	}
	// A library file: Sonos's id for it, its slashes spelled out, a + kept, the cover from the player.
	lib := libraryFav("x-file-cifs://nas/music/A+B%20C.flac", "T", "192.168.8.10:1400", "")
	if !strings.Contains(lib, esc(`id="S:__UNENCODED_SLASH____UNENCODED_SLASH__nas__UNENCODED_SLASH__music__UNENCODED_SLASH__A+B C.flac"`)) ||
		!strings.Contains(lib, "x-file-cifs:*:audio/flac:*") || !strings.Contains(lib, "http://192.168.8.10:1400/getaa?u=x-file-cifs%3A%2F%2Fnas") {
		t.Errorf("library favorite: %s", lib)
	}
	// Through the form, as the page's script sends it: saved with its link, and the answer is the heart after it;
	// removed again, that favorite alone.
	f2, app, h2 := newFakeHouse(t)
	f2.uri = "http://192.168.8.2:9790/minimserver/b.flac"
	f2.meta = `<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/">` +
		`<item id="-1" parentID="-1"><dc:title>Song</dc:title><res protocolInfo="http-get:*:audio/flac:*">` + f2.uri +
		`</res></item></DIDL-Lite>`
	f2.favs["FV:2/7"] = "x-sonosapi-stream:s9?sid=254"
	h2.favorites = &server{Name: "Favorites", Kind: kindFavorites, Control: "http://" + f2.host + "/MediaServer/ContentDirectory/Control"}
	tap := func(do string) string {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "http://192.168.8.147:8788/favorite",
			strings.NewReader(url.Values{"do": {do}, "back": {"/"}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "http://192.168.8.147:8788")
		r.Header.Set("X-Deck", "1")
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", do, rec.Code, rec.Body)
		}
		synced(t, h2) // the speakers follow aside
		return rec.Body.String()
	}
	if got := tap("save"); got != "on" || f2.favs["FV:2/1"] != f2.uri {
		t.Errorf("save: heart %q, favorites %v", got, f2.favs)
	}
	if got := tap("save"); got != "on" || len(f2.favs) != 2 { // what the heart showed was older: no second one
		t.Errorf("save again: heart %q, favorites %v", got, f2.favs)
	}
	if got := tap("remove"); got != "off" || len(f2.favs) != 1 || f2.favs["FV:2/7"] == "" {
		t.Errorf("remove: heart %q, favorites %v", got, f2.favs)
	}
	if n := serviceNames(`<Services><Service Capabilities="1" Id="254" Name="TuneIn"/><Service Id="x" Name="No"/></Services>`); len(n) != 1 || n["254"] != "TuneIn" {
		t.Errorf("services: %v", n)
	}
}

// TestFormRoom: an action acts on the room its page showed (its form's room), though another tab chose another room
// for the device since; a room that's gone is refused, not taken for another; with no room named, the first.
func TestFormRoom(t *testing.T) {
	_, _, h := newFakeHouse(t)
	w := newWeb(h, testStore(t), pollDefault)
	act := func(formRoom, cookieRoom string) (string, bool, *httptest.ResponseRecorder) {
		form := url.Values{"back": {"/"}}
		if formRoom != "" {
			form.Set("room", formRoom)
		}
		r := httptest.NewRequest(http.MethodPost, "/control", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if cookieRoom != "" {
			r.AddCookie(&http.Cookie{Name: "room", Value: cookieRoom})
		}
		rec := httptest.NewRecorder()
		g, _, ok := w.formGroup(rec, r)
		return g.ID, ok, rec
	}
	if id, ok, _ := act("RINCON_K", "RINCON_L"); !ok || id != "RINCON_K" {
		t.Errorf("the page's room: %q %v, want RINCON_K", id, ok)
	}
	if id, ok, _ := act("", "RINCON_L"); !ok || id != "RINCON_L" {
		t.Errorf("no room in the form, the device's: %q %v, want RINCON_L", id, ok)
	}
	if _, ok, rec := act("RINCON_GONE", "RINCON_L"); ok || rec.Code != http.StatusSeeOther {
		t.Errorf("a room that's gone: ok %v, %d, want refused", ok, rec.Code)
	} else if note, _ := cookie(rec, "note"); !strings.Contains(note, "room+isn") {
		t.Errorf("a room that's gone: note %q", note)
	}
	if id, ok, _ := act("", ""); !ok || id == "" {
		t.Errorf("no room at all: %q %v, want the first", id, ok)
	}
}

// TestGroupAsShown: a grouping button from a page that showed another group than the room's now (another device or
// the Sonos app grouped it anew) is refused, and changes nothing.
func TestGroupAsShown(t *testing.T) {
	f, app, _ := newFakeHouse(t)
	f.took()
	rec := post(app, "/group", "RINCON_L", url.Values{"id": {"RINCON_K"}, "room": {"RINCON_L"}, "with": {"RINCON_OLD"},
		"back": {"/"}})
	if note, _ := cookie(rec, "note"); !strings.Contains(note, "grouped+anew") {
		t.Errorf("note %q", note)
	}
	if took := f.took(); took != "" {
		t.Errorf("it changed the grouping: %s", took)
	}
}

// TestGroupIntent: a circle says what it meant, as its page showed the room; a room already so (grouped or let go
// elsewhere meanwhile) is left as it is, rather than toggled the other way.
func TestGroupIntent(t *testing.T) {
	f, app, _ := newFakeHouse(t)
	f.took()
	form := func(do string) url.Values {
		return url.Values{"id": {"RINCON_K"}, "room": {"RINCON_L"}, "with": {"RINCON_L"}, "do": {do}, "back": {"/"}}
	}
	if post(app, "/group", "RINCON_L", form("leave")); f.took() != "" {
		t.Error("a room outside the group, let go: it joined")
	}
	if post(app, "/group", "RINCON_L", form("join")); !strings.HasSuffix(f.took(), "SetAVTransportURI x-rincon:RINCON_L") {
		t.Error("join: it didn't")
	}
	post(app, "/group", "RINCON_L", form("join"))
	if took := f.took(); took != "" {
		t.Errorf("a room in the group, joined again: %s", took)
	}
}

// TestBarAndPanelsMarkup: Play all on a level with tracks, folders first or not; the View and Clear panels start on
// their titles; the queue's button and the panel's say Clear; the ⋮'s Favorites only with hearts; its Cancel without
// the script goes back as Up does.
func TestBarAndPanelsMarkup(t *testing.T) {
	tpl := newWeb(newHousehold(), testStore(t), pollDefault).tpl
	run := func(name string, v view) string {
		var b strings.Builder
		if err := tpl.ExecuteTemplate(&b, name, v); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	mixed := view{Page: "browse", Entries: []entry{{Container: true}, {}}, Kind: "items", HasTracks: true}
	if !strings.Contains(run("bar", mixed), `aria-label="Play all"`) {
		t.Error("no Play all where folders come first")
	}
	if folders := (view{Page: "browse", Entries: []entry{{Container: true}}, Kind: "items"}); strings.Contains(run("bar", folders), `aria-label="Play all"`) {
		t.Error("Play all without a track")
	}
	fav := mixed
	fav.Fav = true
	if strings.Contains(run("bar", fav), `aria-label="Play all"`) {
		t.Error("Play all on the favorites")
	}
	if !strings.Contains(run("order-panel", mixed), `<h2 id="order-head" tabindex="-1" autofocus>`) {
		t.Error("View doesn't start on its title")
	}
	queue := view{Page: "queue", Entries: []entry{{}}}
	if !strings.Contains(run("bar", queue), `aria-haspopup="dialog">Clear</button>`) {
		t.Error("the queue's button doesn't say Clear")
	}
	if p := run("clear-panel", queue); !strings.Contains(p, `<h2 id="clear-title" tabindex="-1" autofocus>`) ||
		!strings.Contains(p, `<button class="pill primary">Clear</button>`) {
		t.Error("Clear queue doesn't start on its title or say Clear")
	}
	if strings.Contains(run("act-panel", mixed), "Favorites") {
		t.Error("the ⋮ has Favorites without hearts")
	}
	withHearts := mixed
	withHearts.Hearts = []string{"off", ""}
	if !strings.Contains(run("act-panel", withHearts), "Favorites") {
		t.Error("the ⋮ has no Favorites with hearts")
	}
	if act := (view{Page: "browse", Entries: []entry{{}}, Act: &entry{}, ActBack: "/x"}); !strings.Contains(run("act-panel", act), `<a class="pill up" href="/x">Cancel</a>`) {
		t.Error("Cancel isn't a way up")
	}
}

// TestQueueAndGroupFocusTitle: start inside the panel for Tab, without putting the ring on a choice.
func TestQueueAndGroupFocusTitle(t *testing.T) {
	tpl := newWeb(newHousehold(), testStore(t), pollDefault).tpl
	popover := view{Page: "browse", Entries: []entry{{}}}
	dialog := view{Page: "browse", Entries: []entry{{}}, Act: &entry{}} // without the script
	for _, v := range []view{popover, dialog} {
		var b strings.Builder
		if err := tpl.ExecuteTemplate(&b, "act-panel", v); err != nil {
			t.Fatal(err)
		}
		page := b.String()
		if !strings.Contains(page, `<h2 id="act-title" tabindex="-1" autofocus>Queue</h2>`) ||
			strings.Count(page, " autofocus") != 1 {
			t.Errorf("Queue's title isn't its only initial focus target (script: %t)", v.Act == nil)
		}
	}
	var b strings.Builder
	v := view{Ask: &ask{ID: "RINCON_K", Name: "Kitchen", Group: "Living Room"}}
	if err := tpl.ExecuteTemplate(&b, "ask", v); err != nil {
		t.Fatal(err)
	}
	if q := b.String(); !strings.Contains(q, `<h2 id="ask-title" tabindex="-1" autofocus>Group Kitchen?</h2>`) ||
		strings.Count(q, " autofocus") != 1 {
		t.Error("the Group question's title isn't its only initial focus target")
	}
}

// TestSideNames: the sidebar's list names (Rooms, Sources) are no headings before the page's own, and its lists have
// those names for a screen reader too.
func TestSideNames(t *testing.T) {
	tpl := newWeb(newHousehold(), testStore(t), pollDefault).tpl
	var b strings.Builder
	v := view{Page: "browse", Rooms: []roomRow{{ID: "kitchen", Name: "Kitchen", Icon: "speaker"}},
		Sources: []sourceRow{{Path: "/", Name: "Favorites", Icon: "heart"}}}
	if err := tpl.ExecuteTemplate(&b, "side", v); err != nil {
		t.Fatal(err)
	}
	s := b.String()
	for _, want := range []string{`<p class="lname">Rooms</p>`, `<form class="list" method="post" action="/room" aria-label="Rooms">`,
		`<p class="lname">Sources</p>`, `<nav class="list" aria-label="Sources">`} {
		if !strings.Contains(s, want) {
			t.Errorf("the sidebar lacks %s", want)
		}
	}
	if strings.Contains(s, "<h2") {
		t.Errorf("the sidebar has a heading:\n%s", s)
	}
}
