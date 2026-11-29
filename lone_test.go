package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// A lone room joins the household's as a group of one, in the order of the names; one with an id already there
// doesn't.
func TestTopologyWith(t *testing.T) {
	house := topology{
		Groups:  []room{{ID: "A", Name: "Beam + 1", Host: "192.168.1.10:1400", Members: 1, Own: "192.168.1.10:1400"}},
		Rooms:   []room{{ID: "A", Name: "Beam"}, {ID: "B", Name: "Era"}},
		GroupOf: map[string]string{"A": "A", "B": "A"},
	}
	lone := []room{
		{ID: "T", Name: "Astra", Own: "192.168.1.20:1400", Host: "elsewhere"},
		{ID: "B", Name: "Twice", Own: "192.168.1.21:1400"},
	}
	got := house.with(lone)
	if len(got.Rooms) != 3 || got.Rooms[0].ID != "T" || len(got.Groups) != 2 || got.Groups[0].ID != "T" {
		t.Fatalf("rooms %+v, groups %+v", got.Rooms, got.Groups)
	}
	r := got.Rooms[0]
	if !r.Lone || r.Host != r.Own || r.Members != 0 || len(r.Players) != 1 || got.GroupOf["T"] != "T" {
		t.Errorf("the lone room: %+v, in group %q", r, got.GroupOf["T"])
	}
	if g, ok := got.group("T"); !ok || !g.Lone || g.ID != "T" {
		t.Errorf("its group: %+v %v", g, ok)
	}
	if got.GroupOf["B"] != "A" || got.Rooms[2].Lone {
		t.Errorf("a room of the household changed: %+v", got)
	}
	if len(house.Rooms) != 2 || len(house.GroupOf) != 2 {
		t.Errorf("the household itself changed: %+v", house)
	}
	if alone := (topology{}).with(lone[:1]); len(alone.Rooms) != 1 || alone.GroupOf["T"] != "T" {
		t.Errorf("without a household: %+v", alone)
	}
	if same := house.with(nil); len(same.Rooms) != 2 {
		t.Errorf("with none: %+v", same)
	}
}

// A SoLite's answer to the search counts only for its own target, from its own address.
func TestSSDPSoLite(t *testing.T) {
	answer := "HTTP/1.1 200 OK\r\nCACHE-CONTROL: max-age=1800\r\nEXT:\r\n" +
		"LOCATION: http://192.168.1.20:1400/xml/device_description.xml\r\nST: " + stSoLite + "\r\n" +
		"USN: uuid:RINCON_0123456789AB01400::" + stSoLite + "\r\n\r\n"
	targets := []string{stZonePlayer, stMediaServer, stSoLite}
	defer swapLAN(func(netip.Addr) bool { return true })() // the test's addresses aren't this machine's network
	a, ok := ssdpParse(answer, netip.MustParseAddr("192.168.1.20"), targets)
	if !ok || a.st != stSoLite || hostOf(a.location) != "192.168.1.20:1400" || !isPlayer(hostOf(a.location)) {
		t.Errorf("answer: %+v %v", a, ok)
	}
	if _, ok := ssdpParse(answer, netip.MustParseAddr("192.168.1.99"), targets); ok {
		t.Error("an answer naming another device's address counted")
	}
	if _, ok := ssdpParse(answer, netip.MustParseAddr("192.168.1.20"), targets[:2]); ok {
		t.Error("an answer for a target not asked for counted")
	}
}

// What a room on its own can't play gets a reason in plain words; any other error stays as it is.
func TestReason(t *testing.T) {
	refused := &statusError{status: 500, code: notHere}
	if got := reason(room{Lone: true}, refused); got != "only a music server's tracks and stations play there" {
		t.Errorf("lone: %q", got)
	}
	if got := reason(room{}, refused); got != refused.Error() {
		t.Errorf("a speaker: %q", got)
	}
	other := &statusError{status: 500, code: noTrack}
	if got := reason(room{Lone: true}, other); got != other.Error() {
		t.Errorf("another error: %q", got)
	}
}

