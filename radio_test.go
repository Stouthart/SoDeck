package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestStationFormat: a stream's format by its headers, as far as they say it.
func TestStationFormat(t *testing.T) {
	for _, c := range []struct {
		h        map[string]string
		want     string
		lossless bool
	}{
		{map[string]string{"Content-Type": "audio/mpeg", "icy-br": "192",
			"ice-audio-info": "samplerate=44100;bitrate=192;channels=2"}, "MP3 192 kb/s 44.1 kHz", false},
		{map[string]string{"Content-Type": "audio/aacp", "icy-br": "64,64"}, "AAC 64 kb/s", false},
		{map[string]string{"Content-Type": "audio/aac", "ice-audio-info": "ice-samplerate=48000;ice-bitrate=128"},
			"AAC 128 kb/s 48 kHz", false},
		{map[string]string{"Content-Type": "audio/flac", "icy-sr": "48000"}, "FLAC 48 kHz", true},
		{map[string]string{"Content-Type": "audio/mpeg; charset=utf-8"}, "MP3", false},
		{map[string]string{"Content-Type": "audio/mpeg", "icy-br": "0"}, "MP3", false},
		{map[string]string{"Content-Type": "application/vnd.apple.mpegurl"}, "", false},
		{map[string]string{"Content-Type": "text/html"}, "", false},
		{map[string]string{}, "", false},
	} {
		h := http.Header{}
		for k, v := range c.h {
			h.Set(k, v)
		}
		if a := stationFormat(h); a.format() != c.want || a.lossless() != c.lossless {
			t.Errorf("%v: %q %v, want %q %v", c.h, a.format(), a.lossless(), c.want, c.lossless)
		}
	}
}

func TestRadioNowBitRate(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	old := stationFormats
	stationFormats = newRadios(nil)
	t.Cleanup(func() { stationFormats = old })
	for _, c := range []struct{ name, attrs, headerRate, headerHz, want string }{
		{"didl-bit-rate", ` bitrate="6000"`, "", "44100", "AAC 48 kb/s 44.1 kHz"},
		{"decoder-depth", ` bitsPerSample="16"`, "64", "44100", "AAC 64 kb/s 44.1 kHz"},
		{"didl-complete", ` bitrate="6000" sampleFrequency="48000"`, "64", "44100", "AAC 48 kb/s 48 kHz"},
		{"device-rate", "", "", "", "AAC 44.1 kHz"},
	} {
		t.Run(c.name, func(t *testing.T) {
			uri := "aac://radio.example/" + c.name
			h := http.Header{}
			h.Set("Content-Type", "audio/aac")
			h.Set("Icy-Br", c.headerRate)
			h.Set("Icy-Sr", c.headerHz)
			stationFormats.read[streamLink(uri)] = radioRead{stationFormat(h), time.Now()}
			doc := `<DIDL-Lite><item><title>Fixture</title><res protocolInfo="http-get:*:audio/aac:*"` +
				c.attrs + `>` + uri + `</res></item></DIDL-Lite>`
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
				out := map[string]string{
					"GetTransportInfo": "<CurrentTransportState>PLAYING</CurrentTransportState>",
					"GetPositionInfo":  "<TrackMetaData>" + esc(doc) + "</TrackMetaData><TrackURI>" + uri + "</TrackURI><X_SourceRate>44100</X_SourceRate>",
				}[action]
				w.Write(reply("AVTransport", action, out))
			}))
			defer srv.Close()
			host := srv.Listener.Addr().String()
			n := readNow(t.Context(), room{ID: host, Host: host, Own: host, Lone: true}, nil, "SoPlay", true, nil)
			if n.Failed || n.Format != c.want || stateOf(n).Format != c.want {
				t.Errorf("Now Playing: %q, %v; want %q", n.Format, n.err, c.want)
			}
		})
	}
}

// TestStreamLink: the link a station's uri streams from; none for another uri.
func TestStreamLink(t *testing.T) {
	for uri, want := range map[string]string{
		"x-rincon-mp3radio://https://s.example/mp3-192?t=1%232&x=y": "https://s.example/mp3-192?t=1%232&x=y",
		"x-rincon-mp3radio://s.example:8000/live":                   "http://s.example:8000/live",
		"aac://http://s.example/aac":                                "http://s.example/aac",
		"x-sonosapi-hls:abc?sid=254":                                "",
		"x-sonosapi-stream:s123?sid=254":                            "",
		"x-sonos-http:track.mp3?sid=303":                            "",
		"x-rincon-mp3radio://user:pw@s.example/live":                "",
		"x-rincon-mp3radio://s.example/live#top":                    "http://s.example/live",
		"x-rincon-mp3radio://":                                      "",
	} {
		if got := streamLink(uri); got != want {
			t.Errorf("%s: %q, want %q", uri, got, want)
		}
	}
}

