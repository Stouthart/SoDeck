package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/xml"
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Music services, Spotify and Qobuz: through the household's own service on Sonos (SMAPI), as the Sonos app reaches
// one. Browsed with Deck's own sign-in (AppLink: the service's page in a browser hands Deck a token; no developer
// account, no address of Deck's to register), played by the speakers with the household's account, as the Sonos app's
// own links in the queue. A room on its own fetches a track of a service whose links are x-sonos-http (Qobuz's) by
// Deck's own address, which sends it on to the address the service gives for it (files.go). The sign-ins are kept in
// Deck's data folder: Spotify's made through the household's player, Qobuz's as a household of Deck's own, with no
// speaker at all.

const (
	spotifyProtocol = "sonos.com-spotify:*:audio/x-spotify:*"
	serviceFlags    = 8232 // a queued track's link's flags, as the Sonos app's
	serviceRoot     = "root"
	smapiNS         = "http://www.sonos.com/Services/1.1"
	linkEvery       = 3 * time.Second  // a sign-in under way is asked about this often,
	linkFor         = 10 * time.Minute // for this long at most
	accountFallback = 1                // the account when none is known: Sonos puts its own in instead
)

// internetHosts are the only hosts on the internet Deck talks to, over HTTPS: the services and their sign-in pages
// (Sonos's Spotify service on sonos.com, Qobuz's on qobuz.com, its covers too), and Spotify's image servers.
var internetHosts = []string{"sonos.com", "scdn.co", "spotifycdn.com", "qobuz.com"}

// newServices are the services Deck reaches, in the order Sources lists them.
func newServices(st *store) []*musicService {
	return []*musicService{
		{name: "Spotify", slug: "spotify", host: "sonos.com", ids: "spotify:", appends: true, st: st},
		{name: "Qobuz", slug: "qobuz", host: "qobuz.com", http: true, sid: 31, uri: "https://www.qobuz.com/api.xml/0.3/sonos",
			st: st},
	}
}

// internetURL is raw when it's an HTTPS URL on one of internetHosts.
func internetURL(raw string) (*url.URL, bool) {
	return httpsURL(raw, internetHosts...)
}

// httpsURL is raw when it's an HTTPS URL, without a user, on one of domains or below it.
func httpsURL(raw string, domains ...string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return nil, false
	}
	h := strings.ToLower(u.Hostname())
	for _, d := range domains {
		if h == d || strings.HasSuffix(h, "."+d) {
			return u, true
		}
	}
	return nil, false
}

// internet is the client for those hosts: names looked up as usual, no proxy, no redirects, within a deadline.
var internet = &http.Client{
	Transport: &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
		ForceAttemptHTTP2:     true,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       time.Minute,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Timeout:       lanDeadline,
}

// smapiFault is the service refusing a call: its faultcode without the prefix (as Client.TokenRefreshRequired gives
// TokenRefreshRequired), its ExceptionInfo (as NOT_LINKED_RETRY), its faultstring, the renewed sign-in a refresh
// brings along, and the reply's HTTP status.
type smapiFault struct {
	code, info, text, token, key string
	status                       int
}

func (e *smapiFault) Error() string { return strings.TrimSpace(e.code + " " + e.info) }

// gone: the service refused a call as for something it doesn't have (any more): Qobuz answers an album it has
// withdrawn with Server.ServiceUnknownError and 404 as its text, in a reply of HTTP 500; ItemNotFound is the
// services' own code for it.
func gone(err error) bool {
	f, ok := errors.AsType[*smapiFault](err)
	return ok && (f.text == "404" || f.info == "404" || f.status == http.StatusNotFound ||
		strings.HasSuffix(f.code, "ItemNotFound"))
}

// goneNote says a level of service (its kind, as album) is gone, for its page: what may have become of it.
func goneNote(service, kind string) string {
	switch kind {
	case "album", "track":
		return service + " no longer has this " + kind + ". It may have been withdrawn, or replaced by another edition."
	case "playlist", "artist":
		return service + " no longer has this " + kind + ". It may have been withdrawn."
	}
	return service + " no longer has this. It may have been withdrawn."
}

// noAnswer is a page's note for what didn't answer: its name, and why.
func noAnswer(name string, err error) string { return name + " didn't answer: " + err.Error() + "." }

// sourceNoAnswer is noAnswer for source s, asked for id: goneNote where its service no longer has it, as an album
// withdrawn that a favorites list still holds.
func sourceNoAnswer(s *server, id string, err error) string {
	if s.Kind == kindService && gone(err) {
		return goneNote(s.Name, s.sv.kind(id))
	}
	return noAnswer(s.Name, err)
}

var errUnlinked = errors.New("not linked")

