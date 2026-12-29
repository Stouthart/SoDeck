package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The cover cache, without a database: a cover's address on Deck is /art?u=<its address on a device, or on a service's
// image servers>. The first time a browser asks for one, Deck fetches it, keeps a copy in the data folder's covers
// folder, and sends it; from then on any device gets the copy, and the speaker or server isn't asked again. So a
// speaker, whose main work is playing, makes each cover once, rather than for every device every day. At most coverJobs
// fetches run at once, coverPerDevice of them at one device, and one per cover however many pages ask for it together,
// so a page of tiles doesn't flood a speaker. A speaker serves its covers one at a time, reading a library track's from
// its file, seconds each: the rest wait their turn here, where no clock runs, and don't hold up another device's. A
// device has slowWait to start its reply (lanSlow). A Music library file's cover (/getaa?u=x-file-cifs:…, from the index
// every speaker keeps) comes from whichever speaker of the household answers quickest at the moment, with a place
// free, and is kept as one, whichever sent it; one that breaks off is asked of another, and "none" counts from the
// speaker whose list gave the cover's address. A copy is kept for coverAge; the copies take up to a limit
// (-covers), past which the oldest go; below coverFloor free on the drive, covers are sent but not kept. A cover its
// device hasn't got isn't asked for again for coverRetry, and one its device didn't answer for, for coverSoon, so the
// requests waiting for it don't each ask again in turn. The folder is the index: read at start, kept in memory after.

const (
	coverAge       = 30 * 24 * time.Hour
	coverRetry     = 24 * time.Hour
	coverSoon      = 10 * time.Second // a cover its device didn't answer for isn't asked for again for this long
	coverJobs      = 8
	coverPerDevice = 2
	coverFade      = 5 * time.Minute           // a device's average this old is forgotten: one slow then gets a fresh try
	coverFloor     = 1e9                       // 1 GB, as -covers counts it
	coverLimit     = "2GB"                     // -covers: about 9,000 covers of 230 kB, Spotify's and Qobuz's among them
	coverCache     = "public, max-age=2592000" // a browser keeps a cover as long as Deck keeps its copy
)

// coverBytes is what the copies may take (-covers): main sets it before the folder is read, which trims it to the limit.
var coverBytes = mustSize(coverLimit)

// coverTypes are the kinds of cover kept, by the extension a copy's file gets. No SVG: it's a document, which can
// hold scripts.
var coverTypes = map[string]string{"avif": "image/avif", "gif": "image/gif", "jpg": "image/jpeg", "png": "image/png", "webp": "image/webp"}

// coverKind is a cover's kind by its first bytes, as a copy's extension; "" for none kept.
func coverKind(head []byte) string {
	if len(head) >= 12 && string(head[4:8]) == "ftyp" && (string(head[8:12]) == "avif" || string(head[8:12]) == "avis") {
		return "avif"
	}
	switch http.DetectContentType(head) {
	case "image/jpeg":
		return "jpg"
	case "image/png":
		return "png"
	case "image/gif":
		return "gif"
	case "image/webp":
		return "webp"
	}
	return ""
}

// coverKey is a cover's file name in the folder, from its address.
func coverKey(u string) string {
	h := sha256.Sum256([]byte(u))
	return hex.EncodeToString(h[:16])
}

