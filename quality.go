package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// The playing track's quality from the speakers' newer local API (which port 1400 serves too, over plain HTTP, as
// UPnP), where the track's own details have no rate, as for a track from a queue (Spotify's, another service's as
// Qobuz's) or the music library: "Lossless 44.1 kHz 16-bit", "MP3 44.1 kHz". Only ever an extra: a key refused, no
// answer, a reply not as expected, or one about another track, and the format line stays as the details make it.
// Asked once per track, for Now Playing; the place in the track (apiPosition), at each read of a room followed.

const (
	apiKey         = "123e4567-e89b-12d3-a456-426655440000" // a public example key: the speakers take any
	qualityAgain   = time.Minute                            // after no answer, or one not as expected
	qualityRefused = time.Hour                              // after the key is refused
	qualityRetry   = 5 * time.Second                        // while a track has none yet: it comes once it streams
)

var (
	groupIDRE = regexp.MustCompile(`^RINCON_[0-9A-Za-z]{1,32}:[0-9]{1,12}$`) // as RINCON_74CA6010A47601400:1776097011
	linkExtRE = regexp.MustCompile(`\.[0-9A-Za-z]{2,5}$`)                    // a service link's file extension
	errKey    = errors.New("key refused")
)

// quality is a track's as the speaker plays it: its bit depth and rate as it reports them, and whether it's lossless;
// and its cover on Spotify's servers, as the Sonos app saves a favorite of it, when the reply has one.
type quality struct {
	bits, hz int
	lossless bool
	cover    string
}

// format is the format line for a track whose resource is protocol: its type by name where that names one ("MP3"),
// else Lossless or Lossy; the rate, and the bit depth for lossless music alone, as a lossy stream's is only what its
// decoder puts out: "MP3 44.1 kHz", "FLAC 96 kHz 24-bit", "Lossless 44.1 kHz 16-bit" (Spotify).
func (q quality) format(protocol string, kbps int) string {
	r := res{ProtocolInfo: protocol, Hz: q.hz}
	kind := ""
	if r.codec() == "" {
		kind = map[bool]string{true: "Lossless", false: "Lossy"}[q.lossless]
	}
	if q.lossless {
		r.Bits = q.bits
	} else {
		r.Kbps = kbps
	}
	return r.format(kind)
}

type qualityRead struct {
	uri string
	q   quality
	ok  bool
	at  time.Time
}

type qualities struct {
	mu     sync.Mutex
	groups map[string]string      // a coordinator's group id, by its address
	again  map[string]time.Time   // a coordinator's next try after a failure, by its address
	last   map[string]qualityRead // a group's track's, by its coordinator's id
}

func newQualities() *qualities {
	return &qualities{groups: map[string]string{}, again: map[string]time.Time{}, last: map[string]qualityRead{}}
}

var trackQuality = newQualities()

// of is the quality at g's coordinator of uri, the link it plays (see qualityIDs); none for another link, while it
// has none, as before the track streams, while the reply is about another track, as at a skip, and for any failure,
// after which that speaker is left alone for a minute, or an hour once the key is refused. soon: none yet, as the
// speaker answered without it; asked again after qualityRetry.
func (qs *qualities) of(ctx context.Context, g room, uri string) (q quality, ok, soon bool) {
	ids := qualityIDs(uri)
	if len(ids) == 0 {
		return quality{}, false, false
	}
	qs.mu.Lock()
	if r, ok := qs.last[g.ID]; ok && r.uri == uri && (r.ok || time.Since(r.at) < qualityRetry) {
		qs.mu.Unlock()
		return r.q, r.ok, !r.ok
	}
	if time.Now().Before(qs.again[g.Host]) {
		qs.mu.Unlock()
		return quality{}, false, false
	}
	group := qs.groups[g.Host]
	qs.mu.Unlock()
	q, ok, group, err := readQuality(ctx, g.Host, group, ids)
	qs.mu.Lock()
	defer qs.mu.Unlock()
	switch {
	case err != nil && ctx.Err() != nil: // the page asking left: nothing learned
	case err != nil:
		delete(qs.groups, g.Host)
		qs.again[g.Host] = time.Now().Add(map[bool]time.Duration{true: qualityRefused, false: qualityAgain}[errors.Is(err, errKey)])
	default:
		qs.groups[g.Host] = group
		qs.last[g.ID] = qualityRead{uri, q, ok, time.Now()}
	}
	return q, ok && err == nil, err == nil && !ok
}

