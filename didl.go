package main

import (
	"cmp"
	"context"
	"encoding/xml"
	"io"
	"net/url"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"
)

// maxHz: Sonos plays nothing above 48 kHz over UPnP.
const maxHz = 48000

// A room on its own plays a file at any rate: what is listed for it isn't held to maxHz. The room rides along in the
// request's context, as a listing is read many calls down from where the room is known.
type anyRateKey struct{}

// roomContext is ctx for a request about g.
func roomContext(ctx context.Context, g room) context.Context {
	if !g.Lone {
		return ctx
	}
	return context.WithValue(ctx, anyRateKey{}, true)
}

// anyRate gives es to a room that plays any rate, when ctx is for one: each track in its file's own form, the
// first supported link the server names, with DSD still held back.
func anyRate(ctx context.Context, es []entry) {
	if ctx.Value(anyRateKey{}) == nil {
		return
	}
	for i := range es {
		if e := &es[i]; !e.Container {
			e.Any = true
			if e.Top != nil {
				e.Res = e.Top
			}
		}
	}
}

// loneStream is a file or station link SoPlay can fetch itself, not a speaker's share or service link.
func loneStream(raw string) bool {
	for _, prefix := range []string{"x-rincon-mp3radio://", "aac://"} {
		if rest, ok := strings.CutPrefix(raw, prefix); ok {
			raw = rest
			if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
				raw = "http://" + raw
			}
			break
		}
	}
	if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && u.Hostname() != ""
}

// res is a track's audio as its server offers it; 0 where the server doesn't say. Kbps is its bit rate in kbit/s.
type res struct {
	URL, ProtocolInfo, Duration string
	Hz, Bits, Kbps              int
}

// kbps is a res's bitrate attribute, which counts bytes a second, in kbit/s; 0 for none, and for a number larger
// than the attribute holds (32 bits), which would come out as another rate.
func kbps(bytes string) int {
	n, err := strconv.ParseUint(bytes, 10, 32)
	if err != nil {
		return 0
	}
	return int((n*8 + 500) / 1000)
}

// codec is the format's name by the protocolInfo's MIME type, as FLAC or MP3.
func (r res) codec() string {
	scheme, typ, ok := protocolType(r.ProtocolInfo)
	mime := ""
	if ok {
		_, sub, _ := strings.Cut(typ, "/")
		mime = strings.ToLower(strings.TrimPrefix(sub, "x-"))
		if typ == "*" {
			mime = "*"
		}
	}
	switch mime {
	case "spotify": // Spotify played from the Sonos app: names the service, not a format
		return ""
	case "mpeg", "mp3":
		return "MP3"
	case "mp4", "m4a":
		return "M4A"
	case "wav", "wave":
		return "WAV"
	case "l16", "l24":
		return "LPCM"
	case "octet-stream": // a stream that names no type: no format to show
		return ""
	case "*": // a radio stream's says only *, as x-rincon-mp3radio:*:*:*: its scheme tells, or nothing does
		switch {
		case strings.Contains(scheme, "mp3"):
			return "MP3"
		case strings.Contains(scheme, "aac"):
			return "AAC"
		}
		return ""
	}
	return strings.ToUpper(mime)
}

// protocolType is a protocolInfo's first part, its protocol, and its third, the MIME type ("http-get:*:audio/flac:*");
// ok is false where it has no third.
func protocolType(info string) (protocol, typ string, ok bool) {
	protocol, rest, _ := strings.Cut(info, ":")
	if _, rest, ok = strings.Cut(rest, ":"); !ok {
		return protocol, "", false
	}
	typ, _, _ = strings.Cut(rest, ":")
	return protocol, typ, true
}

// lossless: the music reaches the speaker as it was recorded: a lossless codec, or a stream that says so (quality).
// An M4A may hold ALAC or AAC, so it doesn't count.
func (r res) lossless(quality string) bool {
	if quality != "" {
		return quality == "Lossless"
	}
	switch r.codec() {
	case "FLAC", "ALAC", "WAV", "LPCM", "AIFF":
		return true
	}
	return false
}