func isCoverKey(s string) bool {
	if len(s) != 32 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

type coverFile struct {
	ext  string
	size int64
	made time.Time
}

// coverFetch shares a successful fetch with its waiting pages even when no copy can be kept.
type coverFetch struct {
	done chan struct{}
	b    []byte
	ext  string
}

type covers struct {
	dir    string
	limit  int64  // what the copies may take (-covers); past it, the oldest go; 0 keeps none
	floor  uint64 // coverFloor; a test raises it
	jobs   chan struct{}
	mu     sync.Mutex
	have   map[string]coverFile    // by key; files are renamed and deleted under mu
	bytes  int64                   // their sizes, added up
	busy   map[string]*coverFetch  // the keys being fetched
	failed map[string]coverMiss    // a key → until when its cover isn't asked for again
	from   map[string]*coverSource // the devices covers come from, by address (host:port)
	freed  chan struct{}           // closed, and made anew, when a device's place comes free
}

// coverMiss is a cover not asked for again until until: one its device hasn't got (none), or didn't answer for.
type coverMiss struct {
	until time.Time
	none  bool
}

// coverSource is a device covers come from: its fetches under way (coverPerDevice at most), and how long it takes,
// on average, from the request to the whole cover, as of at.
type coverSource struct {
	busy int
	took time.Duration
	n    int
	at   time.Time
}

// openCovers reads the folder: its copies, by their names; anything else in it, as a copy half written when Deck
// stopped or an empty one a power cut left, goes, and of two copies of one cover (an old one of another kind that
// couldn't be removed) the older.
func openCovers(dir string, limit int64) (*covers, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	cv := &covers{dir: dir, limit: limit, floor: coverFloor, jobs: make(chan struct{}, coverJobs),
		have: map[string]coverFile{}, busy: map[string]*coverFetch{}, failed: map[string]coverMiss{}}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		key, ext, _ := strings.Cut(e.Name(), ".")
		info, err := e.Info()
		if _, known := coverTypes[ext]; err != nil || !known || !isCoverKey(key) || !info.Mode().IsRegular() ||
			info.Size() == 0 {
			dropFile(filepath.Join(dir, e.Name()))
			continue
		}
		cp := coverFile{ext, info.Size(), info.ModTime()}
		if old, ok := cv.have[key]; ok {
			if !cp.made.After(old.made) {
				dropFile(filepath.Join(dir, e.Name()))
				continue
			}
			dropFile(filepath.Join(dir, key+"."+old.ext))
			cv.bytes -= old.size
		}
		cv.have[key] = cp
		cv.bytes += cp.size
	}
	cv.mu.Lock()
	dropFiles(cv.trim())
	cv.mu.Unlock()
	return cv, nil
}

// serve sends the cover at u, fetched with c when Deck has no copy; a cover the device hasn't got, or that isn't
// an image Deck keeps, is a transparent pixel. from are the speakers that serve it alike, u's among them, for a
// speaker's own cover; none for any other.
func (cv *covers) serve(rw http.ResponseWriter, r *http.Request, u string, c *http.Client, from []string) {
	missKey := coverKey(u) // a cover found is kept as one; "none" counts for its address alone, as its speaker said it
	key := missKey
	if len(from) > 0 {
		key = coverKey(sharedCover(u))
	}
	for {
		cv.mu.Lock()
		if cp, ok := cv.have[key]; ok && time.Since(cp.made) < coverAge {
			cv.mu.Unlock()
			// From the file as it's read, not whole in memory (a cover can be megabytes), with its time, so a browser
			// that asks again whether it changed gets a 304.
			if f, err := os.Open(filepath.Join(cv.dir, key+"."+cp.ext)); err == nil {
				defer f.Close()
				rw.Header().Set("Content-Type", coverTypes[cp.ext])
				rw.Header().Set("Cache-Control", coverCache)
				http.ServeContent(rw, r, "", cp.made, f)
				return
			}
			cv.mu.Lock()
			if cv.have[key] != cp { // another request kept it anew meanwhile: that copy
				cv.mu.Unlock()
				continue
			}
			dropFile(cv.forget(key)) // gone from the folder, or unreadable: fetched again
		}
		// An old copy goes before another is fetched: from then on, only the copy that comes is kept under its name, and
		// no trim or sweep can remove the new file for the old one.
		if _, old := cv.have[key]; old {
			dropFile(cv.forget(key))
		}
		if m, bad := cv.failed[missKey]; bad && time.Now().Before(m.until) {
			cv.mu.Unlock()
			noArt(rw, m.none)
			return
		}
		if job, ok := cv.busy[key]; ok { // another page asks for it already: share what comes
			cv.mu.Unlock()
			select {
			case <-job.done:
				if job.ext != "" {
					sendCover(rw, job.b, job.ext)
					return
				}
				continue
			case <-r.Context().Done():
				return
			}
		}
		job := &coverFetch{done: make(chan struct{})}
		cv.busy[key] = job
		cv.mu.Unlock()
		b, ext, err := cv.fetch(r.Context(), u, c, from)
		if errors.Is(err, errLeft) { // gone before its turn: another page asking for it fetches it
			cv.mu.Lock()
			delete(cv.busy, key)
			close(job.done)
			cv.mu.Unlock()
			return
		}
		// The pages waiting have it at once; the job stays, done, for those that come while its copy is written.
		cv.mu.Lock()
		switch {
		case err == nil:
			job.b, job.ext = b, ext
		case errors.Is(err, errNoCover):
			cv.failed[missKey] = coverMiss{time.Now().Add(coverRetry), true}
		default:
			cv.failed[missKey] = coverMiss{time.Now().Add(coverSoon), false}
		}
		close(job.done)
		if err != nil {
			delete(cv.busy, key)
		}
		cv.mu.Unlock()
		switch {
		case err == nil:
			sendCover(rw, b, ext)
			cv.keep(key, ext, b)
			cv.mu.Lock()
			if cv.busy[key] == job {
				delete(cv.busy, key)
			}
			cv.mu.Unlock()
		case errors.Is(err, errNoCover):
			noArt(rw, true)
		default:
			if r.Context().Err() == nil {
				log.Printf("cover %s: %v", u, err)
			}
			noArt(rw, false) // a device not answering now may later: asked again after coverSoon
		}
		return
	}
}

