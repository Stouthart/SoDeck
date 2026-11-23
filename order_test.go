package main

import (
	"strings"
	"testing"
)

// TestOrder: Title sorts by letters alone (Café as cafe, no capitals), then artist; Artist the other way round; equal
// ones as they came; Custom order as sent.
func TestOrder(t *testing.T) {
	es := []entry{{ID: "1", Title: "zebra", Artist: "B"}, {ID: "2", Title: "Café", Artist: "Z"}, {ID: "3", Title: "cafe", Artist: "A"},
		{ID: "4", Title: "Échos", Artist: "A"}, {ID: "5", Title: "cafe", Artist: "A"}}
	ids := func() string {
		var b strings.Builder
		for _, e := range es {
			b.WriteString(e.ID)
		}
		return b.String()
	}
	inOrder(es, orderCustom)
	if ids() != "12345" {
		t.Errorf("custom %s", ids())
	}
	inOrder(es, orderTitle)
	if ids() != "35241" { // cafe A, cafe A (as they came), Café Z, Échos, zebra
		t.Errorf("title %s", ids())
	}
	inOrder(es, orderArtist)
	if ids() != "35412" { // A: cafe, cafe, Échos; B: zebra; Z: Café
		t.Errorf("artist %s", ids())
	}
}
