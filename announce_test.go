package main

import (
	"html"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// An announcement counts for SoPlay's own kind of device: one that it's here naming its own address, one that it goes
// from wherever it came; not another kind, another address, an update, a search or a search's answer.
func TestSSDPNotify(t *testing.T) {
	alive := "NOTIFY * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\nCACHE-CONTROL: max-age=1800\r\n" +
		"LOCATION: http://192.168.1.20:1400/xml/device_description.xml\r\nNT: " + stSoLite + "\r\nNTS: ssdp:alive\r\n" +
		"USN: uuid:RINCON_0123456789AB01400::" + stSoLite + "\r\n\r\n"
	bye := "NOTIFY * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\nNT: " + stSoLite + "\r\nNTS: ssdp:byebye\r\n" +
		"USN: uuid:RINCON_0123456789AB01400::" + stSoLite + "\r\n\r\n"
	targets := []string{stSoLite}
	from := netip.MustParseAddr("192.168.1.20")
	if n, ok := ssdpParseNotify(alive, from, targets); !ok || !n.alive || n.id != "RINCON_0123456789AB01400" ||
		hostOf(n.location) != "192.168.1.20:1400" ||
		n.from != from {
		t.Errorf("alive: %+v %v", n, ok)
	}
	if n, ok := ssdpParseNotify(bye, from, targets); !ok || n.alive || n.from != from {
		t.Errorf("byebye: %+v %v", n, ok)
	}
	if _, ok := ssdpParseNotify(alive, netip.MustParseAddr("192.168.1.99"), targets); ok {
		t.Error("an announcement naming another device's address counted")
	}
	if _, ok := ssdpParseNotify(alive, from, []string{stZonePlayer}); ok {
		t.Error("an announcement for another kind of device counted")
	}
	if _, ok := ssdpParseNotify(strings.Replace(alive, "ssdp:alive", "ssdp:update", 1), from, targets); ok {
		t.Error("an update counted")
	}
	withoutID := strings.Replace(bye, "USN: uuid:RINCON_0123456789AB01400::"+stSoLite+"\r\n", "", 1)
	wrongType := strings.Replace(bye, "::"+stSoLite, "::"+stZonePlayer, 1)
	for _, text := range []string{withoutID, wrongType} {
		if _, ok := ssdpParseNotify(text, from, targets); ok {
			t.Error("a goodbye without a room of this type counted")
		}
	}
	search := "M-SEARCH * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\nMAN: \"ssdp:discover\"\r\nMX: 1\r\nST: " + stSoLite +
		"\r\n\r\n"
	answer := "HTTP/1.1 200 OK\r\nLOCATION: http://192.168.1.20:1400/x.xml\r\nST: " + stSoLite + "\r\nNT: " + stSoLite +
		"\r\nNTS: ssdp:alive\r\n\r\n"
	for _, text := range []string{search, answer} {
		if _, ok := ssdpParseNotify(text, from, targets); ok {
			t.Errorf("not an announcement, counted: %q", text)
		}
	}
}

// A SoPlay room that says it's here is listed at once, with its model, and its repeats aren't read again; one that
// waits after reads that went unanswered is read again; one that says it goes leaves, from its own address only.
func TestAnnounced(t *testing.T) {
	var reads atomic.Int32
	var id atomic.Value
	id.Store("RINCON_P")
	var host string
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			io.WriteString(rw, `<root><device><displayName>SoPlay</displayName></device></root>`)
			return
		}
		reads.Add(1)
		writeAnnouncedRoom(rw, id.Load().(string), host)
	}))
	defer srv.Close()
	host = srv.Listener.Addr().String()
	ip, port, _ := net.SplitHostPort(host)
	old := playerPort
	playerPort = port
	defer func() { playerPort = old }()
	defer swapLAN(func(netip.Addr) bool { return true })()
	from := netip.MustParseAddr(ip)
	alive := ssdpNotice{alive: true, id: "RINCON_P", location: "http://" + host + "/xml/device_description.xml", from: from}
	h := newHousehold()
	if !h.announced(t.Context(), alive) {
		t.Fatal("a room that said it's here wasn't listed")
	}
	if len(h.lone) != 1 || h.lone[0].ID != "RINCON_P" || h.lone[0].Name != "Legion" || h.models["RINCON_P"] != "SoPlay" {
		t.Fatalf("listed: %+v, models %v", h.lone, h.models)
	}
	if h.announced(t.Context(), alive) || reads.Load() != 1 {
		t.Errorf("a repeat was read again: %d reads", reads.Load())
	}
	h.silent["RINCON_P"] = time.Now() // its reads went unanswered: it's read again
	if !h.announced(t.Context(), alive) || reads.Load() != 2 || len(h.lone) != 1 {
		t.Errorf("a room that waits wasn't read again: %d reads, %+v", reads.Load(), h.lone)
	}
	if _, waiting := h.silent["RINCON_P"]; waiting {
		t.Error("a room read again still waits")
	}
	bye := ssdpNotice{id: alive.id, from: from}
	if h.announced(t.Context(), ssdpNotice{id: alive.id, from: netip.MustParseAddr("192.168.1.99")}) || len(h.lone) != 1 {
		t.Error("a goodbye from another address took the room")
	}
	if !h.announced(t.Context(), bye) || len(h.lone) != 0 {
		t.Errorf("a goodbye didn't take the room: %+v", h.lone)
	}
	if h.announced(t.Context(), bye) {
		t.Error("a second goodbye changed the rooms")
	}
	if !h.announced(t.Context(), alive) {
		t.Fatal("a room couldn't return after saying goodbye")
	}
	other := alive
	other.id = "RINCON_Q"
	if h.announced(t.Context(), other) || h.lone[0].ID != alive.id {
		t.Fatal("listed a room before its identity was confirmed")
	}
	for i := 1; i < maxDevices; i++ {
		n := strconv.Itoa(i)
		h.lone = append(h.lone, room{ID: "ROOM" + n, Own: "192.168.1." + n + ":1400"})
	}
	additional := other
	additional.from = netip.MustParseAddr("127.0.0.2")
	additional.location = "http://" + net.JoinHostPort(additional.from.String(), port) + "/xml/device_description.xml"
	if h.announced(t.Context(), additional) || len(h.lone) != maxDevices {
		t.Fatal("an arrival grew the room list beyond the discovery limit")
	}
	id.Store(other.id)
	if !h.announced(t.Context(), other) || len(h.lone) != maxDevices ||
		h.snapshot(t.Context(), 0).Models[other.id] != "SoPlay" || h.models[alive.id] != "" {
		t.Fatal("a new room at a reused address didn't replace the old one and its model at capacity")
	}
	if h.announced(t.Context(), bye) || len(h.lone) != maxDevices {
		t.Fatal("the previous room's goodbye removed the new room at that address")
	}
}