// readQuality asks the coordinator at host (see apiReadGroup); the group's id as used.
func readQuality(ctx context.Context, host, group string, ids []string) (quality, bool, string, error) {
	b, group, err := apiReadGroup(ctx, host, group, "playbackMetadata")
	if err != nil {
		return quality{}, false, "", err
	}
	q, ok, err := parseQuality(b, ids)
	return q, ok, group, err
}

// apiReadGroup reads what (playbackMetadata, playback) from the coordinator at host by its group's id: read when not
// known, and again once when the reply says there's no such group (regrouped since). The group's id as used.
func apiReadGroup(ctx context.Context, host, group, what string) ([]byte, string, error) {
	fresh := group == ""
	var err error
	if fresh {
		if group, err = zoneGroupID(ctx, host); err != nil {
			return nil, "", err
		}
	}
	b, err := apiRead(ctx, host, group, what)
	if se, ok := errors.AsType[*statusError](err); ok && se.status == http.StatusNotFound && !fresh {
		if group, err = zoneGroupID(ctx, host); err != nil {
			return nil, "", err
		}
		b, err = apiRead(ctx, host, group, what)
	}
	return b, group, err
}

// positions keeps, for the exact place (apiPosition), each coordinator's group id, and when a speaker that didn't
// answer is asked again: after a minute, or an hour once the key is refused, as for the quality.
var positions = struct {
	sync.Mutex
	groups map[string]string
	again  map[string]time.Time
}{groups: map[string]string{}, again: map[string]time.Time{}}

// apiPosition is the place in the track at the coordinator at host, in milliseconds, and the queue item it's in, as
// the speakers' newer API tells them (playback): to the millisecond, where GetPositionInfo has whole seconds, so the
// progress line can move with the music. ok is false where it doesn't tell: no such API, no answer, a reply not as
// expected, and a reply with no place, as for a room stopped or on its TV, which is asked again at the next read.
func apiPosition(ctx context.Context, host string) (ms int, item string, ok bool) {
	positions.Lock()
	group, wait := positions.groups[host], time.Now().Before(positions.again[host])
	positions.Unlock()
	if wait {
		return 0, "", false
	}
	b, group, err := apiReadGroup(ctx, host, group, "playback")
	var d struct {
		ItemID         string   `json:"itemId"`
		PositionMillis *float64 `json:"positionMillis"`
	}
	if err == nil {
		err = json.Unmarshal(b, &d)
	}
	positions.Lock()
	defer positions.Unlock()
	switch {
	case err != nil && ctx.Err() != nil: // the read was given up: nothing learned
		return 0, "", false
	case err != nil:
		delete(positions.groups, host)
		positions.again[host] = time.Now().Add(map[bool]time.Duration{true: qualityRefused, false: qualityAgain}[errors.Is(err, errKey)])
		return 0, "", false
	}
	positions.groups[host] = group
	if d.PositionMillis == nil || *d.PositionMillis < 0 || *d.PositionMillis > 1e9 { // nothing that moves, as the TV
		return 0, "", false
	}
	return int(*d.PositionMillis), d.ItemID, true
}

// zoneGroupID is the group's id at its coordinator host, as UPnP gives it: the newer API's own players/local/info
// isn't served on port 1400.
func zoneGroupID(ctx context.Context, host string) (string, error) {
	out, err := soap(ctx, "http://"+host+"/ZoneGroupTopology/Control", "ZoneGroupTopology", "GetZoneGroupAttributes", "",
		"CurrentZoneGroupID")
	if err != nil {
		return "", err
	}
	if id := strings.TrimSpace(out[0]); groupIDRE.MatchString(id) {
		return id, nil
	}
	return "", errors.New("no group")
}