var (
	errNoCover = errors.New("no cover there")
	errLeft    = errors.New("the page left before its cover's turn")
)

// fetch fetches the cover at u, whole: its bytes and kind, from u's device or, with from, the quickest speaker of
// them with a place free. One the device hasn't got (404), or that isn't an image Deck keeps, is errNoCover. While it
// waits for a place, the page that asked (asked) may leave: errLeft, nothing fetched. Once fetching, it isn't cut
// short when that page leaves: another may want it.
//
// With from, u's own speaker, whose index gave the address, has the last word: its "none" is final; another's isn't,
// and is asked of it. A speaker that breaks off or doesn't answer: once more, at u's own speaker, or when that was
// the one, at another, whose "none" then leaves the first failure standing, not kept.
func (cv *covers) fetch(asked context.Context, u string, c *http.Client, from []string) ([]byte, string, error) {
	p, err := url.Parse(u)
	if err != nil {
		return nil, "", errNoCover
	}
	if len(from) == 0 {
		from = []string{p.Host}
	}
	b, ext, host, err := cv.fetchAt(asked, p, c, from, "")
	if err == nil || errors.Is(err, errLeft) || len(from) == 1 || errors.Is(err, errNoCover) && host == p.Host {
		return b, ext, err
	}
	next, skip := []string{p.Host}, ""
	if host == p.Host {
		next, skip = from, host
	}
	b, ext, again, err2 := cv.fetchAt(asked, p, c, next, skip)
	if errors.Is(err2, errNoCover) && again != p.Host {
		return nil, "", err
	}
	return b, ext, err2
}

// fetchAt fetches cover p at a device of from (not skip), with its place there and one among coverJobs: the device's
// first, so one waiting for a busy device holds none of the others. Also the device it was at.
func (cv *covers) fetchAt(asked context.Context, p *url.URL, c *http.Client, from []string,
	skip string) ([]byte, string, string, error) {
	host, err := cv.take(asked, from, skip)
	if err != nil {
		return nil, "", "", err
	}
	select {
	case cv.jobs <- struct{}{}:
	case <-asked.Done():
		cv.done(host, 0, errLeft)
		return nil, "", host, errLeft
	}
	defer func() { <-cv.jobs }()
	if asked.Err() != nil { // gone while both were free: a select takes either at random
		cv.done(host, 0, errLeft)
		return nil, "", host, errLeft
	}
	at := *p
	at.Host = host
	start := time.Now()
	b, ext, err := getCover(at.String(), c)
	cv.done(host, time.Since(start), err)
	return b, ext, host, err
}

// take is a place at the device of from (not skip) with one free that takes the least time on average, waiting for
// one while they're all busy, until ctx is done: errLeft. An average older than coverFade is forgotten, so a device
// that was slow for a while, as when it played, or broke a cover off, is tried anew rather than passed over for good;
// one not known yet comes first.
func (cv *covers) take(ctx context.Context, from []string, skip string) (string, error) {
	for {
		if ctx.Err() != nil {
			return "", errLeft
		}
		cv.mu.Lock()
		best := ""
		for _, h := range from {
			s := cv.source(h)
			if s.n > 0 && time.Since(s.at) > coverFade {
				s.took, s.n = 0, 0
			}
			if h != skip && s.busy < coverPerDevice && (best == "" || s.took < cv.from[best].took) {
				best = h
			}
		}
		if best != "" {
			cv.from[best].busy++
			cv.mu.Unlock()
			return best, nil
		}
		if cv.freed == nil {
			cv.freed = make(chan struct{})
		}
		freed := cv.freed
		cv.mu.Unlock()
		select {
		case <-freed:
		case <-ctx.Done():
			return "", errLeft
		}
	}
}