// A room on its own is asked for nothing it can't play; a speaker takes any link.
func TestPlaysHere(t *testing.T) {
	lone, speaker := room{Lone: true}, room{}
	for _, u := range []string{"http://192.168.1.2:9790/a.flac", "https://host/live", "x-rincon-mp3radio://host/live",
		"aac://host/live.aac"} {
		if err := playsHere(lone, u); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
	for _, u := range []string{"x-sonos-spotify:spotify%3atrack%3a1?sid=9", "x-file-cifs://nas/share/a.flac",
		"x-sonosapi-stream:s1?sid=254", "x-rincon-cpcontainer:1006206c", "", "http://", "aac://"} {
		if err := playsHere(lone, u); upnpCode(err) != notHere {
			t.Errorf("%q: %v", u, err)
		}
		if err := playsHere(speaker, u); err != nil {
			t.Errorf("a speaker, %q: %v", u, err)
		}
	}
	if err := playsHere(lone, "http://host/a.flac", "x-file-cifs://nas/share/b.flac"); upnpCode(err) != notHere {
		t.Errorf("one of two: %v", err)
	}
}

func TestLoneRejectsWholeQueueAddition(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		rw.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	host := srv.Listener.Addr().String()
	g := room{Lone: true, Host: host, Own: host}
	tracks := make([]entry, batchSize+1)
	for i := range tracks {
		tracks[i].Res = &res{URL: "http://192.168.1.2/song.flac"}
	}
	tracks[batchSize].Res = &res{URL: "x-file-cifs://nas/share/song.flac"}
	for _, how := range []string{"now", "next", "end"} {
		if err := queueTracks(t.Context(), g, tracks, how, always); upnpCode(err) != notHere {
			t.Errorf("%s: got %v, want UPnP %d", how, err, notHere)
		}
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("unsupported additions made %d device requests", n)
	}
}

// A track above 48 kHz: too high for a speaker, which gets the server's lower form of it where there is one; a room on
// its own gets the file's own form, and plays it.
func TestAnyRate(t *testing.T) {
	res := func(kind string, hz int, file string) string {
		return `<res protocolInfo="http-get:*:audio/` + kind + `:*" sampleFrequency="` + strconv.Itoa(hz) +
			`" bitsPerSample="24">http://192.168.1.2:9790/` + file + `</res>`
	}
	track := `<upnp:class>object.item.audioItem.musicTrack</upnp:class>`
	doc := `<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/" ` +
		`xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/" xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/">` +
		`<item id="1" parentID="0"><dc:title>High</dc:title>` + track + res("x-flac", 96000, "a.flac") + `</item>` +
		`<item id="2" parentID="0"><dc:title>Both</dc:title>` + track + res("x-flac", 192000, "b.flac") +
		res("wav", 48000, "b.wav") + `</item><container id="3" parentID="0"><dc:title>Album</dc:title>` +
		`<upnp:class>object.container.album.musicAlbum</upnp:class></container></DIDL-Lite>`
	parse := func() []entry { return parseDIDL(doc, func(u string) string { return u }) }
	speaker := parse()
	anyRate(roomContext(context.Background(), room{}), speaker)
	if e := speaker[0]; !e.TooHigh() || e.Playable() || e.Any {
		t.Errorf("a speaker, the high one: %+v", e)
	}
	if e := speaker[1]; e.TooHigh() || !e.Playable() || e.Res.Hz != 48000 || e.Top == nil || e.Top.Hz != 192000 {
		t.Errorf("a speaker, the one in two forms: res %+v, top %+v", e.Res, e.Top)
	}
	lone := parse()
	anyRate(roomContext(context.Background(), room{Lone: true}), lone)
	if e := lone[0]; e.TooHigh() || !e.Playable() || e.Res.Hz != 96000 {
		t.Errorf("a room on its own, the high one: %+v", e)
	}
	if e := lone[1]; e.TooHigh() || !e.Playable() || e.Res.Hz != 192000 || e.Res.URL != "http://192.168.1.2:9790/b.flac" {
		t.Errorf("a room on its own, the one in two forms: %+v", e.Res)
	}
	if lone[2].Any {
		t.Errorf("a container marked: %+v", lone[2])
	}
}

func TestAnyRateSkipsSpeakerOnlyResource(t *testing.T) {
	doc := `<DIDL-Lite><item id="1">` +
		`<res sampleFrequency="48000">x-file-cifs://nas/music/file.flac</res>` +
		`<res sampleFrequency="96000">http://192.168.1.2/file.flac</res></item></DIDL-Lite>`
	es := parseDIDL(doc, func(u string) string { return u })
	if got := es[0].Res.URL; !strings.HasPrefix(got, "x-file-cifs://") {
		t.Fatalf("speaker resource changed: %q", got)
	}
	anyRate(roomContext(t.Context(), room{Lone: true}), es)
	if got := es[0].Res; got.Hz != 96000 || got.URL != "http://192.168.1.2/file.flac" {
		t.Errorf("SoLite got %+v, want HTTP resource at 96 kHz", got)
	}
}

func TestLoneSettingsAndCoverScope(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		rw.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	host := srv.Listener.Addr().String()
	g := room{ID: "RINCON_PHONE", Name: "Phone", Own: host, Host: host, Lone: true}
	h := newHousehold()
	h.lone = []room{g}
	close(h.ready)
	if h.known(host) {
		t.Error("discovery alone allowed cover fetches from the phone")
	}
	app := newWeb(h, testStore(t), pollDefault).routes()
	rec := post(app, "/rooms/set", g.ID, url.Values{"room": {g.ID}, "key": {sleepKey}, "v": {"10"}, "back": {"/rooms"}})
	note, _ := cookie(rec, "note")
	if rec.Code != http.StatusSeeOther || !strings.Contains(note, "has+no+settings+to+change") {
		t.Errorf("room setting: status %d, cookies %v", rec.Code, rec.Result().Cookies())
	}
	if got := sleepLeft(t.Context(), g); got != -1 {
		t.Errorf("sleep remaining: %d, want -1", got)
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("unsupported settings made %d device requests", n)
	}
}

// About: a speaker tells its model, version, build, hardware and address; a room on its own its version and address.
func TestAboutFacts(t *testing.T) {
	speaker := room{Own: "192.168.1.10:1400"}
	got := aboutFacts(speaker, "Era 300", "17.3", "85.0-64200", "1.34.1.11-2.2", "00-11-22-33-44-55:6", " 192.168.1.10 ")
	want := []rsFact{{"Model", "Era 300"}, {"Version", "17.3"}, {"Build", "85.0-64200"}, {"Hardware", "1.34.1.11-2.2"},
		{"Serial number", "00-11-22-33-44-55:6"}, {"IP address", "192.168.1.10"}}
	if !slices.Equal(got, want) {
		t.Errorf("a speaker: %v", got)
	}
	lone := room{Own: "192.168.1.20:1400", Lone: true}
	if got := aboutFacts(lone, "SoLite", "1.0", "1.0", "NP05J", "0123456789AB01400", ""); !slices.Equal(got,
		[]rsFact{{"Version", "1.0"}, {"IP address", "192.168.1.20"}}) {
		t.Errorf("a room on its own: %v", got)
	}
	if got := aboutFacts(speaker, "", "", "", "", "", ""); !slices.Equal(got, []rsFact{{"IP address", "192.168.1.10"}}) {
		t.Errorf("a speaker that tells nothing: %v", got)
	}
}

// A step of the volume: a speaker is told the level, two from what it tells of; a room on its own the step itself.
func TestStepVolume(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		action := strings.Trim(r.Header.Get("SOAPACTION"), `"`)
		action = action[strings.LastIndex(action, "#")+1:]
		arg := ""
		for _, name := range []string{"DesiredVolume", "Adjustment"} {
			if _, rest, ok := strings.Cut(string(body), "<"+name+">"); ok {
				v, _, _ := strings.Cut(rest, "<")
				arg = " " + v
			}
		}
		asked = append(asked, action+arg)
		io.WriteString(rw, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><u:`+action+
			`Response xmlns:u="urn:schemas-upnp-org:service:RenderingControl:1"><CurrentVolume>30</CurrentVolume>`+
			`<NewVolume>27</NewVolume></u:`+action+`Response></s:Body></s:Envelope>`)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	if err := stepVolume(context.Background(), room{Name: "Beam", Host: host, Own: host}, -2); err != nil {
		t.Fatal(err)
	}
	if err := stepVolume(context.Background(), room{Name: "Phone", Host: host, Own: host, Lone: true}, -2); err != nil {
		t.Fatal(err)
	}
	if want := []string{"GetVolume", "SetVolume 28", "SetRelativeVolume -2"}; !slices.Equal(asked, want) {
		t.Errorf("asked %q, want %q", asked, want)
	}
}
