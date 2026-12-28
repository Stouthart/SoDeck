package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
)

const envelope = `<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" ` +
	`s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/"><s:Body>`

// TestSoapReply checks that only the action's own, whole answer counts, and that its arguments are read.
func TestSoapReply(t *testing.T) {
	ok := envelope + `<u:GetVolumeResponse xmlns:u="urn:schemas-upnp-org:service:RenderingControl:1">` +
		`<CurrentVolume>23</CurrentVolume><Other>&lt;x&gt;</Other></u:GetVolumeResponse></s:Body></s:Envelope>`
	out, good := soapReply([]byte(ok), "GetVolume", "RenderingControl", []string{"CurrentVolume", "Other", "None"})
	if !good || !slices.Equal(out, []string{"23", "<x>", ""}) {
		t.Fatalf("got %q, %v", out, good)
	}
	for name, b := range map[string]string{
		"another action": envelope + `<u:GetMuteResponse xmlns:u="urn:schemas-upnp-org:service:RenderingControl:1">` +
			`</u:GetMuteResponse></s:Body></s:Envelope>`,
		"another service": envelope + `<u:GetVolumeResponse xmlns:u="urn:schemas-upnp-org:service:AVTransport:1">` +
			`</u:GetVolumeResponse></s:Body></s:Envelope>`,
		"cut short":  envelope + `<u:GetVolumeResponse xmlns:u="urn:schemas-upnp-org:service:RenderingControl:1">`,
		"a fault":    envelope + `<s:Fault><faultcode>s:Client</faultcode></s:Fault></s:Body></s:Envelope>`,
		"a web page": `<html><body>GetVolumeResponse</body></html>`,
		"a DTD": `<!DOCTYPE x [<!ENTITY a "b">]>` + envelope + `<u:GetVolumeResponse ` +
			`xmlns:u="urn:schemas-upnp-org:service:RenderingControl:1"></u:GetVolumeResponse></s:Body></s:Envelope>`,
		"two answers": envelope + `<u:GetVolumeResponse xmlns:u="urn:schemas-upnp-org:service:RenderingControl:1">` +
			`</u:GetVolumeResponse><u:GetVolumeResponse xmlns:u="urn:schemas-upnp-org:service:RenderingControl:1">` +
			`</u:GetVolumeResponse></s:Body></s:Envelope>`,
	} {
		if _, good := soapReply([]byte(b), "GetVolume", "RenderingControl", nil); good {
			t.Errorf("%s was taken as the answer", name)
		}
	}
	// A device that answers in no namespace, or at a later version, is answered.
	none := envelope + `<GetVolumeResponse><CurrentVolume>5</CurrentVolume></GetVolumeResponse></s:Body></s:Envelope>`
	if out, good := soapReply([]byte(none), "GetVolume", "RenderingControl", []string{"CurrentVolume"}); !good || out[0] != "5" {
		t.Errorf("no namespace: %q, %v", out, good)
	}
	fault := envelope + `<s:Fault><detail><UPnPError xmlns="urn:schemas-upnp-org:control-1-0"><errorCode>711</errorCode>` +
		`</UPnPError></detail></s:Fault></s:Body></s:Envelope>`
	if n := faultCode([]byte(fault)); n != 711 {
		t.Errorf("fault code %d, want 711", n)
	}
}