// done counts a fetch at host that took took and ended with err, then gives back its place, under one lock: the next
// to take a place sees the count. A device that breaks off or doesn't answer counts as a slow one (slowWait at least);
// one never fetched (errLeft) doesn't count.
func (cv *covers) done(host string, took time.Duration, err error) {
	cv.mu.Lock()
	defer cv.mu.Unlock()
	s := cv.source(host)
	s.busy--
	if !errors.Is(err, errLeft) {
		if s.n == 0 {
			s.took = took
		} else {
			s.took = (3*s.took + took) / 4
		}
		if err != nil && !errors.Is(err, errNoCover) {
			s.took = max(s.took, slowWait)
		}
		s.n, s.at = s.n+1, time.Now()
	}
	if cv.freed != nil {
		close(cv.freed)
		cv.freed = nil
	}
}

// source is host's place among the devices covers come from. Under mu.
func (cv *covers) source(host string) *coverSource {
	if cv.from == nil {
		cv.from = map[string]*coverSource{}
	}
	s := cv.from[host]
	if s == nil {
		s = &coverSource{}
		cv.from[host] = s
	}
	return s
}

// getCover is the cover at u, fetched with c, within lanDeadline.
func getCover(u string, c *http.Client) ([]byte, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), lanDeadline)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", errNoCover
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "image/avif,image/webp,image/png,image/jpeg,image/gif,image/*;q=0.8")
	status, b, err := fetch(c, req)
	switch {
	case err != nil:
		return nil, "", err
	case status == http.StatusNotFound || status == http.StatusGone:
		return nil, "", errNoCover
	case status != http.StatusOK:
		return nil, "", &statusError{status: status}
	}
	ext := coverKind(b[:min(len(b), 512)])
	if ext == "" {
		return nil, "", errNoCover
	}
	return b, ext, nil
}

// sharedCover is a Music library file's cover as it's kept, the same whichever speaker served it: its path and query,
// the file it's for and the index's version.
func sharedCover(u string) string {
	if p, err := url.Parse(u); err == nil {
		return "speaker:" + p.RequestURI()
	}
	return u
}

func sendCover(rw http.ResponseWriter, b []byte, ext string) {
	hd := rw.Header()
	hd.Set("Content-Type", coverTypes[ext])
	hd.Set("Content-Length", strconv.Itoa(len(b)))
	hd.Set("Cache-Control", coverCache)
	rw.Write(b)
}

// keep writes a copy of cover key, whole or not at all, while there's room on the drive; then trims the copies to the
// limit. The file is written outside mu, so no cover waits for that; files are removed under mu, so none can be one a
// fetch has just written anew.
func (cv *covers) keep(key, ext string, b []byte) {
	if cv.limit <= 0 || int64(len(b)) > cv.limit || !cv.room() {
		return
	}
	name := filepath.Join(cv.dir, key+"."+ext)
	if err := writeFile(name, b, false); err != nil {
		log.Printf("cover copy: %v", err)
		return
	}
	var drop []string
	cv.mu.Lock()
	if old, ok := cv.have[key]; ok {
		cv.bytes -= old.size
		if old.ext != ext {
			drop = append(drop, filepath.Join(cv.dir, key+"."+old.ext))
		}
	}
	cv.have[key] = coverFile{ext, int64(len(b)), time.Now()}
	cv.bytes += int64(len(b))
	drop = append(drop, cv.trim()...)
	dropFiles(drop)
	cv.mu.Unlock()
}

// copyOf is copy key, whole, and its kind, where Deck has one.
func (cv *covers) copyOf(key string) ([]byte, string, bool) {
	cv.mu.Lock()
	cp, ok := cv.have[key]
	cv.mu.Unlock()
	if !ok {
		return nil, "", false
	}
	b, err := os.ReadFile(filepath.Join(cv.dir, key+"."+cp.ext))
	if err != nil || coverKind(b[:min(len(b), 512)]) != cp.ext {
		return nil, "", false
	}
	return b, cp.ext, true
}

// forget drops copy key, and gives its file, for the caller to remove before it lets go of mu ("" for none). Under mu.
func (cv *covers) forget(key string) string {
	cp, ok := cv.have[key]
	if !ok {
		return ""
	}
	cv.bytes -= cp.size
	delete(cv.have, key)
	return filepath.Join(cv.dir, key+"."+cp.ext)
}

