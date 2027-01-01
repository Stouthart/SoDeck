package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"
)

// Requests to the speakers and servers: plain HTTP to an IP address on the home network only, never a name (no DNS,
// which could take any time and point anywhere), within a deadline and a size, with no redirects and no proxy.

const (
	lanWait     = 3 * time.Second  // to connect, and for a reply's headers
	lanDeadline = 15 * time.Second // for a whole request: a device dripping a byte at a time can't hold one
	slowWait    = 10 * time.Second // for the headers of a reply that comes once the work is done (lanSlow)
	lookupWait  = 15 * time.Second // for the headers of a queue call whose tracks the speaker looks up first (lanLookup)
	maxReply    = 8 << 20          // no sane reply is this big: a search of a whole library is 2.4 MB
	maxDesc     = 256 << 10        // nor a device's description: a player's is 12 KB
	maxDepth    = 64               // elements inside each other in an XML document: a device's nest a few deep
)

var errNotLAN = errors.New("not an address on the home network")

// onLAN reports whether an address is on one of this machine's home networks (lanSubnets). Tests put their own check
// in lanCheck, as their devices are on loopback: atomically, as a request a test started may still be dialing when
// the next test puts its own in.
func onLAN(a netip.Addr) bool {
	if f := lanCheck.Load(); f != nil {
		return (*f)(a)
	}
	return homeAddr(a)
}

var lanCheck atomic.Pointer[func(netip.Addr) bool]

func homeAddr(a netip.Addr) bool { return within(a, lanSubnets()) }

func homeIP(a netip.Addr) bool { return a.IsPrivate() || a.IsLinkLocalUnicast() }

