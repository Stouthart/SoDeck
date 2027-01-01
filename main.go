// Command sodeck plays a home network's music on Sonos speakers from a browser: it finds the rooms and the UPnP
// servers, browses MinimServer, the Sonos music library and favorites, and serves it all as a web page. Every
// request to a device goes from here; the browser only talks to Deck.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata" // the time zones, in every build: OpenWrt has none, and without them TZ falls back to UTC, unsaid
)

// version is Deck's version, shown in Settings and sent in the User-Agent.
const version = "6.1"

// userAgent goes with every request SoDeck makes, to the speakers and to the internet, but a radio station's.
const userAgent = "Mozilla/5.0 (compatible; SoDeck/" + version + ")"

// radioAgent goes to a radio station: without Mozilla, as a SHOUTcast server answers a browser with its status page,
// not the stream, and the station's format would go unread.
const radioAgent = "SoDeck/" + version

func main() {
	addr := flag.String("addr", ":8788", "listen `address`")
	eventsAt := flag.String("events", eventsDefault, "`address` the speakers send their events to: plain HTTP, on the home network")
	data := flag.String("data", "data.nosync", "`folder` for SoDeck's own data: the settings, the logo and the cover copies")
	poll := flag.Duration("poll", pollDefault, "how often a room open in a page is asked what plays while its speaker sends no events: the polling `interval`, 1s to 10s")
	coverSize := flag.String("covers", coverLimit, "what the covers' copies may take in the data folder: a `size` such as 1GB or 500MB, or 0 for none")
	cert := flag.String("cert", "", "TLS certificate `file` (PEM); plain HTTP without it")
	key := flag.String("key", "", "TLS private key `file` (PEM)")
	sealKey := flag.String("seal", "", "`file` with the key that seals the settings; made when it isn't there (default: seal.key in the data folder)")
	quiet := flag.Bool("quiet", false, "log nothing once it's running: only the start, and why it stopped")
	flag.Parse()
	if *poll < pollMin || *poll > pollMax {
		log.Fatalf("-poll %v: from %v to %v", *poll, pollMin, pollMax)
	}
	if (*cert == "") != (*key == "") {
		log.Fatal("-cert and -key go together")
	}
	var err error
	if coverBytes, err = parseSize(*coverSize); err != nil {
		log.Fatal(err)
	}

	st, err := openStore(*data, *sealKey)
	if err != nil {
		log.Fatal(err)
	}
	evLn, err := net.Listen("tcp", *eventsAt) // taken, it says so now, as -addr does
	if err != nil {
		log.Fatalf("-events: %v", err)
	}
	_, evPort, _ := net.SplitHostPort(evLn.Addr().String())

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	h := newHousehold()
	go h.run(ctx)
	w := newWeb(h, st, *poll)
	w.stopping = ctx.Done() // at shutdown, open streams end; other requests get up to 5 seconds to finish
	// The speakers' events (events.go), hooked to the rooms' watchers before a page can follow one; at shutdown, the
	// subscriptions are ended before main returns (evDone).
	ev, evDone := newEvents(h, w.live, evPort), make(chan struct{})
	go func() {
		ev.serve(ctx, evLn)
		close(evDone)
	}()
	go hearAnnouncements(ctx, h, w.live) // SoPlay rooms that come up or go, at once
	w.shareFrom = shareSettings
	w.sharing()
	go w.covers.run(ctx)
	aside.Go(w.local.keepArt) // the favorites' covers Deck has copies of, kept at once: with no speaker too

	srv := &http.Server{
		Addr:              *addr,
		Handler:           ownHost(w.routes()),
		MaxHeaderBytes:    16 << 10, // a page repeats its address in every ⋮ and form: a long one is refused, not grown
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       time.Minute,
		WriteTimeout:      time.Minute,
		IdleTimeout:       2 * time.Minute,
	}
	shutdown := make(chan error, 1) // main waits for it, rather than end with requests still running
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		shutdown <- srv.Shutdown(sctx)
	}()
	log.Printf("sodeck listening on %s, events on %s", *addr, *eventsAt)
	if *quiet {
		log.SetOutput(io.Discard) // the start above, and a reason to stop below, still show
	}
	if *cert != "" { // read again once it's renewed (cert.go)
		var cs *certs
		if cs, err = loadCerts(*cert, *key); err == nil {
			srv.TLSConfig = &tls.Config{GetCertificate: cs.get}
			err = srv.ListenAndServeTLS("", "")
		}
	} else {
		err = srv.ListenAndServe()
	}
	log.SetOutput(os.Stderr) // why it couldn't start or stopped, -quiet or not
	if !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	if err := <-shutdown; err != nil {
		log.Printf("HTTP shutdown: %v", err)
		if err := srv.Close(); err != nil {
			log.Printf("closing HTTP server: %v", err)
		}
	}
	<-evDone
}
