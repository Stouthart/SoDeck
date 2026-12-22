package main

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// benchFake answers what Deck's pages ask a Sonos player and MinimServer, from replies made once: what the
// benchmark measures is Deck's own work, not the fake's.
type benchFake struct{ replies map[string][]byte }

func (f *benchFake) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	service, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
	key := action
	if action == "Browse" && bytes.Contains(b, []byte("BrowseMetadata")) {
		key = "Meta"
	} else if action == "Browse" {
		for _, id := range []string{"FV:2", "Q:0", "album", "0"} {
			if bytes.Contains(b, []byte("<ObjectID>"+id+"</ObjectID>")) {
				key += " " + id
				break
			}
		}
	}
	out, ok := f.replies[key]
	if !ok {
		if action == "" {
			http.NotFound(rw, r)
			return
		}
		out = []byte(envelope + "<u:" + action + `Response xmlns:u="` + service + `">` + "</u:" + action +
			"Response></s:Body></s:Envelope>")
	}
	rw.Header().Set("Content-Type", `text/xml; charset="utf-8"`)
	rw.Write(out)
}

func reply(service, action, out string) []byte {
	return []byte(envelope + "<u:" + action + `Response xmlns:u="urn:schemas-upnp-org:service:` + service + `:1">` +
		out + "</u:" + action + "Response></s:Body></s:Envelope>")
}

func browseReply(didl string, n int) []byte {
	return reply("ContentDirectory", "Browse", "<Result>"+esc(didl)+"</Result><NumberReturned>"+fmt.Sprint(n)+
		"</NumberReturned><TotalMatches>"+fmt.Sprint(n)+"</TotalMatches><UpdateID>7</UpdateID>")
}

const didlHead = `<DIDL-Lite xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/" xmlns:dc="http://purl.org/dc/elements/1.1/" ` +
	`xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/" xmlns:r="urn:schemas-rinconnetworks-com:metadata-1-0/" ` +
	`xmlns:dlna="urn:schemas-dlna-org:metadata-1-0/">`

// benchTrack is track i of an album on MinimServer at ms: a CD's, every fourth one a 96 kHz file (too high for the
// speakers, grayed out).
func benchTrack(ms string, i int, id string) string {
	hz, bits := "44100", "16"
	if i%4 == 0 {
		hz, bits = "96000", "24"
	}
	return `<item id="` + id + `" parentID="album"><dc:title>Track number ` + fmt.Sprint(i) + ` of the album</dc:title>` +
		`<upnp:class>object.item.audioItem.musicTrack</upnp:class><upnp:artist role="AlbumArtist">The Artist</upnp:artist>` +
		`<upnp:artist>The Artist feat. Someone</upnp:artist><upnp:album>The Album (Deluxe Edition)</upnp:album>` +
		`<upnp:originalTrackNumber>` + fmt.Sprint(i) + `</upnp:originalTrackNumber>` +
		`<upnp:albumArtURI dlna:profileID="JPEG_TN">http://` + ms + `/art/` + fmt.Sprint(i) + `-tn.jpg</upnp:albumArtURI>` +
		`<upnp:albumArtURI dlna:profileID="JPEG_SM">http://` + ms + `/art/` + fmt.Sprint(i) + `-sm.jpg</upnp:albumArtURI>` +
		`<upnp:albumArtURI dlna:profileID="JPEG_LRG">http://` + ms + `/art/` + fmt.Sprint(i) + `-lrg.jpg</upnp:albumArtURI>` +
		`<res protocolInfo="http-get:*:audio/x-flac:*" sampleFrequency="` + hz + `" bitsPerSample="` + bits + `" nrAudioChannels="2" ` +
		`duration="0:04:` + fmt.Sprintf("%02d", i%60) + `.000">http://` + ms + `/m/` + fmt.Sprint(i) + `.flac</res></item>`
}