// musicService is a music service Deck reaches: what it is, and the sign-in under way, if any; the sign-in itself is in
// the store.
type musicService struct {
	name string // as the speakers list it, and as Deck shows it
	slug string // its source's address, its Settings card's, and its sign-in's key in the settings
	host string // where its service is, over HTTPS: the only place its sign-in goes
	ids  string // its ids' own start, before their kind: spotify: as in spotify:album:…
	http bool   // its tracks' links are x-sonos-http, ending in their file's kind: a room on its own fetches them too
	// appends: its playlists grow at their end, as a person adds songs to their own, so their order turned round is
	// newest first (Recently added); not Qobuz's, put together by its editors in their own order.
	appends bool
	// sid and uri are the service's number and address on Sonos, the same in every household, for a service Deck
	// signs in to as a household of its own (ownHousehold), with no speaker: Qobuz. 0 and "" for one whose sign-in
	// goes through the household's player: Spotify.
	sid int
	uri string

	st      *store
	mu      sync.Mutex
	pending *serviceLink
	failed  string                   // the last sign-in's failure, shown once
	levels  map[string]serviceLevel  // whole levels read for a sort (allKept), by id; under mu
	streams map[string]serviceStream // tracks' addresses for a room on its own (stream), by id; under mu
	// gen counts the sign-ins: one more at each sign-in and unlink, under mu, as the store changes. A request
	// keeps nothing, and unlinks nothing, for a sign-in other than the one it started with.
	gen uint64
}

// serviceLogin is Deck's sign-in, as kept in the settings: the household's service (its number and address), the
// household, the player it was made for, the token and key, the account's name, and the household's account as its
// links name it (sn=2), 0 while unknown.
type serviceLogin struct {
	Service   int    `json:"service"`
	URI       string `json:"uri"`
	Household string `json:"household"`
	Device    string `json:"device"`
	Token     string `json:"token"`
	Key       string `json:"key"`
	Nickname  string `json:"nickname,omitempty"`
	Account   int    `json:"account,omitempty"`
	gen       uint64 // which sign-in it was read as (service.gen); not kept
}

// serviceLink is a sign-in under way: the service's page for it, and what Deck asks with until it's done.
type serviceLink struct {
	URL, code, device      string
	service                int
	uri, household, serial string
	cancel                 context.CancelFunc
	started                time.Time
}

// serviceLevel is a whole level as read, and when.
type serviceLevel struct {
	es []entry
	at time.Time
}

// serviceStream is a track's address as the service gave it, and when.
type serviceStream struct {
	url string
	at  time.Time
}

const (
	levelAge   = time.Minute // a sorted level's pages, one after the other, come from one read of it
	levelKept  = 8           // levels kept at most: the ones being paged through
	streamAge  = time.Hour   // a track's address, asked once for its seeks and a Previous: Qobuz's lasts a day
	streamKept = 64          // tracks' addresses kept at most
)

// prune makes room in m for one more: what is age old goes first; past most, the oldest.
func prune[V any](m map[string]V, at func(V) time.Time, age time.Duration, most int) {
	for k, v := range m {
		if time.Since(at(v)) >= age {
			delete(m, k)
		}
	}
	if len(m) >= most {
		oldest := ""
		for k, v := range m {
			if oldest == "" || at(v).Before(at(m[oldest])) {
				oldest = k
			}
		}
		delete(m, oldest)
	}
}

// levelKey is the key a whole level is kept by: the one read from its end (tail) apart from the one read from its start.
func levelKey(id string, tail bool) string {
	if tail {
		return id + "\x00end"
	}
	return id
}

// serviceURL is raw when it's an HTTPS URL on the service's host: the only place its sign-in goes.
func (sv *musicService) serviceURL(raw string) (*url.URL, bool) {
	return httpsURL(raw, sv.host)
}

// kind is what an id of the service names, as album, playlist or track: "" for one without the service's own start.
func (sv *musicService) kind(id string) string {
	rest, ok := strings.CutPrefix(id, sv.ids)
	if !ok {
		return ""
	}
	k, _, _ := strings.Cut(rest, ":")
	return k
}

// smapi makes one call to the service at uri: its reply, or a smapiFault when it refuses.
func (sv *musicService) smapi(ctx context.Context, uri, action, credentials, args string) ([]byte, error) {
	u, ok := sv.serviceURL(uri)
	if !ok {
		return nil, errors.New("not an HTTPS address of " + sv.name + "'s service")
	}
	body := `<?xml version="1.0" encoding="utf-8"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/">` +
		`<s:Header><credentials xmlns="` + smapiNS + `">` + credentials + `</credentials></s:Header><s:Body><` + action +
		` xmlns="` + smapiNS + `">` + args + `</` + action + `></s:Body></s:Envelope>`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Content-Type", `text/xml; charset="utf-8"`)
	req.Header["SOAPACTION"] = []string{`"` + smapiNS + "#" + action + `"`}
	status, b, err := fetch(internet, req)
	if err != nil {
		return nil, err
	}
	if status == http.StatusOK && bytes.Contains(b, []byte(action+"Response")) {
		return b, nil
	}
	f := fields(b, "faultcode", "ExceptionInfo", "faultstring", "authToken", "privateKey")
	if f["faultcode"] == "" {
		return nil, &statusError{status: status}
	}
	_, code, _ := strings.Cut(f["faultcode"], ":")
	return nil, &smapiFault{cmp.Or(code, f["faultcode"]), f["ExceptionInfo"], f["faultstring"], f["authToken"], f["privateKey"],
		status}
}

// fields is the first text of each of names, leaves anywhere in a reply, by their local names.
func fields(b []byte, names ...string) map[string]string {
	out := map[string]string{}
	if !plainXML(b) {
		return out
	}
	d := newXML(bytes.NewReader(b))
	for {
		tok, err := d.Token()
		if err != nil {
			return out
		}
		if e, ok := tok.(xml.StartElement); ok {
			for _, n := range names {
				if e.Name.Local == n {
					if _, done := out[n]; !done {
						s, _ := elementText(d)
						out[n] = strings.TrimSpace(s)
					}
					break
				}
			}
		}
	}
}

