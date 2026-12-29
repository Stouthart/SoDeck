package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestBadgeOf: the sources the sidebar lists have their icon on the cover, the rest none.
func TestBadgeOf(t *testing.T) {
	for kind, want := range map[source]string{srcSpotify: "spotify", srcLibrary: "library", srcServer: "folder",
		srcHDMI: "", srcSPDIF: "", srcTV: "", srcAirPlay: "", srcLineIn: "", srcRadio: "", srcSonosRadio: "", srcOther: ""} {
		if got := badgeOf(kind); got != want {
			t.Errorf("source %d: %q, want %q", kind, got, want)
		}
	}
}

// TestSourceBadge: a Qobuz track is named by Deck itself, with its icon, at once and with no player; another service's
// track by the service, from the household's player's list, asked aside: the read that finds it unknown goes on
// without it, at once, and the pages are told when it comes; then it has the name, and no icon; asked once. Nothing
// asked without a player.
func TestSourceBadge(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		time.Sleep(300 * time.Millisecond) // a slow speaker: no read waits for it
		io.WriteString(w, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body>`+
			`<u:ListAvailableServicesResponse xmlns:u="urn:schemas-upnp-org:service:MusicServices:1">`+
			`<AvailableServiceDescriptorList>&lt;Services&gt;&lt;Service Id="31" Name="Qobuz"/&gt;`+
			`&lt;Service Id="204" Name="Apple Music"/&gt;&lt;/Services&gt;</AvailableServiceDescriptorList>`+
			`</u:ListAvailableServicesResponse></s:Body></s:Envelope>`)
	}))
	defer srv.Close()
	h := newHousehold()
	h.svcs = newServices(nil)
	learned := make(chan struct{}, 4)
	h.svc.learned = func() { learned <- struct{}{} }
	snap := snapshot{Player: srv.Listener.Addr().String()}
	n := nowPlaying{Title: "So What", sid: "31"}
	if h.source(&n, snapshot{}); n.Source != "Qobuz" || n.Badge != "qobuz" || asked.Load() != 0 {
		t.Fatalf("Qobuz without a player: source %q, badge %q, asked %d", n.Source, n.Badge, asked.Load())
	}
	n = nowPlaying{Title: "So What", sid: "204"}
	began := time.Now()
	h.source(&n, snap)
	if took := time.Since(began); n.Source != "" || n.Badge != "" || took > 100*time.Millisecond {
		t.Fatalf("not known yet: source %q, badge %q, after %v", n.Source, n.Badge, took)
	}
	select {
	case <-learned:
	case <-time.After(5 * time.Second):
		t.Fatal("the pages weren't told of the names")
	}
	for _, c := range []struct {
		n             nowPlaying
		source, badge string
	}{
		{nowPlaying{Title: "So What", sid: "31"}, "Qobuz", "qobuz"},
		{nowPlaying{Title: "Qobuz", sid: "31"}, "", "qobuz"}, // not twice
		{nowPlaying{Title: "So What", sid: "204"}, "Apple Music", ""},
		{nowPlaying{Title: "So What", sid: "7"}, "", ""}, // not on the list: asked again a minute on at most
	} {
		n := c.n
		h.source(&n, snap)
		if n.Source != c.source || n.Badge != c.badge {
			t.Errorf("%+v: source %q, badge %q; want %q, %q", c.n, n.Source, n.Badge, c.source, c.badge)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if a := asked.Load(); a != 1 {
		t.Errorf("the services' list asked %d times, want once", a)
	}
	h = newHousehold()
	h.svcs = newServices(nil)
	n = nowPlaying{Title: "So What", sid: "204"}
	h.source(&n, snapshot{})
	time.Sleep(50 * time.Millisecond)
	if n.Source != "" || n.Badge != "" || asked.Load() != 1 {
		t.Errorf("without a player: source %q, badge %q, asked %d", n.Source, n.Badge, asked.Load())
	}
}

// TestServerSource: a server's track has its server's name and logo, the two from the same server: the one at its
// address and port, else the last at its address, as snapshot.Names has it; no logo from a server without one (its
// folder stays).
func TestServerSource(t *testing.T) {
	h := newHousehold()
	snap := snapshot{Servers: []*server{
		{Kind: kindServer, Name: "MinimServer", Host: "192.168.8.5:9790", Icon: "http://192.168.8.5:9790/logo.png"},
		{Kind: kindServer, Name: "FireStream", Host: "192.168.8.5:50001"},
		{Kind: kindServer, Name: "Other", Host: "192.168.8.6:8200", Icon: "http://192.168.8.6:8200/i.png"}}}
	for _, c := range []struct {
		at, title, source, logo string
	}{
		{"192.168.8.5:9790", "So What", "MinimServer", "http://192.168.8.5:9790/logo.png"},
		{"192.168.8.5:50001", "So What", "FireStream", ""},
		{"192.168.8.5:9791", "So What", "FireStream", ""}, // neither's port: the last at the address
		{"192.168.8.6:8201", "So What", "Other", "http://192.168.8.6:8200/i.png"},
		{"192.168.8.5:9790", "MinimServer", "", "http://192.168.8.5:9790/logo.png"}, // not twice
		{"192.168.8.7:80", "So What", "", ""},
	} {
		n := nowPlaying{Title: c.title, Badge: "folder", server: c.at}
		h.source(&n, snap)
		if n.Source != c.source || n.BadgeArt != c.logo || n.Badge != "folder" {
			t.Errorf("%s: source %q, logo %q, badge %q; want %q, %q", c.at, n.Source, n.BadgeArt, n.Badge, c.source, c.logo)
		}
	}
}

// TestBadgeOnTheCover: Now Playing has the source's tile on the cover, its icon shown, a server's logo over it; hidden
// for a source without one.
func TestBadgeOnTheCover(t *testing.T) {
	tpl := newWeb(newHousehold(), testStore(t), pollDefault).tpl
	for _, c := range []struct {
		n    nowPlaying
		want []string
	}{
		{nowPlaying{Title: "So What", Badge: "qobuz"}, []string{`<span class="badge" data-badge="qobuz"><span data-i="spotify">`}},
		{nowPlaying{Title: "So What", Badge: "folder", BadgeArt: "http://192.168.8.5:9790/logo.png"},
			[]string{`<span class="badge" data-badge="folder">`, `</span><img src="/art?u=http%3A%2F%2F192.168.8.5%3A9790%2Flogo.png&amp;s=`}},
		{nowPlaying{Title: "TV", Source: "HDMI"}, []string{`<span class="badge" data-badge="" hidden>`}},
	} {
		var b strings.Builder
		if err := tpl.ExecuteTemplate(&b, "now", view{Page: "now", HasRoom: true, RoomID: "LOCAL", Step: 2, Now: c.n}); err != nil {
			t.Fatal(err)
		}
		for _, w := range c.want {
			if !strings.Contains(b.String(), w) {
				t.Errorf("%+v: want %s in the page", c.n, w)
			}
		}
	}
}