// within: a is a home address in one of nets, even when an interface mask is broader than its private network.
func within(a netip.Addr, nets []netip.Prefix) bool {
	a = a.Unmap()
	if !homeIP(a) {
		return false
	}
	for _, p := range nets {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// subnets is what this machine's interfaces have, read again every half minute: its home networks (list), and its
// own addresses, of every kind (own), when they could be read (read).
var subnets struct {
	sync.Mutex
	at   time.Time
	list []netip.Prefix
	own  []netip.Addr
	read bool
}

// interfaces reads subnets again when it's older than half a minute. Under subnets.
func interfaces() {
	if time.Since(subnets.at) < 30*time.Second {
		return
	}
	addrs, err := net.InterfaceAddrs()
	subnets.at, subnets.list, subnets.own, subnets.read = time.Now(), homeNets(addrs), subnets.own[:0], err == nil
	for _, a := range addrs {
		if p, err := netip.ParsePrefix(a.String()); err == nil {
			subnets.own = append(subnets.own, p.Addr().Unmap())
		}
	}
}

// lanSubnets are the private and link-local networks this machine's interfaces are on: the Mac's Wi-Fi, the router's
// LAN bridge. Never a public network, such as a router's internet side.
func lanSubnets() []netip.Prefix {
	subnets.Lock()
	defer subnets.Unlock()
	interfaces()
	return subnets.list
}

// ownAddrs: a is one of this machine's own addresses; read, whether its interfaces could be read at all.
func ownAddrs(a netip.Addr) (own, read bool) {
	subnets.Lock()
	defer subnets.Unlock()
	interfaces()
	return slices.Contains(subnets.own, a.Unmap()), subnets.read
}

// homeNet6: a is an IPv6 address in the /64 of one of this machine's own global ones: a network it is on, where SLAAC
// gives each device an address, the home network's speakers and NAS among them, that is global all the same.
func homeNet6(a netip.Addr) bool {
	a = a.Unmap()
	p, err := a.Prefix(64)
	if !a.Is6() || err != nil {
		return false
	}
	subnets.Lock()
	defer subnets.Unlock()
	interfaces()
	return slices.ContainsFunc(subnets.own, func(o netip.Addr) bool { return o.Is6() && o.IsGlobalUnicast() && p.Contains(o) })
}

// homeNets are the private and link-local networks among a machine's interface addresses: never loopback, never a
// public address, whatever its mask.
func homeNets(addrs []net.Addr) []netip.Prefix {
	var nets []netip.Prefix
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(n.IP)
		if !ok {
			continue
		}
		ip = ip.Unmap()
		ones, bits := n.Mask.Size()
		if bits != ip.BitLen() || !homeIP(ip) {
			continue
		}
		if p, err := ip.Prefix(ones); err == nil {
			nets = append(nets, p)
		}
	}
	return nets
}

var lanDialer = &net.Dialer{Timeout: lanWait}

// dialLAN connects to addr, an "ip:port" on the home network only, checked here once more, whatever a URL said.
func dialLAN(ctx context.Context, network, addr string) (net.Conn, error) {
	ap, err := netip.ParseAddrPort(addr)
	if err != nil || !onLAN(ap.Addr()) {
		return nil, errNotLAN
	}
	return lanDialer.DialContext(ctx, network, addr)
}

// lan is the client for every request to a device. Its dialer checks the address once more, whatever the URL said.
// Connections stay open where a device allows it, as a server does; a speaker closes after every reply anyway.
var lan = &http.Client{
	Transport: &http.Transport{
		DialContext:           dialLAN,
		ResponseHeaderTimeout: lanWait,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       30 * time.Second,
		DisableCompression:    true,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Timeout:       lanDeadline,
}

// lanSlow is lan for what a speaker answers only once its work is done: a cover it reads from a library file. Its
// headers may take up to slowWait.
var lanSlow = func() *http.Client {
	t := lan.Transport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = slowWait
	return &http.Client{Transport: t, CheckRedirect: lan.CheckRedirect, Timeout: lanDeadline}
}()

// lanLookup is lan for what a speaker answers only after it has looked things up at a service: a hand-over (4 s with
// Spotify playing) and a batch of a service's tracks, which can take longer than a speaker's other calls, the more
// when it is busy or on a weak link. Its headers may take up to lookupWait, and the whole call a little more.
var lanLookup = func() *http.Client {
	t := lan.Transport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = lookupWait
	return &http.Client{Transport: t, CheckRedirect: lan.CheckRedirect, Timeout: lookupWait + lanWait}
}()

// busy has the calls under way that a speaker answers once it has looked things up at a service (lanLookup's), by
// host: it answers nothing else meanwhile, as while it takes a Qobuz playlist in whole, so the other calls to it wait
// for them to end (soapWith), rather than give up after lanWait and have the room not answering.
var busy = hostCalls{calls: map[string]*callsAt{}}

type hostCalls struct {
	mu    sync.Mutex
	calls map[string]*callsAt
}

// callsAt are the calls under way at a host; done closes as the last ends.
type callsAt struct {
	n    int
	done chan struct{}
}

// start notes a call under way at host; the function returned ends it.
func (b *hostCalls) start(host string) func() {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.calls[host]
	if c == nil {
		c = &callsAt{done: make(chan struct{})}
		b.calls[host] = c
	}
	c.n++
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if c.n--; c.n == 0 {
			close(c.done)
			delete(b.calls, host)
		}
	}
}

// wait returns once no call is under way at host, or with ctx's error.
func (b *hostCalls) wait(ctx context.Context, host string) error {
	b.mu.Lock()
	c := b.calls[host]
	b.mu.Unlock()
	if c == nil {
		return nil
	}
	select {
	case <-c.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// lanURL is raw when it's a plain http URL to an IP address on the home network.
func lanURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Host == "" {
		return nil, errNotLAN
	}
	a, err := netip.ParseAddr(u.Hostname())
	if err != nil || !onLAN(a) {
		return nil, errNotLAN
	}
	return u, nil
}

// hostOf is a URL's "ip:port" (port 80 when none), or "".
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Hostname() == "" {
		return ""
	}
	return net.JoinHostPort(u.Hostname(), cmp.Or(u.Port(), "80"))
}

// statusError is a device's answer other than 200; code is a SOAP fault's UPnP errorCode, or 0.
type statusError struct{ status, code int }

func (e *statusError) Error() string {
	if e.code > 0 {
		return fmt.Sprintf("HTTP %d, UPnP error %d", e.status, e.code)
	}
	return fmt.Sprintf("HTTP %d", e.status)
}

// upnpCode is err's UPnP errorCode, or 0.
func upnpCode(err error) int {
	if se, ok := errors.AsType[*statusError](err); ok {
		return se.code
	}
	return 0
}

// fetch sends req with c and reads the whole reply, up to maxReply: its status and body.
func fetch(c *http.Client, req *http.Request) (int, []byte, error) {
	return fetchUpTo(c, req, maxReply)
}

// fetchUpTo is fetch up to most bytes.
func fetchUpTo(c *http.Client, req *http.Request, most int) (int, []byte, error) {
	resp, err := c.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	if resp.ContentLength > int64(most) {
		return 0, nil, errors.New("reply too big")
	}
	var buf bytes.Buffer
	if resp.ContentLength > 0 { // read into one buffer of its size, and room to find the end
		buf.Grow(int(resp.ContentLength) + bytes.MinRead)
	}
	if _, err := buf.ReadFrom(io.LimitReader(resp.Body, int64(most)+1)); err != nil {
		return 0, nil, err
	}
	b := buf.Bytes()
	if len(b) > most {
		return 0, nil, errors.New("reply too big")
	}
	return resp.StatusCode, b, nil
}

// get fetches a device's description, up to maxDesc.
func get(ctx context.Context, raw string) ([]byte, error) {
	u, err := lanURL(raw)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	status, b, err := fetchUpTo(lan, req, maxDesc)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, &statusError{status: status}
	}
	return b, nil
}

