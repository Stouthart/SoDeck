package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestQualityFormat: the format line: a type by name where the protocol names one, else Lossless or
// Lossy; a lossy stream's bit depth left out.
func TestQualityFormat(t *testing.T) {
	for _, c := range []struct {
		q        quality
		protocol string
		kbps     int
		want     string
	}{
		{quality{bits: 16, hz: 44100, lossless: true}, spotifyProtocol, 0, "Lossless 44.1 kHz 16-bit"},
		{quality{bits: 16, hz: 44100}, spotifyProtocol, 0, "Lossy 44.1 kHz"},
		{quality{bits: 16, hz: 44100}, "x-file-cifs:*:audio/mpeg:*", 320, "MP3 320 kb/s 44.1 kHz"},
		{quality{bits: 24, hz: 96000, lossless: true}, "x-file-cifs:*:audio/flac:*", 0, "FLAC 96 kHz 24-bit"},
	} {
		if got := c.q.format(c.protocol, c.kbps); got != c.want {
			t.Errorf("%+v %s: %q, want %q", c.q, c.protocol, got, c.want)
		}
	}
}

// TestBitRate: a track that isn't lossless shows the bit rate its description gives, in bytes a second, and no depth,
// with a bit rate or without; a lossless one stays as it is, and so do M4A and Ogg, which hold either; and the rate goes on
// to the room with the track, to come back for Now Playing.
func TestBitRate(t *testing.T) {
	for _, c := range []struct{ kind, attrs, want string }{
		{"mpeg", `sampleFrequency="44100" bitsPerSample="16" bitrate="40000"`, "MP3 320 kb/s 44.1 kHz"},
		{"mpeg", `sampleFrequency="44100" bitsPerSample="16"`, "MP3 44.1 kHz"},
		{"opus", `sampleFrequency="48000" bitsPerSample="16"`, "OPUS 48 kHz"},
		{"ogg", `sampleFrequency="48000" bitsPerSample="16"`, "OGG 48 kHz 16-bit"},
		{"mp4", `sampleFrequency="44100" bitsPerSample="16"`, "M4A 44.1 kHz 16-bit"},
		{"x-ms-wma", `sampleFrequency="44100" bitsPerSample="16"`, "MS-WMA 44.1 kHz 16-bit"},
		{"mpeg", `bitrate="30662"`, "MP3 245 kb/s"},
		{"flac", `sampleFrequency="44100" bitsPerSample="16" bitrate="110000"`, "FLAC 44.1 kHz 16-bit"},
		{"mpeg", `sampleFrequency="44100" bitrate="soon"`, "MP3 44.1 kHz"},
		{"mpeg", `sampleFrequency="44100" bitrate="2305843009213694077"`, "MP3 44.1 kHz"},
	} {
		doc := `<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/">` +
			`<item id="-1"><res protocolInfo="http-get:*:audio/` + c.kind + `:*" ` + c.attrs + `>http://192.168.1.2/a</res>` +
			`<dc:title>A</dc:title></item></DIDL-Lite>`
		if tr, ok := parseTrack(doc); !ok || tr.Format != c.want {
			t.Errorf("%s %s: %q, want %q", c.kind, c.attrs, tr.Format, c.want)
		}
	}
	e := entry{Title: "A", Res: &res{URL: "http://192.168.1.2/a", ProtocolInfo: "http-get:*:audio/mpeg:*", Hz: 44100, Kbps: 320}}
	if d := trackDIDL(e); !strings.Contains(d, ` bitrate="40000"`) {
		t.Errorf("the bit rate isn't handed on: %s", d)
	}
}

func TestBrowseBitRate(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		attrs := ""
		if strings.Contains(string(b), "res@bitrate") {
			attrs = ` bitrate="40000"`
		}
		doc := `<DIDL-Lite><item id="1"><title>Track</title><res protocolInfo="http-get:*:audio/mpeg:*"` +
			attrs + `>http://127.0.0.1/track.mp3</res></item></DIDL-Lite>`
		w.Write(browseReply(doc, 1))
	}))
	defer srv.Close()
	p, err := browse(t.Context(), srv.URL, "0", browseFilter, 0, pageSize,
		func(doc string) []entry { return parseDIDL(doc, func(s string) string { return s }) })
	if err != nil || len(p.Entries) != 1 {
		t.Fatalf("browse: %+v, %v", p, err)
	}
	if got := p.Entries[0].Detail(); got != "MP3 320 kb/s" {
		t.Errorf("track line: %q, want MP3 320 kb/s", got)
	}
}

