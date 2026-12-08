package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Spotify: through the household's own Spotify service on Sonos (SMAPI), as the Sonos app reaches
// it. Browsed with Deck's own sign-in (AppLink: Spotify's page in a browser hands Deck a token; no developer account,
// no address of Deck's to register), played by the speakers with the household's Spotify account, as the Sonos app's
// own x-sonos-spotify links in the queue. The sign-in is the household's: kept in Deck's data folder.

const (
	spotifyName     = "Spotify" // the service's name in the speakers' list
	spotifyProtocol = "sonos.com-spotify:*:audio/x-spotify:*"
	spotifyFlags    = 8232 // a queued track's link's flags, as the Sonos app's
	spotifyRoot     = "root"
	smapiNS         = "http://www.sonos.com/Services/1.1"
	linkEvery       = 3 * time.Second  // a sign-in under way is asked about this often,
	linkFor         = 10 * time.Minute // for this long at most
	spotifyFallback = 1                // the account when none is known: Sonos puts its own in instead
)

// internetHosts are the only hosts on the internet Deck talks to, over HTTPS: Sonos's Spotify service and its sign-in
// page (sonos.com), and Spotify's image servers.
var internetHosts = []string{"sonos.com", "scdn.co", "spotifycdn.com"}

// internetURL is raw when it's an HTTPS URL on one of internetHosts.
func internetURL(raw string) (*url.URL, bool) {
	return httpsURL(raw, internetHosts...)
}