var errTooDeep = errors.New("XML nested too deep")

// xmlDoc reads XML as xml.Decoder does, but refuses elements nested past maxDepth: the decoder keeps every element
// still open, so a reply of nothing but openings would take some 35 times its size (285 MB for 8 MB).
type xmlDoc struct {
	*xml.Decoder
	depth int
}

func newXML(r io.Reader) *xmlDoc { return &xmlDoc{Decoder: xml.NewDecoder(r)} }

func (d *xmlDoc) Token() (xml.Token, error) {
	tok, err := d.Decoder.Token()
	switch tok.(type) {
	case xml.StartElement:
		if d.depth++; d.depth > maxDepth {
			return nil, errTooDeep
		}
	case xml.EndElement:
		d.depth--
	}
	return tok, err
}

// soap calls action of service (as "AVTransport") at control; args is the arguments' XML, escaped. It gives the
// output arguments names, in their order, read in the same pass that checks the reply is action's own (soapReply);
// "" for one that isn't there.
func soap(ctx context.Context, control, service, action, args string, names ...string) ([]string, error) {
	return soapWith(ctx, lan, control, service, action, args, names...)
}

// soapWith is soap with the client c.
func soapWith(ctx context.Context, c *http.Client, control, service, action, args string, names ...string) ([]string, error) {
	u, err := lanURL(control)
	if err != nil {
		return nil, err
	}
	if c == lanLookup { // the speaker looks things up first: the other calls to it wait for this one (busy)
		defer busy.start(u.Host)()
	} else if err := busy.wait(ctx, u.Host); err != nil {
		return nil, err
	}
	typ := "urn:schemas-upnp-org:service:" + service + ":1"
	body := `<?xml version="1.0" encoding="utf-8"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" ` +
		`s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/"><s:Body><u:` + action + ` xmlns:u="` + typ + `">` +
		args + `</u:` + action + `></s:Body></s:Envelope>`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Content-Type", `text/xml; charset="utf-8"`)
	req.Header["SOAPACTION"] = []string{`"` + typ + "#" + action + `"`} // as devices expect it, not canonicalized
	status, b, err := fetch(c, req)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, &statusError{status: status, code: faultCode(b)}
	}
	out, ok := soapReply(b, action, service, names)
	if !ok {
		return nil, fmt.Errorf("no %s response", action)
	}
	return out, nil
}

const envelopeNS = "http://schemas.xmlsoap.org/soap/envelope/"

// plainXML refuses XML with a DTD before it reaches a parser (no UPnP device sends one), and XML with a NUL byte: not
// UTF-8, as UPnP's must be, and in UTF-16 a DTD wouldn't show to this check.
func plainXML(b []byte) bool {
	return bytes.IndexByte(b, 0) < 0 && !bytes.Contains(b, []byte("<!DOCTYPE")) && !bytes.Contains(b, []byte("<!ENTITY"))
}

// plainText is plainXML for XML that came escaped inside a reply, as a Browse's DIDL-Lite.
func plainText(s string) bool {
	return strings.IndexByte(s, 0) < 0 && !strings.Contains(s, "<!DOCTYPE") && !strings.Contains(s, "<!ENTITY")
}

// soapReply checks that b is action's own answer: one complete SOAP document, its Envelope's Body holding that
// action's response alone, in service's namespace at any version, or none, as a sloppy device may send it. A web
// page, an empty or unfinished reply, or a fault sent with 200 isn't taken as done, so no step that depends on it
// follows. It reads the output arguments names as it goes: the text of each.
func soapReply(b []byte, action, service string, names []string) ([]string, bool) {
	return readReply(b, action, service, names, cutFrom)
}