// TestTopology reads a household as two players report it: a Beam with a Sub, and an Era alone. The Sub is no room,
// nor a player somewhere else, or at another port.
func TestTopology(t *testing.T) {
	defer swapLAN(func(a netip.Addr) bool { return netip.MustParsePrefix("192.168.8.0/24").Contains(a) })()
	state := `<ZoneGroupState><ZoneGroups>` +
		`<ZoneGroup Coordinator="RINCON_K" ID="RINCON_K:1"><ZoneGroupMember UUID="RINCON_K" ` +
		`Location="http://192.168.8.217:1400/xml/device_description.xml" ZoneName="Kitchen"/></ZoneGroup>` +
		`<ZoneGroup Coordinator="RINCON_L" ID="RINCON_L:2"><ZoneGroupMember UUID="RINCON_L" ` +
		`Location="http://192.168.8.10:1400/xml/device_description.xml" ZoneName="Living Room" ` +
		`HTSatChanMapSet="RINCON_L:LF,RF;RINCON_S:SW"><Satellite UUID="RINCON_S" ` +
		`Location="http://192.168.8.204:1400/xml/device_description.xml" ZoneName="Sub Mini" Invisible="1"/>` +
		`</ZoneGroupMember></ZoneGroup>` +
		`<ZoneGroup Coordinator="RINCON_X" ID="RINCON_X:3"><ZoneGroupMember UUID="RINCON_X" ` +
		`Location="http://10.0.0.5:1400/xml/device_description.xml" ZoneName="Elsewhere"/></ZoneGroup>` +
		`<ZoneGroup Coordinator="RINCON_P" ID="RINCON_P:4"><ZoneGroupMember UUID="RINCON_P" ` +
		`Location="http://192.168.8.20:8080/xml/device_description.xml" ZoneName="Port"/></ZoneGroup>` +
		`</ZoneGroups></ZoneGroupState>`
	topo, err := parseTopology(state)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range topo.Rooms {
		names = append(names, r.Name)
	}
	if !slices.Equal(names, []string{"Kitchen", "Living Room"}) || len(topo.Groups) != 2 {
		t.Fatalf("rooms %q, groups %d", names, len(topo.Groups))
	}
	if !topo.Rooms[1].Sub || topo.Rooms[0].Sub {
		t.Errorf("only the Living Room has a Sub: %+v", topo.Rooms)
	}
	if g, ok := topo.group("RINCON_L"); !ok || g.Host != "192.168.8.10:1400" {
		t.Errorf("group of the Living Room: %+v", g)
	}
	if g, ok := topo.group("gone"); ok {
		t.Errorf("a room that's gone: %+v, want none (never another room's)", g)
	}
	// Grouped, the name counts the others, and every player is the group's.
	grouped := `<ZoneGroupState><ZoneGroups><ZoneGroup Coordinator="RINCON_L" ID="RINCON_L:5">` +
		`<ZoneGroupMember UUID="RINCON_L" Location="http://192.168.8.10:1400/x.xml" ZoneName="Living Room"/>` +
		`<ZoneGroupMember UUID="RINCON_K" Location="http://192.168.8.217:1400/x.xml" ZoneName="Kitchen"/>` +
		`</ZoneGroup></ZoneGroups></ZoneGroupState>`
	topo, _ = parseTopology(grouped)
	if len(topo.Groups) != 1 || topo.Groups[0].Name != "Living Room + 1" || len(topo.Groups[0].Players) != 2 ||
		topo.Rooms[0].Host != "192.168.8.10:1400" {
		t.Errorf("grouped: %+v", topo)
	}
	renamed, err := parseTopology(strings.Replace(grouped, `ZoneName="Kitchen"`, `ZoneName="Dining Room"`, 1))
	if err != nil {
		t.Fatal(err)
	}
	if renamed.groupsKey() == topo.groupsKey() {
		t.Error("renaming a room other than the leader doesn't tell open pages to read their room lists again")
	}
}

// TestTopologyLimits: what a household tells is kept within bounds: a long room name is cut, a player whose id is no
// real one is left out, and a household of more rooms than Sonos takes isn't read at all.
func TestTopologyLimits(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	house := func(n int, id, name string) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, `<ZoneGroup Coordinator="%[1]s%[2]d" ID="%[1]s%[2]d:1"><ZoneGroupMember UUID="%[1]s%[2]d" `+
				`Location="http://192.168.8.217:1400/x.xml" ZoneName="%[3]s"/></ZoneGroup>`, id, i, name)
		}
		return "<ZoneGroupState><ZoneGroups>" + b.String() + "</ZoneGroups></ZoneGroupState>"
	}
	topo, err := parseTopology(house(1, "RINCON_", strings.Repeat("N", 60<<10)))
	if err != nil || len(topo.Rooms) != 1 || len(topo.Rooms[0].Name) != maxLabel || len(topo.Groups[0].Name) != maxLabel {
		t.Errorf("a long name: %d rooms, %v", len(topo.Rooms), err)
	}
	if topo, _ = parseTopology(house(1, strings.Repeat("R", maxRoomID), "Kitchen")); len(topo.Rooms) != 0 {
		t.Errorf("a long id: %d rooms", len(topo.Rooms))
	}
	if topo, err = parseTopology(house(maxDevices, "RINCON_", "Room")); err != nil || len(topo.Rooms) != maxDevices {
		t.Errorf("a full household: %d rooms, %v", len(topo.Rooms), err)
	}
	if topo, err = parseTopology(house(600, "RINCON_", "Room")); err == nil {
		t.Errorf("a household of endless rooms: %d rooms", len(topo.Rooms))
	}
}

