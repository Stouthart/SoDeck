package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The settings can appear after Deck starts, and shares can be added or removed without a restart.
func TestSharingRefresh(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "smb.conf")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(conf, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w := &web{shareFrom: []string{conf}}
	r := httptest.NewRequest("GET", "http://deck.home.example.com/now", nil)
	lone := room{Lone: true}
	if f, _ := w.forRoom(context.Background(), r, lone).Value(fileKey{}).(*fileLinks); w.sharing() != nil || f == nil || f.sh != nil {
		t.Fatal("shares with no settings")
	}
	write("[global]\n[podcasts]\n\tpath = /mnt/usb/podcasts\n")
	if w.sharing() != nil {
		t.Fatal("read again within the pause")
	}
	w.shareRead = time.Now().Add(-sharesPause)
	got := w.sharing()
	if got == nil || got.folders["podcasts"] != "/mnt/usb/podcasts" {
		t.Fatalf("shares once the settings are there: %+v", got)
	}
	if w.forRoom(context.Background(), r, lone).Value(fileKey{}) == nil {
		t.Error("a room on its own gets no files, with shares")
	}
	if w.forRoom(context.Background(), r, room{ID: "B"}).Value(fileKey{}) != nil {
		t.Error("a speaker's room gets Deck's files")
	}
	write("[global]\n[music]\n\tpath = /mnt/usb/music\n")
	if w.sharing() != got {
		t.Fatal("read changed settings within the pause")
	}
	w.shareRead = time.Now().Add(-sharesPause)
	if updated := w.sharing(); updated == nil || updated.folders["music"] != "/mnt/usb/music" || updated.folders["podcasts"] != "" {
		t.Fatalf("changed shares: %+v", updated)
	}
	if err := os.Remove(conf); err != nil {
		t.Fatal(err)
	}
	w.shareRead = time.Time{}
	if f, _ := w.forRoom(context.Background(), r, lone).Value(fileKey{}).(*fileLinks); f == nil || f.sh != nil {
		t.Error("removed shares still available")
	}
}

// The shared folders as a router's file sharing and Samba write them: each share's folder, none of the settings'
// own sections.
func TestParseShares(t *testing.T) {
	got := parseShares("[global]\n\tnetbios name = Router\n\tpath = /nowhere\n\n[Podcasts]\n\tpath = /mnt/usb/podcasts\n" +
		"\tread only = yes\n; a note\n[music]\n  Path=/mnt/usb/music  \n[homes]\n\tpath = /home\n[ipc$]\n\tpath = /tmp\n" +
		"[odd]\n\tpath = relative/folder\n")
	if len(got) != 2 || got["podcasts"] != "/mnt/usb/podcasts" || got["music"] != "/mnt/usb/music" {
		t.Errorf("shares %v", got)
	}
}

// A track's link leads to a file in its share's folder, spelled as the link has it; never out of the folder, to
// another machine's share, or to a share this machine hasn't.
func TestShareFile(t *testing.T) {
	s := &shares{folders: map[string]string{"podcasts": "/mnt/usb/podcasts"}, own: func(h string) bool { return h == "192.168.1.2" }}
	for link, want := range map[string]string{
		"x-file-cifs://192.168.1.2/podcasts/Show/Episode%201.mp3": "/mnt/usb/podcasts/Show/Episode 1.mp3",
		"x-file-cifs://192.168.1.2/Podcasts/+New/a+b.mp3":         "/mnt/usb/podcasts/+New/a+b.mp3",
	} {
		if got, ok := s.file(link); !ok || got != want {
			t.Errorf("%s: %q, %v", link, got, ok)
		}
	}
	for _, link := range []string{
		"x-file-cifs://192.168.1.2/podcasts/../secret.mp3", "x-file-cifs://192.168.1.2/podcasts/Show/%2e%2e/%2e%2e/x.mp3",
		"x-file-cifs://192.168.1.2/podcasts/a%2fb.mp3", "x-file-cifs://192.168.1.2/podcasts/", "x-file-cifs://192.168.1.2/podcasts",
		"x-file-cifs://192.168.1.9/podcasts/Show/a.mp3", "x-file-cifs://192.168.1.2/music/a.flac", "http://192.168.1.2/podcasts/a.mp3", "",
		"x-file-cifs://192.168.1.2/podcasts/page.html", "x-file-cifs://192.168.1.2/podcasts/.ssh/id_ed25519", // music alone
	} {
		if got, ok := s.file(link); ok {
			t.Errorf("%s: handed out as %q", link, got)
		}
	}
	if _, ok := (*shares)(nil).file("x-file-cifs://192.168.1.2/podcasts/a.mp3"); ok {
		t.Error("no shares: a file all the same")
	}
}

