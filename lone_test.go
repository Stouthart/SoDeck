package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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

// A SoPlay's answer to the search counts only for its own target, from its own address.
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
	said := &statusError{status: 500, code: notHere}
	if got := reason(room{Lone: true}, said); got != loneOther {
		t.Errorf("lone: %q", got)
	}
	lone := room{Lone: true}
	for link, want := range map[string]string{
		"x-sonos-spotify:spotify%3atrack%3a1?sid=9":                 loneSpotify,
		"x-rincon-cpcontainer:1006206cspotify%3aplaylist%3a1":       loneSpotify,
		"x-sonosapi-stream:s1234?sid=254&flags=8224&sn=0":           loneService,
		"x-sonosapi-radio:sonos%3a1?sid=303":                        loneService,
		"x-rincon-cpcontainer:1006206clibrary%2fplaylists":          loneService,
		"x-file-cifs://192.168.1.9/music/a.flac":                    loneShare,
		"x-file-cifs://192.168.1.9/podcasts/List.m3u":               loneAlbum,
		"x-rincon-playlist:RINCON_000E58000000001400#A:ALBUM/Album": loneAlbum,
		"x-rincon-stream:RINCON_000E58000000001400":                 loneOther,
	} {
		err := playsHere(lone, link)
		if got := reason(lone, err); got != want || upnpCode(err) != notHere {
			t.Errorf("%s: %q, code %d", link, got, upnpCode(err))
		}
	}
	if got := reason(room{}, said); got != said.Error() {
		t.Errorf("a speaker: %q", got)
	}
	phone := room{Name: "Phone", Lone: true}
	if got := refused(phone, "play", "Radio 1", playsHere(phone, "x-sonosapi-stream:s1?sid=254")); got != "Phone can't play Radio 1: "+loneService+"." {
		t.Errorf("a held back station: %q", got)
	}
	if got := refused(phone, "take", "it", &statusError{status: 500, code: noTrack}); got != "Phone didn't take it: HTTP 500, UPnP error 711." {
		t.Errorf("another error on a room on its own: %q", got)
	}
	if got := refused(room{Name: "Beam"}, "play", "it", said); got != "Beam didn't play it: "+said.Error()+"." {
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
	for _, how := range []string{"next", "end"} {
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
		t.Errorf("SoPlay got %+v, want HTTP resource at 96 kHz", got)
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

// TestLoneOwnCover: from a room on its own /art fetches the cover of a file on its device, and nothing else; and
// not that of a device that is no room.
func TestLoneOwnCover(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	var calls atomic.Int32
	device := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		rw.Write([]byte("\xff\xd8\xff\xe0" + strings.Repeat("j", 1000)))
	})
	srv, other := httptest.NewServer(device), httptest.NewServer(device)
	defer srv.Close()
	defer other.Close()
	host := srv.Listener.Addr().String()
	h := newHousehold()
	h.lone = []room{{ID: "RINCON_PHONE", Name: "Phone", Own: host, Host: host, Lone: true}}
	close(h.ready)
	w := newWeb(h, testStore(t), pollDefault)
	w.covers.floor = 0 // whatever the test machine's drive has free
	app := w.routes()
	get := func(u string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, artPath(u), nil))
		return rec
	}
	own := "/getaa?s=1&u=content%3A%2F%2Fmedia%2Fexternal%2Faudio%2Fmedia%2F12"
	if rec := get(srv.URL + own); rec.Code != 200 || rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Errorf("a file on the device: %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("the room was asked %d times", n)
	}
	for _, u := range []string{srv.URL + "/cover.jpg", srv.URL + "/getaa?u=x-file-cifs%3A%2F%2Fnas%2Fa.mp3",
		srv.URL + own + "&u=x", srv.URL + "/art?u=content%3A%2F%2Fmedia%2F12", other.URL + own} {
		if rec := get(u); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d", u, rec.Code)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("what isn't a file on the room's device made %d requests", n-1)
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

func TestSingleVolumeConcurrent(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	old := lan
	defer func() { lan = old }()
	g := room{ID: t.Name(), Name: "Kitchen", Host: "192.168.8.10:1400", Own: "192.168.8.10:1400"}
	defer groupSet.Delete(g.ID)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	var level atomic.Int32
	level.Store(25)
	hold, reads := make(chan struct{}), make(chan struct{}, 2)
	named := regexp.MustCompile(`<s:Body><u:(\w+) xmlns:u="([^"]+)">`) // the action and its service, as the body says
	lan = &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		m := named.FindSubmatch(body)
		if m == nil {
			return nil, errors.New("no action in the request")
		}
		action, service := string(m[1]), string(m[2])
		out := ""
		switch action {
		case "GetVolume":
			n := level.Load()
			reads <- struct{}{}
			select {
			case <-hold:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
			out = "<CurrentVolume>" + strconv.Itoa(int(n)) + "</CurrentVolume>"
		case "SetVolume":
			n, err := strconv.Atoi(fields(body, "DesiredVolume")["DesiredVolume"])
			if err != nil {
				return nil, err
			}
			level.Store(int32(n))
		}
		reply := envelope + `<u:` + action + `Response xmlns:u="` + service + `">` + out +
			`</u:` + action + `Response></s:Body></s:Envelope>`
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader(reply))}, nil
	})}
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if err := stepVolume(ctx, g, 2); err != nil {
				t.Error(err)
			}
		})
	}
	select {
	case <-reads:
	case <-ctx.Done():
		wg.Wait()
		t.Fatal("neither press read the volume")
	}
	// With the lock, the second read must wait for the first change to finish.
	select {
	case <-reads:
	case <-time.After(200 * time.Millisecond):
	}
	close(hold)
	wg.Wait()
	if got := level.Load(); got != 29 {
		t.Errorf("two steps of 2 from 25 set %d, want 29", got)
	}
}