// allKept is all, read once a minute at most per level: a sorted level's next page, or a ⋮ on it, needn't read up
// to 2,000 entries again. A copy each time, as its page puts it in order.
func (sv *musicService) allKept(ctx context.Context, host, id string, tail bool) ([]entry, error) {
	key := levelKey(id, tail)
	sv.mu.Lock()
	if l, ok := sv.levels[key]; ok && time.Since(l.at) < levelAge {
		sv.mu.Unlock()
		return slices.Clone(l.es), nil
	}
	gen := sv.gen
	sv.mu.Unlock()
	es, err := sv.all(ctx, host, id, tail)
	if err != nil {
		return nil, err
	}
	sv.mu.Lock()
	if sv.gen != gen { // read with a sign-in gone since: not kept for the next
		sv.mu.Unlock()
		return es, nil
	}
	if sv.levels == nil {
		sv.levels = map[string]serviceLevel{}
	}
	prune(sv.levels, func(l serviceLevel) time.Time { return l.at }, levelAge, levelKept)
	sv.levels[key] = serviceLevel{es, time.Now()}
	sv.mu.Unlock()
	return slices.Clone(es), nil
}

// login is the sign-in kept, and which one it is (gen).
func (sv *musicService) login() (serviceLogin, bool) {
	sv.mu.Lock()
	defer sv.mu.Unlock()
	s := sv.st.get()
	k := *s.login(sv.slug)
	if k == nil || k.Token == "" {
		return serviceLogin{gen: sv.gen}, false
	}
	l := *k
	l.gen = sv.gen
	return l, true
}

// still makes change to the sign-in kept while that's l's, the one a request started with; false when another
// came, or none is left.
func (sv *musicService) still(l serviceLogin, change func(*serviceLogin)) bool {
	sv.mu.Lock()
	defer sv.mu.Unlock()
	if sv.gen != l.gen {
		return false
	}
	sv.st.update(func(s *settings) {
		if k := s.login(sv.slug); *k != nil { // a copy: one read before keeps what it read
			c := **k
			change(&c)
			*k = &c
		}
	})
	return true
}

// signedOut makes the sign-in kept none: another can come. Under mu.
func (sv *musicService) signedOut() error {
	sv.gen++
	sv.levels, sv.streams = nil, nil // the next may be another account: no level or address of this one
	return sv.st.update(func(s *settings) { *s.login(sv.slug) = nil })
}

func (sv *musicService) linked() bool { _, ok := sv.login(); return ok }

// nickname is the account's name, as the service said it at the sign-in; "" when it didn't.
func (sv *musicService) nickname() string { l, _ := sv.login(); return l.Nickname }

func serviceCredentials(device string, l *serviceLogin) string {
	c := "<deviceId>" + esc(device) + "</deviceId><deviceProvider>Sonos</deviceProvider>"
	if l != nil {
		c += "<loginToken><token>" + esc(l.Token) + "</token><key>" + esc(l.Key) + "</key><householdId>" +
			esc(l.Household) + "</householdId></loginToken>"
	}
	return c
}

// find is the household's service in a player's list (ListAvailableServices): its number and its address, which
// must be on the service's host, over HTTPS: the sign-in goes there and nowhere else.
func (sv *musicService) find(list string) (int, string, bool) {
	if !plainText(list) {
		return 0, "", false
	}
	d := newXML(strings.NewReader(list))
	for {
		tok, err := d.Token()
		if err != nil {
			return 0, "", false
		}
		e, ok := tok.(xml.StartElement)
		if !ok || e.Name.Local != "Service" || attr(e, "Name") != sv.name {
			continue
		}
		id, err := strconv.Atoi(attr(e, "Id"))
		uri := cmp.Or(attr(e, "SecureUri"), attr(e, "Uri"))
		if _, ok := sv.serviceURL(uri); err == nil && id > 0 && id <= 99999 && ok {
			return id, uri, true
		}
	}
}

// start begins a sign-in: as Deck's own household for a service it has the address of (Qobuz), else from the player
// at host. The service gives its page for it; Deck asks every linkEvery whether it's done, for linkFor at most, and
// keeps the sign-in once it is.
func (sv *musicService) start(ctx context.Context, host string) error {
	service, uri, household, serial := sv.sid, sv.uri, "", ""
	var err error
	if uri != "" {
		household, err = sv.ownHousehold()
		serial = household // its only device: Deck itself
	} else {
		service, uri, household, serial, err = sv.fromPlayer(ctx, host)
	}
	if err != nil {
		return err
	}
	reply, err := sv.smapi(ctx, uri, "getAppLink", serviceCredentials(serial, nil), "<householdId>"+esc(household)+
		"</householdId><hardware>"+esc(runtime.GOOS+" "+runtime.GOARCH)+"</hardware><osVersion>"+esc(runtime.Version())+
		"</osVersion><sonosAppName>SoDeck</sonosAppName><callbackPath></callbackPath>")
	if err != nil {
		return err
	}
	f := fields(reply, "regUrl", "linkCode", "linkDeviceId")
	page, ok := internetURL(f["regUrl"])
	if !ok || f["linkCode"] == "" {
		return errors.New("no sign-in page from " + sv.name)
	}
	lctx, cancel := context.WithTimeout(context.Background(), linkFor)
	l := &serviceLink{URL: page.String(), code: f["linkCode"], device: f["linkDeviceId"], service: service, uri: uri,
		household: household, serial: serial, cancel: cancel, started: time.Now()}
	sv.mu.Lock()
	if sv.pending != nil {
		sv.pending.cancel()
	}
	sv.pending, sv.failed = l, ""
	sv.mu.Unlock()
	go sv.wait(lctx, l)
	return nil
}