// shareLink turns an address Deck made for a shared file back into the share link, and nothing else: not an address
// with another signature, a link that isn't a share's, or another path.
func TestShareLink(t *testing.T) {
	f := &fileLinks{base: "https://deck.home.example.com:8788",
		sh: &shares{folders: map[string]string{"podcasts": "/mnt/usb/podcasts"}, own: func(string) bool { return true }}}
	for _, link := range []string{"x-file-cifs://192.168.1.2/podcasts/Show/Episode%201.mp3", "x-file-cifs://192.168.1.2/podcasts/Heldeep_Radio_%23648.mp3"} {
		own, ok := f.of(link)
		if !ok {
			t.Fatalf("%s: no address", link)
		}
		if got, ok := shareLink(own); !ok || got != link {
			t.Errorf("%s: back as %q, %v", own, got, ok)
		}
		if got, ok := shareLink(strings.Replace(own, "https:", "http:", 1)); !ok || got != link {
			t.Errorf("by http: %q, %v", got, ok)
		}
	}
	own, _ := f.of("x-file-cifs://192.168.1.2/podcasts/a.mp3")
	forged := "https://deck.home.example.com:8788/file?u=" + url.QueryEscape("x-file-cifs://192.168.1.2/podcasts/b.mp3") +
		"&s=" + fileSign("x-file-cifs://192.168.1.2/podcasts/a.mp3")
	notCifs := "https://x.example/file?u=" + url.QueryEscape("http://x.example/a.mp3") + "&s=" + fileSign("http://x.example/a.mp3")
	for name, raw := range map[string]string{
		"another file's signature": forged, "no signature": strings.Split(own, "&s=")[0], "not a share link": notCifs,
		"another path": strings.Replace(own, "/file?", "/art?", 1), "another scheme": strings.Replace(own, "https:", "ftp:", 1),
		"a speaker's link": "x-file-cifs://192.168.1.2/podcasts/a.mp3", "empty": "", "a station": "x-rincon-mp3radio://radio.example/live",
	} {
		if got, ok := shareLink(raw); ok {
			t.Errorf("%s: handed back as %q", name, got)
		}
	}
}

// A room on its own gets a shared file by Deck's own address, signed; a speaker's room, and a file Deck can't hand
// out, keep the link they had.
func TestOwnFiles(t *testing.T) {
	s := &shares{folders: map[string]string{"podcasts": "/mnt/usb/podcasts"}, own: func(string) bool { return true }}
	w := &web{files: s}
	r := httptest.NewRequest("GET", "http://deck.home.example.com:8788/music-library", nil)
	tracks := func() []entry {
		return []entry{
			{Res: &res{URL: "x-file-cifs://192.168.1.2/podcasts/Show/Episode%201.mp3", ProtocolInfo: "x-file-cifs:*:audio/mpeg:*"}},
			{Res: &res{URL: "x-file-cifs://192.168.1.2/music/a.flac", ProtocolInfo: "x-file-cifs:*:audio/flac:*"}},
			{Container: true},
		}
	}
	es := tracks()
	ownFiles(w.forRoom(context.Background(), r, room{Lone: true}), es)
	link := "x-file-cifs://192.168.1.2/podcasts/Show/Episode%201.mp3"
	want := "http://deck.home.example.com:8788/file?u=x-file-cifs%3A%2F%2F192.168.1.2%2Fpodcasts%2FShow%2FEpisode%25201.mp3&s=" + fileSign(link)
	if es[0].Res.URL != want || es[0].Res.ProtocolInfo != "http-get:*:audio/mpeg:*" {
		t.Errorf("the shared file: %+v", es[0].Res)
	}
	if !loneStream(es[0].Res.URL) || !strings.HasPrefix(es[1].Res.URL, cifs) {
		t.Errorf("playable there %v; the other share's file %q", loneStream(es[0].Res.URL), es[1].Res.URL)
	}
	es = tracks()
	ownFiles(w.forRoom(context.Background(), r, room{}), es)
	if !strings.HasPrefix(es[0].Res.URL, cifs) {
		t.Errorf("a speaker's room got %q", es[0].Res.URL)
	}
}