// TestDeviceNames: a server's or a player's own name and model are cut as any label.
func TestDeviceNames(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	long := strings.Repeat("N", 200<<10)
	tag := "displayName"
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		io.WriteString(rw, `<root><device><`+tag+`>`+long+`</`+tag+`><UDN>uuid:x</UDN><serviceList><service>`+
			`<serviceType>urn:schemas-upnp-org:service:ContentDirectory:1</serviceType><controlURL>/c</controlURL>`+
			`</service></serviceList></device></root>`)
	}))
	defer srv.Close()
	host := srv.Listener.Addr().String()
	for _, tag = range []string{"displayName", "modelName"} {
		if m, err := readModel(t.Context(), host); err != nil || len(m) != maxLabel {
			t.Errorf("a player's %s: %d bytes, %v", tag, len(m), err)
		}
	}
	tag = "friendlyName"
	if dv, ok, err := readDevice(t.Context(), srv.URL+"/d.xml"); err != nil || !ok || len(dv.Name) != maxLabel {
		t.Errorf("a server's name: %d bytes, %v, %v", len(dv.Name), ok, err)
	}
}

// TestDIDL reads a server's page: the cover for a tile and the largest, the format and length, and links on the
// server alone, at any of its ports.
func TestDIDL(t *testing.T) {
	doc := `<DIDL-Lite xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/" xmlns:dc="http://purl.org/dc/elements/1.1/" ` +
		`xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/" xmlns:dlna="urn:schemas-dlna-org:metadata-1-0/">` +
		`<container id="0$albums$*a0" parentID="0$albums" childCount="9"><dc:title>Talking Hands</dc:title>` +
		`<upnp:class>object.container.album.musicAlbum</upnp:class><upnp:artist>Acoustic Mania</upnp:artist>` +
		`<upnp:albumArtURI dlna:profileID="JPEG_TN">http://192.168.8.2:9790/tn.jpg</upnp:albumArtURI>` +
		`<upnp:albumArtURI dlna:profileID="JPEG_SM">http://192.168.8.2:9790/sm.jpg</upnp:albumArtURI>` +
		`<upnp:albumArtURI dlna:profileID="JPEG_LRG">http://192.168.8.2:9790/lrg.jpg</upnp:albumArtURI>` +
		`</container>` +
		`<item id="t1" parentID="0$albums$*a0"><dc:title>Birdland</dc:title><upnp:class>object.item.audioItem.musicTrack` +
		`</upnp:class><upnp:artist role="AlbumArtist">Someone</upnp:artist><upnp:artist>Acoustic Mania</upnp:artist>` +
		`<upnp:originalTrackNumber>1</upnp:originalTrackNumber>` +
		`<res protocolInfo="http-get:*:audio/x-flac:*" sampleFrequency="96000" bitsPerSample="24" duration="0:05:40.000">` +
		`http://192.168.8.2:9790/hi.flac</res>` +
		`<res protocolInfo="http-get:*:audio/x-flac:*" sampleFrequency="44100" bitsPerSample="16" duration="0:05:40.000">` +
		`http://192.168.8.2:9790/cd.flac</res></item>` +
		`<item id="t2"><dc:title>Elsewhere</dc:title><res protocolInfo="http-get:*:audio/mpeg:*">` +
		`http://192.168.8.99:9790/x.mp3</res><upnp:albumArtURI>http://192.168.8.99/x.jpg</upnp:albumArtURI></item>` +
		`</DIDL-Lite>`
	es := parseDIDL(doc, onHost("192.168.8.2"))
	if len(es) != 3 {
		t.Fatalf("%d entries", len(es))
	}
	album, track, other := es[0], es[1], es[2]
	if !album.Container || album.Count != 9 || album.Art != "http://192.168.8.2:9790/lrg.jpg" ||
		album.Thumb != "http://192.168.8.2:9790/sm.jpg" || album.Detail() != "Acoustic Mania" {
		t.Errorf("album %+v", album)
	}
	if track.Artist != "Acoustic Mania" || track.Track != 1 || !track.Playable() ||
		track.Res.URL != "http://192.168.8.2:9790/cd.flac" ||
		track.Detail() != "Acoustic Mania · 5:40 · FLAC 44.1 kHz 16-bit" {
		t.Errorf("track %+v %q", track, track.Detail())
	}
	if other.Playable() || other.Art != "" || other.Detail() != "MP3" {
		t.Errorf("another host's track %+v", other)
	}
}