// fromPlayer is what a sign-in needs from the household's player at host: its service's number and address, the
// household, and the player's serial, as its device.
func (sv *musicService) fromPlayer(ctx context.Context, host string) (service int, uri, household, serial string, err error) {
	ask := func(path, service, action, args, name string) (string, error) {
		out, err := soap(ctx, "http://"+host+path, service, action, args, name)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(out[0]), nil
	}
	list, err := ask("/MusicServices/Control", "MusicServices", "ListAvailableServices", "", "AvailableServiceDescriptorList")
	if err != nil {
		return 0, "", "", "", err
	}
	service, uri, ok := sv.find(list)
	if !ok {
		return 0, "", "", "", errors.New("the speakers have no " + sv.name + " service: add " + sv.name + " in the Sonos app first")
	}
	if household, err = ask("/DeviceProperties/Control", "DeviceProperties", "GetHouseholdID", "", "CurrentHouseholdID"); err != nil {
		return 0, "", "", "", err
	}
	serial, err = ask("/SystemProperties/Control", "SystemProperties", "GetString",
		"<VariableName>R_TrialZPSerial</VariableName>", "StringValue")
	if err != nil || household == "" || serial == "" {
		return 0, "", "", "", cmp.Or(err, errors.New("no household"))
	}
	return service, uri, household, serial, nil
}

// ownHousehold is Deck's own household, as a service it signs in to with no speaker knows it: made at the first such
// sign-in, and kept in the settings for every one after, so Deck stays one household to the service.
func (sv *musicService) ownHousehold() (string, error) {
	if h := sv.st.get().Household; h != "" {
		return h, nil
	}
	var h string
	err := sv.st.update(func(s *settings) {
		if s.Household == "" {
			s.Household = "SoDeck_" + rand.Text()
		}
		h = s.Household
	})
	return h, err
}

// wait asks whether l's page has given its sign-in, until it has, it's canceled, or linkFor is up.
func (sv *musicService) wait(ctx context.Context, l *serviceLink) {
	t := time.NewTicker(linkEvery)
	defer t.Stop()
	defer l.cancel()
	for {
		select {
		case <-ctx.Done():
			sv.finish(l, nil, "The sign-in took too long. Link again to try once more.")
			return
		case <-t.C:
		}
		dev := ""
		if l.device != "" {
			dev = "<linkDeviceId>" + esc(l.device) + "</linkDeviceId>"
		}
		reply, err := sv.smapi(ctx, l.uri, "getDeviceAuthToken", serviceCredentials(l.serial, nil), "<householdId>"+
			esc(l.household)+"</householdId><linkCode>"+esc(l.code)+"</linkCode>"+dev+"<callbackPath></callbackPath>")
		f, fault := errors.AsType[*smapiFault](err)
		switch {
		case fault && (f.info == "NOT_LINKED_RETRY" || strings.HasSuffix(f.code, "NOT_LINKED_RETRY")):
			continue
		case err != nil && ctx.Err() == nil && !fault:
			continue // the network, for a moment: ask again
		case err != nil:
			if ctx.Err() == nil {
				sv.finish(l, nil, sv.name+" refused the sign-in: "+err.Error()+".")
			} else {
				sv.finish(l, nil, "The sign-in took too long. Link again to try once more.")
			}
			return
		}
		g := fields(reply, "authToken", "privateKey", "nickname")
		if g["authToken"] == "" || g["privateKey"] == "" {
			sv.finish(l, nil, sv.name+" gave no sign-in.")
			return
		}
		sv.finish(l, &serviceLogin{Service: l.service, URI: l.uri, Household: l.household, Device: l.serial,
			Token: g["authToken"], Key: g["privateKey"], Nickname: g["nickname"]}, "")
		return
	}
}

// finish ends sign-in l, while it's still the one under way: kept when it gave one, else why not.
func (sv *musicService) finish(l *serviceLink, login *serviceLogin, why string) {
	sv.mu.Lock()
	defer sv.mu.Unlock()
	if sv.pending != l {
		return // canceled, or another started
	}
	sv.pending = nil
	if login == nil {
		sv.failed = why
		return
	}
	sv.gen++
	sv.levels, sv.streams = nil, nil // another sign-in, maybe another account: no level or address of the one before
	if err := sv.st.update(func(s *settings) { *s.login(sv.slug) = login }); err != nil {
		sv.failed = "The sign-in couldn't be saved: " + err.Error() + "."
	}
}

func (sv *musicService) cancel() {
	sv.mu.Lock()
	defer sv.mu.Unlock()
	sv.cancelLocked()
}