// sonosServiceURL is raw when it's an HTTPS URL on sonos.com: the only place the household's Spotify sign-in goes.
func sonosServiceURL(raw string) (*url.URL, bool) {
	return httpsURL(raw, "sonos.com")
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
// TokenRefreshRequired), its ExceptionInfo (as NOT_LINKED_RETRY), and the renewed sign-in a refresh brings along.
type smapiFault struct{ code, info, token, key string }

func (e *smapiFault) Error() string { return strings.TrimSpace("Spotify: " + e.code + " " + e.info) }

var errUnlinked = errors.New("Spotify isn't linked")

// smapi makes one call to the service at uri: its reply, or a smapiFault when it refuses.
func smapi(ctx context.Context, uri, action, credentials, args string) ([]byte, error) {
	u, ok := sonosServiceURL(uri)
	if !ok {
		return nil, errors.New("not an HTTPS address for Sonos's service")
	}
	body := `<?xml version="1.0" encoding="utf-8"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/">` +
		`<s:Header><credentials xmlns="` + smapiNS + `">` + credentials + `</credentials></s:Header><s:Body><` + action +
		` xmlns="` + smapiNS + `">` + args + `</` + action + `></s:Body></s:Envelope>`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", `text/xml; charset="utf-8"`)
	req.Header["SOAPACTION"] = []string{`"` + smapiNS + "#" + action + `"`}
	status, b, err := fetch(internet, req)
	if err != nil {
		return nil, err
	}
	if status == http.StatusOK && bytes.Contains(b, []byte(action+"Response")) {
		return b, nil
	}
	f := fields(b, "faultcode", "ExceptionInfo", "authToken", "privateKey")
	if f["faultcode"] == "" {
		return nil, &statusError{status: status}
	}
	_, code, _ := strings.Cut(f["faultcode"], ":")
	return nil, &smapiFault{cmp.Or(code, f["faultcode"]), f["ExceptionInfo"], f["authToken"], f["privateKey"]}
}

// fields is the first text of each of names, leaves anywhere in a reply, by their local names.
func fields(b []byte, names ...string) map[string]string {
	out := map[string]string{}
	if !plainXML(b) {
		return out
	}
	d := xml.NewDecoder(bytes.NewReader(b))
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

// spotifyLogin is Deck's sign-in, as kept in the settings: the household's service (its number and address), the
// household, the player it was made for, the token and key, the account's name, and the household's account as its
// links name it (sn=2), 0 while unknown.
type spotifyLogin struct {
	Service   int    `json:"service"`
	URI       string `json:"uri"`
	Household string `json:"household"`
	Device    string `json:"device"`
	Token     string `json:"token"`
	Key       string `json:"key"`
	Nickname  string `json:"nickname,omitempty"`
	Account   int    `json:"account,omitempty"`
	gen       uint64 // which sign-in it was read as (spotify.gen); not kept
}

// spotifyLink is a sign-in under way: Spotify's page for it, and what Deck asks with until it's done.
type spotifyLink struct {
	URL, code, device      string
	service                int
	uri, household, serial string
	cancel                 context.CancelFunc
	started                time.Time
}

// spotify is Deck's way to Spotify: the sign-in under way, if any; the sign-in itself is in the store.
type spotify struct {
	st      *store
	mu      sync.Mutex
	pending *spotifyLink
	failed  string                  // the last sign-in's failure, shown once
	levels  map[string]spotifyLevel // whole levels read for a sort (allKept), by id; under mu
	// gen counts the sign-ins: one more at each sign-in and unlink, under mu, as the store changes. A request
	// keeps nothing, and unlinks nothing, for a sign-in other than the one it started with.
	gen uint64
}

// spotifyLevel is a whole level as read, and when.
type spotifyLevel struct {
	es []entry
	at time.Time
}

const (
	levelAge  = time.Minute // a sorted level's pages, one after the other, come from one read of it
	levelKept = 8           // levels kept at most: the ones being paged through
)

// levelKey is the key a whole level is kept by: the one read from its end (tail) apart from the one read from its start.
func levelKey(id string, tail bool) string {
	if tail {
		return id + "\x00end"
	}
	return id
}

// allKept is all, read once a minute at most per level: a sorted level's next page, or a ⋮ on it, needn't read up
// to 2,000 entries again. A copy each time, as its page puts it in order.
func (sp *spotify) allKept(ctx context.Context, host, id string, tail bool) ([]entry, error) {
	key := levelKey(id, tail)
	sp.mu.Lock()
	if l, ok := sp.levels[key]; ok && time.Since(l.at) < levelAge {
		sp.mu.Unlock()
		return slices.Clone(l.es), nil
	}
	gen := sp.gen
	sp.mu.Unlock()
	es, err := sp.all(ctx, host, id, tail)
	if err != nil {
		return nil, err
	}
	sp.mu.Lock()
	if sp.gen != gen { // read with a sign-in gone since: not kept for the next
		sp.mu.Unlock()
		return es, nil
	}
	if sp.levels == nil {
		sp.levels = map[string]spotifyLevel{}
	}
	for k, l := range sp.levels { // the old ones go first; past levelKept, the oldest
		if time.Since(l.at) >= levelAge {
			delete(sp.levels, k)
		}
	}
	if len(sp.levels) >= levelKept {
		oldest := ""
		for k, l := range sp.levels {
			if oldest == "" || l.at.Before(sp.levels[oldest].at) {
				oldest = k
			}
		}
		delete(sp.levels, oldest)
	}
	sp.levels[key] = spotifyLevel{es, time.Now()}
	sp.mu.Unlock()
	return slices.Clone(es), nil
}

// login is the sign-in kept, and which one it is (gen).
func (sp *spotify) login() (spotifyLogin, bool) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	s := sp.st.get()
	if s.Spotify == nil || s.Spotify.Token == "" {
		return spotifyLogin{gen: sp.gen}, false
	}
	l := *s.Spotify
	l.gen = sp.gen
	return l, true
}

// still makes change to the sign-in kept while that's l's, the one a request started with; false when another
// came, or none is left.
func (sp *spotify) still(l spotifyLogin, change func(*spotifyLogin)) bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.gen != l.gen {
		return false
	}
	sp.st.update(func(s *settings) {
		if s.Spotify != nil { // a copy: one read before keeps what it read
			k := *s.Spotify
			change(&k)
			s.Spotify = &k
		}
	})
	return true
}

// signedOut makes the sign-in kept none: another can come. Under mu.
func (sp *spotify) signedOut() error {
	sp.gen++
	sp.levels = nil // the next may be another account: no level of this one
	return sp.st.update(func(s *settings) { s.Spotify = nil })
}

func (sp *spotify) linked() bool { _, ok := sp.login(); return ok }

// nickname is the account's name, as the service said it at the sign-in; "" when it didn't.
func (sp *spotify) nickname() string { l, _ := sp.login(); return l.Nickname }

func spotifyCredentials(device string, l *spotifyLogin) string {
	c := "<deviceId>" + esc(device) + "</deviceId><deviceProvider>Sonos</deviceProvider>"
	if l != nil {
		c += "<loginToken><token>" + esc(l.Token) + "</token><key>" + esc(l.Key) + "</key><householdId>" +
			esc(l.Household) + "</householdId></loginToken>"
	}
	return c
}