// lossy is whether the format is never lossless, by its stream's quality or its codec's name. M4A, Ogg and WMA are
// files that hold either kind, and a type Deck has no name for may be lossless: none of them is lossy here.
func (r res) lossy(quality string) bool {
	if quality != "" {
		return quality != "Lossless"
	}
	switch r.codec() {
	case "MP3", "AAC", "AACP", "VORBIS", "OPUS":
		return true
	}
	return false
}

// format is "FLAC 44.1 kHz 16-bit", as far as the server tells; a stream's quality ("Lossless") follows the codec.
// Music that isn't lossless has its bit rate, where the server tells it, and no depth, which is only what its decoder
// puts out: "MP3 320 kb/s 44.1 kHz", as a radio station's, or "MP3 44.1 kHz" without a bit rate.
func (r res) format(quality string) string {
	parts := append(make([]string, 0, 5), r.codec(), quality) // the most it has: on the stack, not grown
	rated := r.Kbps > 0 && !r.lossless(quality)
	if rated {
		parts = append(parts, strconv.Itoa(r.Kbps)+" kb/s")
	}
	switch {
	case r.Hz >= 1_000_000: // DSD
		parts = append(parts, strconv.FormatFloat(float64(r.Hz)/1e6, 'f', 1, 64)+" MHz")
	case r.Hz > 0:
		parts = append(parts, khz(r.Hz))
	}
	if r.Bits > 0 && !rated && !r.lossy(quality) {
		parts = append(parts, strconv.Itoa(r.Bits)+"-bit")
	}
	return join(" ", parts...)
}

// khz is a sample rate as every screen shows it: "44.1 kHz", "96 kHz", "22.05 kHz".
func khz(hz int) string {
	if hz%1000 == 0 {
		return strconv.Itoa(hz/1000) + " kHz"
	}
	return strconv.FormatFloat(float64(hz)/1000, 'f', -1, 64) + " kHz"
}

// join joins the parts that aren't empty.
func join(sep string, parts ...string) string {
	n := 0
	for _, p := range parts {
		if p != "" {
			n += len(p) + len(sep)
		}
	}
	var b strings.Builder
	b.Grow(n) // once, not at each part
	for _, p := range parts {
		if p == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString(sep)
		}
		b.WriteString(p)
	}
	return b.String()
}

// entry is a container or track from a Browse. Res is the first resource Sonos can play, else the first; Top is the
// first non-DSD link a lone room can fetch, whatever its rate (Any, set by anyRate); Fav is
// set for a Sonos favorite. File is the title as the server gave it when it's the file's name, which Title shows as a
// name (fileTitle); a speaker gets it back as it was.
type entry struct {
	ID, Parent, Title, Class string
	File                     string
	Container                bool
	Artist, Album            string
	Art, Thumb               string // the largest cover, and the one for a tile; "" for none
	Count                    int    // a container's children, or -1
	Res, Top                 *res
	Any                      bool
	Fav                      *favorite
	Track, Disc              int  // its number on its album and its disc's, from the file's tags; 0 for none
	At                       int  // the place in its level of a track to play, what can't play counted too (addPlayable)
	SonosOnly                bool // a favorite only a Sonos room plays, listed for a room on its own: shown, not played
}

// favorite is what plays a Sonos favorite: its URI and description. A shortcut, to a page in a music service, has
// no URI: it can't be played over UPnP. Its protocol and cover as saved, to save it again (localfav.go).
type favorite struct{ URI, Meta, Protocol, Art string }

// whole: the favorite is an album or a playlist by its description (its class), whatever its link: a music library's
// playlist file (x-file-cifs://…/name.m3u) too, which a speaker given it to play steps through with its queue empty.
func (f favorite) whole() bool {
	c := f.class()
	return strings.HasPrefix(c, "object.container.album") || strings.HasPrefix(c, "object.container.playlistContainer")
}

