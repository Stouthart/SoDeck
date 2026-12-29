package main

import (
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"hash/fnv"
	"io"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// seconds reads UPnP's "H:MM:SS(.fff)"; 0 for anything else, as NOT_IMPLEMENTED.
func seconds(t string) int {
	s, _ := parseUPnPTime(t)
	return s
}

// parseUPnPTime reads UPnP's "H:MM:SS(.fff)" in seconds; false for anything else.
func parseUPnPTime(t string) (int, bool) {
	t, _, _ = strings.Cut(t, ".")
	hh, rest, _ := strings.Cut(t, ":")
	mm, ss, _ := strings.Cut(rest, ":")
	h, err1 := strconv.Atoi(hh)
	m, err2 := strconv.Atoi(mm)
	s, err3 := strconv.Atoi(ss) // none, or one with another colon in it, is no number
	if err1 != nil || err2 != nil || err3 != nil || h < 0 || m < 0 || m > 59 || s < 0 || s > 59 || h > 596522 {
		return 0, false
	}
	return h*3600 + m*60 + s, true
}

// clock is "1:46" or "1:02:03".
func clock(s int) string {
	pad := func(n int) string {
		if n < 10 {
			return "0" + strconv.Itoa(n)
		}
		return strconv.Itoa(n)
	}
	if s >= 3600 {
		return strconv.Itoa(s/3600) + ":" + pad(s/60%60) + ":" + pad(s%60)
	}
	return strconv.Itoa(s/60) + ":" + pad(s%60)
}

// source is where a room's music comes from, by the URI of what plays, in the Sonos app's terms.
type source int

const (
	srcOther source = iota
	srcHDMI
	srcSPDIF
	srcTV
	srcSpotify
	srcAirPlay
	srcLibrary
	srcLineIn
	srcSonosRadio
	srcRadio
	srcServer
)

// sidOf is the first sid= parameter of uri (after a ? or an &) that is one to five digits, up to the next & or the
// end; "" for none.
func sidOf(uri string) string {
	for at := 0; ; {
		i := strings.Index(uri[at:], "sid=")
		if i < 0 {
			return ""
		}
		i += at
		at = i + len("sid=")
		if i == 0 || uri[i-1] != '?' && uri[i-1] != '&' {
			continue
		}
		end := at
		for end < len(uri) && end-at <= 5 && '0' <= uri[end] && uri[end] <= '9' {
			end++
		}
		if n := end - at; n >= 1 && n <= 5 && (end == len(uri) || uri[end] == '&') {
			return uri[at:end]
		}
	}
}

// serviceID is the number of the music service uri comes from, as 31 for Qobuz in x-sonos-http:…?sid=31; "" for none.
func serviceID(uri string) string {
	if !strings.HasPrefix(uri, "x-sonos") {
		return ""
	}
	sid := sidOf(uri)
	if strings.Trim(sid, "0") == "" {
		return ""
	}
	return sid
}

// sourceOf is uri's source. The TV's input by the soundbar's model: Beam, Arc and Amp connect by HDMI, Ray, Playbar
// and Playbase optically.
func sourceOf(uri, model string) source {
	m := strings.ToLower(model)
	has := func(prefixes ...string) bool {
		for _, p := range prefixes {
			if strings.HasPrefix(uri, p) {
				return true
			}
		}
		return false
	}
	switch {
	case has("x-sonos-htastream:"):
		switch {
		case strings.Contains(m, "beam") || strings.Contains(m, "arc") || strings.Contains(m, "amp"):
			return srcHDMI
		case strings.Contains(m, "ray") || strings.Contains(m, "playbar") || strings.Contains(m, "playbase"):
			return srcSPDIF
		}
		return srcTV
	case has("x-sonos-vli:"): // a service streaming to the speaker itself: x-sonos-vli:<player>:2,spotify:<session>
		_, after, _ := strings.Cut(uri, ",")
		name, _, _ := strings.Cut(after, ":")
		switch name {
		case "spotify":
			return srcSpotify
		case "airplay":
			return srcAirPlay
		}
		return srcOther
	case has("x-sonos-spotify:"):
		return srcSpotify
	case serviceID(uri) == "303": // Sonos's own radio: its stations and the tracks they play
		return srcSonosRadio
	case has("x-file-cifs:"):
		return srcLibrary
	case has("x-rincon-stream:"):
		return srcLineIn
	case has("x-rincon-mp3radio:", "x-sonosapi-stream:", "x-sonosapi-radio:", "x-sonosapi-hls:", "aac:"):
		return srcRadio
	case has("http://"):
		return srcServer
	}
	return srcOther
}

// track is the playing track, from its TrackMetaData; uri is its own, protocol its protocolInfo, hz its rate as the
// details give it (0: none, as for a track from a service's queue).
type track struct {
	Title, Artist, Album, Art, Format, URI, Protocol string
	Lossless                                         bool
	Told                                             bool // the speaker said some of its quality: rate, a lossless depth or lossless
	Hz, Kbps                                         int
}

// parseTrack reads TrackMetaData; ok is false for none.
func parseTrack(didl string) (track, bool) {
	if strings.TrimSpace(didl) == "" || didl == "NOT_IMPLEMENTED" || !plainText(didl) {
		return track{}, false
	}
	var t track
	var stream, info, quality string
	var hz, bits, rate int
	d := newXML(strings.NewReader(didl))
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return track{}, false
		}
		e, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch e.Name.Local {
		case "title":
			t.Title = label(d)
		case "creator":
			t.Artist = label(d)
		case "album":
			t.Album = label(d)
		case "albumArtURI":
			t.Art = strings.TrimSpace(text(d))
		case "streamContent": // a station's "Artist - Title"; the speaker's own state while it connects is none
			if s := text(d); !strings.HasPrefix(s, "ZPSTR_") {
				stream = s
			}
		case "res":
			info = attr(e, "protocolInfo")
			if n, err := strconv.Atoi(attr(e, "sampleFrequency")); err == nil {
				hz = n
			}
			if n, err := strconv.Atoi(attr(e, "bitsPerSample")); err == nil {
				bits = n
			}
			rate = kbps(attr(e, "bitrate"))
			t.URI = strings.TrimSpace(text(d))
		case "streamInfo": // Sonos's own, as for Spotify: "bd:16,sr:44100,c:0,l:1,d:0"; l is lossless
			for kv := range strings.SplitSeq(text(d), ",") {
				k, v, _ := strings.Cut(kv, ":")
				n, err := strconv.Atoi(v)
				if err != nil {
					continue
				}
				switch {
				case k == "sr" && hz == 0:
					hz = n
				case k == "bd" && bits == 0:
					bits = n
				case k == "l":
					quality = map[bool]string{true: "Lossless", false: "Lossy"}[n == 1]
				}
			}
		}
	}
	r := res{ProtocolInfo: info, Hz: hz, Bits: bits, Kbps: rate}
	t.Protocol, t.Hz, t.Kbps = info, hz, rate
	t.Told = hz > 0 || bits > 0 && !r.lossy(quality) || quality != ""
	t.Format, t.Lossless = r.format(quality), r.lossless(quality)
	// A stream's own title is often its station's, else its link's file name: not a name to show.
	if linkTitle(t.Title, t.URI) {
		t.Title = ""
	}
	if stream != "" {
		t.Artist, t.Title = t.Title, stream
		return t, true
	}
	return t, t.Title != ""
}