func (sv *musicService) cancelLocked() {
	if sv.pending != nil {
		sv.pending.cancel()
		sv.pending = nil
	}
}

func (sv *musicService) unlink() error {
	sv.mu.Lock()
	defer sv.mu.Unlock()
	sv.cancelLocked()
	return sv.signedOut()
}

// state is the sign-in as Settings shows it: the page of one under way, and why the last one failed (shown once).
func (sv *musicService) state() (page, failed string) {
	sv.mu.Lock()
	defer sv.mu.Unlock()
	if sv.pending != nil {
		page = sv.pending.URL
	}
	failed, sv.failed = sv.failed, ""
	return page, failed
}

// call makes action with the sign-in. A token the service renews on the way is kept, and the call made once more;
// one it refuses outright unlinks the service. Either while the sign-in is still the one the call started with, and
// an unlink only while its token is still the one refused.
func (sv *musicService) call(ctx context.Context, action, args string) ([]byte, serviceLogin, error) {
	l, ok := sv.login()
	if !ok {
		return nil, l, errUnlinked
	}
	for try := 0; ; try++ {
		b, err := sv.smapi(ctx, l.URI, action, serviceCredentials(l.Device, &l), args)
		f, fault := errors.AsType[*smapiFault](err)
		switch {
		case err == nil:
			return b, l, nil
		case !fault:
			return nil, l, err
		case try == 0 && strings.HasSuffix(f.code, "TokenRefreshRequired") && f.token != "" && f.key != "":
			l.Token, l.Key = f.token, f.key
			old := l
			sv.still(l, func(k *serviceLogin) { k.Token, k.Key = old.Token, old.Key })
			continue
		case strings.HasSuffix(f.code, "AuthTokenExpired") || strings.HasSuffix(f.code, "LoginUnauthorized") ||
			strings.HasSuffix(f.code, "LoginInvalid"):
			sv.mu.Lock() // refused what this call sent: not a token renewed by another call meanwhile
			s := sv.st.get()
			k := *s.login(sv.slug)
			gone := sv.gen == l.gen && k != nil && k.Token == l.Token && k.Key == l.Key
			if gone {
				sv.signedOut()
			}
			sv.mu.Unlock()
			if gone {
				return nil, l, errUnlinked
			}
		}
		return nil, l, err
	}
}

// learn finds the household's account, as its number in the speakers' own links of the service (sn=2): in the
// queue of the player at host, else its favorites. Kept once found; while none has one, Sonos puts its own in. Not
// accountFallback, the number Deck's own links have meanwhile, which a speaker may keep as it was given.
func (sv *musicService) learn(ctx context.Context, host string, l serviceLogin) {
	re := regexp.MustCompile(`[?&](?:amp;)?sid=` + strconv.Itoa(l.Service) + `&(?:amp;)?flags=\d+&(?:amp;)?sn=(\d{1,5})(?:\D|$)`)
	for _, where := range []string{"Q:0", "FV:2"} {
		out, err := soap(ctx, "http://"+host+"/MediaServer/ContentDirectory/Control", "ContentDirectory", "Browse",
			"<ObjectID>"+where+"</ObjectID><BrowseFlag>BrowseDirectChildren</BrowseFlag><Filter>res</Filter>"+
				"<StartingIndex>0</StartingIndex><RequestedCount>100</RequestedCount><SortCriteria></SortCriteria>", "Result")
		if err != nil {
			continue
		}
		for _, m := range re.FindAllStringSubmatch(out[0], -1) {
			if n, _ := strconv.Atoi(m[1]); n > 0 && n != accountFallback {
				sv.still(l, func(k *serviceLogin) { k.Account = n })
				return
			}
		}
	}
}

// relearn is learn from the queue of the player at host, while the account isn't known: there an album or playlist
// just queued (the older way, loadContainer) has the household's own number.
func (sv *musicService) relearn(ctx context.Context, host string) {
	if l, ok := sv.login(); ok && l.Account <= 0 {
		sv.learn(ctx, host, l)
	}
}

// browse reads a page of id's children from start, at most count (100). At the top, the household's account is
// learned from the player at host while it isn't known.
func (sv *musicService) browse(ctx context.Context, host, id string, start, count int) (page, error) {
	if l, ok := sv.login(); ok && id == serviceRoot && start == 0 && l.Account <= 0 && host != "" {
		sv.learn(ctx, host, l)
	}
	b, l, err := sv.call(ctx, "getMetadata", "<id>"+esc(id)+"</id><index>"+strconv.Itoa(max(start, 0))+"</index><count>"+
		strconv.Itoa(min(max(count, 1), 100))+"</count>")
	if err != nil {
		return page{}, err
	}
	return sv.page(b, id, l.Service, cmp.Or(max(l.Account, 0), accountFallback)), nil
}

// reader is browse for one level, for fullPage.
func (sv *musicService) reader(host, id string) reader {
	return func(ctx context.Context, start, count int) (page, error) {
		return sv.browse(ctx, host, id, start, count)
	}
}

// before is how many times id's list has track before place; where it can't be read, as many as a queue holds.
func (sv *musicService) before(ctx context.Context, host, id, track string, place int) int {
	n := 0
	for start := 0; start < place; {
		p, err := sv.browse(ctx, host, id, start, place-start)
		if err != nil || p.Returned <= 0 {
			return maxQueue
		}
		for _, e := range p.Entries {
			if e.ID == track {
				n++
			}
		}
		start += p.Returned
	}
	return n
}