// spotifyService is the household's Spotify service in a player's list (ListAvailableServices): its number and its
// address, which must be on sonos.com, over HTTPS: the sign-in goes there and nowhere else.
func spotifyService(list string) (int, string, bool) {
	if !plainText(list) {
		return 0, "", false
	}
	d := xml.NewDecoder(strings.NewReader(list))
	for {
		tok, err := d.Token()
		if err != nil {
			return 0, "", false
		}
		e, ok := tok.(xml.StartElement)
		if !ok || e.Name.Local != "Service" || attr(e, "Name") != spotifyName {
			continue
		}
		id, err := strconv.Atoi(attr(e, "Id"))
		uri := cmp.Or(attr(e, "SecureUri"), attr(e, "Uri"))
		if _, ok := sonosServiceURL(uri); err == nil && id > 0 && id <= 99999 && ok {
			return id, uri, true
		}
	}
}

// start begins a sign-in from the player at host: the household's Spotify service gives Spotify's page for it; Deck
// asks every linkEvery whether it's done, for linkFor at most, and keeps the sign-in once it is.
func (sp *spotify) start(ctx context.Context, host string) error {
	ask := func(path, service, action, args, name string) (string, error) {
		out, err := soap(ctx, "http://"+host+path, service, action, args, name)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(out[0]), nil
	}
	list, err := ask("/MusicServices/Control", "MusicServices", "ListAvailableServices", "", "AvailableServiceDescriptorList")
	if err != nil {
		return err
	}
	service, uri, ok := spotifyService(list)
	if !ok {
		return errors.New("the speakers have no Spotify service: add Spotify in the Sonos app first")
	}
	household, err := ask("/DeviceProperties/Control", "DeviceProperties", "GetHouseholdID", "", "CurrentHouseholdID")
	if err != nil {
		return err
	}
	serial, err := ask("/SystemProperties/Control", "SystemProperties", "GetString",
		"<VariableName>R_TrialZPSerial</VariableName>", "StringValue")
	if err != nil || household == "" || serial == "" {
		return cmp.Or(err, errors.New("no household"))
	}
	reply, err := smapi(ctx, uri, "getAppLink", spotifyCredentials(serial, nil), "<householdId>"+esc(household)+
		"</householdId><hardware>"+esc(runtime.GOOS+" "+runtime.GOARCH)+"</hardware><osVersion>"+esc(runtime.Version())+
		"</osVersion><sonosAppName>UPnP Deck</sonosAppName><callbackPath></callbackPath>")
	if err != nil {
		return err
	}
	f := fields(reply, "regUrl", "linkCode", "linkDeviceId")
	page, ok := internetURL(f["regUrl"])
	if !ok || f["linkCode"] == "" {
		return errors.New("no sign-in page from Spotify")
	}
	lctx, cancel := context.WithTimeout(context.Background(), linkFor)
	l := &spotifyLink{URL: page.String(), code: f["linkCode"], device: f["linkDeviceId"], service: service, uri: uri,
		household: household, serial: serial, cancel: cancel, started: time.Now()}
	sp.mu.Lock()
	if sp.pending != nil {
		sp.pending.cancel()
	}
	sp.pending, sp.failed = l, ""
	sp.mu.Unlock()
	go sp.wait(lctx, l)
	return nil
}

// wait asks whether l's page has given its sign-in, until it has, it's canceled, or linkFor is up.
func (sp *spotify) wait(ctx context.Context, l *spotifyLink) {
	t := time.NewTicker(linkEvery)
	defer t.Stop()
	defer l.cancel()
	for {
		select {
		case <-ctx.Done():
			sp.finish(l, nil, "The sign-in took too long. Link again to try once more.")
			return
		case <-t.C:
		}
		dev := ""
		if l.device != "" {
			dev = "<linkDeviceId>" + esc(l.device) + "</linkDeviceId>"
		}
		reply, err := smapi(ctx, l.uri, "getDeviceAuthToken", spotifyCredentials(l.serial, nil), "<householdId>"+
			esc(l.household)+"</householdId><linkCode>"+esc(l.code)+"</linkCode>"+dev+"<callbackPath></callbackPath>")
		var f *smapiFault
		switch {
		case errors.As(err, &f) && (f.info == "NOT_LINKED_RETRY" || strings.HasSuffix(f.code, "NOT_LINKED_RETRY")):
			continue
		case err != nil && ctx.Err() == nil && !errors.As(err, &f):
			continue // the network, for a moment: ask again
		case err != nil:
			if ctx.Err() == nil {
				sp.finish(l, nil, "Spotify refused the sign-in: "+err.Error()+".")
			} else {
				sp.finish(l, nil, "The sign-in took too long. Link again to try once more.")
			}
			return
		}
		g := fields(reply, "authToken", "privateKey", "nickname")
		if g["authToken"] == "" || g["privateKey"] == "" {
			sp.finish(l, nil, "Spotify gave no sign-in.")
			return
		}
		sp.finish(l, &spotifyLogin{Service: l.service, URI: l.uri, Household: l.household, Device: l.serial,
			Token: g["authToken"], Key: g["privateKey"], Nickname: g["nickname"]}, "")
		return
	}
}

