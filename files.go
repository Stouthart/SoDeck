package main

import (
	"context"
	"crypto/hmac"
	"log"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// A Music library track is a file on a shared folder, which a speaker opens itself (x-file-cifs://host/share/path).
// A room on its own fetches web addresses alone. Where Deck runs on the machine that shares the folder, it hands
// such a room the file itself: an address of its own (/file), signed as a cover's is, for a file in a folder that
// machine's file sharing names. Nothing is set for it: the folders are read from the file sharing's own settings. A
// track of a linked music service whose links are x-sonos-http (Qobuz's) gets such an address too, which sends the
// room on to the address the service gives for it.

const cifs = "x-file-cifs://"

// shareSettings are where a machine's file sharing keeps its settings: OpenWrt's (ksmbd, Samba), then Samba's own.
var shareSettings = []string{"/var/etc/ksmbd/ksmbd.conf", "/etc/ksmbd/ksmbd.conf", "/var/etc/smb.conf", "/etc/samba/smb.conf"}

// shares are this machine's shared folders by share name (lower case), and own, which says whether an address in a
// track's link is this machine's.
type shares struct {
	folders map[string]string
	own     func(host string) bool
	from    string
}

// readShares reads the first config that names any shared folders, logging only changes.
func readShares(paths []string, prev *shares) *shares {
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if f := parseShares(string(b)); len(f) > 0 {
			if prev != nil && p == prev.from && maps.Equal(f, prev.folders) {
				return prev
			}
			names := make([]string, 0, len(f))
			for n := range f {
				names = append(names, n)
			}
			slices.Sort(names)
			log.Printf("files for rooms on their own from %s: %s", p, strings.Join(names, ", "))
			return &shares{folders: f, own: ownAddress, from: p}
		}
	}
	if prev != nil {
		log.Print("files for rooms on their own: no shared folders found")
	}
	return nil
}

// parseShares reads share settings as Samba writes them: a [name] line opens a share, "path = folder" names its
// folder. Not [global], nor the shares Samba makes up itself.
func parseShares(text string) map[string]string {
	out := map[string]string{}
	name := ""
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if line[0] == '[' {
			name = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(line[1:], "]")))
			if name == "global" || name == "homes" || name == "printers" || strings.HasSuffix(name, "$") {
				name = ""
			}
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok && name != "" && strings.EqualFold(strings.TrimSpace(k), "path") {
			if v = strings.TrimSpace(v); filepath.IsAbs(v) {
				out[name] = v
			}
		}
	}
	return out
}

// ownAddress: host, an address, is one of this machine's; none is, while its interfaces can't be read.
func ownAddress(host string) bool {
	a, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	own, _ := ownAddrs(a)
	return own
}

// file is the file a track's link names, when it is in one of this machine's shared folders: the share's folder and
// the link's path below it, each part as the link spells it, none of them a way up. Music alone: a link in a queue or
// a favorite may name any file of a share.
func (s *shares) file(link string) (string, bool) {
	rest, ok := strings.CutPrefix(link, cifs)
	if s == nil || !ok {
		return "", false
	}
	host, rest, _ := strings.Cut(rest, "/")
	share, rest, _ := strings.Cut(rest, "/")
	share, err := url.PathUnescape(share)
	folder, known := s.folders[strings.ToLower(share)]
	if err != nil || !known || rest == "" || !s.own(host) || audioTypes[strings.ToLower(path.Ext(rest))] == "" {
		return "", false
	}
	parts := []string{folder}
	for p := range strings.SplitSeq(rest, "/") {
		p, err := url.PathUnescape(p)
		if err != nil || p == "" || p == "." || p == ".." || strings.ContainsAny(p, "/\\\x00") {
			return "", false
		}
		parts = append(parts, p)
	}
	return filepath.Join(parts...), true
}

// fileSign is a file link's signature in its address: the covers' key, for another kind of address.
func fileSign(link string) string { return artSign("file\x00" + link) }

// fileLinks hand a room on its own the files of this machine's shared folders, and the tracks of a service it fetches
// through Deck (stream): base is Deck's own address as the page that asked reached it, which the room fetches from.
type fileLinks struct {
	base   string
	sh     *shares
	stream func(link string) bool
}

type fileKey struct{}