// tracks reads id's playable tracks over its pages from start, up to maxQueue, only forward: what a play queues;
// total is the container's size.
func (sv *musicService) tracks(ctx context.Context, host, id string, start int) ([]entry, int, error) {
	var out []entry
	total := 0
	for pages := 0; len(out) < maxQueue && pages < 50; pages++ {
		p, err := sv.browse(ctx, host, id, start, 100)
		if err != nil {
			return nil, 0, err
		}
		total = p.Total
		out = addPlayable(out, p.Entries, start)
		if p.Returned <= 0 {
			break
		}
		if start += p.Returned; start >= p.Total {
			break
		}
	}
	return out[:min(len(out), maxQueue)], total, nil
}

// chain is a service level's path from the top, as its address carries it: each level's place in the one above and
// its id, "4:yourmusic_root", down to the level itself.
type chain []string

// chainOf is the path in an address (its p values) when it ends at id; else none.
func chainOf(p []string, id string) chain {
	if len(p) == 0 || len(p) > 20 || !strings.HasSuffix(p[len(p)-1], ":"+id) {
		return nil
	}
	for _, s := range p {
		if at, _, ok := strings.Cut(s, ":"); !ok || at == "" || strings.Trim(at, "0123456789") != "" {
			return nil
		}
	}
	return chain(p)
}

// step is level i's place in the one above, and its id.
func (c chain) step(i int) (int, string) {
	at, id, _ := strings.Cut(c[i], ":")
	n, _ := strconv.Atoi(at)
	return n, id
}

// parent is the id of the level level i is listed in: the top's for the first.
func (c chain) parent(i int) string {
	if i == 0 {
		return serviceRoot
	}
	_, id := c.step(i - 1)
	return id
}

// query is the path as an address's p values.
func (c chain) query() string {
	var b strings.Builder
	for _, s := range c {
		b.WriteString("&p=")
		b.WriteString(url.QueryEscape(s))
	}
	return b.String()
}

// trackLink is a track's link in the queue, as the Sonos app queues one: service, the household's account. An
// x-sonos-http link ends in the kind of file the service sends (mime), as .mp3.
func (sv *musicService) trackLink(id, mime string, service, account int) string {
	link := "x-sonos-spotify:" + strings.ReplaceAll(id, ":", "%3a")
	if sv.http {
		link = "x-sonos-http:" + strings.ReplaceAll(id, ":", "%3a") + mimeExt(mime)
	}
	return link + "?sid=" + strconv.Itoa(service) + "&flags=" + strconv.Itoa(serviceFlags) + "&sn=" + strconv.Itoa(account)
}

// mimeExt is the file kind an x-sonos-http link of mime ends in: audio/mp3 and audio/mpeg as .mp3, audio/flac as .flac.
func mimeExt(mime string) string {
	_, sub, _ := strings.Cut(strings.ToLower(mime), "/")
	if ext := "." + strings.TrimPrefix(sub, "x-"); ext != ".mpeg" && linkExtRE.MatchString(ext) {
		return ext
	}
	return ".mp3"
}

// linkID is the service's own id in a queued track's link, x-sonos-spotify:spotify%3atrack%3a…?sid=… or
// x-sonos-http:track%3a…%3a5.mp3?sid=…: unescaped, without the file kind an x-sonos-http link ends in.
func linkID(link string) (string, bool) {
	rest, ok := strings.CutPrefix(link, "x-sonos-spotify:")
	if !ok {
		if rest, ok = strings.CutPrefix(link, "x-sonos-http:"); !ok {
			return "", false
		}
		rest, _, _ = strings.Cut(rest, "?")
		rest = linkExtRE.ReplaceAllString(rest, "")
	}
	rest, _, _ = strings.Cut(rest, "?")
	id, err := url.PathUnescape(rest)
	return id, err == nil && id != ""
}

// linkProtocol is the protocol a service's track of link is queued with: Spotify's own, or an x-sonos-http link's
// by the file kind it ends in.
func linkProtocol(link string) string {
	if strings.HasPrefix(link, "x-sonos-spotify:") {
		return spotifyProtocol
	}
	p, _, _ := strings.Cut(link, "?")
	return "sonos.com-http:*:" + cmp.Or(audioTypes[strings.ToLower(path.Ext(p))], "*") + ":*"
}

// serviceRes: r is a track of a service the speaker opens itself, as Deck queues one (sonos.com-spotify, sonos.com-http).
func serviceRes(r *res) bool { return strings.HasPrefix(r.ProtocolInfo, "sonos.com-") }

// serviceFormatless: r is a music service's track, as Deck queues one for a speaker (serviceRes), or for a room on its own
// by Deck's own address for its x-sonos-http link (/file), as a SoPlay room's queue gives it back.
func serviceFormatless(r *res) bool {
	if serviceRes(r) {
		return true
	}
	if !strings.Contains(r.URL, "/file?") || !strings.Contains(r.URL, "x-sonos-http") { // a track's link, not parsed
		return false
	}
	u, err := url.Parse(r.URL)
	return err == nil && u.Path == "/file" && strings.HasPrefix(u.Query().Get("u"), "x-sonos-http:")
}

