package main

import (
	"context"
	"log"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// SSDP: one M-SEARCH per kind of device; the answers come back unicast.

const (
	stZonePlayer  = "urn:schemas-upnp-org:device:ZonePlayer:1"
	stMediaServer = "urn:schemas-upnp-org:device:MediaServer:1"
	// SoPlay, a player on a phone or tablet: a room on its own, found by a target of its own (the app's first name)
	stSoLite = "urn:stouthart-nl:device:SoLite:1"
	ssdpWait = 2 * time.Second // devices answer within MX (1 s); 2 s, a usual timeout on a network
	// ssdpRetry: how soon to listen for announcements again when the group couldn't be joined, as before the
	// network is up, or the socket failed
	ssdpRetry = 30 * time.Second
)

// ssdpAnswer is what a device is (st), where its description is, and its USN ("uuid:…::<st>").
type ssdpAnswer struct{ st, location, usn string }

// ssdpSearch sends an M-SEARCH for each target, twice, as a datagram on Wi-Fi can be lost, and calls found for each
// answer until wait has passed or ctx is done.
func ssdpSearch(ctx context.Context, wait time.Duration, targets []string, found func(ssdpAnswer)) error {
	c, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return err
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.SetReadDeadline(time.Now()) })
	defer stop()
	group := &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 1900}
	for range 2 {
		for _, t := range targets {
			msg := "M-SEARCH * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\nMAN: \"ssdp:discover\"\r\nMX: 1\r\nST: " + t + "\r\n\r\n"
			if _, err := c.WriteToUDP([]byte(msg), group); err != nil {
				return err
			}
		}
	}
	c.SetReadDeadline(time.Now().Add(wait))
	buf := make([]byte, 4096) // a speaker or server answers in a few hundred bytes; a wordy one has room
	for {
		n, from, err := c.ReadFromUDPAddrPort(buf)
		if err != nil {
			return nil // the wait is over
		}
		if a, ok := ssdpParse(string(buf[:n]), from.Addr(), targets); ok {
			found(a)
		}
	}
}

// ssdpParse reads an answer sent from addr: one for one of targets that names its own address as its location. Any
// other would aim our requests at a third party.
func ssdpParse(text string, addr netip.Addr, targets []string) (ssdpAnswer, bool) {
	var a ssdpAnswer
	for line := range strings.SplitSeq(text, "\r\n") {
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch strings.ToUpper(strings.TrimSpace(name)) {
		case "ST":
			a.st = value
		case "LOCATION":
			a.location = value
		case "USN":
			a.usn = value
		}
	}
	if !ownLocation(a.location, addr) {
		return a, false
	}
	if slices.Contains(targets, a.st) {
		return a, true
	}
	return a, false
}

// ownLocation: location is an http address at addr itself, the device that sent it.
func ownLocation(location string, addr netip.Addr) bool {
	u, err := url.Parse(location)
	if err != nil || u.Scheme != "http" {
		return false
	}
	host, err := netip.ParseAddr(u.Hostname())
	return err == nil && host.Unmap() == addr.Unmap()
}

// ssdpNotice is what the device with id announced: that it's here (alive), its description at location, or that
// it goes (byebye); from the address it came from.
type ssdpNotice struct {
	alive    bool
	id       string
	location string
	from     netip.Addr
}

func (n ssdpNotice) player() string {
	host := net.JoinHostPort(n.from.String(), playerPort)
	if !isPlayer(host) || n.alive && hostOf(n.location) != host {
		return ""
	}
	return host
}

// ssdpParseNotify reads an announcement (NOTIFY) sent from addr, for one of targets: one that it's here names its own
// address as its location, as ssdpParse asks of an answer; both name the room in USN.
func ssdpParseNotify(text string, addr netip.Addr, targets []string) (ssdpNotice, bool) {
	n := ssdpNotice{from: addr.Unmap()}
	first, rest, _ := strings.Cut(text, "\r\n")
	if first != "NOTIFY * HTTP/1.1" {
		return n, false
	}
	var nt, nts, usn string
	for line := range strings.SplitSeq(rest, "\r\n") {
		if line == "" {
			break
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch strings.ToUpper(strings.TrimSpace(name)) {
		case "NT":
			nt = value
		case "NTS":
			nts = value
		case "LOCATION":
			n.location = value
		case "USN":
			usn = value
		}
	}
	uuid, target, typed := strings.Cut(usn, "::")
	id, named := strings.CutPrefix(uuid, "uuid:")
	if !slices.Contains(targets, nt) || !typed || target != nt || !named || id == "" || len(id) > maxRoomID {
		return n, false
	}
	n.id = id
	switch nts {
	case "ssdp:byebye":
		return n, true
	case "ssdp:alive":
		n.alive = true
		return n, ownLocation(n.location, addr)
	}
	return n, false
}

type noticeKey struct {
	from netip.Addr
	id   string
}

// noticeInbox keeps one pending notice per room and address. A repeat takes no slot another room could use.
type noticeInbox struct {
	mu      sync.Mutex
	ready   chan noticeKey
	pending map[noticeKey]ssdpNotice
}

func newNoticeInbox(size int) *noticeInbox {
	return &noticeInbox{ready: make(chan noticeKey, size), pending: make(map[noticeKey]ssdpNotice, size)}
}

func (q *noticeInbox) offer(n ssdpNotice) {
	key := noticeKey{n.from, n.id}
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, waiting := q.pending[key]; !waiting {
		select {
		case q.ready <- key:
		default:
			return
		}
	}
	q.pending[key] = n
}

func (q *noticeInbox) take(key noticeKey) ssdpNotice {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := q.pending[key]
	delete(q.pending, key)
	return n
}

// ssdpListen hears the announcements sent to the SSDP group on this machine's network, as a search goes out (its
// default one), until ctx is done, and calls heard with each for one of targets, in turn: heard mustn't wait long.
// The port is shared with whatever else listens there, as a media server. Where the group can't be joined, as
// before the network is up, or the socket fails, it listens again ssdpRetry later; said once till it listens.
func ssdpListen(ctx context.Context, targets []string, heard func(ssdpNotice)) {
	group := &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 1900}
	said := false
	for ctx.Err() == nil {
		c, err := net.ListenMulticastUDP("udp4", nil, group)
		if err != nil {
			if !said {
				log.Printf("not hearing announcements: %v", err)
				said = true
			}
		} else {
			said = false
			stop := context.AfterFunc(ctx, func() { c.Close() })
			buf := make([]byte, 4096) // as a search's answers: an announcement is a few hundred bytes
			for {
				n, from, err := c.ReadFromUDPAddrPort(buf)
				if err != nil {
					break
				}
				if a, ok := ssdpParseNotify(string(buf[:n]), from.Addr(), targets); ok {
					heard(a)
				}
			}
			stop()
			c.Close()
		}
		select {
		case <-ctx.Done():
		case <-time.After(ssdpRetry):
		}
	}
}
