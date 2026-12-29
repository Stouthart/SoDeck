package main

import (
	"context"
	"log"
	"net/http"
	"sync"
	"time"
)

// The Music library's Scan for new content, as in the Sonos app: the speaker indexes the shared
// folders again by itself; Deck starts it (or finds it running) and follows it until the speaker says it's done.
// Meanwhile the library's pages show its icon turning, in the header of every level; one that failed is said once.

const scanFor = 30 * time.Minute // a speaker that never says it's done can't keep it going

var scanEvery = time.Second // how often a scan is asked about: the speaker answers in ~10 ms; tests ask faster

type scanState struct {
	mu   sync.Mutex
	on   bool
	said string // what went wrong with the last one, said once
}

// state is whether a scan runs, and what went wrong with the last one, which it then forgets.
func (sc *scanState) state() (bool, string) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	said := sc.said
	if !sc.on {
		sc.said = ""
	}
	return sc.on, said
}

func (sc *scanState) finish(said string) {
	sc.mu.Lock()
	sc.on, sc.said = false, said
	sc.mu.Unlock()
}

func indexing(ctx context.Context, control string) (bool, error) {
	out, err := soap(ctx, control, "ContentDirectory", "GetShareIndexInProgress", "", "IsIndexing")
	return err == nil && out[0] == "1", err
}

// scanLibrary starts the Music library's scan, unless one runs, and goes back to the library.
func (w *web) scanLibrary(rw http.ResponseWriter, r *http.Request) {
	var lib *server
	for _, s := range w.h.snapshot(r.Context(), lanDeadline).Servers {
		if s.Kind == kindLibrary {
			lib = s
		}
	}
	if lib == nil {
		fail(rw, r, "There's no Music library to scan.")
		return
	}
	w.scan.mu.Lock()
	if w.scan.on {
		w.scan.mu.Unlock()
		done(rw, r, "")
		return
	}
	w.scan.on, w.scan.said = true, ""
	w.scan.mu.Unlock()
	busy, err := indexing(r.Context(), lib.Control)
	if err == nil && !busy {
		_, err = soap(r.Context(), lib.Control, "ContentDirectory", "RefreshShareIndex",
			"<AlbumArtistDisplayOption></AlbumArtistDisplayOption>") // empty: the library keeps its own setting
	}
	if err != nil {
		log.Printf("music library scan: %v", err)
		w.scan.finish("")
		fail(rw, r, "The Music library couldn't be scanned: "+err.Error()+".")
		return
	}
	go w.scan.follow(lib.Control)
	done(rw, r, "")
}

// follow asks the speaker every scanEvery whether it still scans, until it doesn't, or scanFor is up.
func (sc *scanState) follow(control string) {
	ctx, cancel := context.WithTimeout(context.Background(), scanFor)
	defer cancel()
	failed := 0
	for {
		select {
		case <-ctx.Done():
			sc.finish("Couldn't complete the Music library scan.")
			return
		case <-time.After(scanEvery):
		}
		busy, err := indexing(ctx, control)
		switch {
		case err != nil && ctx.Err() == nil:
			if failed++; failed > 10 {
				log.Printf("music library scan: %v", err)
				sc.finish("Couldn't complete the Music library scan.")
				return
			}
		case err == nil && !busy:
			sc.finish("") // done: the icon stops turning, and the library has what's new
			return
		}
	}
}