// TestEndlessPage: a page holds no more than the most a Browse asks for, whatever comes.
func TestEndlessPage(t *testing.T) {
	items := func(n int) string {
		return "<DIDL-Lite>" + strings.Repeat(`<item id="1"><res>http://192.168.8.2:9790/a.flac</res></item>`, n) + "</DIDL-Lite>"
	}
	for n, want := range map[int]int{3: 3, pageSize: pageSize, 5000: pageSize} {
		if es := parseDIDL(items(n), onHost("192.168.8.2")); len(es) != want {
			t.Errorf("%d items sent: %d entries, want %d", n, len(es), want)
		}
		if es := parseFavorites(items(n), "http://192.168.8.217:1400/c", func(string) bool { return true }); len(es) != want {
			t.Errorf("%d favorites sent: %d entries, want %d", n, len(es), want)
		}
	}
}

// TestFavoritesServiceCover: a favorite's cover on a music service's image servers, as a Spotify playlist's, is kept,
// so Favorites shows it; one on another site, or not over HTTPS, gives way to the player's copy.
func TestFavoritesServiceCover(t *testing.T) {
	const pl = "x-rincon-cpcontainer:1006206cspotify%3aplaylist%3aabc"
	fav := func(art string) string {
		return `<item id="FV:2/1"><dc:title>A</dc:title><res>` + esc(pl) + `</res><upnp:albumArtURI>` + esc(art) +
			`</upnp:albumArtURI></item>`
	}
	doc := "<DIDL-Lite>" + fav("https://mosaic.scdn.co/640/abc") + fav("https://evil.example/x.jpg") +
		fav("http://i.scdn.co/image/a") + "</DIDL-Lite>"
	es := parseFavorites(doc, "http://192.168.8.217:1400/c", func(string) bool { return false })
	copy := coverCopy("192.168.8.217:1400", pl)
	for i, want := range []string{"https://mosaic.scdn.co/640/abc", copy, copy} {
		if i >= len(es) || es[i].Art != want || es[i].Thumb != want {
			t.Errorf("favorite %d: %+v, want %q", i, es, want)
		}
	}
}

// TestDIDLServiceCover: a queue read from a room on a phone or tablet keeps a music service's cover, on the service's
// image servers, which the check refuses, so a Move to… takes it along and the Queue shows it; a cover on another
// site, or not over HTTPS, stays refused.
func TestDIDLServiceCover(t *testing.T) {
	check := moveCheck(queueCheck(room{Host: "192.168.8.101:1400", Lone: true}, func(string) bool { return false }))
	const qobuz = "https://static.qobuz.com/images/covers/dv/34/xetru34w7hkdv_600.jpg"
	for _, c := range []struct{ art, want string }{
		{qobuz, qobuz},
		{"http://static.qobuz.com/images/covers/dv/34/xetru34w7hkdv_600.jpg", ""},
		{"https://example.com/x.jpg", ""},
		{"https://static.qobuz.com.example.com/x.jpg", ""},
	} {
		doc := `<DIDL-Lite xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/" xmlns:dc="http://purl.org/dc/elements/1.1/" ` +
			`xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/"><item id="Q:0/1" parentID="Q:0">` +
			`<dc:title>Thou Swell</dc:title><upnp:class>object.item.audioItem.musicTrack</upnp:class>` +
			`<upnp:albumArtURI>` + esc(c.art) + `</upnp:albumArtURI></item></DIDL-Lite>`
		es := parseDIDL(doc, check)
		if len(es) != 1 || es[0].Art != c.want || es[0].Thumb != c.want {
			t.Errorf("%s: %+v", c.art, es)
		}
	}
}

