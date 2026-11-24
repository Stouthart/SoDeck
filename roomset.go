package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Room settings: a room's own settings, on its own player, in the Sonos app's words: Trueplay, EQ
// with Height level, Volume limit, Sub audio with a bonded Sub, Home theater on a soundbar, and Hardware. Whatever the
// player hasn't got stays hidden. One room shows at a time, at first the one the device controls; its settings are
// read each time the page opens, and a change goes out as it's made.

// settingRange is every setting the page can change, with the values the speaker takes.
var settingRange = map[string][2]int{
	"Trueplay": {0, 1}, "Loudness": {0, 1}, "SubEnable": {0, 1}, "NightMode": {0, 1}, "LED": {0, 1}, "Touch": {0, 1},
	"Bass": {-10, 10}, "Treble": {-10, 10}, "HeightChannelLevel": {-10, 10}, "VolumeScalingFactor": {1, 100},
	"SubGain": {-15, 15}, "SubPolarity": {0, 1}, "Speech": {0, 4}, "AudioDelay": {0, 5},
}

// roomKeys are what a room's page reads; subKeys only with a bonded Sub, as a player answers for them without one.
var (
	roomKeys = []string{"Trueplay", "Bass", "Treble", "HeightChannelLevel", "Loudness", "VolumeScalingFactor", "Speech",
		"NightMode", "AudioDelay", "LED", "Touch"}
	subKeys = []string{"SubEnable", "SubGain", "SubPolarity"}
)

// own calls one of a room's own services on its player at host: tone and EQ in RenderingControl, the light and the
// buttons in DeviceProperties.
func own(ctx context.Context, host, service, action, args string, names ...string) ([]string, error) {
	path := "/MediaRenderer/" + service + "/Control"
	if service == "DeviceProperties" {
		path = "/DeviceProperties/Control"
	}
	return soap(ctx, "http://"+host+path, service, action, "<InstanceID>0</InstanceID>"+args, names...)
}

// readSetting reads setting key from the player at host: Bass, Treble, Loudness, Trueplay (1 on, plus 2 once Trueplay
// has tuned the room, from one reply), Speech (0 off, else its level 1 to 4), LED and Touch (1 on, Touch as not
// locked), else an EQ type, as NightMode. has is false when the player hasn't got it: it answers with a UPnP error,
// as 402 for Night Sound on an Era 300. An error is the player not answering.
func readSetting(ctx context.Context, host, key string) (v int, has bool, err error) {
	one := func(service, action, args, name string) (string, error) {
		out, err := own(ctx, host, service, action, args, name)
		if err != nil {
			return "", err
		}
		return out[0], nil
	}
	eq := func(t string) (string, error) {
		return one("RenderingControl", "GetEQ", "<EQType>"+t+"</EQType>", "CurrentValue")
	}
	flag := func(on bool) string { return map[bool]string{true: "1", false: "0"}[on] }
	var s string
	switch key {
	case "Bass", "Treble":
		s, err = one("RenderingControl", "Get"+key, "", "Current"+key)
	case "Loudness":
		s, err = one("RenderingControl", "GetLoudness", "<Channel>Master</Channel>", "CurrentLoudness")
	case "Trueplay":
		var out []string
		if out, err = own(ctx, host, "RenderingControl", "GetRoomCalibrationStatus", "", "RoomCalibrationEnabled",
			"RoomCalibrationAvailable"); err == nil {
			if n, e := strconv.Atoi(out[0]); e == nil {
				if out[1] == "1" {
					n += 2
				}
				s = strconv.Itoa(n)
			}
		}
	case "Speech":
		if s, err = eq("SpeechEnhanceEnabled"); err == nil {
			if s == "1" {
				s, err = eq("DialogLevel")
			} else {
				s = "0"
			}
		}
	case "LED":
		if s, err = one("DeviceProperties", "GetLEDState", "", "CurrentLEDState"); err == nil {
			s = flag(s == "On")
		}
	case "Touch":
		if s, err = one("DeviceProperties", "GetButtonLockState", "", "CurrentButtonLockState"); err == nil {
			s = flag(s == "Off")
		}
	default:
		s, err = eq(key)
	}
	if err != nil {
		if upnpCode(err) > 0 {
			return 0, false, nil
		}
		return 0, false, err
	}
	n, e := strconv.Atoi(s)
	return n, e == nil, nil
}

