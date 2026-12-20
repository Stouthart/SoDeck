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

// fakeSettings is a player's own settings as RenderingControl and DeviceProperties answer them; an EQ type it hasn't
// got is a UPnP fault, as a real one's.
type fakeSettings struct {
	mu   sync.Mutex
	eq   map[string]string
	set  []string
	down bool // not answering at all
}

func (f *fakeSettings) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	service, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
	args := map[string]string{}
	for _, m := range tagRE.FindAllStringSubmatch(string(b), -1) {
		args[m[1]] = m[2]
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		rw.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	out, fault := "", false
	switch action {
	case "GetBass":
		out = "<CurrentBass>2</CurrentBass>"
	case "GetTreble":
		out = "<CurrentTreble>-1</CurrentTreble>"
	case "GetLoudness":
		out = "<CurrentLoudness>1</CurrentLoudness>"
	case "GetRoomCalibrationStatus":
		out = "<RoomCalibrationEnabled>1</RoomCalibrationEnabled><RoomCalibrationAvailable>1</RoomCalibrationAvailable>"
	case "GetLEDState":
		out = "<CurrentLEDState>On</CurrentLEDState>"
	case "GetButtonLockState":
		out = "<CurrentButtonLockState>On</CurrentButtonLockState>"
	case "GetEQ":
		v, ok := f.eq[args["EQType"]]
		fault = !ok
		out = "<CurrentValue>" + v + "</CurrentValue>"
	default: // a Set; what a page asks about what plays answers empty
		if !strings.HasPrefix(action, "Set") {
			break
		}
		f.set = append(f.set, action+" "+args["EQType"]+args["DesiredValue"]+args["DesiredBass"]+args["DesiredLEDState"]+
			args["DesiredButtonLockState"])
	}
	if fault {
		rw.WriteHeader(http.StatusInternalServerError)
		rw.Write([]byte(envelope + `<s:Fault><detail><UPnPError xmlns="urn:schemas-upnp-org:control-1-0"><errorCode>402` +
			`</errorCode></UPnPError></detail></s:Fault></s:Body></s:Envelope>`))
		return
	}
	rw.Write([]byte(envelope + "<u:" + action + `Response xmlns:u="` + service + `">` + out + "</u:" + action +
		"Response></s:Body></s:Envelope>"))
}

// TestRoomSettings reads a room as an Era 300 with a Sub answers: what it hasn't got (Night Sound, Height level)
// stays hidden, Trueplay is tuned and on, so the Sub's phase is grayed; the cards come in the app's order; a change
// goes out as the speaker takes it; a room that doesn't answer is an error, not an empty page.
func TestRoomSettings(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	f := &fakeSettings{eq: map[string]string{"VolumeScalingFactor": "80", "SpeechEnhanceEnabled": "1", "DialogLevel": "3",
		"AudioDelay": "2", "SubEnable": "1", "SubGain": "-4", "SubPolarity": "0"}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	x := room{ID: "RINCON_K", Name: "Kitchen", Own: srv.Listener.Addr().String(), Sub: true}
	v, err := readRoom(t.Context(), x)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := v["NightMode"]; ok || v["Bass"] != 2 || v["Treble"] != -1 || v["Trueplay"] != 3 || v["Speech"] != 3 ||
		v["LED"] != 1 || v["Touch"] != 0 || v["SubGain"] != -4 {
		t.Errorf("read %v", v)
	}
	cards := roomCards(v, x.ID, "/rooms")
	var ids []string
	for _, c := range cards {
		ids = append(ids, c.ID)
	}
	if strings.Join(ids, " ") != "trueplay eq limit sub theater hardware" {
		t.Fatalf("cards %v", ids)
	}
	if c := cards[0]; !c.Good || c.Items[0].V != 1 || c.Items[0].Off {
		t.Errorf("Trueplay %+v", c)
	}
	if n := len(cards[1].Items); n != 3 { // Bass, Treble, Loudness: no Height level
		t.Errorf("EQ has %d settings", n)
	}
	if phase := cards[3].Items[2]; phase.Key != "SubPolarity" || !phase.Off {
		t.Errorf("phase while Trueplay is on: %+v", phase)
	}
	if s := cards[4].Items[0]; s.V != 3 || len(s.Segs) != 5 || cards[4].Items[1].Key != "AudioDelay" {
		t.Errorf("home theater %+v", cards[4].Items)
	}
	if got := (rsItem{Unit: "signed", V: 2}).Shown() + " " + (rsItem{Unit: "percent", V: 80}).Shown(); got != "+2 80%" {
		t.Errorf("shown %q", got)
	}

	// Through the form: Speech off is its switch alone; the status light; out of range or unknown, refused.
	h := newHousehold()
	close(h.ready)
	h.setTopo(topology{Groups: []room{x}, Rooms: []room{x}, GroupOf: map[string]string{x.ID: x.ID}}, time.Now())
	app := newWeb(h, testStore(t), pollDefault).routes()
	for _, c := range []struct {
		key, v string
		code   int
	}{{"Speech", "0", 303}, {"LED", "0", 303}, {"Bass", "11", 400}, {"Volume", "5", 400}} {
		rec := post(app, "/rooms/set", x.ID, url.Values{"room": {x.ID}, "key": {c.key}, "v": {c.v}, "back": {"/rooms"},
			"card": {"eq"}})
		if rec.Code != c.code {
			t.Errorf("%s=%s: %d, want %d", c.key, c.v, rec.Code, c.code)
		}
	}
	if got := strings.Join(f.set, ", "); got != "SetEQ SpeechEnhanceEnabled0, SetLEDState Off" {
		t.Errorf("sent %s", got)
	}
	f.mu.Lock()
	f.down = true
	f.mu.Unlock()
	if _, err := readRoom(t.Context(), x); err == nil {
		t.Error("a room that doesn't answer read as one without settings")
	}
}

// TestDoneStaysHere: a form's anchor (a card, a place) never leads off the site, as /\host would.
func TestDoneStaysHere(t *testing.T) {
	for card, want := range map[string]string{"eq": "/rooms#eq", `/../\evil.example`: "/rooms#%2F..%2F%5Cevil.example"} {
		r := httptest.NewRequest(http.MethodPost, "/rooms/set", strings.NewReader(url.Values{"back": {"/rooms"},
			"card": {card}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		done(rec, r, r.FormValue("card"))
		if got := rec.Header().Get("Location"); got != want {
			t.Errorf("card %q: to %q, want %q", card, got, want)
		}
	}
}