// song: the favorite is a single track by its description, not a station.
func (f favorite) song() bool {
	return strings.HasPrefix(f.class(), "object.item.audioItem.musicTrack")
}

// class is what the favorite is, by its description; "" when it doesn't say.
func (f favorite) class() string {
	_, c, _ := strings.Cut(f.Meta, "<upnp:class>")
	c, _, _ = strings.Cut(c, "<")
	return strings.TrimSpace(c)
}

// A favorite plays its own URI, not another resource its saved metadata may also name.
func (f favorite) dsd() bool {
	if (res{URL: f.URI}).dsd() {
		return true
	}
	if f.URI == "" || !plainText(f.Meta) {
		return false
	}
	var md struct {
		Resources []struct {
			URL      string `xml:",chardata"`
			Protocol string `xml:"protocolInfo,attr"`
			Rate     string `xml:"sampleFrequency,attr"`
		} `xml:"item>res"`
	}
	if err := xml.Unmarshal([]byte(f.Meta), &md); err != nil {
		return false
	}
	uri := strings.ReplaceAll(f.URI, "%20", " ")
	for _, r := range md.Resources {
		if strings.ReplaceAll(strings.TrimSpace(r.URL), "%20", " ") == uri {
			hz, _ := strconv.Atoi(r.Rate)
			if (res{URL: f.URI, ProtocolInfo: r.Protocol, Hz: hz}).dsd() {
				return true
			}
		}
	}
	return false
}

// Acts: the ⋮ menu's queue choices apply: an album or a playlist, or a track that plays; not a favorite.
func (e entry) Acts() bool {
	if e.Fav != nil {
		return false
	}
	if e.Container {
		return strings.HasPrefix(e.Class, "object.container.album") || strings.HasPrefix(e.Class, "object.container.playlistContainer")
	}
	return e.Playable()
}

// Playable: the room can play it. A Sonos room, what it takes (maxHz); a room on its own, a file at any rate, but no DSD.
func (e entry) Playable() bool {
	if e.Fav != nil {
		return e.Fav.URI != "" && (!e.Any || !e.dsd())
	}
	if e.Res == nil || e.Res.URL == "" {
		return false
	}
	if e.Any {
		return !e.dsd()
	}
	return e.Res.Hz <= maxHz
}

// fits is Playable and TooHigh at once, for a page's rows: a room on its own's DSD check, which for a favorite reads
// its saved metadata, made once.
func (e entry) fits() (playable, tooHigh bool) {
	if !e.Any || e.Container {
		return e.Playable(), e.TooHigh()
	}
	d := e.dsd()
	if e.Fav != nil {
		return e.Fav.URI != "" && !d, d
	}
	return e.Res != nil && e.Res.URL != "" && !d, d
}

// dsd: a DSD file (DSF or DFF), by its rate (1 MHz and up), its MIME type or its file's extension. Android has no
// reader for it, so a room on its own (SoPlay) can't play it.
func (e entry) dsd() bool {
	if e.Container {
		return false
	}
	if e.Fav != nil {
		return e.Fav.dsd()
	}
	return e.Res != nil && e.Res.dsd()
}

func (r res) dsd() bool {
	if r.Hz >= 1_000_000 {
		return true
	}
	if _, typ, ok := protocolType(r.ProtocolInfo); ok {
		m := strings.ToLower(typ)
		if strings.Contains(m, "dsf") || strings.Contains(m, "dff") || strings.Contains(m, "dsd") {
			return true
		}
	}
	u := strings.ToLower(r.URL)
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		u = u[:i]
	}
	return strings.HasSuffix(u, ".dsf") || strings.HasSuffix(u, ".dff")
}