// readReply is soapReply, with texts from long taken out first (cutTexts).
func readReply(b []byte, action, service string, names []string, long int) ([]string, bool) {
	if !plainXML(b) {
		return nil, false
	}
	b, cut := cutTexts(b, names, long)
	out := make([]string, len(names))
	got := make([]bool, len(names))
	d := newXML(bytes.NewReader(b))
	depth, roots := 0, 0
	body, answer := false, false
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, false
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			switch depth {
			case 1:
				roots++
				if roots != 1 || t.Name.Local != "Envelope" || t.Name.Space != envelopeNS {
					return nil, false
				}
			case 2:
				if body { // a Header may come first; nothing after the Body
					return nil, false
				}
				body = t.Name.Local == "Body" && t.Name.Space == envelopeNS
			case 3:
				if body {
					if answer || t.Name.Local != action+"Response" || !serviceNS(t.Name.Space, service) {
						return nil, false
					}
					answer = true
				}
			case 4:
				if answer {
					if i := slices.Index(names, t.Name.Local); i >= 0 && !got[i] {
						at := d.InputOffset()
						raw, wasCut := cut[at]
						s, ok := elementText(d) // what's left of a text taken out: nothing, then its end
						if wasCut && ok {
							s, ok = xmlText(raw)
							delete(cut, at)
						}
						if !ok {
							return nil, false
						}
						out[i], got[i] = s, true
						depth--
					}
				}
			}
		case xml.EndElement:
			depth--
		case xml.CharData:
			if depth == 0 && len(bytes.TrimSpace(t)) > 0 {
				return nil, false
			}
		case xml.Directive:
			return nil, false
		}
	}
	for _, raw := range cut { // a text taken out but not read is checked still, as the decoder would have
		if _, ok := xmlText(raw); !ok {
			return nil, false
		}
	}
	return out, answer && depth == 0
}

// cutFrom is the length from which an argument's text is taken out of a reply before it's parsed (cutTexts).
const cutFrom = 512

// cutTexts takes the texts of names from long bytes out of reply b, a Browse's DIDL-Lite (Result) above all: the
// XML decoder reads text one character at a time, and the list of a hundred tracks, escaped, is most of the reply.
// b comes back with those elements empty, for soapReply to check as before, and the texts as they were, by where
// each element's text began in the b returned; xmlText reads them as the decoder would. Only <name>text</name> as
// it stands, text without a '<' in it (no element, comment or CDATA inside), and only from a reply whose every '<'
// starts an element (plainMarkup): elsewhere such a tag might be text the decoder passes over. Any other reply is
// read by the decoder alone.
func cutTexts(b []byte, names []string, long int) ([]byte, map[int64][]byte) {
	if len(b) < long || !plainMarkup(b) {
		return b, nil
	}
	type span struct{ from, to int }
	var spans []span
	for _, n := range names {
		open, end := []byte("<"+n+">"), []byte("</"+n+">")
		for at := 0; ; {
			i := bytes.Index(b[at:], open)
			if i < 0 {
				break
			}
			from := at + i + len(open)
			j := bytes.IndexByte(b[from:], '<')
			if j < 0 {
				break
			}
			at = from + j
			if j >= long && bytes.HasPrefix(b[at:], end) {
				spans = append(spans, span{from, at})
			}
		}
	}
	if len(spans) == 0 {
		return b, nil
	}
	slices.SortFunc(spans, func(x, y span) int { return x.from - y.from })
	spans = slices.Compact(spans)
	size := len(b)
	for _, sp := range spans {
		size -= sp.to - sp.from
	}
	out := make([]byte, 0, size)
	cut := make(map[int64][]byte, len(spans))
	last := 0
	for _, sp := range spans {
		out = append(out, b[last:sp.from]...)
		cut[int64(len(out))] = b[sp.from:sp.to]
		last = sp.to
	}
	return append(out, b[last:]...), cut
}

// plainMarkup: b holds elements alone, past its XML declaration, if any, at the very start (<?xml, then a space or
// its end; not another instruction whose name starts so, as <?xml-stylesheet): no comment, CDATA section or
// directive (<!), and no processing instruction (<?), inside any of which a tag is text.
func plainMarkup(b []byte) bool {
	if bytes.Contains(b, []byte("<!")) {
		return false
	}
	if rest, ok := bytes.CutPrefix(b, []byte("<?xml")); ok && len(rest) > 0 &&
		(bytes.IndexByte([]byte(" \t\r\n"), rest[0]) >= 0 || bytes.HasPrefix(rest, []byte("?>"))) {
		end := bytes.Index(b, []byte("?>"))
		if end < 0 || bytes.IndexByte(b[1:end], '<') >= 0 {
			return false
		}
		b = b[end:]
	}
	return !bytes.Contains(b, []byte("<?"))
}

