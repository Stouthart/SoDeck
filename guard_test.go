package main

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestHomeNets: of a machine's interface addresses only the private and link-local networks count as the home
// network, by the interface's own mask: never loopback, never a public address such as a router's internet side, and
// no other network next to the home one. This is the guard of every request Deck sends (lanURL, the dialer), which the
// other tests replace with their own (swapLAN).
func TestHomeNets(t *testing.T) {
	cidr := func(s string) net.Addr {
		ip, n, err := net.ParseCIDR(s)
		if err != nil {
			t.Fatal(err)
		}
		n.IP = ip // as an interface lists it: its own address with the network's mask
		return n
	}
	nets := homeNets([]net.Addr{
		cidr("127.0.0.1/8"),      // loopback
		cidr("192.168.8.2/24"),   // the LAN bridge
		cidr("10.8.0.1/24"),      // a VPN
		cidr("84.105.20.7/24"),   // the internet side, a public address
		cidr("169.254.3.4/16"),   // link-local
		cidr("::1/128"),          // loopback
		cidr("fe80::1/64"),       // link-local
		cidr("fd12:3456::2/64"),  // a private IPv6 network
		cidr("2001:db8::7/64"),   // not a private one
		&net.UnixAddr{Name: "x"}, // not an IP network at all
	})
	for _, tc := range []struct {
		ip   string
		home bool
	}{
		{"192.168.8.10", true}, {"192.168.8.255", true}, {"192.168.9.10", false}, // the interface's /24 alone
		{"10.8.0.7", true}, {"10.8.1.7", false}, {"10.0.0.1", false},
		{"169.254.9.9", true}, {"169.254.255.255", true},
		{"::ffff:192.168.8.9", true}, // an IPv4 address as IPv6 writes it
		{"fe80::2", true}, {"fd12:3456::99", true}, {"fd12:3457::1", false},
		{"84.105.20.7", false}, {"84.105.20.200", false}, // the public side's own network is no home
		{"8.8.8.8", false}, {"1.1.1.1", false}, {"2001:db8::1", false}, {"2606:4700::1111", false},
		{"127.0.0.1", false}, {"::1", false}, {"0.0.0.0", false}, {"255.255.255.255", false},
	} {
		if got := within(netip.MustParseAddr(tc.ip), nets); got != tc.home {
			t.Errorf("%s: on the home network = %v, want %v", tc.ip, got, tc.home)
		}
	}
	if nets := homeNets(nil); len(nets) != 0 || within(netip.MustParseAddr("192.168.1.1"), nets) {
		t.Error("no interfaces, yet a home network")
	}
	wide := homeNets([]net.Addr{cidr("192.168.8.2/8"), cidr("fd12:3456::2/0")})
	for _, ip := range []string{"192.0.2.1", "2001:db8::1", "::1"} {
		if within(netip.MustParseAddr(ip), wide) {
			t.Errorf("%s: a wide mask allowed a non-home address", ip)
		}
	}
	bad := &net.IPNet{IP: net.IPv4(192, 168, 8, 2), Mask: net.IPMask{255, 0, 255, 0}}
	if len(homeNets([]net.Addr{bad})) != 0 {
		t.Error("a malformed interface mask became a home network")
	}
}

// previousSpeaker answers the AVTransport actions of Previous, recording them in order ("Seek 0:00:00").
type previousSpeaker struct {
	mu       sync.Mutex
	duration string // TrackDuration
	rel      string // RelTime
	noPrev   bool   // Previous answers "no previous track" (711)
	took     []string
}

func (p *previousSpeaker) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	_, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
	p.mu.Lock()
	defer p.mu.Unlock()
	out := ""
	switch action {
	case "GetPositionInfo":
		out = "<Track>2</Track><TrackDuration>" + p.duration + "</TrackDuration><RelTime>" + p.rel + "</RelTime>"
	case "Seek":
		action += " " + regexp.MustCompile(`<Target>([^<]*)</Target>`).FindStringSubmatch(string(body))[1]
	case "Previous":
		if p.noPrev {
			p.took = append(p.took, action)
			rw.WriteHeader(http.StatusInternalServerError)
			rw.Write([]byte(envelope + `<s:Fault><detail><UPnPError xmlns="urn:schemas-upnp-org:control-1-0"><errorCode>711` +
				`</errorCode></UPnPError></detail></s:Fault></s:Body></s:Envelope>`))
			return
		}
	}
	p.took = append(p.took, action)
	name, _, _ := strings.Cut(action, " ")
	rw.Write(reply("AVTransport", name, out))
}