// TestServiceTrackDetail: a music service's track names no format under its title, as which one comes is settled as
// it plays: queued for a speaker, or by Deck's own address for a room on its own, as SoPlay's queue gives it back. A
// file of a share by that address keeps its format.
func TestServiceTrackDetail(t *testing.T) {
	for _, c := range []struct {
		r    res
		want string
	}{
		{res{URL: "x-sonos-http:track%3a1%3a5.mp3?sid=31&flags=8232&sn=6", ProtocolInfo: "sonos.com-http:*:audio/mpeg:*",
			Duration: "0:03:00"}, "Someone · 3:00"},
		{res{URL: "http://192.168.8.2:8080/file?u=x-sonos-http%3Atrack%253a1%253a5.mp3%3Fsid%3D31&s=ab",
			ProtocolInfo: "http-get:*:audio/mpeg:*", Duration: "0:03:00"}, "Someone · 3:00"},
		{res{URL: "http://192.168.8.2:8080/file?u=x-file-cifs%3A%2F%2Fnas%2Fmusic%2Fa.flac&s=ab",
			ProtocolInfo: "http-get:*:audio/flac:*", Duration: "0:03:00", Hz: 44100, Bits: 16},
			"Someone · 3:00 · FLAC 44.1 kHz 16-bit"},
		{res{URL: "http://192.168.8.2:9790/file?u=x.mp3", ProtocolInfo: "http-get:*:audio/mpeg:*", Duration: "0:03:00"},
			"Someone · 3:00 · MP3"},
	} {
		r := c.r
		if got := (entry{Artist: "Someone", Res: &r}).Detail(); got != c.want {
			t.Errorf("%s: %q, want %q", c.r.URL, got, c.want)
		}
	}
}

// TestTrack reads what plays: a server's track, Spotify's with Sonos's stream info, a station between songs.
func TestTrack(t *testing.T) {
	didl := func(inner string) string {
		return `<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/" ` +
			`xmlns:r="urn:schemas-rinconnetworks-com:metadata-1-0/" xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/">` +
			`<item id="-1">` + inner + `</item></DIDL-Lite>`
	}
	tr, ok := parseTrack(didl(`<res protocolInfo="http-get:*:audio/flac:*" sampleFrequency="48000" bitsPerSample="24">` +
		`http://192.168.8.2:9790/a.flac</res><dc:title>Whispers of Rain</dc:title><dc:creator>Alina</dc:creator>` +
		`<upnp:album>Whispers</upnp:album>`))
	if !ok || tr.Format != "FLAC 48 kHz 24-bit" || !tr.Lossless || tr.Artist != "Alina" {
		t.Errorf("server track %+v", tr)
	}
	tr, ok = parseTrack(didl(`<res protocolInfo="sonos.com-spotify:*:audio/x-spotify:*">x-sonos-spotify:spotify%3atrack` +
		`%3aabc?sid=9</res><dc:title>Venture</dc:title><r:streamInfo>bd:16,sr:44100,c:0,l:1,d:0</r:streamInfo>`))
	if !ok || tr.Format != "Lossless 44.1 kHz 16-bit" || !tr.Lossless {
		t.Errorf("Spotify %+v", tr)
	}
	tr, ok = parseTrack(didl(`<res protocolInfo="x-rincon-mp3radio:*:*:*">x-rincon-mp3radio://s.example/live</res>` +
		`<dc:title>Live</dc:title><r:streamInfo>l:1</r:streamInfo>`))
	if !ok || !tr.Told || tr.Hz != 0 {
		t.Errorf("a station the speaker calls lossless, without a rate, isn't told: %+v", tr)
	}
	tr, ok = parseTrack(didl(`<res protocolInfo="x-rincon-mp3radio:*:*:*">x-rincon-mp3radio://s.example/regc-trance` +
		`</res><dc:title>regc-trance</dc:title><r:streamContent>ZPSTR_CONNECTING</r:streamContent>`))
	if ok {
		t.Errorf("a station connecting has no track: %+v", tr)
	}
}