// xmlText is the character data raw stands for, as encoding/xml reads it: the five entities XML names, character
// references (decimal, or hexadecimal after a small x), each \r\n and lone \r as \n, then every character checked
// (UTF-8, and in XML's range); false where the decoder fails, as for any other entity or a "]]>". raw has no '<'.
func xmlText(raw []byte) (string, bool) {
	if bytes.Contains(raw, []byte("]]>")) {
		return "", false
	}
	var sb strings.Builder
	sb.Grow(len(raw))
	for len(raw) > 0 {
		i := bytes.IndexAny(raw, "&\r")
		if i < 0 {
			sb.Write(raw)
			break
		}
		sb.Write(raw[:i])
		if raw[i] == '\r' {
			sb.WriteByte('\n')
			raw = raw[i+1:]
			if len(raw) > 0 && raw[0] == '\n' {
				raw = raw[1:]
			}
			continue
		}
		raw = raw[i+1:]
		semi := bytes.IndexByte(raw, ';')
		if semi < 0 {
			return "", false
		}
		ent := raw[:semi]
		raw = raw[semi+1:]
		switch string(ent) {
		case "lt":
			sb.WriteByte('<')
		case "gt":
			sb.WriteByte('>')
		case "amp":
			sb.WriteByte('&')
		case "apos":
			sb.WriteByte('\'')
		case "quot":
			sb.WriteByte('"')
		default:
			num, ok := bytes.CutPrefix(ent, []byte("#"))
			if !ok || len(num) == 0 {
				return "", false
			}
			base := 10
			if hex, ok := bytes.CutPrefix(num, []byte("x")); ok {
				num, base = hex, 16
			}
			if len(num) == 0 || num[0] == '+' || num[0] == '-' || bytes.IndexByte(num, '_') >= 0 {
				return "", false
			}
			n, err := strconv.ParseUint(string(num), base, 64)
			if err != nil || n > unicode.MaxRune {
				return "", false
			}
			sb.WriteString(string(rune(n)))
		}
	}
	s := sb.String()
	for _, r := range s { // a byte that isn't UTF-8 comes as RuneError, which is in range: told apart below
		if !inXMLRange(r) {
			return "", false
		}
	}
	return s, utf8.ValidString(s)
}

// inXMLRange is encoding/xml's isInCharacterRange: the characters XML allows.
func inXMLRange(r rune) bool {
	return r == 0x09 || r == 0x0A || r == 0x0D || r >= 0x20 && r <= 0xD7FF || r >= 0xE000 && r <= 0xFFFD ||
		r >= 0x10000 && r <= 0x10FFFF
}

// serviceNS: an answer's namespace is the service's at any version (a number), or none, as some devices answer.
func serviceNS(ns, service string) bool {
	if ns == "" {
		return true
	}
	v, ok := strings.CutPrefix(ns, "urn:schemas-upnp-org:service:"+service+":")
	if !ok || v == "" {
		return false
	}
	for _, c := range v {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// elementText reads the text of the element the decoder has just entered, up to its end; none of its own inside.
func elementText(d *xmlDoc) (string, bool) {
	var sb strings.Builder
	for {
		tok, err := d.Token()
		if err != nil {
			return "", false
		}
		switch t := tok.(type) {
		case xml.CharData:
			sb.Write(t)
		case xml.EndElement:
			return sb.String(), true
		case xml.StartElement, xml.Directive:
			return "", false
		}
	}
}

// faultCode is a SOAP fault's UPnP errorCode, whatever its prefix, or 0.
func faultCode(b []byte) int {
	if !plainXML(b) {
		return 0
	}
	d := newXML(bytes.NewReader(b))
	for {
		tok, err := d.Token()
		if err != nil {
			return 0
		}
		if t, ok := tok.(xml.StartElement); ok && t.Name.Local == "errorCode" {
			s, _ := elementText(d)
			n, _ := strconv.Atoi(strings.TrimSpace(s))
			return n
		}
	}
}

// esc escapes text for an XML argument or attribute: as it is when it has nothing to escape, as most ids, links and
// names (printable ASCII alone, none of "&'<>).
func esc(s string) string {
	plain := true
	for i := 0; i < len(s) && plain; i++ {
		c := s[i]
		plain = c >= ' ' && c <= '~' && c != '"' && c != '&' && c != '\'' && c != '<' && c != '>'
	}
	if plain {
		return s
	}
	var b strings.Builder
	xml.EscapeText(&b, []byte(s))
	return b.String()
}