// serviceItem is a queued service track's id, as the Sonos app gives it: its kind's prefix, then its escaped id.
func serviceItem(id string) string { return "10032020" + strings.ReplaceAll(id, ":", "%3a") }

// serviceDesc is the tag naming the household's service, by the link's sid, as the Sonos app sends it.
func serviceDesc(uri string) string {
	n, _ := strconv.Atoi(serviceID(uri))
	n = n*256 + 7
	return `<desc id="cdudn" nameSpace="urn:schemas-rinconnetworks-com:metadata-1-0/">SA_RINCON` + strconv.Itoa(n) +
		"_X_#Svc" + strconv.Itoa(n) + "-0-Token</desc>"
}

// containerOf is an album's or playlist's own link in the queue, as Sonos takes a whole one (x-rincon-cpcontainer,
// Sonos's id for it, the service's tag), and its metadata: one request, and Sonos queues its tracks itself, in their
// order. ok is false for anything else, as Songs.
func (sv *musicService) containerOf(id, title string, service, account int) (uri, didl string, ok bool) {
	item, class, ok := sv.containerItem(id)
	if !ok || service < 1 || service > 99_999 || account <= 0 {
		return "", "", false
	}
	n := strconv.Itoa(service*256 + 7)
	didl = `<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/" ` +
		`xmlns:r="urn:schemas-rinconnetworks-com:metadata-1-0/" xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/">` +
		`<item id="` + esc(item) + `" parentID="" restricted="true"><dc:title>` + esc(title) + "</dc:title><upnp:class>" +
		class + `</upnp:class><desc id="cdudn" nameSpace="urn:schemas-rinconnetworks-com:metadata-1-0/">SA_RINCON` + n +
		"_X_#Svc" + n + "-0-Token</desc></item></DIDL-Lite>"
	return "x-rincon-cpcontainer:" + item + "?sid=" + strconv.Itoa(service) + "&flags=8300&sn=" + strconv.Itoa(account), didl, true
}

// containerItem is Sonos's id for an album or playlist of the service (id), as its link and metadata name it, and
// its class; ok is false for anything else, and for an id that would add to its link's query (?, &, #, %, space).
func (sv *musicService) containerItem(id string) (item, class string, ok bool) {
	if strings.ContainsAny(id, "?&#% \t\r\n") {
		return "", "", false
	}
	switch sv.kind(id) {
	case "album":
		return "1004206c" + strings.ReplaceAll(id, ":", "%3a"), "object.container.album.musicAlbum", true
	case "playlist":
		return "1006206c" + strings.ReplaceAll(id, ":", "%3a"), "object.container.playlistContainer", true
	}
	return "", "", false
}

// cover is a track's cover on the service's servers, as the service gives it (getMediaMetadata), for a favorite
// saved as the Sonos app saves one; "" when it gives none, or none there.
func (sv *musicService) cover(ctx context.Context, id string) string {
	b, _, err := sv.call(ctx, "getMediaMetadata", "<id>"+esc(id)+"</id>")
	if err != nil {
		return ""
	}
	if u, ok := internetURL(fields(b, "albumArtURI")["albumArtURI"]); ok {
		return u.String()
	}
	return ""
}

// stream is the address the service gives for the track of id (getMediaURI), for a room on its own to fetch: a
// plain web address, which asks for no headers of the service's own. Kept streamAge, as the room fetches the track
// again at each seek, and at Previous.
func (sv *musicService) stream(ctx context.Context, id string) (string, error) {
	sv.mu.Lock()
	if s, ok := sv.streams[id]; ok && time.Since(s.at) < streamAge {
		sv.mu.Unlock()
		return s.url, nil
	}
	gen := sv.gen
	sv.mu.Unlock()
	b, _, err := sv.call(ctx, "getMediaURI", "<id>"+esc(id)+"</id>")
	if err != nil {
		return "", err
	}
	f := fields(b, "getMediaURIResult", "header")
	u, err := url.Parse(f["getMediaURIResult"])
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || u.User != nil || f["header"] != "" {
		return "", errors.New("no address a room on its own can fetch")
	}
	sv.mu.Lock()
	if sv.gen == gen { // asked with a sign-in gone since: not kept for the next
		if sv.streams == nil {
			sv.streams = map[string]serviceStream{}
		}
		prune(sv.streams, func(s serviceStream) time.Time { return s.at }, streamAge, streamKept)
		sv.streams[id] = serviceStream{u.String(), time.Now()}
	}
	sv.mu.Unlock()
	return u.String(), nil
}

// formats are the qualities a service's track id may end in, in Qobuz's numbers: 5 MP3, 6 CD, 7 up to 24-bit
// 96 kHz, 27 up to 24-bit 192 kHz.
var formats = map[string]bool{"5": true, "6": true, "7": true, "27": true}

// inQuality is the id of the track of id in quality q, 7 or 27, the two a room on its own may ask (X-Deck-Quality):
// the format its id ends in (track:<n>:5) swapped for q. The most it gets: a track made below that comes as made. id
// as it is for another q, or an id that ends in no format.
func inQuality(id, q string) string {
	i := strings.LastIndexByte(id, ':')
	if q != "7" && q != "27" || i < 0 || !formats[id[i+1:]] {
		return id
	}
	return id[:i+1] + q
}