// TestQualityIDs: the ids the speakers' newer API gives what a link plays.
func TestQualityIDs(t *testing.T) {
	for uri, want := range map[string][]string{
		"x-sonos-spotify:spotify%3atrack%3a6rqhFgbbKwnb9MLmUQDhG6?sid=9&flags=8232&sn=2": {"spotify:track:6rqhFgbbKwnb9MLmUQDhG6"},
		"x-sonos-http:track%3a123%3a5.flac?sid=31&flags=0&sn=1":                          {"track:123:5.flac", "track:123:5"},
		"x-file-cifs://192.168.8.2/music/A%20B.flac":                                     {"S://192.168.8.2/music/A B.flac"},
		"x-rincon-mp3radio://radio.example/stream":                                       nil,
		"x-sonos-htastream:RINCON_X:spdif":                                               nil,
	} {
		if got := qualityIDs(uri); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", uri, got, want)
		}
	}
}

// qualitySpeaker answers GetZoneGroupAttributes with group and playbackMetadata for it with reply, under the
// Sonos app's key; another group's is a 404. hits counts the requests by path.
type qualitySpeaker struct {
	mu     sync.Mutex
	group  string
	reply  string
	status int
	hits   map[string]int
}

func (s *qualitySpeaker) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hits[r.URL.Path]++
	switch {
	case r.URL.Path == "/ZoneGroupTopology/Control":
		rw.Write([]byte(envelope + `<u:GetZoneGroupAttributesResponse xmlns:u="urn:schemas-upnp-org:service:ZoneGroupTopology:1">` +
			"<CurrentZoneGroupName>Kitchen</CurrentZoneGroupName><CurrentZoneGroupID>" + s.group + "</CurrentZoneGroupID>" +
			"</u:GetZoneGroupAttributesResponse></s:Body></s:Envelope>"))
	case r.Header.Get("X-Sonos-Api-Key") != apiKey:
		http.Error(rw, "key", http.StatusBadRequest)
	case r.URL.Path != "/api/v1/groups/"+s.group+"/playbackMetadata":
		http.NotFound(rw, r)
	case s.status != 0:
		http.Error(rw, "no", s.status)
	default:
		rw.Write([]byte(s.reply))
	}
}

func (s *qualitySpeaker) set(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f()
}

func (s *qualitySpeaker) count() (group, meta int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for p, n := range s.hits {
		if p == "/ZoneGroupTopology/Control" {
			group += n
		} else {
			meta += n
		}
	}
	return
}

// TestQuality: a track's quality is asked once, by the group's id, read once; a reply about another track is none;
// the group read again after a regroup; a refused key leaves the speaker alone.
func TestQuality(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	const link = "x-sonos-spotify:spotify%3atrack%3aAAA?sid=9&flags=8232&sn=2"
	reply := func(id string) string {
		return `{"container":{"type":"playlist"},"currentItem":{"track":{"id":{"objectId":"` + id +
			`","serviceId":"9"},"quality":{"bitDepth":16,"sampleRate":44100,"lossless":true,"codec":"flac"}}}}`
	}
	s := &qualitySpeaker{group: "RINCON_K1400:5", reply: reply("spotify%3atrack%3aAAA"), hits: map[string]int{}}
	srv := httptest.NewServer(s)
	defer srv.Close()
	g := room{ID: "RINCON_K1400", Name: "Kitchen", Host: srv.Listener.Addr().String()}
	qs := newQualities()
	for range 3 {
		if q, ok, _ := qs.of(t.Context(), g, link); !ok || q != (quality{bits: 16, hz: 44100, lossless: true}) {
			t.Fatalf("quality %+v %v", q, ok)
		}
	}
	if gr, m := s.count(); gr != 1 || m != 1 {
		t.Errorf("asked the group %d and the quality %d times, want once each", gr, m)
	}
	if _, ok, soon := qs.of(t.Context(), g, "x-rincon-mp3radio://radio.example/a"); ok || soon {
		t.Error("a stream has a quality, or will")
	}

	// About another track, as around a skip: none, and asked again later.
	s.set(func() { s.reply = reply("spotify:track:BBB") })
	if _, ok, soon := qs.of(t.Context(), g, strings.Replace(link, "AAA", "CCC", 1)); ok || !soon {
		t.Errorf("another track's quality taken, or none said to come (%v)", soon)
	}

	// Regrouped: the old group's id is a 404, so it's read again, once.
	s.set(func() { s.group, s.reply = "RINCON_K1400:6", reply("spotify:track:DDD") })
	if q, ok, _ := qs.of(t.Context(), g, strings.Replace(link, "AAA", "DDD", 1)); !ok || q.hz != 44100 {
		t.Errorf("after a regroup: %+v %v", q, ok)
	}
	if gr, _ := s.count(); gr != 2 {
		t.Errorf("group read %d times, want 2", gr)
	}

	// The key refused: none, and the speaker isn't asked again for a while.
	s.set(func() { s.status = http.StatusBadRequest })
	_, before := s.count()
	for _, id := range []string{"EEE", "FFF"} {
		if _, ok, soon := qs.of(t.Context(), g, strings.Replace(link, "AAA", id, 1)); ok || soon {
			t.Error("a quality with the key refused, or one to come")
		}
	}
	if _, after := s.count(); after != before+1 {
		t.Errorf("asked %d times after the key was refused, want once", after-before)
	}
}