// linkTitle: a radio stream's title is no more than its link's file name.
func linkTitle(title, uri string) bool {
	if s := sourceOf(uri, ""); s != srcRadio && s != srcSonosRadio {
		return false
	}
	file, _, _ := strings.Cut(uri, "?")
	file = file[strings.LastIndexByte(file, '/')+1:]
	t, _, _ := strings.Cut(title, "?")
	return file != "" && t == file
}

// station is the radio station a room plays: a stream's own track info may have neither its name nor its logo.
type station struct{ Name, Art, URI string }

// nowPlaying is what a room or group plays, as the player bar and Now Playing show it.
type nowPlaying struct {
	Room            string
	Failed          bool  // the room didn't answer
	err             error // why not, for the household's own count (heard)
	Playing         bool
	Starting        bool // still opening the track (TRANSITIONING): playing, but not moving yet
	Title, By       string
	Album           string
	Cover           string // a device URL, through /art
	Source, Format  string
	Badge           string // the source's icon on the cover: an icon's name, or "" for none (badgeOf, household.source)
	BadgeArt        string // in its place, a music server's own logo: a device URL, through /art
	sid             string // a music service's number, which the household names (household.source)
	server          string // a music server's address, "ip:port", whose name and logo it has (household.source)
	Lossless        bool
	Output          string // a room on its own: what its output does with what plays (loneOutput)
	OutputWarn      bool   // and that it resamples
	OutputName      string // and the name Android has for what it plays to; "" where it tells none
	OutputDry       string // and how many times it ran out of sound in this track, "2 underruns"; "" for none (loneDry)
	PlayFailed      bool   // a room on its own couldn't play its track: Format says so (loneFailed), in the warning color
	Elapsed, Length int
	Ms              int    // the place to the millisecond, as the speaker's newer API tells it (apiPosition); -1 where it doesn't
	Index           int    // its place in the queue, from 1
	Key             string // the track in short (trackKeys), by which a list of tracks knows it; "" for none
	Sleep           int    // the sleep timer's minutes to go, a started one counted (full); 0 for none, -1 unread
	Volume          int    // -1 when unknown
	Muted           bool   //
	Mode            mode   // the play mode, read for Now Playing alone (full)
	HasMode         bool
	Can             can       // what the speaker takes now (full); all, when not read
	StopOnly        bool      // what plays stops rather than pauses: it takes Stop but not Pause (full)
	Heart           string    // "on" for a favorite, "off" for what could be one, "" for neither (see heart)
	item            playing   // to save it as a favorite
	pending         bool      // the track's quality or the station's format is still to come: a later read has it
	began           time.Time // when a watcher's read of it began (shared)
}