func newBench(b *testing.B) (http.Handler, func()) {
	b.Helper()
	restore := swapLAN(func(netip.Addr) bool { return true })
	// Connections kept for every page's requests side by side: thousands of pages a second would run out of ports
	// otherwise (a speaker closes after every reply anyway: what's measured is Deck's work, not connecting).
	tr := lan.Transport.(*http.Transport)
	oldIdle := tr.MaxIdleConnsPerHost
	tr.MaxIdleConnsPerHost = 64
	msrv := httptest.NewServer(nil)
	ms := msrv.Listener.Addr().String()
	var tracks, albums, queue, favs strings.Builder
	for i := 1; i <= 100; i++ {
		tracks.WriteString(benchTrack(ms, i, fmt.Sprintf("album$t%d", i)))
		queue.WriteString(strings.Replace(benchTrack(ms, i, fmt.Sprintf("Q:0/%d", i)), `parentID="album"`, `parentID="Q:0"`, 1))
		fmt.Fprintf(&albums, `<container id="album%[1]d" parentID="0" childCount="12"><dc:title>Album %[1]d</dc:title>`+
			`<upnp:class>object.container.album.musicAlbum</upnp:class><upnp:artist>Artist %[1]d</upnp:artist>`+
			`<upnp:albumArtURI dlna:profileID="JPEG_SM">http://%[2]s/a/%[1]d.jpg</upnp:albumArtURI></container>`, i, ms)
	}
	for i := 1; i <= 30; i++ {
		meta := didlHead + `<item id="album` + fmt.Sprint(i) + `" parentID="0"><dc:title>Album ` + fmt.Sprint(i) +
			`</dc:title><upnp:class>object.container.album.musicAlbum</upnp:class><desc id="cdudn" ` +
			`nameSpace="urn:schemas-rinconnetworks-com:metadata-1-0/">uuid:minim</desc></item></DIDL-Lite>`
		fmt.Fprintf(&favs, `<item id="FV:2/%[1]d" parentID="FV:2" restricted="false"><dc:title>Favorite %[1]d`+
			`</dc:title><upnp:class>object.itemobject.item.sonos-favorite</upnp:class><r:ordinal>%[1]d</r:ordinal>`+
			`<res protocolInfo="x-rincon-cpcontainer:*:*:*">x-rincon-cpcontainer:album%[1]d</res>`+
			`<upnp:albumArtURI>http://%[2]s/a/%[1]d.jpg</upnp:albumArtURI><r:type>instantPlay</r:type>`+
			`<r:description>MinimServer</r:description><r:resMD>%[3]s</r:resMD></item>`, i, ms, esc(meta))
	}
	msrv.Config.Handler = &benchFake{replies: map[string][]byte{
		"Browse album": browseReply(didlHead+tracks.String()+`</DIDL-Lite>`, 100),
		"Browse 0":     browseReply(didlHead+albums.String()+`</DIDL-Lite>`, 100),
		"Meta": browseReply(didlHead+`<container id="album" parentID="0" childCount="100"><dc:title>The Album</dc:title>`+
			`<upnp:class>object.container.album.musicAlbum</upnp:class><upnp:artist>The Artist</upnp:artist></container>`+
			`</DIDL-Lite>`, 1),
	}}

	player := &benchFake{}
	psrv := httptest.NewServer(player)
	host := psrv.Listener.Addr().String()
	_, port, _ := net.SplitHostPort(host)
	oldPort := playerPort
	playerPort = port
	m := func(id, name string) string {
		return `<ZoneGroupMember UUID="` + id + `" Location="http://` + host + `/xml/device_description.xml" ZoneName="` +
			name + `"/>`
	}
	topo := `<ZoneGroupState><ZoneGroups><ZoneGroup Coordinator="RINCON_K" ID="K:1">` + m("RINCON_K", "Kitchen") +
		`</ZoneGroup><ZoneGroup Coordinator="RINCON_L" ID="L:1">` + m("RINCON_L", "Living Room") +
		`</ZoneGroup></ZoneGroups></ZoneGroupState>`
	now := strings.Replace(didlHead+benchTrack(ms, 3, "-1")+`</DIDL-Lite>`, `parentID="album"`, `parentID="-1"`, 1)
	player.replies = map[string][]byte{
		"GetZoneGroupState":    reply("ZoneGroupTopology", "GetZoneGroupState", "<ZoneGroupState>"+esc(topo)+"</ZoneGroupState>"),
		"GetTransportInfo":     reply("AVTransport", "GetTransportInfo", "<CurrentTransportState>PLAYING</CurrentTransportState>"),
		"GetTransportSettings": reply("AVTransport", "GetTransportSettings", "<PlayMode>SHUFFLE_NOREPEAT</PlayMode>"),
		"GetPositionInfo": reply("AVTransport", "GetPositionInfo", "<Track>3</Track><TrackDuration>0:04:03</TrackDuration>"+
			"<RelTime>0:01:10</RelTime><TrackURI>http://"+ms+"/m/3.flac</TrackURI><TrackMetaData>"+esc(now)+"</TrackMetaData>"),
		"GetMediaInfo": reply("AVTransport", "GetMediaInfo", "<NrTracks>100</NrTracks><CurrentURI>x-rincon-queue:RINCON_K#0"+
			"</CurrentURI><CurrentURIMetaData></CurrentURIMetaData>"),
		"GetVolume":      reply("RenderingControl", "GetVolume", "<CurrentVolume>23</CurrentVolume>"),
		"GetGroupVolume": reply("GroupRenderingControl", "GetGroupVolume", "<CurrentVolume>23</CurrentVolume>"),
		"GetMute":        reply("RenderingControl", "GetMute", "<CurrentMute>0</CurrentMute>"),
		"Browse FV:2":    browseReply(didlHead+favs.String()+`</DIDL-Lite>`, 30),
		"Browse Q:0":     browseReply(didlHead+queue.String()+`</DIDL-Lite>`, 100),
	}

	h := newHousehold()
	close(h.ready)
	h.player = host
	t, err := readTopology(b.Context(), host)
	if err != nil {
		b.Fatal(err)
	}
	h.setTopo(t, time.Now())
	h.mu.Lock()
	h.favorites = &server{Slug: "", Name: "Favorites", Kind: kindFavorites, Host: host,
		Control: "http://" + host + "/MediaServer/ContentDirectory/Control"}
	h.servers = []*server{{Slug: "minimserver", Name: "MinimServer", Kind: kindServer, Host: ms,
		Control: "http://" + ms + "/ctl"}}
	h.scanned = time.Now()
	h.mu.Unlock()
	st, err := openStore(b.TempDir(), "")
	if err != nil {
		b.Fatal(err)
	}
	app := newWeb(h, st, pollDefault).routes()
	return app, func() { msrv.Close(); psrv.Close(); playerPort = oldPort; tr.MaxIdleConnsPerHost = oldIdle; restore() }
}