// TestQualityCover: Spotify's cover comes along when the reply plays from the track itself or its album, on Spotify's
// image servers; not a playlist's, nor one from anywhere else.
func TestQualityCover(t *testing.T) {
	ids := []string{"spotify:track:AAA"}
	reply := func(kind, image string) []byte {
		return []byte(`{"container":{"type":"` + kind + `","imageUrl":"` + image + `"},"currentItem":{"track":{"id":` +
			`{"objectId":"spotify:track:AAA"},"quality":{"bitDepth":16,"sampleRate":44100,"lossless":true}}}}`)
	}
	for _, c := range []struct{ kind, image, want string }{
		{"track", "https://i.scdn.co/image/ab67616d0000b273", "https://i.scdn.co/image/ab67616d0000b273"},
		{"album", "https://i.scdn.co/image/ab67616d0000b273", "https://i.scdn.co/image/ab67616d0000b273"},
		{"playlist", "https://mosaic.scdn.co/640/abc", ""},
		{"track", "https://evil.example/x.jpg", ""},
		{"track", "http://i.scdn.co/image/a", ""},
	} {
		q, ok, err := parseQuality(reply(c.kind, c.image), ids)
		if err != nil || !ok || q.cover != c.want {
			t.Errorf("%s %s: %q %v %v, want %q", c.kind, c.image, q.cover, ok, err, c.want)
		}
	}
}

// TestPositionWhileBusy: while a speaker takes a long list in (busy), it answers nothing else: the newer API's read
// of the place waits for it, as SOAP does, rather than time out and leave the room without its exact place a minute.
func TestPositionWhileBusy(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	var gate sync.Mutex // held while the lookup call is under way: the speaker answers nothing else
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("SOAPACTION"), "#AddMultipleURIsToQueue") {
			gate.Lock()
			time.Sleep(lanWait + 500*time.Millisecond)
			gate.Unlock()
			rw.Write(reply("AVTransport", "AddMultipleURIsToQueue", "<FirstTrackNumberEnqueued>1</FirstTrackNumberEnqueued>"))
			return
		}
		gate.Lock()
		gate.Unlock()
		switch {
		case strings.Contains(r.Header.Get("SOAPACTION"), "#GetZoneGroupAttributes"):
			rw.Write(reply("ZoneGroupTopology", "GetZoneGroupAttributes", "<CurrentZoneGroupID>RINCON_K:1</CurrentZoneGroupID>"))
		case strings.HasSuffix(r.URL.Path, "/playback"):
			rw.Write([]byte(`{"itemId":"1","positionMillis":1234}`))
		default:
			http.NotFound(rw, r)
		}
	}))
	defer srv.Close()
	host := srv.Listener.Addr().String()
	positions.Lock()
	positions.groups[host] = "RINCON_K:1" // known from an earlier read, as for a room followed
	positions.Unlock()
	go avtSlow(context.Background(), host, "AddMultipleURIsToQueue", "")
	time.Sleep(100 * time.Millisecond)
	ms, _, ok := apiPosition(context.Background(), host)
	positions.Lock()
	again := positions.again[host]
	positions.Unlock()
	if !ok || ms != 1234 || !again.IsZero() {
		t.Errorf("place while the speaker was busy: %d %v, backed off till %v", ms, ok, again)
	}
}

// TestPositionWithoutPlace: a room stopped or on its TV has no place to tell: none, and asked again at the next read,
// not a minute later.
func TestPositionWithoutPlace(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	body := `{"itemId":"","playbackState":"PLAYBACK_STATE_IDLE"}`
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/playback") {
			rw.Write([]byte(body))
			return
		}
		http.NotFound(rw, r)
	}))
	defer srv.Close()
	host := srv.Listener.Addr().String()
	positions.Lock()
	positions.groups[host] = "RINCON_K:1"
	positions.Unlock()
	if _, _, ok := apiPosition(t.Context(), host); ok {
		t.Error("a place where there's none")
	}
	body = `{"itemId":"3","positionMillis":61234}`
	if ms, _, ok := apiPosition(t.Context(), host); !ok || ms != 61234 {
		t.Errorf("as it plays: %d %v", ms, ok)
	}
}
