package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestScan: Scan for new content starts the library's scan and follows it until the speaker says it's done, with
// nothing said after; a scan already running is followed, not started again; one that failed says so once.
func TestScan(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	defer func(d time.Duration) { scanEvery = d }(scanEvery)
	scanEvery = 20 * time.Millisecond
	var mu sync.Mutex
	asks, started := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		service, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
		mu.Lock()
		out := ""
		switch action {
		case "GetShareIndexInProgress":
			asks++
			busy := "0"
			if started > 0 && asks < 4 {
				busy = "1"
			}
			out = "<IsIndexing>" + busy + "</IsIndexing>"
		case "RefreshShareIndex":
			started++
		}
		mu.Unlock()
		rw.Write([]byte(envelope + "<u:" + action + `Response xmlns:u="` + service + `">` + out + "</u:" + action +
			"Response></s:Body></s:Envelope>"))
	}))
	defer srv.Close()
	h := newHousehold()
	close(h.ready)
	h.servers = []*server{{Slug: "music-library", Name: "Music library", Kind: kindLibrary,
		Control: srv.URL + "/MediaServer/ContentDirectory/Control"}}
	w := newWeb(h, testStore(t), pollDefault)
	app := w.routes()
	if rec := post(app, "/library/scan", "", url.Values{"back": {"/music-library"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("scan: %d", rec.Code)
	}
	if on, _ := w.scan.state(); !on {
		t.Error("not scanning after the start")
	}
	post(app, "/library/scan", "", url.Values{"back": {"/music-library"}}) // while it runs: followed, not started again
	time.Sleep(200 * time.Millisecond)
	on, said := w.scan.state()
	mu.Lock()
	defer mu.Unlock()
	if on || said != "" || started != 1 {
		t.Errorf("after: on %v, said %q, started %d", on, said, started)
	}
	// One that failed says so, once.
	w.scan.finish("Couldn't complete the Music library scan.")
	if _, said := w.scan.state(); said == "" {
		t.Error("a failed scan says nothing")
	}
	if _, again := w.scan.state(); again != "" {
		t.Error("said twice")
	}
}