// TestPrevious: past restartS seconds into a track, Previous goes back to the track's start; before, to the track
// before it, and on the first track, which has none, to its start too; a stream, with no length to seek in, gets
// Previous as it is, and the speaker's refusal comes back.
func TestPrevious(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	for _, tc := range []struct {
		name, duration, rel string
		noPrev              bool
		want                string
		err                 bool
	}{
		{"well into a track", "0:04:00", "0:01:00", false, "GetPositionInfo, Seek 0:00:00", false},
		{"just past the limit", "0:04:00", "0:00:06", false, "GetPositionInfo, Seek 0:00:00", false},
		{"at the limit", "0:04:00", "0:00:05", false, "GetPositionInfo, Previous", false},
		{"at a track's start", "0:04:00", "0:00:01", false, "GetPositionInfo, Previous", false},
		{"first track", "0:04:00", "0:00:02", true, "GetPositionInfo, Previous, Seek 0:00:00", false},
		{"a stream", "0:00:00", "0:09:00", false, "GetPositionInfo, Previous", false},
		{"a stream with none before", "0:00:00", "0:00:01", true, "GetPositionInfo, Previous", true},
	} {
		sp := &previousSpeaker{duration: tc.duration, rel: tc.rel, noPrev: tc.noPrev}
		srv := httptest.NewServer(sp)
		g := room{ID: "RINCON_K", Name: "Kitchen", Host: srv.Listener.Addr().String()}
		err := previous(t.Context(), g)
		srv.Close()
		if got := strings.Join(sp.took, ", "); got != tc.want {
			t.Errorf("%s: sent %q, want %q", tc.name, got, tc.want)
		}
		if (err != nil) != tc.err || tc.err && upnpCode(err) != noTrack {
			t.Errorf("%s: error %v, want one: %v", tc.name, err, tc.err)
		}
	}
}

// TestBusySpeaker: a speaker answers nothing else while it looks tracks up at a service (a call of lanLookup's, as a
// Qobuz playlist taken in whole): another call to it waits for that one to end, rather than meet it under way.
func TestBusySpeaker(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	var mu sync.Mutex
	adding, overlapped := false, false
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		service, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
		out := ""
		if action == "AddURIToQueue" {
			mu.Lock()
			adding = true
			mu.Unlock()
			<-release
			mu.Lock()
			adding = false
			mu.Unlock()
			out = "<FirstTrackNumberEnqueued>1</FirstTrackNumberEnqueued>"
		} else {
			mu.Lock()
			overlapped = overlapped || adding
			mu.Unlock()
			out = "<CurrentTransportState>PLAYING</CurrentTransportState>"
		}
		rw.Write([]byte(envelope + "<u:" + action + `Response xmlns:u="` + service + `">` + out + "</u:" + action +
			"Response></s:Body></s:Envelope>"))
	}))
	defer srv.Close()
	host := srv.Listener.Addr().String()
	added := make(chan error, 1)
	go func() {
		_, err := avtSlow(t.Context(), host, "AddURIToQueue", "", "FirstTrackNumberEnqueued")
		added <- err
	}()
	for { // the slow call is under way
		mu.Lock()
		a := adding
		mu.Unlock()
		if a {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	read := make(chan error, 1)
	go func() {
		_, err := avt(t.Context(), host, "GetTransportInfo", "", "CurrentTransportState")
		read <- err
	}()
	select {
	case err := <-read:
		t.Fatalf("read while the speaker was busy: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	if err := <-added; err != nil {
		t.Errorf("add: %v", err)
	}
	if err := <-read; err != nil || overlapped {
		t.Errorf("read after: %v, overlapped %v", err, overlapped)
	}
	if err := busy.wait(t.Context(), host); err != nil || len(busy.calls) != 0 {
		t.Errorf("calls left under way: %v, %d", err, len(busy.calls))
	}
}