// TestSSDP: an answer counts only for what was asked, at the address it came from.
func TestSSDP(t *testing.T) {
	from := netip.MustParseAddr("192.168.8.10")
	answer := "HTTP/1.1 200 OK\r\nST: " + stZonePlayer + "\r\nLOCATION: http://192.168.8.10:1400/xml/device_description.xml\r\n" +
		"LOCATION.SMARTSPEAKER.AUDIO: lc_x\r\nUSN: uuid:RINCON_L::" + stZonePlayer + "\r\n\r\n"
	a, ok := ssdpParse(answer, from, []string{stZonePlayer})
	if !ok || a.location != "http://192.168.8.10:1400/xml/device_description.xml" || a.usn != "uuid:RINCON_L::"+stZonePlayer {
		t.Errorf("%+v %v", a, ok)
	}
	if _, ok := ssdpParse(answer, netip.MustParseAddr("192.168.8.11"), []string{stZonePlayer}); ok {
		t.Error("an answer pointing at another address was taken")
	}
	if _, ok := ssdpParse(answer, from, []string{stMediaServer}); ok {
		t.Error("an answer for something not asked was taken")
	}
}

func TestTimes(t *testing.T) {
	for in, want := range map[string]int{"0:05:40.000": 340, "1:02:03": 3723, "NOT_IMPLEMENTED": 0, "0:61:00": 0, "": 0,
		"5:40": 0, "1:0:05:40": 0, "0:05:": 0} {
		if got := seconds(in); got != want {
			t.Errorf("seconds(%q) = %d, want %d", in, got, want)
		}
	}
	if clock(340) != "5:40" || clock(3723) != "1:02:03" || khz(44100) != "44.1 kHz" || khz(22050) != "22.05 kHz" {
		t.Error("clock or khz")
	}
	if s := sourceOf("x-sonos-htastream:RINCON_L:spdif", "Beam Ultra"); s != srcHDMI {
		t.Errorf("a Beam's TV is HDMI, got %d", s)
	}
	if s := sourceOf("x-sonos-http:track.mp3?sid=303&sn=1", ""); s != srcSonosRadio {
		t.Errorf("Sonos Radio, got %d", s)
	}
}

// swapLAN makes onLAN answer with f until the returned function puts the check before it back.
func swapLAN(f func(netip.Addr) bool) func() {
	old := lanCheck.Swap(&f)
	return func() { lanCheck.Store(old) }
}

type testTransport func(*http.Request) (*http.Response, error)