// can is what the player's buttons may do now, as the speaker allows it (GetCurrentTransportActions): Play/Pause,
// Previous, Next, seeking (the bar, Quick skip), and the play mode (Shuffle, Repeat), which is the queue's alone.
type can struct {
	Toggle bool `json:"toggle"`
	Prev   bool `json:"prev"`
	Next   bool `json:"next"`
	Seek   bool `json:"seek"`
	Mode   bool `json:"mode"`
}

var canAll = can{true, true, true, true, true}

// stopOnly: a stream that takes Stop but not Pause, which Play/Pause stops.
func stopOnly(acts map[string]bool) bool { return acts["Stop"] && !acts["Pause"] }

// transportActions are the actions the speaker takes now, such as Play, Pause, Next, X_DLNA_SeekTime: the TV input
// takes Set and Play alone. A list with none (empty, or commas alone) says nothing: an error, as one not read.
func transportActions(ctx context.Context, g room) (map[string]bool, error) {
	out, err := avt(ctx, g.Host, "GetCurrentTransportActions", "", "Actions")
	if err != nil {
		return nil, err
	}
	acts := map[string]bool{}
	for a := range strings.SplitSeq(out[0], ",") {
		if a = strings.TrimSpace(a); a != "" {
			acts[a] = true
		}
	}
	if len(acts) == 0 {
		return nil, errors.New("no transport actions")
	}
	return acts, nil
}

// stations keeps each stream's station, read once per stream link: maxStations at most, past which they're all
// forgotten and read again as they play.
var stations = struct {
	sync.Mutex
	of map[string]station // by the stream's uri
}{of: map[string]station{}}

const maxStations = 256

// stationOf is the station kept for uri; keepStation keeps one.
func stationOf(uri string) (station, bool) {
	stations.Lock()
	defer stations.Unlock()
	st, ok := stations.of[uri]
	return st, ok
}

func keepStation(uri string, st station) {
	stations.Lock()
	defer stations.Unlock()
	if len(stations.of) >= maxStations {
		clear(stations.of)
	}
	stations.of[uri] = st
}

// slowAge: a watcher asks a room's play mode, transport actions and sleep timer again after this, when nothing called
// for it sooner.
const slowAge = 30 * time.Second

