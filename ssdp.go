package main

import (
	"context"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"
)

// SSDP: one M-SEARCH per kind of device; the answers come back unicast.

const (
	stZonePlayer  = "urn:schemas-upnp-org:device:ZonePlayer:1"
	stMediaServer = "urn:schemas-upnp-org:device:MediaServer:1"
	// SoPlay, a player on a phone or tablet: a room on its own, found by a target of its own (the app's first name)
	stSoLite = "urn:stouthart-nl:device:SoLite:1"
	ssdpWait = 2 * time.Second // devices answer within MX (1 s); 2 s, a usual timeout on a network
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
	u, err := url.Parse(a.location)
	if err != nil || u.Scheme != "http" {
		return a, false
	}
	host, err := netip.ParseAddr(u.Hostname())
	if err != nil || host.Unmap() != addr.Unmap() {
		return a, false
	}
	if slices.Contains(targets, a.st) {
		return a, true
	}
	return a, false
}