// A group's leader says the group's old volume for a moment after every speaker got a new one: what Deck set stands
// meanwhile, for what shows and for the next press of − or +, which counts from it; after that the leader's word.
// Two presses at the same moment each take their turn and add two steps. The level stands for the speakers that got
// it, in whatever order, and not for a group with another speaker in it, nor after a speaker refused a new level.
func TestGroupVolumeJustSet(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	defer func(d time.Duration) { groupLag = d }(groupLag)
	var mu sync.Mutex
	var set []string
	speaker := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		service, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
		if _, rest, ok := strings.Cut(string(body), "<DesiredVolume>"); ok {
			v, _, _ := strings.Cut(rest, "<")
			mu.Lock()
			set = append(set, v)
			mu.Unlock()
		}
		io.WriteString(rw, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><u:`+action+
			`Response xmlns:u="`+service+`"><CurrentVolume>26</CurrentVolume></u:`+action+
			`Response></s:Body></s:Envelope>`) // the leader, behind: always 26
	})
	leader := httptest.NewServer(speaker)
	defer leader.Close()
	var refuses atomic.Bool
	member := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if refuses.Load() {
			http.Error(rw, "refused", http.StatusBadGateway)
			return
		}
		speaker.ServeHTTP(rw, r)
	}))
	defer member.Close()
	host, other := strings.TrimPrefix(leader.URL, "http://"), strings.TrimPrefix(member.URL, "http://")
	g := room{ID: "RINCON_G", Name: "Living Room + 1", Host: host, Own: host, Members: 1, Players: []string{host, other}}
	ctx := context.Background()
	groupSet.Delete(g.ID)
	defer groupSet.Delete(g.ID)
	if v := volume(ctx, g); v != 26 {
		t.Fatalf("before anything is set: %d, want the leader's 26", v)
	}
	groupLag = time.Minute
	if err := setVolume(ctx, g, 25); err != nil {
		t.Fatal(err)
	}
	if v := volume(ctx, g); v != 25 {
		t.Errorf("right after 25 was set: %d", v)
	}
	var presses sync.WaitGroup
	for range 2 { // two presses of +, at the same moment
		presses.Go(func() {
			if err := stepVolume(ctx, g, 2); err != nil {
				t.Error(err)
			}
		})
	}
	presses.Wait()
	if v := volume(ctx, g); v != 29 {
		t.Errorf("after two steps of 2 at once from 25: %d, want 29", v)
	}
	if want := []string{"25", "25", "27", "27", "29", "29"}; !slices.Equal(set, want) {
		t.Errorf("the speakers were set to %q, want %q", set, want)
	}
	same := g
	same.Players = []string{other, host}
	if v := volume(ctx, same); v != 29 {
		t.Errorf("the same speakers in another order: %d, want 29", v)
	}
	joined := g
	joined.Players = []string{host, "192.168.1.30:1400"}
	if v := volume(ctx, joined); v != 26 {
		t.Errorf("with another speaker in the group: %d, want the leader's 26", v)
	}
	refuses.Store(true)
	if err := setVolume(ctx, g, 31); err == nil {
		t.Error("a speaker refused 31, and no error")
	}
	if v := volume(ctx, g); v != 26 {
		t.Errorf("after a speaker refused: %d, want the leader's 26", v)
	}
	refuses.Store(false)
	if err := setVolume(ctx, g, 29); err != nil {
		t.Fatal(err)
	}
	groupLag = 0
	if v := volume(ctx, g); v != 26 {
		t.Errorf("once the moment is over: %d, want the leader's 26", v)
	}
}

// A room on its own leaves by itself, but only after loneGrace of reads in a row that went unanswered, a refused
// connection (its app closed, as while it is installed again) or silence alike; an answer in between, also an error
// of its own, ends the wait. A speaker's room never leaves this way.
func TestHeard(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	srv := httptest.NewServer(http.NotFoundHandler())
	host := strings.TrimPrefix(srv.URL, "http://")
	srv.Close() // nothing listens there now: a connection is refused
	phone := room{ID: "P", Name: "Phone", Host: host, Own: host, Lone: true}
	other := room{ID: "Q", Name: "Tablet", Host: "192.168.1.21:1400", Own: "192.168.1.21:1400", Lone: true}
	h := newHousehold()
	h.lone = []room{phone, other}
	silence := errors.New("no answer in time")
	for _, err := range []error{silence, silence, silence, silence} {
		h.heard(phone, err) // many reads, but within the wait
	}
	if len(h.lone) != 2 {
		t.Fatalf("silent reads within the wait: %+v", h.lone)
	}
	h.heard(phone, nil) // an answer ends the wait
	h.heard(phone, silence)
	h.silent["P"] = time.Now().Add(-loneGrace + 10*time.Second) // ten seconds short of it
	h.heard(phone, silence)
	if len(h.lone) != 2 {
		t.Fatalf("ten seconds before the wait is over: %+v", h.lone)
	}
	h.heard(phone, &statusError{status: 500, code: 701}) // an error it sent itself is an answer
	if _, waiting := h.silent["P"]; waiting {
		t.Error("an answer of its own didn't end the wait")
	}
	h.heard(phone, silence)
	h.silent["P"] = time.Now().Add(-loneGrace - time.Second)
	beforeMove := phone
	beforeMove.Own = "192.168.1.19:1400"
	h.heard(beforeMove, silence)
	if len(h.lone) != 2 {
		t.Fatal("a late read at the old address removed the room at its new one")
	}
	h.heard(room{ID: "P", Name: "Beam"}, silence) // a speaker's room of the same id: not counted
	h.heard(phone, context.Canceled)              // a read the page gave up
	if len(h.lone) != 2 {
		t.Fatalf("not counted, yet gone: %+v", h.lone)
	}
	if h.heard(phone, silence); len(h.lone) != 1 || h.lone[0].ID != "Q" {
		t.Fatalf("after the wait: %+v", h.lone)
	}
	// A closed port is silence like the rest: the room waits, and goes after the wait.
	h.lone = []room{phone, other}
	n := readNow(context.Background(), phone, nil, "", false, nil)
	if !n.Failed || n.err == nil {
		t.Fatalf("a read of a closed port: %+v", n)
	}
	if h.heard(phone, n.err); len(h.lone) != 2 {
		t.Fatalf("a refused connection (%v), the first read: %+v", n.err, h.lone)
	}
	h.silent["P"] = time.Now().Add(-loneGrace - time.Second)
	if h.heard(phone, n.err); len(h.lone) != 1 || h.lone[0].ID != "Q" {
		t.Errorf("a refused connection (%v), after the wait: %+v", n.err, h.lone)
	}
}

// A search that doesn't find a room on its own holds it for loneGrace, from the first time it was missed, by a read or
// by a search; one that has waited longer it lets go; a room it finds is its own, wherever it was.
func TestWithWaiting(t *testing.T) {
	a, b, c, d := room{ID: "A"}, room{ID: "B"}, room{ID: "C"}, room{ID: "D"}
	moved := room{ID: "A", Host: "192.168.1.30:1400", Own: "192.168.1.30:1400"}
	replaced := room{ID: "E", Own: moved.Own}
	silent := map[string]time.Time{
		"A": time.Now(),                               // found, at another address: the found one stands
		"B": time.Now().Add(-10 * time.Second),        // waiting: stays
		"C": time.Now().Add(-loneGrace - time.Second), // waited too long: goes
		"E": time.Now(),                               // another room now answers at this address
	}
	got := withWaiting([]room{moved}, []room{a, b, c, d, replaced}, silent)
	if len(got) != 3 || got[0].Host != moved.Host || got[1].ID != "B" || got[2].ID != "D" {
		t.Fatalf("rooms after a search: %+v", got)
	}
	if _, waiting := silent["D"]; !waiting {
		t.Error("a room the search missed first didn't start its wait")
	}
	if _, waiting := silent["C"]; waiting {
		t.Error("a room let go kept its wait")
	}
	if _, waiting := silent["E"]; waiting {
		t.Error("a room replaced at the same address kept its wait")
	}
	// Missed again a search later, after the wait: gone.
	silent["D"] = time.Now().Add(-loneGrace - time.Second)
	if got := withWaiting(nil, []room{d}, silent); len(got) != 0 {
		t.Errorf("a room missed twice, a minute apart: %+v", got)
	}
}

// A rescan can find an uncached room before a room whose model it already knows.
func TestReadModelsWithNewRoom(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		io.WriteString(rw, `<root><device><displayName>SoLite</displayName></device></root>`)
	}))
	defer srv.Close()
	h := newHousehold()
	h.models["KNOWN"] = "Era 300"
	topo := topology{Rooms: []room{{ID: "NEW", Own: srv.Listener.Addr().String()}, {ID: "KNOWN"}}}
	got := h.readModels(t.Context(), topo)
	if got["NEW"] != "SoLite" || got["KNOWN"] != "Era 300" {
		t.Errorf("models: %v", got)
	}
}

// What a room on its own says its output does, in its own screen's words, with the name of what it plays to when it
// tells one; nothing while it doesn't tell.
func TestLoneOutput(t *testing.T) {
	for _, c := range []struct {
		source, out, direct, name, want, to string
		warn                                bool
	}{
		{"96000", "96000", "1", "", "Direct 96 kHz", "", false},
		{"96000", "96000", "1", "Cayin RU7", "Direct 96 kHz", "Cayin RU7", false},
		{"44100", "44100", "0", "", "Output 44.1 kHz", "", false},
		{"44100", "48000", "0", "Noble FoKus Prestige Encore", "Output 48 kHz", "Noble FoKus Prestige Encore", true},
		{"44100", "48000", "0", "  ", "Output 48 kHz", "", true}, // a name of spaces is none
		{"44100", "0", "0", "Cayin RU7", "", "", false},          // no rate, no line: the name alone says nothing
		{"0", "0", "0", "", "", "", false},
		{"", "", "", "", "", "", false}, // a speaker, or a SoPlay from before it told
	} {
		if got, to, warn := loneOutput(c.source, c.out, c.direct, c.name); got != c.want || to != c.to || warn != c.warn {
			t.Errorf("%+v: %q, %q, %v", c, got, to, warn)
		}
	}
}

// A room on its own's format line takes the rate the device plays at where it has none, before a depth; a line
// with a rate, or a device that tells none, stays as it is.
func TestLoneFormat(t *testing.T) {
	for _, c := range []struct{ format, source, want string }{
		{"AAC", "44100", "AAC 44.1 kHz"},
		{"MP3 128 kb/s", "48000", "MP3 128 kb/s 48 kHz"},
		{"M4A 16-bit", "44100", "M4A 44.1 kHz 16-bit"},
		{"16-bit", "44100", "44.1 kHz 16-bit"},
		{"", "44100", "44.1 kHz"},
		{"FLAC 96 kHz 24-bit", "44100", "FLAC 96 kHz 24-bit"}, // the track's own rate stands
		{"DSD 2.8 MHz", "44100", "DSD 2.8 MHz"},
		{"AAC", "0", "AAC"},
		{"AAC", "", "AAC"}, // a speaker, or a SoPlay from before it told
		{"", "", ""},
	} {
		if got := loneFormat(c.format, c.source); got != c.want {
			t.Errorf("loneFormat(%q, %q) = %q, want %q", c.format, c.source, got, c.want)
		}
	}
}

// How many times a room on its own's output ran out of sound, in the screen's words; nothing for none.
func TestLoneDry(t *testing.T) {
	for count, want := range map[string]string{"": "", "0": "", "-1": "", "x": "", "1": "1 underrun", "2": "2 underruns", "14": "14 underruns"} {
		if got := loneDry(count); got != want {
			t.Errorf("loneDry(%q) = %q, want %q", count, got, want)
		}
	}
}

// A room on its own that couldn't play its track (CurrentTransportStatus ERROR_OCCURRED) says so where the format goes,
// in the warning color, as its own screen does: in what's read, in the stream's state and on the page. OK, or a device
// that tells no status, shows the format; a speaker's status isn't read for it.
func TestLoneTrackFailed(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	const uri = "http://192.168.8.2:9790/a.flac"
	doc := `<DIDL-Lite><item><title>Song</title><res protocolInfo="http-get:*:audio/flac:*" sampleFrequency="44100" ` +
		`bitsPerSample="16">` + uri + `</res></item></DIDL-Lite>`
	var status atomic.Pointer[string]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
		out := map[string]string{
			"GetTransportInfo": "<CurrentTransportState>STOPPED</CurrentTransportState>" + *status.Load(),
			"GetPositionInfo": "<Track>1</Track><TrackMetaData>" + esc(doc) + "</TrackMetaData>" +
				"<TrackURI>" + uri + "</TrackURI>",
		}[action]
		w.Write(reply("AVTransport", action, out))
	}))
	defer srv.Close()
	host := srv.Listener.Addr().String()
	tpl := newWeb(newHousehold(), testStore(t), pollDefault).tpl
	const failed = `<span class="warn">Couldn&#39;t play that</span></p>`
	for _, c := range []struct {
		status string
		lone   bool
		failed bool
	}{
		{"ERROR_OCCURRED", true, true},
		{"OK", true, false},
		{"", true, false},
		{"ERROR_OCCURRED", false, false}, // a speaker's
	} {
		told := ""
		if c.status != "" {
			told = "<CurrentTransportStatus>" + c.status + "</CurrentTransportStatus>"
		}
		status.Store(&told)
		n := readNow(t.Context(), room{ID: host, Host: host, Own: host, Lone: c.lone}, nil, "SoPlay", false, nil)
		want := "FLAC 44.1 kHz 16-bit"
		if c.failed {
			want = loneFailed
		}
		if n.Failed || n.Title != "Song" || n.Format != want || n.PlayFailed != c.failed || n.Lossless == c.failed ||
			stateOf(n).PlayFail != c.failed || stateOf(n).Format != want {
			t.Errorf("%q, lone %t: %+v, %v", c.status, c.lone, n, n.err)
		}
		var b strings.Builder
		v := view{Page: "now", HasRoom: true, RoomID: "LOCAL", Step: 2, Now: n}
		if err := tpl.ExecuteTemplate(&b, "now", v); err != nil || strings.Contains(b.String(), failed) != c.failed {
			t.Errorf("%q, lone %t: the page says it failed: %t, want %t (%v)", c.status, c.lone, !c.failed, c.failed, err)
		}
	}
}