// slow keeps a room's play mode, transport actions and sleep timer between a watcher's reads (live.go), for the
// coordinator they were read from: another one, as after a regrouping, starts anew. The mode and the actions change
// with the track, the play state or a change made from Deck, seldom otherwise, so they're asked again only then (a
// new key, or the watcher starting anew), or slowAge later; one that failed isn't kept: it's asked again at the next
// read. The timer is the coordinator's whatever plays: asked again slowAge later and counted down between reads from
// when it was read. One read that fails leaves it counting, and the next read asks again; when that fails too it's
// unread (-1), asked again slowAge later, so a speaker that doesn't tell isn't asked at every read.
type slow struct {
	coordinator    [2]string // room ID and host
	key            string    // the play state, the place in the queue and the track they were read for
	modeAt, actsAt time.Time
	sleepAsked     time.Time // when the timer was last asked
	sleepAt        time.Time // when sleep was read
	mode           mode
	acts           map[string]bool
	sleep          int  // the timer's seconds to go at sleepAt; -1 unread
	sleepMissed    bool // the last ask failed, what was read before still counting: the next read asks again
}

// read gives now its play mode and its sleep timer, and returns the transport actions (nil: unread), kept or asked.
func (k *slow) read(ctx context.Context, g room, key string, now *nowPlaying) map[string]bool {
	if coordinator := [2]string{g.ID, g.Host}; coordinator != k.coordinator {
		*k = slow{coordinator: coordinator, key: key}
	} else if key != k.key {
		k.key, k.modeAt, k.actsAt = key, time.Time{}, time.Time{}
	}
	t := time.Now()
	var wg sync.WaitGroup
	if t.Sub(k.modeAt) >= slowAge {
		wg.Go(func() {
			m, err := readMode(ctx, g) // the TV or line-in may not answer it
			if k.mode, k.modeAt = m, t; err != nil {
				k.modeAt = time.Time{}
			}
		})
	}
	if t.Sub(k.actsAt) >= slowAge {
		wg.Go(func() {
			a, err := transportActions(ctx, g)
			if k.acts, k.actsAt = a, t; err != nil {
				k.actsAt = time.Time{}
			}
		})
	}
	if k.sleepMissed || t.Sub(k.sleepAsked) >= slowAge {
		wg.Go(func() {
			s := sleepLeft(ctx, g)
			k.sleepAsked = t
			switch {
			case s >= 0:
				k.sleep, k.sleepAt, k.sleepMissed = s, t, false
			case k.sleep >= 0 && !k.sleepAt.IsZero() && !k.sleepMissed:
				k.sleepMissed = true
			default:
				k.sleep, k.sleepAt, k.sleepMissed = -1, t, false
			}
		})
	}
	wg.Wait()
	now.Mode, now.HasMode = k.mode, !k.modeAt.IsZero()
	now.Sleep = sleepRemaining(k.sleep, t.Sub(k.sleepAt))
	return k.acts
}

