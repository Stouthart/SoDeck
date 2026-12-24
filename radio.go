package main

import (
	"cmp"
	"context"
	"errors"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// A station's format, which the speakers don't give for internet radio (no rate in the track's details, none in
// their newer API): the stream says it in its own headers, as most internet radio sends them with every connection:
// its type (Content-Type), its bit rate (icy-br) and its sample rate (ice-audio-info), as "MP3 192 kb/s 44.1 kHz".
// Deck opens the stream once per link, in the background, so no page waits for a station; it reads the headers and
// closes it before any audio, and the format shows from the next reading on. A link that isn't such a stream (HLS,
// Sonos Radio, a service's), that isn't on the internet (below) or that doesn't answer so keeps the format line as it
// is: only ever an extra, as a track's quality (quality.go).

const (
	radioWait     = 5 * time.Second  // for a station's headers
	radioAgain    = 10 * time.Minute // after none, before the same link is tried again
	radioKeep     = 64               // links remembered, the oldest forgotten first
	radioParallel = 4                // stations read at once; another waits for a later reading
)

// stationAudio is what a station's stream says it sends: its type by name ("" for none), its bit rate in kbit/s
// and its sample rate, 0 where it says none. Kept apart so a bit rate the track's own details have stays (readNow).
type stationAudio struct {
	codec    string
	kbps, hz int
}

func (a stationAudio) lossless() bool { return a.codec == "FLAC" }

func (a stationAudio) format() string {
	parts := []string{a.codec}
	if a.kbps > 0 {
		parts = append(parts, strconv.Itoa(a.kbps)+" kb/s")
	}
	if a.hz > 0 {
		parts = append(parts, khz(a.hz))
	}
	return join(" ", parts...)
}

type radioRead struct {
	audio stationAudio
	at    time.Time
}

type radios struct {
	client *http.Client
	mu     sync.Mutex
	read   map[string]radioRead // by link
	busy   map[string]bool      // links being read now
}

func newRadios(c *http.Client) *radios {
	return &radios{client: c, read: map[string]radioRead{}, busy: map[string]bool{}}
}

var stationFormats = newRadios(radioClient())

// Only a station on the internet is read, and never at an address of the machine Deck runs on (the router's own
// internet address too, which could reach its services or a port it forwards home). A speaker plays whatever link it's
// given, so Deck could otherwise be made to ask the router itself or the home network. The address is checked as each
// connection dials it,
// once its name is looked up, so on every redirect too; a redirect to a link with a user and password, to another
// scheme or from https down to http is left alone, and none carries the link it came from (Referer), with its tokens.
var radioNotPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // this network
	netip.MustParsePrefix("100.64.0.0/10"),   // carrier-grade NAT
	netip.MustParsePrefix("192.0.0.0/24"),    // protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // documentation
	netip.MustParsePrefix("192.88.99.0/24"),  // 6to4 relays
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // documentation
	netip.MustParsePrefix("203.0.113.0/24"),  // documentation
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved
	netip.MustParsePrefix("2001::/23"),       // protocol assignments
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
	netip.MustParsePrefix("2002::/16"),       // 6to4, which can carry a home address
	netip.MustParsePrefix("3fff::/20"),       // documentation
}

var radioIPv6 = netip.MustParsePrefix("2000::/3") // the internet's IPv6 addresses