// Detail is a row's line under its title: the artist, or a container's size, or for a track also its format and
// length; a music service's track has no format, as which one comes is settled as it plays (serviceFormatless).
func (e entry) Detail() string {
	if e.Container {
		switch {
		case e.Artist != "":
			return e.Artist
		case e.Count < 0:
			return ""
		case strings.HasPrefix(e.Class, "object.container.album"):
			return plural(e.Count, "track", "tracks")
		}
		return plural(e.Count, "item", "items")
	}
	if e.Res == nil {
		return e.Artist
	}
	length := ""
	if s := seconds(e.Res.Duration); s > 0 {
		length = clock(s)
	}
	format := ""
	if !serviceFormatless(e.Res) {
		format = e.Res.format("")
	}
	return join(" · ", e.Artist, length, format)
}

// TooHigh: a track above what Sonos plays over UPnP (48 kHz), listed for a room held to that. Its format is why it
// can't play, so a row shows it in the warning color.
func (e entry) TooHigh() bool {
	if e.Container {
		return false
	}
	if e.Any { // a room on its own plays any rate: only DSD is more than it takes
		return e.dsd()
	}
	if e.Fav != nil || e.Res == nil {
		return false
	}
	return e.Res.Hz > maxHz
}

// around is an unsupported track's detail line in two parts, the format apart, last: "Artist · 5:40 · ", the format.
type around struct{ Before, Format string }

func (e entry) Around() around {
	a := around{}
	length := ""
	if e.Res != nil {
		a.Format = e.Res.format("")
		if s := seconds(e.Res.Duration); s > 0 {
			length = clock(s)
		}
	}
	a.Format = cmp.Or(a.Format, "DSD")
	if before := join(" · ", e.Artist, length); before != "" {
		a.Before = before + " · "
	}
	return a
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return num(n) + " " + many
}

// coverSize is a cover's size class by its DLNA profile, as a server labels each size it offers: JPEG_TN, the
// thumbnail, up to JPEG_LRG; 0 without a label.
func coverSize(profile string) int {
	switch profile[strings.LastIndexByte(profile, '_')+1:] {
	case "TN":
		return 1
	case "SM":
		return 2
	case "MED":
		return 3
	case "LRG":
		return 4
	}
	return 0
}

// tileRank orders the sizes for a tile, best first: the small one (up to 640 px), then medium, large, the
// thumbnail (160 px, blurred at twice its size), and last one without a label.
var tileRank = [5]int{0: 1, 1: 2, 2: 5, 3: 4, 4: 3}