// readNow asks g's coordinator what plays: the play state and the position side by side, then a radio stream's
// station once per stream. names are the servers' names by address, for the source line; model is the room's.
// kept, a watcher's, spares it the play mode and the transport actions while they hold; nil: asked with the rest.
func readNow(ctx context.Context, g room, names map[string]string, model string, full bool, kept *slow) nowPlaying {
	now := nowPlaying{Room: g.Name, Can: canAll, Sleep: -1, Ms: -1}
	var state, status string
	var stateErr error
	var acts map[string]bool
	var wg sync.WaitGroup
	wg.Go(func() { state, status, stateErr = transportInfo(ctx, g) })
	wg.Go(func() { now.Volume = volume(ctx, g) })
	wg.Go(func() { now.Muted = muted(ctx, g) })
	var ms int
	var msItem string
	var msOK bool
	if !g.Lone && kept != nil { // a Sonos room's, for its stream (a page shows whole seconds): to the millisecond
		wg.Go(func() { ms, msItem, msOK = apiPosition(ctx, g.Host) })
	}
	if kept == nil { // for the mini player's buttons too: right from the start, not once the stream tells
		wg.Go(func() { acts, _ = transportActions(ctx, g) }) // unread: every button
	}
	if full && kept == nil {
		wg.Go(func() { // the TV or line-in may not answer it: the rest still shows
			m, err := readMode(ctx, g)
			now.Mode, now.HasMode = m, err == nil
		})
		wg.Go(func() { now.Sleep = sleepRemaining(sleepLeft(ctx, g), 0) })
	}
	// The last five are a room on its own's: what its output does with what plays. A speaker tells none of them.
	pos, err := avt(ctx, g.Host, "GetPositionInfo", "", "Track", "TrackMetaData", "TrackDuration", "RelTime", "TrackURI",
		"X_SourceRate", "X_OutputRate", "X_OutputDirect", "X_Underruns", "X_OutputName")
	wg.Wait()
	if err != nil || stateErr != nil {
		now.Failed, now.err = true, cmp.Or(stateErr, err)
		return now
	}
	if full && kept != nil {
		acts = kept.read(ctx, g, state+"\x00"+pos[0]+"\x00"+pos[4], &now)
	}
	now.Playing, now.Starting = state == "PLAYING" || state == "TRANSITIONING", state == "TRANSITIONING"
	now.Index, _ = strconv.Atoi(pos[0])
	now.Elapsed, now.Length = seconds(pos[3]), seconds(pos[2])
	uri := pos[4]
	link, own := shareLink(uri) // a room on its own plays by Deck's own address what a speaker opens by its link
	if !own {
		link = uri
	}
	kind := sourceOf(link, model)
	if !fromQueue(kind, uri) {
		now.Index = 0 // its place in the queue says nothing: the queue's page marks none
	}
	// The exact place, where it's the same track's (its queue item) and agrees with the whole seconds, as the two are
	// read side by side: a skip between them leaves the whole seconds alone.
	if d := ms - now.Elapsed*1000; msOK && (now.Index == 0 || msItem == strconv.Itoa(now.Index)) && d > -1000 && d < 2000 {
		now.Ms = ms
	}
	t, hasTrack := parseTrack(pos[1])
	// A track from a service's queue (Spotify's, Qobuz's) or the music library has no rate in its details: Now Playing
	// asks the speaker for its quality (see quality.go), once per track.
	if full && hasTrack && t.Hz == 0 {
		if q, ok, soon := trackQuality.of(ctx, g, uri); ok {
			t.Format, t.Lossless = q.format(t.Protocol, t.Kbps), q.lossless
		} else {
			now.pending = soon
		}
	}
	if full && strings.HasPrefix(uri, "x-sonos-htastream:") { // the TV's: what it sends, as Dolby Atmos (MAT)
		t.Format = tvFormat(ctx, g.Host)
	}
	if full && kind == srcRadio && !t.Told { // a station's, the speaker saying none: what its stream says (radio.go)
		if f, reading := stationFormats.of(uri); f.codec == "" {
			now.pending = reading
		} else {
			if !f.lossless() {
				f.kbps = cmp.Or(t.Kbps, f.kbps) // the track's own bit rate, where its details have one
			}
			t.Format, t.Lossless = f.format(), f.lossless()
		}
	}

	var st station
	if kind == srcRadio || kind == srcSonosRadio {
		if kept, ok := stationOf(uri); ok {
			st = kept
		} else if mi, err := avt(ctx, g.Host, "GetMediaInfo", "", "CurrentURI", "CurrentURIMetaData"); err == nil {
			s, _ := parseTrack(mi[1])
			st = station{s.Title, s.Art, mi[0]}
			keepStation(uri, st)
		}
	}

	switch {
	case hasTrack:
		now.Title = fileTitle(t.Title, cmp.Or(t.URI, uri)) // shown as a name; the heart keeps the track's own (t)
	case strings.HasPrefix(uri, "x-sonos-htastream:"):
		now.Title = "TV"
	case strings.HasPrefix(uri, "x-sonos-vli:") && strings.Contains(uri, ",spotify:"):
		now.Title = "Spotify"
	case st.Name != "":
		now.Title = st.Name
	default:
		now.Title = "No music"
	}
	// A radio stream: its station where the artist goes, as the Sonos app has it; not twice.
	now.By = t.Artist
	if now.By == "" && st.Name != now.Title {
		now.By = st.Name
	}
	now.Album = t.Album
	switch {
	case kind == srcSonosRadio && st.URI != "": // a track's cover can be another station's logo
		now.Cover = cover(g, st.Art, st.URI, names)
	case hasTrack && t.Art != "":
		now.Cover = cover(g, t.Art, t.URI, names)
	case st.URI != "":
		now.Cover = cover(g, st.Art, st.URI, names)
	}
	now.Source, now.Badge = sourceName(kind, uri, names), badgeOf(kind)
	switch kind {
	case srcServer:
		now.server = hostOf(uri)
	case srcOther:
		now.sid = serviceID(link)
	}
	if now.Source == now.Title {
		now.Source = ""
	}
	now.Format, now.Lossless = t.Format, t.Lossless && t.Format != ""
	if g.Lone {
		now.Format = loneFormat(now.Format, pos[5])
		now.Output, now.OutputName, now.OutputWarn = loneOutput(pos[5], pos[6], pos[7], pos[9])
		now.OutputDry = loneDry(pos[8])
		if status == "ERROR_OCCURRED" { // in place of the format, as on its own screen, which also says why
			now.Format, now.Lossless, now.PlayFailed = loneFailed, false, true
		}
	}
	if acts != nil {
		seeks := acts["X_DLNA_SeekTime"] && now.Length > 0
		now.StopOnly = now.Playing && stopOnly(acts)
		now.Can = can{
			Toggle: now.Playing && (acts["Pause"] || acts["Stop"]) || !now.Playing && acts["Play"],
			Prev:   acts["Previous"] || seeks, // past restartS, or on the first track, it goes to the start
			Next:   acts["Next"],
			Seek:   seeks,
			Mode:   fromQueue(kind, uri),
		}
	}
	if hasTrack || st.URI != "" {
		if own {
			t.Protocol = "" // of Deck's address, not of the link a favorite plays
		}
		now.item = playing{kind: kind, uri: link, meta: pos[1], t: t, st: st, host: g.Host}
	}
	title := "" // the track's own alone: by its address still, when the speaker tells no more of it
	if hasTrack {
		title = now.Title
	}
	now.Key = trackKeys(cmp.Or(uri, t.URI), title, t.Artist, t.Album)
	return now
}