// BenchmarkPages asks Deck's pages as a browser does (the device's room, gzip), against fake speakers and a fake
// MinimServer that answer at once.
func BenchmarkPages(b *testing.B) {
	app, done := newBench(b)
	defer done()
	for _, p := range []struct{ name, path string }{
		{"Favorites", "/"}, {"Album", "/minimserver?id=album"}, {"Albums", "/minimserver"},
		{"Queue", "/queue"}, {"Now", "/now"}, {"Settings", "/settings"},
	} {
		b.Run(p.name, func(b *testing.B) {
			for b.Loop() {
				r := httptest.NewRequest(http.MethodGet, "http://192.168.8.2:8788"+p.path, nil)
				r.Header.Set("Accept-Encoding", "gzip")
				r.AddCookie(&http.Cookie{Name: "room", Value: "RINCON_K"})
				rec := httptest.NewRecorder()
				app.ServeHTTP(rec, r)
				if rec.Code != http.StatusOK {
					b.Fatalf("%s: %d", p.path, rec.Code)
				}
			}
		})
	}
}

// The release notes' figures for the hearts, a service's level and the list items: in-process, with no network, so
// the loopback's system calls don't swamp what Deck itself does.

func benchStore(b *testing.B) *store {
	b.Helper()
	st, err := openStore(b.TempDir(), "")
	if err != nil {
		b.Fatal(err)
	}
	return st
}

