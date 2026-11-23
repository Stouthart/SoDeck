package main

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
)

// TestQualityFormat: the format line: a type by name where the protocol names one, else Lossless or
// Lossy; a lossy stream's bit depth left out.
func TestQualityFormat(t *testing.T) {
	for _, c := range []struct {
		q        quality
		protocol string
		want     string
	}{
		{quality{bits: 16, hz: 44100, lossless: true}, spotifyProtocol, "Lossless 44.1 kHz 16-bit"},
		{quality{bits: 16, hz: 44100}, spotifyProtocol, "Lossy 44.1 kHz"},
		{quality{bits: 16, hz: 44100}, "x-file-cifs:*:audio/mpeg:*", "MP3 44.1 kHz"},
		{quality{bits: 24, hz: 96000, lossless: true}, "x-file-cifs:*:audio/flac:*", "FLAC 96 kHz 24-bit"},
	} {
		if got := c.q.format(c.protocol); got != c.want {
			t.Errorf("%+v %s: %q, want %q", c.q, c.protocol, got, c.want)
		}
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
	case r.Header.Get("X-Sonos-Api-Key") != qualityKey:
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
		if q, ok := qs.of(t.Context(), g, link); !ok || q != (quality{bits: 16, hz: 44100, lossless: true}) {
			t.Fatalf("quality %+v %v", q, ok)
		}
	}
	if gr, m := s.count(); gr != 1 || m != 1 {
		t.Errorf("asked the group %d and the quality %d times, want once each", gr, m)
	}
	if _, ok := qs.of(t.Context(), g, "x-rincon-mp3radio://radio.example/a"); ok {
		t.Error("a stream has a quality")
	}

	// About another track, as around a skip: none, and asked again later.
	s.set(func() { s.reply = reply("spotify:track:BBB") })
	if _, ok := qs.of(t.Context(), g, strings.Replace(link, "AAA", "CCC", 1)); ok {
		t.Error("another track's quality taken")
	}

	// Regrouped: the old group's id is a 404, so it's read again, once.
	s.set(func() { s.group, s.reply = "RINCON_K1400:6", reply("spotify:track:DDD") })
	if q, ok := qs.of(t.Context(), g, strings.Replace(link, "AAA", "DDD", 1)); !ok || q.hz != 44100 {
		t.Errorf("after a regroup: %+v %v", q, ok)
	}
	if gr, _ := s.count(); gr != 2 {
		t.Errorf("group read %d times, want 2", gr)
	}

	// The key refused: none, and the speaker isn't asked again for a while.
	s.set(func() { s.status = http.StatusBadRequest })
	_, before := s.count()
	for _, id := range []string{"EEE", "FFF"} {
		if _, ok := qs.of(t.Context(), g, strings.Replace(link, "AAA", id, 1)); ok {
			t.Error("a quality with the key refused")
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