// apiRead reads what (playbackMetadata, playback) of group from its coordinator at host, by the newer API: once the
// speaker answers again, as SOAP waits (busy), while it takes a long list in.
func apiRead(ctx context.Context, host, group, what string) ([]byte, error) {
	if err := busy.wait(ctx, host); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+host+"/api/v1/groups/"+group+"/"+what, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("X-Sonos-Api-Key", apiKey)
	status, b, err := fetch(lan, req)
	switch {
	case err != nil:
		return nil, err
	case status == http.StatusBadRequest || status == http.StatusUnauthorized || status == http.StatusForbidden:
		return nil, errKey // the speakers answer 400 (ERROR_API_KEY_VALIDATION_FAILED)
	case status != http.StatusOK:
		return nil, &statusError{status: status}
	}
	return b, nil
}

// qualityIDs are the ids the speakers' newer API gives the track uri plays, unescaped: Spotify's own, as
// spotify:track:<id>; a service's, as Qobuz's track:<id>:5, with and without the file extension its link may end in;
// a music library file's, as S://<host>/<share>/<path>. None for another link: a stream, a station, the TV.
func qualityIDs(uri string) []string {
	var id string
	switch {
	case strings.HasPrefix(uri, "x-sonos-spotify:"), strings.HasPrefix(uri, "x-sonos-http:"):
		_, id, _ = strings.Cut(uri, ":")
	case strings.HasPrefix(uri, "x-file-cifs:"):
		id = "S:" + strings.TrimPrefix(uri, "x-file-cifs:")
	default:
		return nil
	}
	id, _, _ = strings.Cut(id, "?")
	id = unescape(id)
	if id == "" || len(id) > 512 || strings.ContainsFunc(id, func(r rune) bool { return r < ' ' }) {
		return nil
	}
	ids := []string{id}
	if strings.HasPrefix(uri, "x-sonos-http:") {
		if bare := linkExtRE.ReplaceAllString(id, ""); bare != id {
			ids = append(ids, bare)
		}
	}
	return ids
}

// unescape is s percent-decoded, as a link escapes it; as it is when it isn't escaped properly.
func unescape(s string) string {
	if u, err := url.PathUnescape(s); err == nil {
		return u
	}
	return s
}

// parseQuality reads a playbackMetadata reply: the current track's quality when it's one of ids (see qualityIDs);
// none while it has none, as before it streams, or it's another, as around a skip, when the reply can still be about
// the track before. With its cover from what the reply plays from, when that's the track itself or its album (not a
// playlist), on Spotify's servers (internetURL). An error for a reply not as expected.
func parseQuality(b []byte, ids []string) (quality, bool, error) {
	var d struct {
		Container struct {
			Type     string `json:"type"`
			ImageURL string `json:"imageUrl"`
		} `json:"container"`
		CurrentItem struct {
			Track struct {
				ID struct {
					ObjectID string `json:"objectId"`
				} `json:"id"`
				Quality *struct {
					SampleRate float64 `json:"sampleRate"`
					BitDepth   float64 `json:"bitDepth"`
					Lossless   *bool   `json:"lossless"` // as the speaker says it, true or false: nothing else
				} `json:"quality"`
			} `json:"track"`
		} `json:"currentItem"`
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return quality{}, false, err
	}
	t := d.CurrentItem.Track
	if !slices.Contains(ids, unescape(t.ID.ObjectID)) || t.Quality == nil || t.Quality.Lossless == nil ||
		t.Quality.SampleRate <= 0 || t.Quality.SampleRate > 1e8 {
		return quality{}, false, nil
	}
	q := quality{bits: int(max(min(t.Quality.BitDepth, 64), 0)), hz: int(t.Quality.SampleRate), lossless: *t.Quality.Lossless}
	if c := d.Container; c.Type == "track" || c.Type == "album" {
		if u, ok := internetURL(c.ImageURL); ok {
			q.cover = u.String()
		}
	}
	return q, true, nil
}