// trackKeys names a track in short, twice, with a dot between: by its address, and by its title, artist and album;
// "" with neither. A page marks the track that plays among those it lists by the first, else by the second when one
// row alone has it (markPlaying, the script's markTracks), with no address on it. By its address: a queue keeps the
// one a list of tracks has for it; a space and its %20 are one, as Deck queues the second for the first (enqueue),
// and a service's track goes by its id alone, whatever service and account numbers its link carries. By what it's
// called: a server may give one track another address each time it's asked, as FireStream does, and the speaker has
// the names Deck queued it with. Either part is empty when there's nothing to make it of.
func trackKeys(uri, title, artist, album string) string {
	short := func(s string) string {
		h := fnv.New64a()
		h.Write([]byte(s))
		return strconv.FormatUint(h.Sum64(), 36)
	}
	var addr, names string
	if uri != "" {
		if id, ok := linkID(uri); ok {
			uri = id
		}
		addr = short(strings.ReplaceAll(uri, "%20", " "))
	}
	if title = strings.TrimSpace(title); title != "" {
		names = short(strings.ToLower(title + "\x00" + strings.TrimSpace(artist) + "\x00" + strings.TrimSpace(album)))
	}
	if addr == "" && names == "" {
		return ""
	}
	return addr + "." + names
}

// tvFormats are the TV input's formats by the HTAudioIn code in a player's zone info (GetZoneInfo).
var tvFormats = map[int]string{
	0: "No input connected", 2: "Stereo", 7: "Dolby Digital 2.0", 18: "Dolby Digital 5.1", 21: "No input",
	22: "No audio", 59: "Dolby Atmos (DD+)", 61: "Dolby Atmos (TrueHD)", 63: "Dolby Atmos (MAT)",
	33554434: "PCM 2.0", 33554454: "PCM 2.0 no audio", 33554488: "Dolby Digital 2.0",
	33554490: "Dolby Digital Plus 2.0", 33554492: "Dolby TrueHD 2.0", 33554494: "Dolby Multichannel PCM 2.0",
	84934658: "Multichannel PCM 5.1", 84934713: "Dolby Digital 5.1", 84934714: "Dolby Digital Plus 5.1",
	84934716: "Dolby TrueHD 5.1", 84934718: "Dolby Multichannel PCM 5.1", 84934721: "DTS 5.1",
	118489090: "Multichannel PCM 7.1", 118489146: "Dolby Digital Plus 7.1", 118489148: "Dolby TrueHD 7.1",
}