// of is Deck's own address for a track's link, when Deck can hand its file out, or the service's.
func (f *fileLinks) of(link string) (string, bool) {
	if _, ok := f.sh.file(link); !ok && (f.stream == nil || !f.stream(link)) {
		return "", false
	}
	return f.base + "/file?u=" + url.QueryEscape(link) + "&s=" + fileSign(link), true
}

// sharesPause is how long sharing waits before it reads the settings again.
const sharesPause = 5 * time.Second

// sharing is this machine's shared folders, nil while it has none. Read on demand so late or changed settings take
// effect without a restart, but don't check the files more often than sharesPause.
func (w *web) sharing() *shares {
	w.shareMu.Lock()
	defer w.shareMu.Unlock()
	if len(w.shareFrom) != 0 && time.Since(w.shareRead) >= sharesPause {
		w.files = readShares(w.shareFrom, w.files)
		w.shareRead = time.Now()
	}
	return w.files
}

// forRoom is ctx for a request of r's about g: a room on its own plays any rate (roomContext), and gets this
// machine's files, where it shares any, and a service's tracks by Deck's own address.
func (w *web) forRoom(ctx context.Context, r *http.Request, g room) context.Context {
	ctx = roomContext(ctx, g)
	if !g.Lone {
		return ctx
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return context.WithValue(ctx, fileKey{}, &fileLinks{base: scheme + "://" + r.Host, sh: w.sharing(), stream: w.fetched})
}

// shareLink is the share or service link behind one of Deck's own file addresses (fileLinks.of), as a speaker opens
// it: only for an address Deck made, which its signature says.
func shareLink(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Path != "/file" || u.Scheme != "http" && u.Scheme != "https" {
		return "", false
	}
	q := u.Query()
	link := q.Get("u")
	if !strings.HasPrefix(link, cifs) && !strings.HasPrefix(link, "x-sonos-http:") ||
		!hmac.Equal([]byte(q.Get("s")), []byte(fileSign(link))) {
		return "", false
	}
	return link, true
}

// ownFile is Deck's address for link, a file here, when ctx is for a room on its own that gets those.
func ownFile(ctx context.Context, link string) (string, bool) {
	f, _ := ctx.Value(fileKey{}).(*fileLinks)
	if f == nil {
		return "", false
	}
	return f.of(link)
}

// ownFiles gives a room on its own the tracks of es that are files here by Deck's address, when ctx is for one.
func ownFiles(ctx context.Context, es []entry) {
	for i := range es {
		if e := &es[i]; !e.Container && e.Res != nil {
			if u, ok := ownFile(ctx, e.Res.URL); ok && !e.dsd() {
				r := *e.Res
				r.URL = u
				if _, kind, ok := strings.Cut(r.ProtocolInfo, ":"); ok {
					r.ProtocolInfo = "http-get:" + kind // fetched, no longer opened on a share
				}
				e.Res = &r
			}
		}
	}
}

// audioTypes: a file's kind by its ending, where the machine has no list of its own, as a router hasn't.
var audioTypes = map[string]string{".mp3": "audio/mpeg", ".flac": "audio/flac", ".m4a": "audio/mp4", ".aac": "audio/aac",
	".wav": "audio/wav", ".ogg": "audio/ogg", ".opus": "audio/ogg", ".aiff": "audio/aiff", ".aif": "audio/aiff", ".wma": "audio/x-ms-wma"}

// fileStreams is the most files handed out at once: a room takes one, and the next as the first ends.
const fileStreams = 16

var (
	fileIdle  = time.Minute                      // a player that takes nothing of a file this long is let go: paused, it asks again
	fileSlots = make(chan struct{}, fileStreams) // a place for each file being handed out
)

// roomQuality is the quality, in Qobuz's numbers, a room on its own gets a service's track in: by the highest sample
// rate its output takes as it is (X-Deck-Rate, in Hz), up to 24-bit 192 kHz above 96 kHz, else up to 24-bit 96 kHz;
// the number itself where an older SoPlay names it (X-Deck-Quality); "" for neither, the service's own.
func roomQuality(h http.Header) string {
	if hz, err := strconv.Atoi(h.Get("X-Deck-Rate")); err == nil && hz > 0 {
		if hz > 96000 {
			return "27"
		}
		return "7"
	}
	return h.Get("X-Deck-Quality")
}

// file hands out a file of this machine's shared folders, by an address Deck itself made (fileLinks): whole or from
// a place in it, as a player asks. A link that leads out of its folder, as over a link in it, isn't followed (root).
// At most fileStreams at once (503 past them), each let go once the player has taken nothing for fileIdle. A
// service's track is sent on to the address the service gives for it (stream), in the quality the room asks
// (roomQuality, inQuality), else in the service's own.
func (w *web) file(rw http.ResponseWriter, r *http.Request) {
	link := r.URL.Query().Get("u")
	if !hmac.Equal([]byte(r.URL.Query().Get("s")), []byte(fileSign(link))) { // an address Deck didn't hand out
		http.NotFound(rw, r)
		return
	}
	if sv := w.trackOf(link); sv != nil && sv.http {
		id, _ := linkID(link)
		u, err := sv.stream(r.Context(), inQuality(id, roomQuality(r.Header)))
		if err != nil {
			log.Printf("%s for a room on its own: %v", sv.name, err)
			http.Error(rw, sv.name+" gave no address for it.", http.StatusBadGateway)
			return
		}
		rw.Header().Set("Cache-Control", "no-store")
		http.Redirect(rw, r, u, http.StatusFound)
		return
	}
	select {
	case fileSlots <- struct{}{}:
		defer func() { <-fileSlots }()
	default:
		http.Error(rw, "Too many files on their way: try again in a moment.", http.StatusServiceUnavailable)
		return
	}
	root, rel, ok := w.sharing().root(link)
	if !ok {
		http.NotFound(rw, r)
		return
	}
	defer root.Close()
	// Not waiting at the open: a pipe made to look like a song, on a share others can write to, would hold a place in
	// fileSlots for good. The file it is must be a file, which a plain file opened so reads as ever.
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		http.NotFound(rw, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		http.NotFound(rw, r)
		return
	}
	rw.Header().Set("Content-Type", audioTypes[strings.ToLower(filepath.Ext(rel))]) // music alone (root): never sniffed
	rw.Header().Set("Cache-Control", "no-store")
	// A player takes a file as it plays it, an hour for an hour's worth: the deadline moves on with each part.
	http.ServeContent(idleWriter{rw, http.NewResponseController(rw)}, r, "", st.ModTime(), f)
}

// idleWriter writes an answer with its deadline pushed fileIdle on before each part.
type idleWriter struct {
	http.ResponseWriter
	rc *http.ResponseController
}

func (w idleWriter) Write(b []byte) (int, error) {
	w.rc.SetWriteDeadline(time.Now().Add(fileIdle)) // a connection gone says so in the write
	return w.ResponseWriter.Write(b)
}

// root is the share's folder of the file link names, opened, and where below it the file really is (rel), links in
// the way followed: nothing when that is outside the folder. The file is opened below root, which holds it there
// also when a part of the way is swapped for a link out between this look and the opening, as someone who may write
// to the share could. The folder is opened before the look, so one swapped itself meanwhile, by someone who may write
// to the folder it is in, changes nothing either: the file comes from the folder that was opened.
func (s *shares) root(link string) (root *os.Root, rel string, ok bool) {
	p, ok := s.file(link)
	if !ok {
		return nil, "", false
	}
	rest, _ := strings.CutPrefix(link, cifs)
	_, rest, _ = strings.Cut(rest, "/")
	share, _, _ := strings.Cut(rest, "/")
	share, _ = url.PathUnescape(share)
	folder := s.folders[strings.ToLower(share)]
	root, err := os.OpenRoot(folder)
	if err != nil {
		return nil, "", false
	}
	// Music by the file it is, too: a link in the share named as music may lead to another of its files.
	if rel, ok = below(folder, p); !ok || audioTypes[strings.ToLower(filepath.Ext(rel))] == "" {
		root.Close()
		return nil, "", false
	}
	return root, rel, true
}

// below is where p really is below folder, links in the way followed, in both: nothing when it is outside it.
func below(folder, p string) (rel string, ok bool) {
	folder, err := filepath.EvalSymlinks(folder)
	if err != nil {
		return "", false
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", false
	}
	rel, err = filepath.Rel(folder, real)
	return rel, err == nil && filepath.IsLocal(rel)
}