// finish ends sign-in l, while it's still the one under way: kept when it gave one, else why not.
func (sp *spotify) finish(l *spotifyLink, login *spotifyLogin, why string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.pending != l {
		return // canceled, or another started
	}
	sp.pending = nil
	if login == nil {
		sp.failed = why
		return
	}
	sp.gen++
	sp.levels = nil // another sign-in, maybe another account: no level of the one before
	if err := sp.st.update(func(s *settings) { s.Spotify = login }); err != nil {
		sp.failed = "The sign-in couldn't be saved: " + err.Error() + "."
	}
}

func (sp *spotify) cancel() {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.cancelLocked()
}

func (sp *spotify) cancelLocked() {
	if sp.pending != nil {
		sp.pending.cancel()
		sp.pending = nil
	}
}

func (sp *spotify) unlink() error {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.cancelLocked()
	return sp.signedOut()
}

// state is the sign-in as Settings shows it: the page of one under way, and why the last one failed (shown once).
func (sp *spotify) state() (page, failed string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.pending != nil {
		page = sp.pending.URL
	}
	failed, sp.failed = sp.failed, ""
	return page, failed
}

// call makes action with the sign-in. A token the service renews on the way is kept, and the call made once more;
// one it refuses outright unlinks Spotify. Either while the sign-in is still the one the call started with, and an
// unlink only while its token is still the one refused.
func (sp *spotify) call(ctx context.Context, action, args string) ([]byte, spotifyLogin, error) {
	l, ok := sp.login()
	if !ok {
		return nil, l, errUnlinked
	}
	for try := 0; ; try++ {
		b, err := smapi(ctx, l.URI, action, spotifyCredentials(l.Device, &l), args)
		var f *smapiFault
		switch {
		case err == nil:
			return b, l, nil
		case !errors.As(err, &f):
			return nil, l, err
		case try == 0 && strings.HasSuffix(f.code, "TokenRefreshRequired") && f.token != "" && f.key != "":
			l.Token, l.Key = f.token, f.key
			old := l
			sp.still(l, func(k *spotifyLogin) { k.Token, k.Key = old.Token, old.Key })
			continue
		case strings.HasSuffix(f.code, "AuthTokenExpired") || strings.HasSuffix(f.code, "LoginUnauthorized") ||
			strings.HasSuffix(f.code, "LoginInvalid"):
			sp.mu.Lock() // refused what this call sent: not a token renewed by another call meanwhile
			k := sp.st.get().Spotify
			gone := sp.gen == l.gen && k != nil && k.Token == l.Token && k.Key == l.Key
			if gone {
				sp.signedOut()
			}
			sp.mu.Unlock()
			if gone {
				return nil, l, errUnlinked
			}
		}
		return nil, l, err
	}
}

// learn finds the household's Spotify account, as its number in the speakers' own Spotify links (sn=2): in the
// queue of the player at host, else its favorites. Kept once found; while none has one, Sonos puts its own in.
func (sp *spotify) learn(ctx context.Context, host string, l spotifyLogin) {
	re := regexp.MustCompile(`[?&](?:amp;)?sid=` + strconv.Itoa(l.Service) + `&(?:amp;)?flags=\d+&(?:amp;)?sn=(\d{1,5})(?:\D|$)`)
	for _, where := range []string{"Q:0", "FV:2"} {
		out, err := soap(ctx, "http://"+host+"/MediaServer/ContentDirectory/Control", "ContentDirectory", "Browse",
			"<ObjectID>"+where+"</ObjectID><BrowseFlag>BrowseDirectChildren</BrowseFlag><Filter>res</Filter>"+
				"<StartingIndex>0</StartingIndex><RequestedCount>100</RequestedCount><SortCriteria></SortCriteria>", "Result")
		if err != nil {
			continue
		}
		m := re.FindStringSubmatch(out[0])
		if m == nil {
			continue
		}
		if n, _ := strconv.Atoi(m[1]); n > 0 {
			sp.still(l, func(k *spotifyLogin) { k.Account = n })
			return
		}
	}
}

