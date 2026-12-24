package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestEveryRequestSaysWhoAsks: each kind of request SoDeck makes, to a speaker, a radio station or the internet,
// carries SoDeck's own User-Agent, not Go's; a station's without Mozilla, or a SHOUTcast server sends its status page.
func TestEveryRequestSaysWhoAsks(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	defer func(d time.Duration) { loadEvery = d }(loadEvery)
	loadEvery = time.Millisecond
	var mu sync.Mutex
	seen := map[string]string{} // what was asked: the User-Agent it came with
	saw := func(r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		seen[r.Method+" "+r.URL.Path] = r.UserAgent()
	}
	f := &fakePlayer{mode: "NORMAL", track: 2, queue: []string{"a", "b", "c", "d"}, api: 1}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		saw(r)
		f.ServeHTTP(rw, r)
	}))
	defer srv.Close()
	host := srv.Listener.Addr().String()
	old := internet
	internet = &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		saw(r)
		return &http.Response{StatusCode: http.StatusInternalServerError, Body: io.NopCloser(strings.NewReader("")),
			Header: http.Header{}, Request: r}, nil
	})}
	defer func() { internet = old }()

	ctx := t.Context()
	get(ctx, srv.URL+"/xml/device_description.xml")
	soap(ctx, srv.URL+"/MediaRenderer/AVTransport/Control", "AVTransport", "GetTransportInfo", "<InstanceID>0</InstanceID>")
	gena(ctx, host, "SUBSCRIBE", "/MediaRenderer/RenderingControl/Event", func(string) http.Header { return http.Header{} })
	apiRead(ctx, host, "RINCON_K:1", "playbackMetadata")
	getCover(srv.URL+"/getaa", lan)
	readStation(ctx, srv.Client(), srv.URL+"/station")
	spotifyOf(nil).smapi(ctx, "https://spotify-v5.ws.sonos.com/smapi", "getMetadata", "", "")
	g := room{ID: "RINCON_K", Name: "Kitchen", Host: host}
	list, meta, _ := spotifyOf(nil).containerOf("spotify:playlist:1445a78tePUIYkMYrI5b9n", "Mix", 9, 2)
	if err := queueContainer(ctx, g, list, meta, "end", "", 0, nil, always); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, want := range []string{"GET /xml/device_description.xml", "POST /MediaRenderer/AVTransport/Control",
		"SUBSCRIBE /MediaRenderer/RenderingControl/Event", "GET /api/v1/groups/RINCON_K:1/playbackMetadata",
		"GET /getaa", "GET /station", "POST /smapi", "POST /api/v1/groups/RINCON_K:1/playback/content"} {
		if _, ok := seen[want]; !ok {
			t.Errorf("%s: never asked", want)
		}
	}
	for what, ua := range seen {
		want := userAgent
		if what == "GET /station" {
			want = radioAgent
		}
		if ua != want {
			t.Errorf("%s: User-Agent %q, want %q", what, ua, want)
		}
	}
	if !strings.Contains(userAgent, "SoDeck/"+version) {
		t.Errorf("User-Agent %q without SoDeck's version", userAgent)
	}
}