// parseDIDL reads the entries of a DIDL-Lite document. check vets every cover and track URL; a refused track URL
// keeps the track's format and length but makes it unplayable. A cover check refuses is kept when it is a music
// service's, on its image servers (internetURL), as a room on a phone or tablet holds a Qobuz track's: /art fetches
// those.
func parseDIDL(doc string, check func(string) string) []entry {
	if strings.TrimSpace(doc) == "" {
		return nil
	}
	var out []entry
	var e entry
	var first, playable, top *res
	size, tile := -1, -1
	var creator string
	d := newXML(strings.NewReader(doc))
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return out // what came before a fault, as far as it went
		}
		switch t := tok.(type) {
		case xml.EndElement:
			if t.Name.Local == "item" || t.Name.Local == "container" {
				e.Artist = cmp.Or(e.Artist, creator)
				e.Res, e.Top = playable, top
				if e.Res == nil {
					e.Res = first
				}
				addr := "" // a track's file, a Sonos playlist's own (its id: S://host/share/…/name.m3u)
				if e.Res != nil {
					addr = e.Res.URL
				} else if strings.Contains(e.ID, "://") {
					addr = e.ID
				}
				if s := fileTitle(e.Title, addr); s != e.Title {
					e.File, e.Title = e.Title, s
				}
				if out = append(out, e); len(out) == pageSize { // no Browse asks for more
					return out
				}
			}
		case xml.StartElement:
			switch name := t.Name.Local; name {
			case "item", "container":
				e = entry{ID: attr(t, "id"), Parent: attr(t, "parentID"), Container: name == "container", Count: -1}
				if n, err := strconv.Atoi(attr(t, "childCount")); err == nil {
					e.Count = n
				}
				first, playable, top, size, tile, creator = nil, nil, nil, -1, -1, ""
			case "title":
				e.Title = label(d)
			case "class":
				e.Class = text(d)
			case "artist": // album artist and composer come with a role; the plain one is the performer
				if hasRole := attr(t, "role") != ""; !hasRole && e.Artist == "" {
					e.Artist = label(d)
				}
			case "creator":
				creator = label(d)
			case "album":
				e.Album = label(d)
			case "originalTrackNumber":
				if n, err := strconv.Atoi(strings.TrimSpace(text(d))); err == nil && n >= 1 && n <= 999 {
					e.Track = n
				}
			case "originalDiscNumber":
				if n, err := strconv.Atoi(strings.TrimSpace(text(d))); err == nil && n >= 1 && n <= 99 {
					e.Disc = n
				}
			case "albumArtURI":
				k := coverSize(attr(t, "profileID"))
				raw := strings.TrimSpace(text(d))
				u := check(raw)
				if _, ok := internetURL(raw); ok && u == "" { // a music service's cover, from its own image servers
					u = raw
				}
				if u == "" {
					continue
				}
				if k > size {
					e.Art, size = u, k
				}
				if r := tileRank[k]; r > tile {
					e.Thumb, tile = u, r
				}
			case "res":
				if playable != nil && top != nil {
					continue
				}
				hz, _ := strconv.Atoi(attr(t, "sampleFrequency"))
				bits, _ := strconv.Atoi(attr(t, "bitsPerSample"))
				r := &res{URL: check(strings.TrimSpace(text(d))), ProtocolInfo: attr(t, "protocolInfo"),
					Duration: attr(t, "duration"), Hz: hz, Bits: bits, Kbps: kbps(attr(t, "bitrate"))}
				if first == nil {
					first = r
				}
				if playable == nil && r.URL != "" && hz <= maxHz { // one whose link was refused leaves room for the next
					playable = r
				}
				if top == nil && loneStream(r.URL) && !r.dsd() {
					top = r
				}
			}
		}
	}
	return out
}

// fileTitle: a title that is no more than its file's name, the last part of its address (addr) with or without the
// extension, as a server gives a file without a title tag, as a name: without the extension, spaces for its
// underscores. Any other title is as it is. Only an audio file's or a playlist's extension goes (mediaExts,
// listExts), so "Episode_5.1" keeps its ".1"; an address without a path, as a host's name alone, has no file.
func fileTitle(title, addr string) string {
	u, err := url.Parse(addr)
	if title == "" || err != nil || u.Host == "" || u.Path == "" || strings.HasSuffix(u.Path, "/") {
		return title
	}
	file := path.Base(u.Path)
	ext := path.Ext(file)
	if !mediaExts[strings.ToLower(ext)] && !listExts[strings.ToLower(ext)] {
		ext = ""
	}
	stem := strings.TrimSuffix(file, ext)
	if title != file && title != stem {
		return title
	}
	return cmp.Or(strings.Join(strings.Fields(strings.ReplaceAll(stem, "_", " ")), " "), title)
}

// mediaExts are the audio files' extensions fileTitle takes off, with the playlists' (listExts).
var mediaExts = map[string]bool{
	".aac": true, ".aif": true, ".aifc": true, ".aiff": true, ".alac": true, ".ape": true, ".dff": true, ".dsf": true,
	".flac": true, ".m4a": true, ".m4b": true, ".mp2": true, ".mp3": true, ".mp4": true, ".mpc": true, ".oga": true,
	".ogg": true, ".opus": true, ".wav": true, ".wma": true, ".wv": true,
}

// listExts are the playlists' extensions: a playlist file's, as the Music library's.
var listExts = map[string]bool{".asx": true, ".m3u": true, ".m3u8": true, ".pls": true, ".wpl": true, ".xspf": true}

// text is the text of the element just entered, or "" for one with elements inside.
func text(d *xmlDoc) string {
	s, _ := elementText(d)
	return s
}