// TestStationRead: the first ask reads the station in the background and has nothing yet; then its format; the
// stream is left after its headers.
func TestStationRead(t *testing.T) {
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if r.Header.Get("Icy-MetaData") != "1" {
			t.Error("no Icy-MetaData asked for")
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Header().Set("icy-br", "128")
		w.WriteHeader(http.StatusOK)
		w.Write(make([]byte, 4096))
	}))
	defer srv.Close()
	rs := newRadios(srv.Client()) // the test's own server is on this machine, which the real client refuses
	uri := "x-rincon-mp3radio://" + srv.URL + "/live"
	if a, reading := rs.of(uri); a.codec != "" || !reading {
		t.Fatalf("a first ask has nothing yet, and reads it: %q %v", a.format(), reading)
	}
	var f string
	for range 100 {
		if a, _ := rs.of(uri); a.format() != "" {
			f = a.format()
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if f != "MP3 128 kb/s" {
		t.Fatalf("format %q", f)
	}
	rs.of(uri)
	if n := asked.Load(); n != 1 {
		t.Errorf("asked %d times, want once", n)
	}
	if a, reading := rs.of("x-sonosapi-hls:abc?sid=254"); a.codec != "" || reading {
		t.Errorf("an HLS station: %q", a.format())
	}
}

// TestStationCodec: a station's own resource names its type by its scheme alone; a stream that names none, as
// application/octet-stream, has none to show.
func TestStationCodec(t *testing.T) {
	for info, want := range map[string]string{
		"x-rincon-mp3radio:*:*:*":               "MP3",
		"aac:*:*:*":                             "AAC",
		"x-sonosapi-stream:*:*:*":               "",
		"http-get:*:application/octet-stream:*": "",
		"http-get:*:audio/mpeg:*":               "MP3",
	} {
		if got := (res{ProtocolInfo: info}).codec(); got != want {
			t.Errorf("%s: %q, want %q", info, got, want)
		}
	}
}

// TestRadioPublic: only an address on the internet is a station's; the router's own and the home network's aren't.
func TestRadioPublic(t *testing.T) {
	for _, a := range []string{"127.0.0.1", "::1", "192.168.8.2", "10.0.0.1", "::ffff:10.0.0.1", "100.64.0.1",
		"169.254.1.1", "fe80::1", "fd00::1", "64:ff9b::1", "2002:c0a8:802::1", "0.0.0.0", "255.255.255.255"} {
		if radioPublic(netip.MustParseAddr(a)) {
			t.Errorf("%s taken for a station's", a)
		}
	}
	for _, a := range []string{"8.8.8.8", "185.85.29.141", "2606:4700:4700::1111"} {
		if !radioPublic(netip.MustParseAddr(a)) {
			t.Errorf("%s refused", a)
		}
	}
}

// TestRadioLocal: the real client doesn't read a station on this machine, as it wouldn't the router or the home
// network.
func TestRadioLocal(t *testing.T) {
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		w.Header().Set("Content-Type", "audio/mpeg")
	}))
	defer srv.Close()
	if a := readStation(t.Context(), radioClient(), srv.URL+"/live"); a.codec != "" || asked.Load() != 0 {
		t.Errorf("a station on this machine was read: %q, asked %d", a.format(), asked.Load())
	}
}

// TestRadioRedirect: a redirect is followed within the rules, without the link it came from.
func TestRadioRedirect(t *testing.T) {
	req := func(s string) *http.Request {
		u, _ := url.Parse(s)
		return &http.Request{URL: u, Header: http.Header{"Referer": {"https://a.example/live?token=1"}}}
	}
	via := []*http.Request{req("https://a.example/live?token=1")}
	if r := req("https://b.example/live"); radioRedirect(r, via) != nil || r.Header.Get("Referer") != "" {
		t.Error("an https redirect wasn't followed, or kept its Referer")
	}
	for _, to := range []string{"http://b.example/live", "https://u:p@b.example/live", "ftp://b.example/live"} {
		if radioRedirect(req(to), via) != http.ErrUseLastResponse {
			t.Errorf("redirect to %s followed", to)
		}
	}
	if radioRedirect(req("https://b.example/live"), append(via, via[0], via[0], via[0], via[0])) != nil {
		t.Error("a fifth redirect not followed")
	}
	if radioRedirect(req("https://b.example/live"), append(via, via[0], via[0], via[0], via[0], via[0])) == nil {
		t.Error("a sixth redirect followed")
	}
}

// TestOwnAddr: this machine's own addresses are its own, whatever their kind; another's isn't.
func TestOwnAddr(t *testing.T) {
	addrs, err := net.InterfaceAddrs()
	if err != nil || len(addrs) == 0 {
		t.Skip("no interfaces to read")
	}
	for _, ad := range addrs {
		if p, err := netip.ParsePrefix(ad.String()); err == nil && !ownAddr(p.Addr()) {
			t.Errorf("%s not taken for this machine's", p.Addr())
		}
	}
	if ownAddr(netip.MustParseAddr("192.0.2.77")) {
		t.Error("a documentation address taken for this machine's")
	}
}

// TestRadioNotToHomeIPv6: a station, or a redirect it sends, at a global IPv6 address of the home network (in the
// /64 of one of this machine's own addresses, as SLAAC gives every LAN device one) isn't on the internet: the radio
// probe mustn't dial it, as it doesn't dial a private IPv4 one.
func TestRadioNotToHomeIPv6(t *testing.T) {
	subnets.Lock()
	subnets.at, subnets.read = time.Now(), true
	subnets.own = []netip.Addr{netip.MustParseAddr("192.168.8.2"), netip.MustParseAddr("2a02:a46f:1:8::2")}
	subnets.Unlock()
	t.Cleanup(func() {
		subnets.Lock()
		subnets.at = time.Time{} // read again from the interfaces
		subnets.Unlock()
	})
	for _, c := range []struct {
		addr string
		dial bool
	}{
		{"2a02:a46f:1:8::2", false},      // this machine
		{"2a02:a46f:1:8::10", false},     // a speaker or NAS beside it
		{"2a02:a46f:1:8:1:2:3:4", false}, // any device of that LAN
		{"2a02:a46f:1:9::10", true},      // another network
		{"2a00:1450:4001::1", true},      // the internet
	} {
		a := netip.MustParseAddr(c.addr)
		if got := radioPublic(a) && !ownAddr(a); got != c.dial {
			t.Errorf("%s: dialed %v, want %v", c.addr, got, c.dial)
		}
	}
}