// loneFormat is a room on its own's format line with the rate the device plays the track at, where the line has
// none: a station's details and its stream may tell no rate, and the device knows it, as its own screen shows.
// "AAC" becomes "AAC 44.1 kHz"; a depth stays last. source is that rate in Hz, as the room tells it.
func loneFormat(format, source string) string {
	hz, _ := strconv.Atoi(source)
	if hz <= 0 || strings.Contains(format, "Hz") {
		return format
	}
	if i := strings.LastIndexByte(format, ' '); strings.HasSuffix(format, "-bit") {
		return join(" ", format[:max(i, 0)], khz(hz), format[i+1:])
	}
	return join(" ", format, khz(hz))
}

// loneOutput is what a room on its own says its output does, in its own screen's words: the direct output, at the
// track's own rate; or Android's mixer, at that same rate or at another, which resamples (warn: the rate shows in the
// warning color, where it is green otherwise); and to, the name Android has for what the music plays to, as a USB
// DAC's, when it tells one. Both "" while nothing plays, or where the device doesn't tell. source and out are rates
// in Hz, direct "1" or "0".
func loneOutput(source, out, direct, name string) (text, to string, warn bool) {
	s, _ := strconv.Atoi(source)
	o, _ := strconv.Atoi(out)
	if s <= 0 || o <= 0 {
		return "", "", false
	}
	text, warn = "Output "+khz(o), o != s
	if direct == "1" {
		text, warn = "Direct "+khz(o), false
	}
	return text, strings.TrimSpace(name), warn
}

// loneFailed is what Now Playing says, where the format goes, when a room on its own couldn't play its track: its own
// screen's words, which go on with the reason there. A speaker's status isn't read for it.
const loneFailed = "Couldn't play that"

// loneDry is how many times a room on its own's output ran out of sound in the track that plays, in the screen's
// words: "1 underrun", "2 underruns"; "" for none, or where the device doesn't tell.
func loneDry(count string) string {
	n, _ := strconv.Atoi(count)
	switch {
	case n <= 0:
		return ""
	case n == 1:
		return "1 underrun"
	}
	return strconv.Itoa(n) + " underruns"
}

// tvFormat is the format the TV sends to the player at host, such as Dolby Atmos (MAT); a code not in tvFormats shows
// as a number, and nonsense, or no answer, as nothing.
func tvFormat(ctx context.Context, host string) string {
	out, err := soap(ctx, "http://"+host+"/DeviceProperties/Control", "DeviceProperties", "GetZoneInfo", "", "HTAudioIn")
	if err != nil {
		return ""
	}
	return tvFormatName(strings.TrimSpace(out[0]))
}

func tvFormatName(code string) string {
	if code == "" || len(code) > 10 || strings.Trim(code, "0123456789") != "" {
		return ""
	}
	n, err := strconv.Atoi(code)
	if err != nil {
		return ""
	}
	if name, ok := tvFormats[n]; ok {
		return name
	}
	return "Format " + code
}

// fromQueue: what plays at uri, of kind, is a track of the room's queue, rather than the TV, line-in, a station or a
// service playing to the speaker itself (Spotify Connect, AirPlay).
func fromQueue(kind source, uri string) bool {
	switch kind {
	case srcHDMI, srcSPDIF, srcTV, srcAirPlay, srcLineIn, srcSonosRadio, srcRadio:
		return false
	}
	return !strings.HasPrefix(uri, "x-sonos-vli:")
}