// radioPublic: a is an address on the internet: not the router's own, nor the home network's, nor any other kind.
func radioPublic(a netip.Addr) bool {
	a = a.Unmap()
	if a.Zone() != "" || !a.IsGlobalUnicast() || a.IsPrivate() || a.Is6() && !radioIPv6.Contains(a) {
		return false
	}
	for _, p := range radioNotPublic {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

var errNotPublic = errors.New("not a station on the internet")

// ownAddr: a is an address of this machine's own (ownAddrs), or a global IPv6 one on a network it is on (homeNet6),
// as the home network's devices have; all are, while its interfaces can't be read.
func ownAddr(a netip.Addr) bool {
	own, read := ownAddrs(a)
	return own || !read || homeNet6(a)
}

// radioClient is the internet's (service.go), dialing only what radioPublic allows, following up to five redirects.
func radioClient() *http.Client {
	d := &net.Dialer{Timeout: radioWait, Control: func(_, address string, _ syscall.RawConn) error {
		if ap, err := netip.ParseAddrPort(address); err != nil || !radioPublic(ap.Addr()) || ownAddr(ap.Addr()) {
			return errNotPublic
		}
		return nil
	}}
	t := internet.Transport.(*http.Transport).Clone()
	t.DialContext = d.DialContext
	t.MaxResponseHeaderBytes = 64 << 10 // a station's headers are a few hundred bytes
	return &http.Client{Transport: t, Timeout: radioWait, CheckRedirect: radioRedirect}
}

// radioRedirect follows a station's redirect within the rules above (radioNotPublic's comment).
func radioRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > 5 { // via: the first request and each redirect followed so far
		return http.ErrUseLastResponse
	}
	from := via[len(via)-1].URL
	if req.URL.User != nil || req.URL.Scheme != "http" && req.URL.Scheme != "https" ||
		from.Scheme == "https" && req.URL.Scheme != "https" {
		return http.ErrUseLastResponse
	}
	req.Header.Del("Referer")
	return nil
}

// of is what the station uri plays sends: none while it's read (the first time, in the background; reading), and
// none for a link that gave none, until radioAgain has passed.
func (rs *radios) of(uri string) (audio stationAudio, reading bool) {
	link := streamLink(uri)
	if link == "" {
		return stationAudio{}, false
	}
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if r, ok := rs.read[link]; ok && (r.audio.codec != "" || time.Since(r.at) < radioAgain) {
		return r.audio, false
	}
	if !rs.busy[link] && len(rs.busy) < radioParallel {
		rs.busy[link] = true
		go rs.fill(link)
	}
	return stationAudio{}, rs.busy[link]
}

func (rs *radios) fill(link string) {
	ctx, cancel := context.WithTimeout(context.Background(), radioWait)
	defer cancel()
	audio := readStation(ctx, rs.client, link)
	rs.mu.Lock()
	defer rs.mu.Unlock()
	delete(rs.busy, link)
	if _, ok := rs.read[link]; !ok && len(rs.read) >= radioKeep {
		var oldest string
		var at time.Time
		for l, r := range rs.read {
			if at.IsZero() || r.at.Before(at) {
				oldest, at = l, r.at
			}
		}
		delete(rs.read, oldest)
	}
	rs.read[link] = radioRead{audio, time.Now()}
}

// readStation opens link with c and reads its headers alone: its format, as far as they say one.
func readStation(ctx context.Context, c *http.Client, link string) stationAudio {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return stationAudio{}
	}
	req.Header.Set("User-Agent", radioAgent)
	req.Header.Set("Icy-MetaData", "1") // some stations send their icy- headers only when asked for them
	resp, err := c.Do(req)
	if err != nil {
		return stationAudio{}
	}
	resp.Body.Close() // no audio read: the headers are all it takes
	if resp.StatusCode != http.StatusOK {
		return stationAudio{}
	}
	return stationFormat(resp.Header)
}

// stationFormat is a stream's format by its headers: its type by name, its bit rate and its sample rate, as far as
// they say them ("MP3 192 kb/s 44.1 kHz", "AAC 64 kb/s"); lossless for FLAC. None for a type that isn't audio as a
// station streams it (an HLS playlist, a web page). MP4 audio is M4A, as a track's (didl.go): AAC or ALAC.
func stationFormat(h http.Header) stationAudio {
	mt, _, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil {
		return stationAudio{}
	}
	codec := map[string]string{
		"audio/mpeg": "MP3", "audio/mp3": "MP3", "audio/mpeg3": "MP3",
		"audio/aac": "AAC", "audio/aacp": "AAC", "audio/x-aac": "AAC", "audio/mp4": "M4A",
		"audio/flac": "FLAC", "audio/x-flac": "FLAC",
		"audio/ogg": "Ogg", "application/ogg": "Ogg", "audio/opus": "Opus",
	}[mt]
	if codec == "" {
		return stationAudio{}
	}
	info := map[string]string{} // ice-audio-info: "samplerate=44100;bitrate=192;channels=2", or ice-samplerate=…
	for kv := range strings.SplitSeq(h.Get("Ice-Audio-Info"), ";") {
		k, v, _ := strings.Cut(kv, "=")
		info[strings.TrimPrefix(strings.ToLower(strings.TrimSpace(k)), "ice-")] = strings.TrimSpace(v)
	}
	audio := stationAudio{codec: codec}
	br, _, _ := strings.Cut(cmp.Or(h.Get("Icy-Br"), info["bitrate"]), ",") // some say it twice: "128,128"
	if n, err := strconv.Atoi(strings.TrimSpace(br)); err == nil && n >= 8 && n <= 9999 {
		audio.kbps = n
	}
	if n, err := strconv.Atoi(cmp.Or(info["samplerate"], h.Get("Icy-Sr"))); err == nil && n >= 8000 && n <= 384000 {
		audio.hz = n
	}
	return audio
}

// streamLink is the http or https link a station's uri streams from: x-rincon-mp3radio://https://host/…, or
// x-rincon-mp3radio://host/… (http), and aac://… alike, without a fragment; none for another uri (HLS, Sonos Radio,
// a service's), nor for a link with a user and password.
func streamLink(uri string) string {
	for _, scheme := range []string{"x-rincon-mp3radio://", "aac://"} {
		rest, ok := strings.CutPrefix(uri, scheme)
		if !ok {
			continue
		}
		if !strings.HasPrefix(rest, "http://") && !strings.HasPrefix(rest, "https://") {
			rest = "http://" + rest
		}
		u, err := url.Parse(rest)
		if err != nil || u.Hostname() == "" || u.User != nil || len(rest) > 2048 {
			return ""
		}
		u.Fragment, u.RawFragment = "", ""
		return u.String()
	}
	return ""
}
