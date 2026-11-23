package main

import (
	"encoding/xml"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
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
	service, action, _ := strings.Cut(soapAction, "#")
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
		for id, res := range f.favs {
			items.WriteString(`<item id="` + id + `" parentID="FV:2"><dc:title>F</dc:title><res>` + esc(res) + `</res></item>`)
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
	h.setTopo(topo)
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
	if m := h.snapshot(t.Context()).Topo.members("RINCON_L"); len(m) != 2 {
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

// TestHeart: a server's track is saved with its link and metadata, the heart then shows filled, and a removal
// removes that favourite alone; what can't be a favourite has no heart.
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
		t.Errorf("heart with another favourite: %q", got)
	}
	f.favs["FV:2/10"] = uri
	f.rev++
	h.favs.mu.Lock()
	h.favs.at = time.Time{} // as favAge later: the counter is read again, it moved, so the favourites are read again
	h.favs.mu.Unlock()
	if got := h.heart(t.Context(), fav, p); got != "on" {
		t.Errorf("heart once saved elsewhere: %q, want on", got)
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
		t.Errorf("library favourite: %s", lib)
	}
	// Through the form, as the page's script sends it: saved with its link, and the answer is the heart after it;
	// removed again, that favourite alone.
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
		return rec.Body.String()
	}
	if got := tap("save"); got != "on" || f2.favs["FV:2/1"] != f2.uri {
		t.Errorf("save: heart %q, favourites %v", got, f2.favs)
	}
	if got := tap("save"); got != "on" || len(f2.favs) != 2 { // what the heart showed was older: no second one
		t.Errorf("save again: heart %q, favourites %v", got, f2.favs)
	}
	if got := tap("remove"); got != "off" || len(f2.favs) != 1 || f2.favs["FV:2/7"] == "" {
		t.Errorf("remove: heart %q, favourites %v", got, f2.favs)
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