// cover is a cover's URL when it is on the speaker (often relative, as /getaa?…) or on a known server. One on the
// internet, as Spotify's, comes from the speaker too: it fetches the cover of the track's uri itself. A room on its
// own has no such copy: a music service's track there (Qobuz's) shows the cover its description names, from the
// service's image servers alone (internetHosts), as /art fetches them.
func cover(g room, ref, uri string, names map[string]string) string {
	if ref == "" {
		return ""
	}
	base := &url.URL{Scheme: "http", Host: g.Host, Path: "/"}
	if u, err := base.Parse(ref); err == nil && u.Scheme == "http" {
		// A room on its own has one cover of its own, that of a file on its device (deviceFile): a Music library
		// file's is a speaker's, which /art asks only where the address is one Deck knows.
		if _, known := names[u.Hostname()]; known || !g.Lone && u.Host == g.Host ||
			g.Lone && u.Path == "/getaa" && (u.Host != g.Host || deviceFile(u)) {
			return u.String()
		}
	}
	if g.Lone {
		if _, ok := internetURL(ref); ok {
			return ref
		}
		return ""
	}
	if uri == "" {
		return ""
	}
	return coverCopy(g.Host, uri)
}

// deviceFile: u asks a player for the cover of a file on its own device, as a track of SoPlay's library, which
// Android names content://…; a room on its own serves those, and no other cover.
func deviceFile(u *url.URL) bool {
	files := u.Query()["u"]
	return u.Path == "/getaa" && len(files) == 1 && strings.HasPrefix(files[0], "content://")
}

// sourceName is uri's source in the Sonos app's words; "" for one without a name.
func sourceName(kind source, uri string, names map[string]string) string {
	switch kind {
	case srcHDMI:
		return "HDMI"
	case srcSPDIF:
		return "SPDIF"
	case srcSpotify:
		return "Spotify"
	case srcAirPlay:
		return "AirPlay"
	case srcLibrary:
		return "Music library"
	case srcLineIn:
		return "Line-in"
	case srcRadio:
		return "Radio"
	case srcSonosRadio:
		return "Sonos Radio"
	case srcServer:
		return names[ipOf(hostOf(uri))]
	}
	return ""
}

// badgeOf is the icon on the cover for a source of kind, the sidebar's for it: Spotify's, the music library's, a
// music server's (its own logo in its place, where it has one: household.source); "" for one the sidebar doesn't
// list, as the TV, line-in, AirPlay and radio. A service's other tracks (Qobuz's) are named by household.source.
func badgeOf(kind source) string {
	switch kind {
	case srcSpotify:
		return "spotify"
	case srcLibrary:
		return "library"
	case srcServer:
		return "folder"
	}
	return ""
}

// source names what n plays from where readNow couldn't: a music server's track by its server, at its address and
// port, else the last one at its address (as snapshot.Names has it), its name and its logo, where it has one, for
// its folder; a music service's track by the service's name: Qobuz's by Deck itself, as it knows its number, in any
// room; another's as the household's player lists it (not a room on its own's: it has none), with the service's icon
// where Deck reaches it. A name not known yet is asked aside (knownServiceName): the read goes on without it, and the
// pages read again once it comes.
func (h *household) source(n *nowPlaying, snap snapshot) {
	if n.server != "" {
		var at *server
		for _, s := range snap.Servers {
			if s.Kind != kindServer {
				continue
			}
			if s.Host == n.server {
				at = s
				break
			}
			if ipOf(s.Host) == ipOf(n.server) {
				at = s
			}
		}
		if at != nil {
			n.Source, n.BadgeArt = at.Name, at.Icon
			if n.Source == n.Title {
				n.Source = ""
			}
		}
	}
	if n.sid == "" {
		return
	}
	name := ""
	for _, sv := range h.svcs {
		if sv.sid > 0 && strconv.Itoa(sv.sid) == n.sid {
			name = sv.name
		}
	}
	if name == "" && snap.Player != "" {
		name = h.knownServiceName(snap.Player, n.sid)
	}
	if name == "" {
		return
	}
	if n.Source == "" && name != n.Title {
		n.Source = name
	}
	for _, sv := range h.svcs {
		if strings.EqualFold(sv.name, name) {
			n.Badge = sv.slug
		}
	}
}