// /file hands out a shared file by a signed address, whole or from a place in it; not by another signature, nor a
// file a link in the folder leads out to.
func TestFile(t *testing.T) {
	dir := t.TempDir()
	out := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "Show"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Show", "Episode 1.mp3"), []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "secret.mp3"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(out, "secret.mp3"), filepath.Join(dir, "Show", "way-out.mp3")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "Show", "Episode 1.mp3"), filepath.Join(dir, "Show", "same.mp3")); err != nil {
		t.Fatal(err)
	}
	h := newHousehold()
	close(h.ready)
	w := newWeb(h, testStore(t), pollDefault)
	w.files = &shares{folders: map[string]string{"podcasts": dir}, own: func(string) bool { return true }}
	app := w.routes()
	ask := func(link, sign, from string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/file?u="+strings.ReplaceAll(strings.ReplaceAll(link, "%", "%25"), "+", "%2B")+"&s="+sign, nil)
		if from != "" {
			r.Header.Set("Range", from)
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, r)
		return rec
	}
	link := "x-file-cifs://192.168.1.2/podcasts/Show/Episode%201.mp3"
	if rec := ask(link, fileSign(link), ""); rec.Code != http.StatusOK || rec.Body.String() != "0123456789" ||
		rec.Header().Get("Content-Type") != "audio/mpeg" || rec.Header().Get("Accept-Ranges") != "bytes" {
		t.Errorf("whole: %d %q %v", rec.Code, rec.Body.String(), rec.Header())
	}
	if rec := ask(link, fileSign(link), "bytes=4-"); rec.Code != http.StatusPartialContent || rec.Body.String() != "456789" ||
		rec.Header().Get("Content-Range") != "bytes 4-9/10" {
		t.Errorf("from a place: %d %q %q", rec.Code, rec.Body.String(), rec.Header().Get("Content-Range"))
	}
	same := "x-file-cifs://192.168.1.2/podcasts/Show/same.mp3"
	if rec := ask(same, fileSign(same), ""); rec.Code != http.StatusOK || rec.Body.String() != "0123456789" {
		t.Errorf("a link that stays in the folder: %d %q", rec.Code, rec.Body.String())
	}
	if rec := ask(link, artSign(link), ""); rec.Code != http.StatusNotFound {
		t.Errorf("a cover's signature: %d", rec.Code)
	}
	for _, other := range []string{"x-file-cifs://192.168.1.2/podcasts/Show/way-out.mp3", "x-file-cifs://192.168.1.2/podcasts/Show",
		"x-file-cifs://192.168.1.2/podcasts/Show/none.mp3", "x-file-cifs://192.168.1.2/music/a.flac"} {
		if rec := ask(other, fileSign(other), ""); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d %q", other, rec.Code, rec.Body.String())
		}
	}
	w.files = nil
	if rec := ask(link, fileSign(link), ""); rec.Code != http.StatusNotFound {
		t.Errorf("no shares: %d", rec.Code)
	}
}

// TestFileIdle: a player that takes nothing for fileIdle is let go, its place freed; past fileStreams, a file waits.
func TestFileIdle(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "big.flac"), make([]byte, 64<<20), 0o644); err != nil { // past any buffer
		t.Fatal(err)
	}
	defer func(was time.Duration) { fileIdle = was }(fileIdle)
	fileIdle = 200 * time.Millisecond
	h := newHousehold()
	close(h.ready)
	w := newWeb(h, testStore(t), pollDefault)
	w.files = &shares{folders: map[string]string{"music": dir}, own: func(string) bool { return true }}
	srv := httptest.NewServer(w.routes())
	defer srv.Close()
	link := "x-file-cifs://192.168.1.2/music/big.flac"
	path := "/file?u=" + url.QueryEscape(link) + "&s=" + fileSign(link)

	for range fileStreams { // all places taken: the next waits
		fileSlots <- struct{}{}
	}
	resp, err := http.Get(srv.URL + path)
	for range fileStreams {
		<-fileSlots
	}
	if err != nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("past the places: %v %v", resp, err)
	}
	resp.Body.Close()

	c, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n", path) // and then takes nothing
	deadline := time.Now().Add(10 * time.Second)
	for len(fileSlots) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(fileSlots) != 1 {
		t.Fatalf("the file isn't on its way: %d", len(fileSlots))
	}
	for len(fileSlots) > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(fileSlots) != 0 {
		t.Error("a player that takes nothing is held on to")
	}
}