func writeAnnouncedRoom(w io.Writer, id, host string) {
	state := `<ZoneGroupState><ZoneGroups><ZoneGroup Coordinator="` + id + `" ID="P:1"><ZoneGroupMember ` +
		`UUID="` + id + `" Location="http://` + host + `/xml/device_description.xml" ZoneName="Legion"/>` +
		`</ZoneGroup></ZoneGroups></ZoneGroupState>`
	io.WriteString(w, envelope+`<u:GetZoneGroupStateResponse xmlns:u="urn:schemas-upnp-org:service:ZoneGroupTopology:1">`+
		"<ZoneGroupState>"+html.EscapeString(state)+"</ZoneGroupState></u:GetZoneGroupStateResponse></s:Body></s:Envelope>")
}

func TestAnnouncementRepeatsLeaveRoomForOtherDevices(t *testing.T) {
	q := newNoticeInbox(2)
	a := ssdpNotice{alive: true, id: "A", from: netip.MustParseAddr("192.168.1.20")}
	b := ssdpNotice{alive: true, id: "B", from: netip.MustParseAddr("192.168.1.21")}
	for range 3 {
		q.offer(a)
	}
	q.offer(b)
	a.alive = false
	q.offer(a)
	if len(q.ready) != 2 || q.take(<-q.ready) != a || q.take(<-q.ready) != b {
		t.Fatal("repeats took a second slot, or the newest status wasn't kept")
	}
}

func TestAnnouncedLetsSearchCommitDuringProbe(t *testing.T) {
	asked, answer := make(chan struct{}), make(chan struct{})
	var host string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			io.WriteString(w, `<root><device><displayName>SoPlay</displayName></device></root>`)
			return
		}
		close(asked)
		<-answer
		writeAnnouncedRoom(w, "P", host)
	}))
	defer srv.Close()
	host = srv.Listener.Addr().String()
	ip, port, _ := net.SplitHostPort(host)
	old := playerPort
	playerPort = port
	defer func() { playerPort = old }()
	defer swapLAN(func(netip.Addr) bool { return true })()
	h := newHousehold()
	n := ssdpNotice{alive: true, id: "P", from: netip.MustParseAddr(ip), location: srv.URL + "/xml/device_description.xml"}
	done := make(chan bool, 1)
	go func() { done <- h.announced(t.Context(), n) }()
	select {
	case <-asked:
	case <-time.After(3 * time.Second):
		close(answer)
		<-done
		t.Fatal("the announcement didn't start a probe")
	}
	if !h.scanMu.TryLock() {
		close(answer)
		<-done
		t.Fatal("the slow probe blocked the search lock")
	}
	moved := room{ID: n.id, Own: net.JoinHostPort("192.168.1.21", port)}
	h.mu.Lock()
	h.scanStart = time.Now()
	h.mu.Unlock()
	h.commit(houseRead{}, []room{moved}, nil, nil, true)
	h.scanMu.Unlock()
	close(answer)
	if <-done || len(h.lone) != 1 || h.lone[0].Own != moved.Own {
		t.Fatalf("an older announcement undid the later search: %+v", h.lone)
	}
}