// browse reads a page of id's children from start, at most count (100). At the top, the household's account is
// learned from the player at host while it isn't known.
func (sp *spotify) browse(ctx context.Context, host, id string, start, count int) (page, error) {
	if l, ok := sp.login(); ok && id == spotifyRoot && start == 0 && l.Account <= 0 && host != "" {
		sp.learn(ctx, host, l)
	}
	b, l, err := sp.call(ctx, "getMetadata", "<id>"+esc(id)+"</id><index>"+strconv.Itoa(max(start, 0))+"</index><count>"+
		strconv.Itoa(min(max(count, 1), 100))+"</count>")
	if err != nil {
		return page{}, err
	}
	account := l.Account
	if account <= 0 {
		account = spotifyFallback
	}
	return spotifyPage(b, id, l.Service, account), nil
}

// tracks reads id's playable tracks over its pages from start, up to maxQueue, only forward: what a play queues;
// total is the container's size.
func (sp *spotify) tracks(ctx context.Context, host, id string, start int) ([]entry, int, error) {
	var out []entry
	total := 0
	for pages := 0; len(out) < maxQueue && pages < 50; pages++ {
		p, err := sp.browse(ctx, host, id, start, 100)
		if err != nil {
			return nil, 0, err
		}
		total = p.Total
		for _, e := range p.Entries {
			if !e.Container && e.Playable() {
				out = append(out, e)
			}
		}
		if p.Returned <= 0 {
			break
		}
		if start += p.Returned; start >= p.Total {
			break
		}
	}
	return out[:min(len(out), maxQueue)], total, nil
}

// chain is a Spotify level's path from the top, as its address carries it: each level's place in the one above and
// its id, "4:yourmusic_root", down to the level itself.
type chain []string