// writeSetting sets key (see readSetting) to v on the player at host.
func writeSetting(ctx context.Context, host, key string, v int) error {
	rc := func(action, args string) error {
		_, err := own(ctx, host, "RenderingControl", action, args)
		return err
	}
	eq := func(t string, x int) error {
		return rc("SetEQ", "<EQType>"+t+"</EQType><DesiredValue>"+strconv.Itoa(x)+"</DesiredValue>")
	}
	dp := func(action, name, x string) error {
		_, err := own(ctx, host, "DeviceProperties", action, "<Desired"+name+">"+x+"</Desired"+name+">")
		return err
	}
	n := strconv.Itoa(v)
	switch key {
	case "Bass", "Treble":
		return rc("Set"+key, "<Desired"+key+">"+n+"</Desired"+key+">")
	case "Loudness":
		return rc("SetLoudness", "<Channel>Master</Channel><DesiredLoudness>"+n+"</DesiredLoudness>")
	case "Trueplay":
		return rc("SetRoomCalibrationStatus", "<RoomCalibrationEnabled>"+n+"</RoomCalibrationEnabled>")
	case "Speech": // its switch, then the level once that took; the speaker takes level 0 and ignores it
		if err := eq("SpeechEnhanceEnabled", min(v, 1)); err != nil || v == 0 {
			return err
		}
		return eq("DialogLevel", v)
	case "LED":
		return dp("SetLEDState", "LEDState", map[bool]string{true: "On", false: "Off"}[v == 1])
	case "Touch":
		return dp("SetButtonLockState", "ButtonLockState", map[bool]string{true: "Off", false: "On"}[v == 1])
	}
	return eq(key, v)
}