func (f testTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestTooHigh: a track above 48 kHz can't play, and its row shows why, the format apart from the rest of its line.
func TestTooHigh(t *testing.T) {
	e := entry{Artist: "Alina", Res: &res{URL: "http://192.168.8.2:9790/hi.flac", ProtocolInfo: "http-get:*:audio/x-flac:*",
		Hz: 96000, Bits: 24, Duration: "0:05:40"}}
	if e.Playable() || !e.TooHigh() {
		t.Fatalf("a 96 kHz track: playable %v, too high %v", e.Playable(), e.TooHigh())
	}
	if a := e.Around(); a != (around{"Alina · 5:40 · ", "FLAC 96 kHz 24-bit"}) {
		t.Errorf("around %+v", a)
	}
	e.Res.Hz = 48000
	if !e.Playable() || e.TooHigh() {
		t.Errorf("a 48 kHz track: playable %v, too high %v", e.Playable(), e.TooHigh())
	}
}

// TestServerNames: two servers of one name are numbered, their addresses apart; one named as a page of Deck's isn't
// given that page's address.
func TestServerNames(t *testing.T) {
	ss := []*server{{Name: "MinimServer"}, {Name: "MinimServer"}, {Name: "Settings"}, {Name: "Music library"}}
	nameServers(ss)
	var got []string
	for _, s := range ss {
		got = append(got, s.Name+"="+s.Slug)
	}
	if want := "MinimServer=minimserver MinimServer 2=minimserver-2 Settings=settings-2 Music library=music-library"; strings.Join(got, " ") != want {
		t.Errorf("got %q", strings.Join(got, " "))
	}
}

// TestTVFormat: the TV input's format by its code, as a player's zone info gives it; one not known as its number,
// nonsense as nothing.
func TestTVFormat(t *testing.T) {
	for code, want := range map[string]string{"63": "Dolby Atmos (MAT)", "84934721": "DTS 5.1", "2": "Stereo",
		"12345": "Format 12345", "": "", "-1": "", "6x": "", "12345678901": ""} {
		if got := tvFormatName(code); got != want {
			t.Errorf("%q: %q, want %q", code, got, want)
		}
	}
}

// TestFileTitle: a title that is its file's name shows as a name, without its extension or underscores; any other
// title is as the server gave it, and a speaker gets the file's name back as it was.
func TestFileTitle(t *testing.T) {
	for _, c := range []struct{ title, addr, want string }{
		{"Cosmic_Gate_-_WYM_Radio_659.mp3", "x-file-cifs://192.168.8.2/podcasts/Cosmic_Gate_-_WYM_Radio_659.mp3", "Cosmic Gate - WYM Radio 659"},
		{"Dialekt_Radio_#355.mp3", "x-file-cifs://192.168.8.2/podcasts/Dialekt_Radio_%23355.mp3", "Dialekt Radio #355"},
		{"Cosmic_Gate_659", "http://192.168.8.2:9790/minimserver/*/podcasts/Cosmic_Gate_659.mp3", "Cosmic Gate 659"}, // without its extension
		{"+Podcasts.m3u", "S://192.168.8.2/podcasts/+Podcasts.m3u", "+Podcasts"},
		{"Radio_5.1_mix", "http://h/Radio_5.1_mix", "Radio 5.1 mix"}, // ".1_mix" is no extension
		{"Episode_5.1", "http://h/Episode_5.1", "Episode 5.1"},       // nor ".1"
		{"Episode_5.1", "http://h/Episode_5.1.mp3#start", "Episode 5.1"},
		{"Live_Set.DSF", "http://h/Live_Set.DSF", "Live Set"},
		{"Show_Name", "http://Show_Name", "Show_Name"}, // a host's name, no file
		{"Show_Name", "http://h/Show_Name/", "Show_Name"},
		{"Heldeep Radio #646", "x-file-cifs://192.168.8.2/podcasts/Heldeep_Radio_%23646.mp3", "Heldeep Radio #646"},
		{"Spectrum_Radio", "x-file-cifs://192.168.8.2/podcasts/Spectrum_Radio_499.mp3", "Spectrum_Radio"}, // not the file's name
		{"Intro.mp3", "x-file-cifs://h/Intro.mp3?x=1", "Intro"},
		{".mp3", "x-file-cifs://h/.mp3", ".mp3"}, // nothing but an extension
		{"", "x-file-cifs://h/a.mp3", ""},
		{"Birdland", "", "Birdland"},
	} {
		if got := fileTitle(c.title, c.addr); got != c.want {
			t.Errorf("fileTitle(%q, %q) = %q, want %q", c.title, c.addr, got, c.want)
		}
	}

	doc := `<DIDL-Lite xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/" xmlns:dc="http://purl.org/dc/elements/1.1/" ` +
		`xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/"><container id="S://192.168.8.2/podcasts/+Podcasts.m3u" ` +
		`parentID="A:PLAYLISTS"><dc:title>+Podcasts.m3u</dc:title><upnp:class>object.container.playlistContainer</upnp:class>` +
		`</container><item id="S://192.168.8.2/podcasts/Purified_Radio_535.mp3"><dc:title>Purified_Radio_535.mp3</dc:title>` +
		`<upnp:class>object.item.audioItem.musicTrack</upnp:class><res protocolInfo="x-file-cifs:*:audio/mpeg:*">` +
		`x-file-cifs://192.168.8.2/podcasts/Purified_Radio_535.mp3</res></item></DIDL-Lite>`
	es := parseDIDL(doc, func(s string) string { return s })
	if len(es) != 2 || es[0].Title != "+Podcasts" || es[0].File != "+Podcasts.m3u" ||
		es[1].Title != "Purified Radio 535" || es[1].File != "Purified_Radio_535.mp3" {
		t.Fatalf("%+v", es)
	}
	if md := trackDIDL(es[1]); !strings.Contains(md, "<dc:title>Purified_Radio_535.mp3</dc:title>") {
		t.Errorf("queued as %s", md)
	}
}