// maxLabel is the most of a title, an artist, an album or a device's name kept: no real one is a tenth of it.
const maxLabel = 1 << 10

// label is text cut to maxLabel, at a character's start: what a page shows, and the trail remembers.
func label(d *xmlDoc) string { return short(text(d)) }

// short is s cut to maxLabel, with none of the rest kept in memory.
func short(s string) string {
	if len(s) > maxLabel {
		i := maxLabel
		for !utf8.RuneStart(s[i]) {
			i--
		}
		s = strings.Clone(s[:i])
	}
	return s
}

// onHost is a check for parseDIDL that keeps http URLs on ip alone, at any port: a server's own files and covers
// (MinimServer describes itself on one port and serves its files on another).
func onHost(ip string) func(string) string {
	return func(raw string) string {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "http" || u.Hostname() != ip {
			return ""
		}
		return u.String()
	}
}

// onLibrary is the music library's check: its tracks and imported playlists are SMB links (x-file-cifs), and its
// albums the speaker's own (x-rincon-playlist), which only a speaker opens; its covers are links on the player at
// control, often relative.
func onLibrary(control string) func(string) string {
	base, err := url.Parse(control)
	if err != nil {
		return func(string) string { return "" }
	}
	return func(raw string) string {
		if strings.HasPrefix(raw, "x-file-cifs://") || strings.HasPrefix(raw, "x-rincon-playlist:") {
			return raw
		}
		return onDevice(base, raw)
	}
}

// parseFavorites reads the Sonos favorites (FV:2) from the player at control: each by its title, with its service
// ("90s90s Radio") where the artist goes. The cover is the favorite's, on the player, on a device known has (a
// server's track, a library track saved on another player) or on a music service's image servers (internetHosts);
// else the player's copy for the favorite's link.
func parseFavorites(doc, control string, known func(host string) bool) []entry {
	base, err := url.Parse(control)
	if err != nil || strings.TrimSpace(doc) == "" {
		return nil
	}
	var out []entry
	var e entry
	var typ, uri, meta, proto, art string
	d := newXML(strings.NewReader(doc))
	for {
		tok, err := d.Token()
		if err != nil {
			return out
		}
		switch t := tok.(type) {
		case xml.EndElement:
			if t.Name.Local == "item" {
				if typ == "shortcut" {
					uri = ""
				}
				if e.Art == "" && uri != "" {
					e.Art = coverCopy(base.Host, uri)
				}
				e.Thumb = e.Art
				e.Fav = &favorite{URI: uri, Meta: meta, Protocol: proto, Art: art}
				if out = append(out, e); len(out) == pageSize {
					return out
				}
			}
		case xml.StartElement:
			switch t.Name.Local {
			case "item":
				e = entry{ID: attr(t, "id"), Parent: attr(t, "parentID"), Class: "object.item.sonos-favorite", Count: -1}
				typ, uri, meta, proto, art = "", "", "", "", ""
			case "title":
				e.Title = label(d)
			case "type":
				typ = text(d)
			case "description":
				e.Artist = label(d)
			case "res":
				proto = attr(t, "protocolInfo")
				uri = strings.TrimSpace(text(d))
			case "resMD": // DIDL-Lite of its own, as text: the speaker takes it back as it is
				meta = text(d)
			case "albumArtURI":
				raw := strings.TrimSpace(text(d))
				if art == "" {
					art = raw
				}
				if e.Art != "" {
					continue
				}
				if u := onDevice(base, raw); u != "" {
					e.Art = u
				} else if u, err := url.Parse(raw); err == nil && u.Scheme == "http" && known(u.Host) {
					e.Art = u.String()
				} else if u, ok := internetURL(raw); ok {
					e.Art = u.String()
				}
			}
		}
	}
}

// coverCopy is the player at host's own copy of the cover for uri: the player fetches it, so Deck stays on the LAN.
func coverCopy(host, uri string) string {
	return "http://" + host + "/getaa?s=1&u=" + url.QueryEscape(uri)
}