// spotifyChain is the path in an address (its p values) when it ends at id; else none.
func spotifyChain(p []string, id string) chain {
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
		return spotifyRoot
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

// spotifyTrackLink is a track's link in the queue, as the Sonos app queues one: service, the household's account.
func spotifyTrackLink(id string, service, account int) string {
	return "x-sonos-spotify:" + strings.ReplaceAll(id, ":", "%3a") + "?sid=" + strconv.Itoa(service) + "&flags=" +
		strconv.Itoa(spotifyFlags) + "&sn=" + strconv.Itoa(account)
}

// spotifyItem is a queued Spotify track's id, as the Sonos app gives it: its kind's prefix, then its escaped id.
func spotifyItem(id string) string { return "10032020" + strings.ReplaceAll(id, ":", "%3a") }

// spotifyDesc is the tag naming the household's Spotify service, by the link's sid, as the Sonos app sends it.
func spotifyDesc(uri string) string {
	n, _ := strconv.Atoi(serviceID(uri))
	n = n*256 + 7
	return `<desc id="cdudn" nameSpace="urn:schemas-rinconnetworks-com:metadata-1-0/">SA_RINCON` + strconv.Itoa(n) +
		"_X_#Svc" + strconv.Itoa(n) + "-0-Token</desc>"
}

// spotifyContainer is a Spotify album's or playlist's own link in the queue, as Sonos takes a whole one
// (x-rincon-cpcontainer, Sonos's id for it, the service's tag), and its metadata: one request, and Sonos queues its
// tracks itself, in their order. ok is false for anything else, as Songs.
func spotifyContainer(id, title string, service, account int) (uri, didl string, ok bool) {
	var prefix, class string
	switch {
	case strings.HasPrefix(id, "spotify:album:"):
		prefix, class = "1004206c", "object.container.album.musicAlbum"
	case strings.HasPrefix(id, "spotify:playlist:"):
		prefix, class = "1006206c", "object.container.playlistContainer"
	default:
		return "", "", false
	}
	if service < 1 || service > 99_999 || account <= 0 {
		return "", "", false
	}
	item := prefix + strings.ReplaceAll(id, ":", "%3a")
	n := strconv.Itoa(service*256 + 7)
	didl = `<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/" ` +
		`xmlns:r="urn:schemas-rinconnetworks-com:metadata-1-0/" xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/">` +
		`<item id="` + esc(item) + `" parentID="" restricted="true"><dc:title>` + esc(title) + "</dc:title><upnp:class>" +
		class + `</upnp:class><desc id="cdudn" nameSpace="urn:schemas-rinconnetworks-com:metadata-1-0/">SA_RINCON` + n +
		"_X_#Svc" + n + "-0-Token</desc></item></DIDL-Lite>"
	return "x-rincon-cpcontainer:" + item + "?sid=" + strconv.Itoa(service) + "&flags=8300&sn=" + strconv.Itoa(account), didl, true
}

// cover is a Spotify track's cover on Spotify's servers, as the service gives it (getMediaMetadata), for a favorite
// saved as the Sonos app saves one; "" when it gives none, or none there.
func (sp *spotify) cover(ctx context.Context, id string) string {
	b, _, err := sp.call(ctx, "getMediaMetadata", "<id>"+esc(id)+"</id>")
	if err != nil {
		return ""
	}
	if u, ok := internetURL(fields(b, "albumArtURI")["albumArtURI"]); ok {
		return u.String()
	}
	return ""
}

// container is spotifyContainer for the household's service and account, while linked.
func (sp *spotify) container(id, title string) (string, string, bool) {
	l, ok := sp.login()
	if !ok {
		return "", "", false
	}
	account := l.Account
	if account <= 0 {
		account = spotifyFallback
	}
	return spotifyContainer(id, title, l.Service, account)
}

// spotifyPage reads a getMetadata reply: its collections as containers, its tracks as queue links of service and
// the household's account; anything else, as an episode, shows but doesn't play. parent is the level read, for the
// trail.
func spotifyPage(b []byte, parent string, service, account int) page {
	var p page
	if !plainXML(b) {
		return p
	}
	d := xml.NewDecoder(bytes.NewReader(b))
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
				if e, ok := spotifyEntry(kind == "mediaCollection", f, parent, service, account); ok {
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
				case "id", "itemType", "title", "artist", "album", "albumArtURI", "canPlay", "duration":
					// a track's canPlay is in its trackMetadata: false for one gone from Spotify, or not in this country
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

func spotifyEntry(collection bool, f map[string]string, parent string, service, account int) (entry, bool) {
	id := f["id"]
	if id == "" {
		return entry{}, false
	}
	art := ""
	if u, ok := internetURL(f["albumArtURI"]); ok {
		art = u.String()
	}
	e := entry{ID: id, Parent: parent, Title: f["title"], Artist: f["artist"], Art: art, Thumb: art, Count: -1}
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
	e.Class, e.Album = "object.item.audioItem.musicTrack", f["album"]
	if f["itemType"] == "track" && strings.HasPrefix(id, "spotify:track:") && f["canPlay"] != "false" {
		dur := ""
		if s, err := strconv.Atoi(f["duration"]); err == nil && s > 0 {
			dur = hms(s)
		}
		e.Res = &res{URL: spotifyTrackLink(id, service, account), ProtocolInfo: spotifyProtocol, Duration: dur}
	}
	return e, true
}

// The Settings card's forms: link (a sign-in from the household's player), cancel one under way, unlink.

func (w *web) spotifyLink(rw http.ResponseWriter, r *http.Request) {
	w.h.mu.RLock()
	host := w.h.player
	w.h.mu.RUnlock()
	if host == "" {
		fail(rw, r, "No Sonos player found to link Spotify through.")
		return
	}
	if err := w.sp.start(r.Context(), host); err != nil {
		log.Printf("Spotify link: %v", err)
		fail(rw, r, "Spotify couldn't be linked: "+err.Error()+".")
		return
	}
	done(rw, r, "spotify")
}

func (w *web) spotifyCancel(rw http.ResponseWriter, r *http.Request) {
	w.sp.cancel()
	done(rw, r, "spotify")
}

func (w *web) spotifyUnlink(rw http.ResponseWriter, r *http.Request) {
	if err := w.sp.unlink(); err != nil {
		fail(rw, r, "The setting couldn't be saved: "+err.Error()+".")
		return
	}
	done(rw, r, "spotify")
}