// readRoom reads all of x's settings side by side: those it has, by key. An error: it didn't answer.
func readRoom(ctx context.Context, x room) (map[string]int, error) {
	keys := roomKeys
	if x.Sub {
		keys = append(slices.Clone(roomKeys), subKeys...)
	}
	vals, has, errs := make([]int, len(keys)), make([]bool, len(keys)), make([]error, len(keys))
	var wg sync.WaitGroup
	for i, k := range keys {
		wg.Go(func() { vals[i], has[i], errs[i] = readSetting(ctx, x.Own, k) })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	out := make(map[string]int, len(keys))
	for i, k := range keys {
		if has[i] {
			out[k] = vals[i]
		}
	}
	return out, nil
}

// rsCard is a card of a room's settings; rsItem one setting on it: a switch, a level (a slider) or segments. Each
// item carries what its form sends back: the room, the card to come back to, the page.
type rsCard struct {
	ID, Title, Note string
	Good            bool // the note is good news: Trueplay has tuned the room
	Items           []rsItem
}

type rsItem struct {
	Kind        string // "switch", "level" or "segs"
	Key, Name   string
	V, Min, Max int
	Unit        string // a level's value: "signed" (+2), "percent" (60%) or as it is
	Segs        []rsSeg
	Off         bool // not to change now: Trueplay on an untuned room, the Sub's phase while Trueplay sets it
	Room, Card  string
	Title       string // the card's, which names a level without a name of its own (Volume limit)
	Back        string
}

type rsSeg struct {
	V    int
	Name string
}

// Shown is a level's value as the page shows it.
func (it rsItem) Shown() string { return levelText(it.Unit, it.V) }

func levelText(unit string, v int) string {
	switch {
	case unit == "signed" && v > 0:
		return "+" + strconv.Itoa(v)
	case unit == "percent":
		return strconv.Itoa(v) + "%"
	}
	return strconv.Itoa(v)
}

// SegsClass is the segments' width class: five or six share the row; fewer take a third each, as Settings' do.
func (it rsItem) SegsClass() string {
	return map[int]string{5: "five", 6: "six"}[len(it.Segs)]
}

// roomCards are a room's settings as cards, from what it has (v): Trueplay, EQ, Volume limit, Sub audio, Home
// theater and Hardware, each only with something on it.
func roomCards(v map[string]int, roomID, back string) []rsCard {
	item := func(kind, key, name, unit string) []rsItem {
		x, ok := v[key]
		if !ok {
			return nil
		}
		r := settingRange[key]
		return []rsItem{{Kind: kind, Key: key, Name: name, V: x, Min: r[0], Max: r[1], Unit: unit}}
	}
	segs := func(key, name string, names ...string) []rsItem {
		it := item("segs", key, name, "")
		if it == nil {
			return nil
		}
		it[0].V = min(max(it[0].V, 0), len(names)-1)
		for i, n := range names {
			it[0].Segs = append(it[0].Segs, rsSeg{i, n})
		}
		return it
	}
	tp, hasTP := v["Trueplay"]
	var cards []rsCard
	add := func(c rsCard, items ...[]rsItem) {
		for _, it := range items {
			c.Items = append(c.Items, it...)
		}
		if len(c.Items) == 0 {
			return
		}
		for i := range c.Items {
			c.Items[i].Room, c.Items[i].Card, c.Items[i].Title, c.Items[i].Back = roomID, c.ID, c.Title, back
		}
		cards = append(cards, c)
	}
	if hasTP {
		tuned := tp >= 2
		c := rsCard{ID: "trueplay", Title: "Trueplay", Note: "Not tuned yet: tune this room in the Sonos app.", Good: tuned}
		if tuned {
			c.Note = "Tuned for this room."
		}
		add(c, []rsItem{{Kind: "switch", Key: "Trueplay", Name: "Trueplay tuning", V: tp & 1, Max: 1, Off: !tuned}})
	}
	add(rsCard{ID: "eq", Title: "EQ"}, item("level", "Bass", "Bass", "signed"),
		item("level", "Treble", "Treble", "signed"), item("level", "HeightChannelLevel", "Height level", "signed"),
		item("switch", "Loudness", "Loudness", ""))
	add(rsCard{ID: "limit", Title: "Volume limit"}, item("level", "VolumeScalingFactor", "", "percent"))
	if _, ok := v["SubEnable"]; ok {
		phase := segs("SubPolarity", "Phase control", "0°", "180°")
		if len(phase) > 0 {
			phase[0].Off = tp&1 == 1 // Trueplay sets the Sub's phase itself
		}
		add(rsCard{ID: "sub", Title: "Sub audio"}, item("switch", "SubEnable", "Sub", ""),
			item("level", "SubGain", "Sub level", "signed"), phase)
	}
	add(rsCard{ID: "theater", Title: "Home theater"},
		segs("Speech", "Speech Enhancement", "Off", "Low", "Medium", "High", "Max"),
		item("switch", "NightMode", "Night Sound", ""),
		segs("AudioDelay", "TV dialog sync", "0", "1", "2", "3", "4", "5"))
	add(rsCard{ID: "hardware", Title: "Hardware"}, item("switch", "LED", "Status Light", ""),
		item("switch", "Touch", "Touch controls", ""))
	return cards
}

// roomSettings shows Room settings: those of a room from its row in the rooms panel (?room=), or else of the room the
// device controls (chosen in the sidebar or the rooms panel), as its player answers now, with its name after the
// title; with a way back to the page it was opened from (?back=). Opening another room's doesn't change the device's.
func (w *web) roomSettings(rw http.ResponseWriter, r *http.Request) {
	var open room
	var vals map[string]int
	var err error
	q := r.URL.Query()
	asked := q.Has("room") // a room's own, from its row: never another's in its place, as one gone since
	v, _ := w.start(r, "rooms", func(snap snapshot) {
		id := q.Get("room")
		if !asked {
			_, chosen, ok := chosenGroup(r, snap)
			if !ok {
				return
			}
			id = chosen
		}
		i := slices.IndexFunc(snap.Topo.Rooms, func(x room) bool { return x.ID == id })
		if i < 0 {
			return
		}
		open = snap.Topo.Rooms[i]
		vals, err = readRoom(r.Context(), open)
	})
	v.Title, v.Up, v.UpLabel, v.Of = "Room settings", back(r), "Back", open.Name
	if strings.HasPrefix(v.Up, "/rooms") { // never back to itself
		v.Up = "/"
	}
	v.roomSetLinks(open.ID, v.Up) // the rooms panel's way to each room's settings: back where these were opened from
	switch {
	case open.ID == "" && asked:
		v.Err = "That room is no longer available."
	case open.ID == "":
	case err != nil:
		log.Printf("room settings of %s: %v", open.Name, err)
		v.Err = open.Name + " isn't answering."
	default:
		v.Cards = roomCards(vals, open.ID, v.Here)
	}
	w.render(rw, r, "rooms", v)
}

// setRoom sets one of a room's settings (room, key, v), then goes back to its card.
func (w *web) setRoom(rw http.ResponseWriter, r *http.Request) {
	snap := w.h.snapshot(r.Context())
	id, key := r.FormValue("room"), r.FormValue("key")
	rg, known := settingRange[key]
	n, err := strconv.Atoi(r.FormValue("v"))
	i := slices.IndexFunc(snap.Topo.Rooms, func(x room) bool { return x.ID == id })
	if !known || err != nil || n < rg[0] || n > rg[1] || i < 0 {
		http.Error(rw, "Bad form.", http.StatusBadRequest)
		return
	}
	x := snap.Topo.Rooms[i]
	if err := writeSetting(r.Context(), x.Own, key, n); err != nil {
		log.Printf("%s on %s: %v", key, x.Name, err)
		msg := x.Name + " isn't answering."
		if upnpCode(err) > 0 {
			msg = x.Name + " didn't take that setting."
		}
		fail(rw, r, msg)
		return
	}
	done(rw, r, r.FormValue("card"))
}

// roomSetLinks gives each room's row in the rooms panel its Room settings, with a way back to here; the open
// room's (on Room settings itself) is that way back, lit, so a second tap closes them.
func (v *view) roomSetLinks(open, here string) {
	back := url.QueryEscape(here)
	for i := range v.Rooms {
		if row := &v.Rooms[i]; open != "" && row.ID == open {
			row.Set, row.SetOn = here, true
		} else {
			row.Set = "/rooms?room=" + url.QueryEscape(row.ID) + "&back=" + back
		}
	}
}

// RoomsLink is Room settings' address from this page; on Room settings itself, the way back, so a second tap closes
// it, as Settings'.
func (v view) RoomsLink() string {
	if v.Page == "rooms" {
		return v.Up
	}
	return "/rooms?back=" + url.QueryEscape(v.Here)
}