// benchQobuz is a web with a linked Qobuz, a Favorites server whose favorites are known (no read), and a Qobuz level of
// 100 albums, every third one a favorite.
func benchQobuz(b *testing.B) (*web, *server, *server, []entry) {
	b.Helper()
	h := newHousehold()
	close(h.ready)
	st := benchStore(b)
	if err := st.update(func(s *settings) {
		s.Qobuz = &serviceLogin{Service: 31, URI: "https://www.qobuz.com/api.xml/0.3/sonos", Household: "Sonos_H",
			Device: "D", Token: "t", Key: "k", Account: 6}
	}); err != nil {
		b.Fatal(err)
	}
	w := newWeb(h, st, pollDefault)
	sv := w.svcs[1]
	s := &server{Slug: "qobuz", Name: "Qobuz", Kind: kindService, sv: sv}
	fav := &server{Slug: "", Name: "Favorites", Kind: kindFavorites, Host: "192.168.8.10:1400",
		Control: "http://192.168.8.10:1400/MediaServer/ContentDirectory/Control"}
	var reply strings.Builder
	reply.WriteString(`<getMetadataResponse xmlns="http://www.sonos.com/Services/1.1"><getMetadataResult><index>0</index>` +
		`<count>100</count><total>100</total>`)
	for i := range 100 {
		fmt.Fprintf(&reply, `<mediaCollection><id>album:xetru34w7h%03d</id><itemType>album</itemType>`+
			`<title>Album number %d of the list</title><artist>The Artist %d</artist><canPlay>true</canPlay>`+
			`<albumArtURI>https://static.qobuz.com/images/covers/dv/34/xetru34w7h%03d_600.jpg</albumArtURI>`+
			`</mediaCollection>`, i, i, i, i)
	}
	reply.WriteString(`</getMetadataResult></getMetadataResponse>`)
	p := sv.page([]byte(reply.String()), "featured-albums:all", 31, 6)
	if len(p.Entries) != 100 {
		b.Fatalf("%d entries", len(p.Entries))
	}
	ids := map[string]string{}
	for i, e := range p.Entries {
		if i%3 == 0 {
			if key, _ := h.itemFav(s, e); key != "" {
				ids[key] = fmt.Sprintf("FV:2/%d", i)
			}
		}
	}
	if len(ids) == 0 {
		b.Fatal("no favorites")
	}
	h.favs.control, h.favs.ids, h.favs.rev, h.favs.at = fav.Control, ids, "7", time.Now().Add(time.Hour)
	return w, s, fav, p.Entries
}

// BenchmarkHearts works out a Qobuz level's 100 hearts, every third album a favorite.
func BenchmarkHearts(b *testing.B) {
	w, s, fav, es := benchQobuz(b)
	ctx := b.Context()
	for b.Loop() {
		if h := w.hearts(ctx, fav, s, es); len(h) != len(es) || h[0] != "on" || h[1] != "off" {
			b.Fatalf("hearts %v", h[:3])
		}
	}
}

// BenchmarkServiceLevel draws a Qobuz level of 100 albums as tiles, with the ⋮s' hearts: what browse does after its
// read (hearts, items, the template), without gzip.
func BenchmarkServiceLevel(b *testing.B) {
	w, s, fav, es := benchQobuz(b)
	here := "/qobuz?id=featured-albums%3Aall&p=4%3Afeatured-albums%3Aall"
	for b.Loop() {
		r := httptest.NewRequest(http.MethodGet, "http://192.168.8.2:8788"+here, nil)
		v := view{Page: "browse", Here: here, Slug: s.Slug, Title: "All", Parent: "Qobuz", Up: "/qobuz", Entries: es,
			Chain: true, Trail: "&p=4%3Afeatured-albums%3Aall", Kind: "items", Tiles: true, Count: 100, Total: 100,
			Level: "featured-albums:all", HasRoom: true}
		v.Hearts = w.hearts(r.Context(), fav, s, v.Entries)
		rec := httptest.NewRecorder()
		w.render(rec, r, "browse", v)
		if rec.Code != http.StatusOK {
			b.Fatal(rec.Code)
		}
	}
}

// benchAlbum is a server's album of 100 tracks.
func benchAlbum(ms string) string {
	var tracks strings.Builder
	for i := 1; i <= 100; i++ {
		tracks.WriteString(benchTrack(ms, i, fmt.Sprintf("album$t%d", i)))
	}
	return didlHead + tracks.String() + `</DIDL-Lite>`
}

// BenchmarkItems makes the rows of a server's album and the tiles of a Qobuz level, 100 each.
func BenchmarkItems(b *testing.B) {
	es := parseDIDL(benchAlbum("192.168.8.20:9790"), onHost("192.168.8.20"))
	v := view{Here: "/minimserver?id=album", Slug: "minimserver", Entries: es, album: true}
	b.Run("tracks", func(b *testing.B) {
		for b.Loop() {
			if it := v.items("row"); len(it) != 100 {
				b.Fatal(len(it))
			}
		}
	})
	_, _, _, albums := benchQobuz(b)
	va := view{Here: "/qobuz?id=x&p=0%3Ax", Slug: "qobuz", Entries: albums, Chain: true, Trail: "&p=0%3Ax"}
	b.Run("albums", func(b *testing.B) {
		for b.Loop() {
			if it := va.items("tile"); len(it) != 100 {
				b.Fatal(len(it))
			}
		}
	})
}