// container is containerOf for the household's service and account, while linked.
func (sv *musicService) container(id, title string) (string, string, bool) {
	l, ok := sv.login()
	if !ok {
		return "", "", false
	}
	return sv.containerOf(id, title, l.Service, cmp.Or(max(l.Account, 0), accountFallback))
}

// page reads a getMetadata reply: its collections as containers, its tracks as queue links of service and the
// household's account; anything else, as an episode, shows but doesn't play. parent is the level read, for the
// trail.
func (sv *musicService) page(b []byte, parent string, service, account int) page {
	var p page
	if !plainXML(b) {
		return p
	}
	d := newXML(bytes.NewReader(b))
	f := map[string]string{}
	kind, depth, level := "", 0, 0
	for {
		tok, err := d.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.EndElement:
			if kind != "" && t.Name.Local == kind && depth == level {
				if e, ok := sv.entry(kind == "mediaCollection", f, parent, service, account); ok {
					p.Entries = append(p.Entries, e)
				}
				kind = ""
			}
			depth--
		case xml.StartElement:
			depth++
			name := t.Name.Local
			switch {
			case kind == "" && (name == "mediaCollection" || name == "mediaMetadata"):
				kind, level = name, depth
				clear(f)
			case kind == "" && (name == "total" || name == "count"):
				s, _ := elementText(d)
				depth--
				n, _ := strconv.Atoi(strings.TrimSpace(s))
				if name == "total" {
					p.Total = n
				} else {
					p.Returned = n
				}
			case kind != "":
				switch name {
				case "id", "itemType", "title", "artist", "album", "albumArtURI", "canPlay", "duration", "mimeType":
					// a track's canPlay is in its trackMetadata: false for one gone from the service, or not in this country
					if _, done := f[name]; !done {
						s, _ := elementText(d)
						depth--
						f[name] = strings.TrimSpace(s)
					}
				}
			}
		}
	}
	if p.Returned == 0 {
		p.Returned = len(p.Entries)
	}
	return p
}

func (sv *musicService) entry(collection bool, f map[string]string, parent string, service, account int) (entry, bool) {
	id := f["id"]
	if id == "" {
		return entry{}, false
	}
	art := ""
	if u, ok := internetURL(f["albumArtURI"]); ok {
		art = u.String()
	}
	e := entry{ID: id, Parent: parent, Title: short(f["title"]), Artist: short(f["artist"]), Art: art, Thumb: art, Count: -1}
	if collection {
		e.Container = true
		switch f["itemType"] {
		case "album":
			e.Class = "object.container.album.musicAlbum"
		case "playlist":
			e.Class = "object.container.playlistContainer"
		default:
			e.Class = "object.container"
		}
		return e, true
	}
	e.Class, e.Album = "object.item.audioItem.musicTrack", short(f["album"])
	if f["itemType"] == "track" && sv.kind(id) == "track" && f["canPlay"] != "false" {
		dur := ""
		if s, err := strconv.Atoi(f["duration"]); err == nil && s > 0 {
			dur = hms(s)
		}
		link := sv.trackLink(id, f["mimeType"], service, account)
		e.Res = &res{URL: link, ProtocolInfo: linkProtocol(link), Duration: dur}
	}
	return e, true
}

// The Settings cards' forms: link (a sign-in, from the household's player where the service needs one), cancel one
// under way, unlink.

func (w *web) link(rw http.ResponseWriter, r *http.Request, sv *musicService) {
	host := w.h.housePlayer()
	if host == "" && sv.uri == "" {
		fail(rw, r, "No Sonos speaker found to link "+sv.name+" through.")
		return
	}
	if err := sv.start(r.Context(), host); err != nil {
		log.Printf("%s link: %v", sv.name, err)
		fail(rw, r, sv.name+" couldn't be linked: "+err.Error()+".")
		return
	}
	done(rw, r, sv.slug)
}

func (w *web) cancelLink(rw http.ResponseWriter, r *http.Request, sv *musicService) {
	sv.cancel()
	done(rw, r, sv.slug)
}

func (w *web) unlink(rw http.ResponseWriter, r *http.Request, sv *musicService) {
	if err := sv.unlink(); err != nil {
		fail(rw, r, "The setting couldn't be saved: "+err.Error()+".")
		return
	}
	done(rw, r, sv.slug)
}

// trackOf is the service a queued track's link is of: Spotify's by its form alone, its own (x-sonos-spotify);
// another's, an x-sonos-http link as many services have, by the number its service has here, while linked.
func (w *web) trackOf(link string) *musicService { return serviceOf(w.svcs, link) }

// serviceOf is the service of svcs link is a track of (trackOf), or nil.
func serviceOf(svcs []*musicService, link string) *musicService {
	for _, sv := range svcs {
		if !sv.http && strings.HasPrefix(link, "x-sonos-spotify:") {
			return sv
		}
		if sv.http && strings.HasPrefix(link, "x-sonos-http:") { // the sign-in read only for a service's link
			if l, ok := sv.login(); ok && serviceID(link) == strconv.Itoa(l.Service) {
				return sv
			}
		}
	}
	return nil
}

// fetched: link is a track of a linked service a room on its own fetches by Deck's own address.
func (w *web) fetched(link string) bool {
	sv := w.trackOf(link)
	return sv != nil && sv.http
}