// trim drops the oldest copies while they take more than the limit: down to nine tenths of it, so the next covers
// fit without a sort each. Their files, for the caller to remove before it lets go of mu. Under mu.
func (cv *covers) trim() []string {
	if cv.bytes <= cv.limit {
		return nil
	}
	goal := cv.limit / 10 * 9
	type aged struct {
		key  string
		made time.Time
	}
	all := make([]aged, 0, len(cv.have))
	for k, cp := range cv.have {
		all = append(all, aged{k, cp.made})
	}
	slices.SortFunc(all, func(a, b aged) int { return a.made.Compare(b.made) })
	var drop []string
	for _, a := range all {
		if cv.bytes <= goal {
			break
		}
		drop = append(drop, cv.forget(a.key))
	}
	return drop
}

// dropFiles removes files, as forget and trim gave them.
func dropFiles(names []string) {
	for _, n := range names {
		if n != "" {
			dropFile(n)
		}
	}
}

// room: the drive has coverFloor free, so a copy may be kept.
func (cv *covers) room() bool {
	var s syscall.Statfs_t
	if err := syscall.Statfs(cv.dir, &s); err != nil {
		return false
	}
	return uint64(s.Bavail)*uint64(s.Bsize) >= cv.floor
}

// run drops copies older than coverAge, and forgets covers that failed, every hour, until ctx is done.
func (cv *covers) run(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			var drop []string
			cv.mu.Lock()
			for k, cp := range cv.have {
				if now.Sub(cp.made) >= coverAge {
					drop = append(drop, cv.forget(k))
				}
			}
			for k, m := range cv.failed {
				if now.After(m.until) {
					delete(cv.failed, k)
				}
			}
			dropFiles(drop)
			cv.mu.Unlock()
		}
	}
}

// info is what Settings says of the copies, and its color: good while they're kept, warn while the drive is too
// full for new ones, or while the copies take 90% of the limit, as the oldest then go before their 30 days
// (-covers is too small); none with -covers 0.
func (cv *covers) info() (string, string) {
	cv.mu.Lock()
	defer cv.mu.Unlock()
	if cv.limit <= 0 {
		return "Covers aren't kept (-covers 0)", ""
	}
	s := plural(len(cv.have), "cover", "covers") + " · " + decimal(cv.bytes) + " of " + decimal(cv.limit) + " used"
	if !cv.room() {
		return s + " · drive almost full (less than " + decimal(int64(cv.floor)) + " free): new covers aren't saved", "warn"
	}
	if cv.bytes >= cv.limit/10*9 {
		return s + " · almost full: older covers are removed early, a larger -covers keeps more", "warn"
	}
	return s, "good"
}

// decimal is a size in the units -covers takes them in: 1 GB is 10⁹ bytes, so the limit reads as it was given.
func decimal(n int64) string {
	switch {
	case n >= 1e9:
		return strconv.FormatFloat(float64(n/1e8)/10, 'f', -1, 64) + " GB"
	case n >= 1e6:
		return strconv.FormatFloat(float64(n/1e5)/10, 'f', -1, 64) + " MB"
	case n >= 1e3:
		return strconv.FormatInt((n+500)/1e3, 10) + " kB"
	}
	return strconv.FormatInt(n, 10) + " bytes"
}

func mustSize(s string) int64 {
	n, err := parseSize(s)
	if err != nil {
		panic(err)
	}
	return n
}

// parseSize reads -covers: a size such as 1GB or 500MB, or 0 for no copies.
func parseSize(s string) (int64, error) {
	t := strings.ToUpper(strings.TrimSpace(s))
	if t == "0" {
		return 0, nil
	}
	for _, u := range []struct {
		suffix string
		times  float64
	}{{"KB", 1e3}, {"MB", 1e6}, {"GB", 1e9}, {"TB", 1e12}} {
		if n, ok := strings.CutSuffix(t, u.suffix); ok {
			if v, err := strconv.ParseFloat(strings.TrimSpace(n), 64); err == nil && v >= 0 && v*u.times < 1<<62 {
				return int64(v * u.times), nil
			}
			break
		}
	}
	return 0, fmt.Errorf("-covers %q: a size such as 1GB or 500MB, or 0 for no cover copies", s)
}