// A folder on the way swapped for a link out of the share, after the look and before the opening, opens nothing.
func TestFileSwapped(t *testing.T) {
	dir, out := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "Show"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Show", "Episode 1.mp3"), []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "Episode 1.mp3"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	sh := &shares{folders: map[string]string{"podcasts": dir}, own: func(string) bool { return true }}
	root, rel, ok := sh.root("x-file-cifs://192.168.1.2/podcasts/Show/Episode%201.mp3")
	if !ok {
		t.Fatal("no file")
	}
	defer root.Close()
	if err := os.RemoveAll(filepath.Join(dir, "Show")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(out, filepath.Join(dir, "Show")); err != nil {
		t.Fatal(err)
	}
	if f, err := root.Open(rel); err == nil {
		f.Close()
		t.Error("opened a file outside the share")
	}
}

// A favorite that is a file here plays on a room on its own by Deck's address; a speaker's room gets its own link.
func TestFavoriteFile(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	var set []string
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if _, rest, ok := strings.Cut(string(body), "<CurrentURI>"); ok {
			uri, _, _ := strings.Cut(rest, "</CurrentURI>")
			set = append(set, strings.ReplaceAll(uri, "&amp;", "&"))
		}
		action := strings.Trim(r.Header.Get("SOAPACTION"), `"`)
		action = action[strings.LastIndex(action, "#")+1:]
		io.WriteString(rw, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><u:`+action+
			`Response xmlns:u="urn:schemas-upnp-org:service:AVTransport:1"></u:`+action+`Response></s:Body></s:Envelope>`)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	w := &web{files: &shares{folders: map[string]string{"podcasts": "/mnt/usb/podcasts"}, own: func(string) bool { return true }}}
	r := httptest.NewRequest("POST", "https://deck.home.example.com:8788/favorite", nil)
	r.TLS = &tls.ConnectionState{}
	link := "x-file-cifs://192.168.1.2/podcasts/Show/Episode%201.mp3"
	for _, g := range []room{{ID: "P", Name: "Phone", Host: host, Own: host, Lone: true}, {ID: "B", Name: "Beam", Host: host, Own: host}} {
		if err := playFavorite(w.forRoom(context.Background(), r, g), g, favorite{URI: link}, always); err != nil {
			t.Fatalf("%s: %v", g.Name, err)
		}
	}
	want := "https://deck.home.example.com:8788/file?u=x-file-cifs%3A%2F%2F192.168.1.2%2Fpodcasts%2FShow%2FEpisode%25201.mp3&s=" + fileSign(link)
	if len(set) != 2 || set[0] != want || set[1] != link {
		t.Errorf("set to play: %q", set)
	}
	other := favorite{URI: "x-file-cifs://192.168.1.2/music/a.flac"}
	g := room{ID: "P", Name: "Phone", Host: host, Own: host, Lone: true}
	if err := playFavorite(w.forRoom(context.Background(), r, g), g, other, always); upnpCode(err) != notHere {
		t.Errorf("a file of a share Deck hasn't: %v", err)
	}
}

// TestTrackFavoriteOnALoneRoom: a favorite that is a library track goes into a room on its own's queue by Deck's
// address, not by the share's, which such a room can't open.
func TestTrackFavoriteOnALoneRoom(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	f := &fakePlayer{queue: []string{"old"}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	host := srv.Listener.Addr().String()
	w := &web{files: &shares{folders: map[string]string{"podcasts": "/mnt/usb/podcasts"}, own: func(string) bool { return true }}}
	g := room{ID: "P", Name: "Phone", Host: host, Own: host, Lone: true}
	link := "x-file-cifs://192.168.1.2/podcasts/Show/Episode%201.mp3"
	e := entry{ID: "FV:2/18", Title: "Episode 1", Fav: &favorite{URI: link, Meta: `<DIDL-Lite><item id="S:x">` +
		`<upnp:class>object.item.audioItem.musicTrack</upnp:class></item></DIDL-Lite>`}}
	r := httptest.NewRequest("POST", "http://192.168.8.147:8788/play/favorite", nil)
	if err := playFavorite(w.forRoom(context.Background(), r, g), g, toldFavorite(g, e), always); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	want := "http://192.168.8.147:8788/file?u=" + url.QueryEscape(link) + "&s=" + fileSign(link)
	if f.added != want || slices.Contains(f.queue, "old") {
		t.Errorf("queued %q, want %q; queue %q, actions %v", f.added, want, f.queue, f.actions)
	}
}

// TestStationFavoriteOnALoneRoom: a favorite station whose description has no title plays at once in a room on its
// own, by the favorite's name, whatever that is, and the queue stays, as with a station that has one.
func TestStationFavoriteOnALoneRoom(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	for _, meta := range []string{"", `<DIDL-Lite><item><upnp:class>object.item.audioItem.audioBroadcast</upnp:class></item></DIDL-Lite>`} {
		f := &fakePlayer{queue: []string{"old"}}
		srv := httptest.NewServer(f)
		host := srv.Listener.Addr().String()
		g := room{ID: "P", Name: "Phone", Host: host, Own: host, Lone: true}
		name := "audioItem.musicTrack</upnp:class>"
		told := toldFavorite(g, entry{ID: "FV:2/3", Title: name,
			Fav: &favorite{URI: "x-rincon-mp3radio://stream.example.com/live", Meta: meta}})
		if tr, ok := parseTrack(told.Meta); !ok || tr.Title != name {
			t.Errorf("told %q", told.Meta)
		}
		if err := playFavorite(t.Context(), g, told, always); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		if !slices.Equal(f.queue, []string{"old"}) || !slices.Contains(f.actions, "SetAVTransportURI") {
			t.Errorf("described as %q: queue %q, actions %v", meta, f.queue, f.actions)
		}
		f.mu.Unlock()
		srv.Close()
	}
}

// A favorite that is a library file says nothing of itself: a speaker reads the rest from its index. A room on its
// own is told the favorite's own title, artist and cover, and shows that cover, a speaker's; a speaker's room, and
// a favorite that tells its title, keep what they had.
func TestToldFavorite(t *testing.T) {
	bare := `<DIDL-Lite><item id="S://192.168.1.2/podcasts/Show/Episode 1.mp3"><upnp:class>object.item.audioItem.musicTrack</upnp:class></item></DIDL-Lite>`
	art := "http://192.168.1.10:1400/getaa?u=x-file-cifs%3a%2f%2f192.168.1.2%2fpodcasts%2fShow%2fEpisode%25201.mp3&v=1"
	e := entry{ID: "FV:2/7", Title: "Episode 1", Artist: "The Show", Art: art,
		Fav: &favorite{URI: "x-file-cifs://192.168.1.2/podcasts/Show/Episode%201.mp3", Meta: bare}}
	phone := room{ID: "P", Host: "192.168.1.20:1400", Own: "192.168.1.20:1400", Lone: true}
	got := toldFavorite(phone, e)
	tr, ok := parseTrack(got.Meta)
	if !ok || tr.Title != "Episode 1" || tr.Artist != "The Show" || tr.Art != art || got.URI != e.Fav.URI {
		t.Errorf("told: %+v from %s", tr, got.Meta)
	}
	if c := cover(phone, tr.Art, "https://deck.home.example.com/file?u=x", nil); c != art {
		t.Errorf("its cover on a room on its own: %q", c)
	}
	if c := cover(phone, "/getaa?u=x", "https://deck.home.example.com/file?u=x", nil); c != "" {
		t.Errorf("a cover on the phone itself: %q", c)
	}
	own := "/getaa?s=1&u=content%3A%2F%2Fmedia%2Fexternal%2Faudio%2Fmedia%2F12"
	if c := cover(phone, own, "content://media/external/audio/media/12", nil); c != "http://192.168.1.20:1400"+own {
		t.Errorf("the cover of a file on the phone: %q", c)
	}
	for _, ref := range []string{"/art?u=content%3A%2F%2Fmedia%2F12", own + "&u=x", "/getaa?u=x-file-cifs%3A%2F%2Fnas%2Fa.mp3"} {
		if c := cover(phone, ref, "content://media/external/audio/media/12", nil); c != "" {
			t.Errorf("%s on the phone itself: %q", ref, c)
		}
	}
	// A music service's track: its cover from the service's image servers, and from no other host on the internet.
	link := "https://deck.home.example.com/file?u=x-sonos-http%3Atrack%253a1%253a6.flac%3Fsid%3D31"
	qobuz := "https://static.qobuz.com/images/covers/20/03/0614427960320_600.jpg"
	if c := cover(phone, qobuz, link, nil); c != qobuz {
		t.Errorf("a service's cover on a room on its own: %q", c)
	}
	for _, ref := range []string{"https://example.com/a.jpg", "http://static.qobuz.com/a.jpg", "https://static.qobuz.com.example.com/a.jpg"} {
		if c := cover(phone, ref, link, nil); c != "" {
			t.Errorf("%s on a room on its own: %q", ref, c)
		}
	}
	if got := toldFavorite(room{ID: "B"}, e); got.Meta != bare {
		t.Errorf("a speaker's room: %s", got.Meta)
	}
	e.Fav = &favorite{URI: "x-rincon-mp3radio://stream.example.com/live", Meta: "<DIDL-Lite><item><dc:title>Station</dc:title></item></DIDL-Lite>"}
	if got := toldFavorite(phone, e); got.Meta != e.Fav.Meta {
		t.Errorf("a favorite that tells its title: %s", got.Meta)
	}
}

// TestFileOtherKindByLink: /file hands out music alone, by the file it opens: a link in the share named as music
// (x.mp3) that leads to another file of the share (a page) is refused, and nothing it sends is typed by sniffing.
func TestFileOtherKindByLink(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "notes.html"), []byte("<!doctype html><title>x</title><h1>not music</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "notes.html"), filepath.Join(dir, "x.mp3")); err != nil {
		t.Fatal(err)
	}
	h := newHousehold()
	close(h.ready)
	w := newWeb(h, testStore(t), pollDefault)
	w.files = &shares{folders: map[string]string{"music": dir}, own: func(string) bool { return true }}
	app := w.routes()
	link := "x-file-cifs://192.168.1.2/music/x.mp3"
	r := httptest.NewRequest("GET", "/file?u="+url.QueryEscape(link)+"&s="+fileSign(link), nil)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, r)
	if rec.Code != http.StatusNotFound {
		t.Errorf("a link to a page, named as music: %d, %s, %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
}

// TestListFileFavoriteOnALoneRoom: a favorite that is a Music library playlist's file (x-file-cifs://…/name.m3u)
// plays on a room on its own as the playlist's tracks, read from the Music library and handed out by Deck's own
// address, from the first, with shuffle on too, as on a Sonos room; the file itself is no song a room on its own can
// open. Where Deck hands out no shared
// files, it is refused as a playlist of the Music library, not as a song on a share.
func TestListFileFavoriteOnALoneRoom(t *testing.T) {
	_, _, h := newFakeHouse(t)
	list := "x-file-cifs://192.168.1.2/podcasts/List.m3u"
	meta := didlHead + `<item id="S://192.168.1.2/podcasts/List.m3u" parentID="A:PLAYLISTS" restricted="true">` +
		`<dc:title>List</dc:title><upnp:class>object.container.playlistContainer</upnp:class></item></DIDL-Lite>`
	episode := func(name string) string {
		return `<item id="S://192.168.1.2/podcasts/` + name + `" parentID="S://192.168.1.2/podcasts/List.m3u">` +
			`<dc:title>` + name + `</dc:title><upnp:class>object.item.audioItem.musicTrack</upnp:class>` +
			`<res protocolInfo="x-file-cifs:*:audio/mpeg:*">x-file-cifs://192.168.1.2/podcasts/` + name +
			`</res></item>`
	}
	library := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		items, n := "", 0
		switch _, id, _ := strings.Cut(string(body), "<ObjectID>"); {
		case strings.HasPrefix(id, "FV:2<"):
			items, n = `<item id="FV:2/1" parentID="FV:2"><dc:title>List</dc:title><res>`+esc(list)+`</res>`+
				`<r:resMD>`+esc(meta)+`</r:resMD></item>`, 1
		case strings.HasPrefix(id, "S://192.168.1.2/podcasts/List.m3u<"):
			items, n = episode("A.mp3")+episode("B.mp3"), 2
		}
		rw.Write(reply("ContentDirectory", "Browse", "<Result>"+esc(didlHead+items+"</DIDL-Lite>")+"</Result>"+
			"<NumberReturned>"+strconv.Itoa(n)+"</NumberReturned><TotalMatches>"+strconv.Itoa(n)+"</TotalMatches>"+
			"<UpdateID>1</UpdateID>"))
	}))
	defer library.Close()
	at := library.Listener.Addr().String()
	h.favorites = &server{Name: "Favorites", Kind: kindFavorites, Host: at, Control: library.URL + "/control"}
	h.servers = []*server{{Name: "Music library", Slug: "music-library", Kind: kindLibrary, Host: at,
		Control: library.URL + "/control"}}
	player := &fakePlayer{mode: "SHUFFLE_NOREPEAT"}
	srv := httptest.NewServer(player)
	defer srv.Close()
	g := room{ID: "PHONE", Name: "Phone", Own: srv.Listener.Addr().String(), Host: srv.Listener.Addr().String(),
		Lone: true}
	h.lone = []room{g}
	w := newWeb(h, testStore(t), pollDefault)
	app := w.routes()
	w.files = &shares{folders: map[string]string{"podcasts": "/mnt/usb/podcasts"},
		own: func(string) bool { return true }}
	own := func(name string) string {
		link := "x-file-cifs://192.168.1.2/podcasts/" + name
		return "http://192.168.8.147:8788/file?u=" + url.QueryEscape(link) + "&s=" + fileSign(link)
	}

	defer func(p func(int) int) { pick = p }(pick)
	pick = func(n int) int { return n - 1 } // a random start would be the last
	inStepNow(t, w)
	rec := post(app, "/play/favorite", g.ID, url.Values{"id": {"FV:L/1"}, "back": {"/"}})
	settled(g)
	note, _ := cookie(rec, "note")
	player.mu.Lock()
	queue, actions := slices.Clone(player.queue), slices.Clone(player.actions)
	player.actions = nil
	player.mu.Unlock()
	if note != "" || !slices.Equal(queue, []string{own("A.mp3"), own("B.mp3")}) || !slices.Contains(actions, "Seek 1") {
		t.Errorf("with shares: note %q, queue %q, actions %v", note, queue, actions)
	}

	w.files = nil // no shares: nothing to hand out
	rec = post(app, "/play/favorite", g.ID, url.Values{"id": {"FV:L/1"}, "back": {"/"}})
	note, _ = cookie(rec, "note")
	note, _ = url.QueryUnescape(note)
	player.mu.Lock()
	defer player.mu.Unlock()
	if !strings.Contains(note, loneAlbum) || len(player.actions) != 0 {
		t.Errorf("without shares: note %q, actions %v", note, player.actions)
	}
}

// TestFilePipe: a pipe named as a song in a share is no file to play: not found at once, rather than an open that waits
// for a writer and keeps a place in fileSlots.
func TestFilePipe(t *testing.T) {
	dir := t.TempDir()
	pipe := filepath.Join(dir, "pipe.mp3")
	if err := syscall.Mkfifo(pipe, 0o644); err != nil {
		t.Skip("no pipes here:", err)
	}
	t.Cleanup(func() { // a reader left waiting, if it does, is let go
		if f, err := os.OpenFile(pipe, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
	})
	h := newHousehold()
	close(h.ready)
	w := newWeb(h, testStore(t), pollDefault)
	w.files = &shares{folders: map[string]string{"music": dir}, own: func(string) bool { return true }}
	app := w.routes()
	link := "x-file-cifs://192.168.1.2/music/pipe.mp3"
	done := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest("GET", "/file?u="+link+"&s="+fileSign(link), nil))
		done <- rec.Code
	}()
	select {
	case code := <-done:
		if code != http.StatusNotFound {
			t.Errorf("a pipe: %d", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the pipe's open waited")
	}
}
