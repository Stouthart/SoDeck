package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"hash/fnv"
	"io"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// playerPort is where every Sonos player answers; tests replace it, as their fake players listen elsewhere.
var playerPort = "1400"

// room is a Sonos room or group: playback and the queue go to its coordinator, at host ("ip:port"). members: the
// other players grouped with it. own: the room's own player, where it joins or leaves a group. players: a group's
// players, coordinator included. sub: the room has a bonded Sub. lone: a SoPlay player, which takes a speaker's
// commands for playing and its queue, and is a room on its own: it never groups, and has no sound settings. version:
// the software its own player runs, as the household tells it (a room in the rooms' list only).
type room struct {
	ID, Name, Host string
	Members        int
	Own            string
	Players        []string
	Sub            bool
	Lone           bool
	Version        string
}

// topology is the household: its groups (a room on its own is a group of one), every room, and the group each
// room is in, by its coordinator's id.
type topology struct {
	Groups  []room
	Rooms   []room
	GroupOf map[string]string
}

// with is t and the lone rooms beside it, each a group of one, in the order of their names; a lone room with a
// room's id already there is left out.
func (t topology) with(lone []room) topology {
	if len(lone) == 0 {
		return t
	}
	out := topology{Groups: slices.Clone(t.Groups), Rooms: slices.Clone(t.Rooms), GroupOf: maps.Clone(t.GroupOf)}
	if out.GroupOf == nil {
		out.GroupOf = map[string]string{}
	}
	for _, r := range lone {
		if _, taken := out.GroupOf[r.ID]; taken {
			continue
		}
		r.Lone, r.Members, r.Host, r.Players = true, 0, r.Own, []string{r.Own}
		out.Groups, out.Rooms, out.GroupOf[r.ID] = append(out.Groups, r), append(out.Rooms, r), r.ID
	}
	byName := func(a, b room) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID)) }
	slices.SortFunc(out.Groups, byName)
	slices.SortFunc(out.Rooms, byName)
	return out
}

// group is the group room id is in; none when there's no such room, never another room's.
func (t topology) group(id string) (room, bool) {
	lead, ok := t.GroupOf[id]
	if !ok {
		return room{}, false // never another room's: a page shows the first room by choosing it (chosenGroup)
	}
	for _, g := range t.Groups {
		if g.ID == lead {
			return g, true
		}
	}
	return room{}, false
}

// members are the ids of the rooms in the group room id is in, sorted; none for no such room.
func (t topology) members(id string) []string {
	lead, ok := t.GroupOf[id]
	if !ok {
		return nil
	}
	var out []string
	for _, r := range t.Rooms {
		if t.GroupOf[r.ID] == lead {
			out = append(out, r.ID)
		}
	}
	slices.Sort(out)
	return out
}

// hasSub: a player's channel map, as "RINCON_A:LF,RF;RINCON_B:SW", has a Sub, a player on the SW channel.
func hasSub(m string) bool {
	for part := range strings.SplitSeq(m, ";") {
		_, chans, _ := strings.Cut(part, ":")
		if slices.Contains(strings.Split(chans, ","), "SW") {
			return true
		}
	}
	return false
}

// isPlayer: "ip:port" is a Sonos player's address on the home network.
func isPlayer(host string) bool {
	h, p, err := net.SplitHostPort(host)
	if err != nil || p != playerPort {
		return false
	}
	a, err := netip.ParseAddr(h)
	return err == nil && onLAN(a)
}

// groupsKey is the grouping in short: each group's leader, name and players, and every room's id and name, hashed.
// It changes when rooms are grouped anew, here or elsewhere, or renamed: open pages then read their room lists
// again (live.js).
func (t topology) groupsKey() string {
	h := fnv.New64a()
	for _, g := range t.Groups {
		h.Write([]byte(g.ID + "\x00" + g.Name + "\x00" + strings.Join(g.Players, ",") + "\x01"))
	}
	for _, r := range t.Rooms {
		h.Write([]byte(r.ID + "\x00" + r.Name + "\x02"))
	}
	return strconv.FormatUint(h.Sum64(), 36)
}

// readTopology reads the household from any one player at host.
func readTopology(ctx context.Context, host string) (topology, error) {
	out, err := soap(ctx, "http://"+host+"/ZoneGroupTopology/Control", "ZoneGroupTopology", "GetZoneGroupState", "",
		"ZoneGroupState")
	if err != nil {
		return topology{}, err
	}
	return parseTopology(out[0])
}

// parseTopology reads a ZoneGroupState document. Only players at Sonos's port on the home network count: the
// topology names the addresses asked from then on. A bonded Sub or surround is an Invisible member, or a Satellite
// inside one, and isn't a room.
func parseTopology(state string) (topology, error) {
	t := topology{GroupOf: map[string]string{}}
	if state == "" {
		return t, nil
	}
	if !plainText(state) {
		return t, errors.New("topology with a DTD")
	}
	type member struct {
		id, name, host, version string
		sub                     bool
	}
	var members []member
	var coordinator string
	d := newXML(strings.NewReader(state))
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return t, err
		}
		switch e := tok.(type) {
		case xml.StartElement:
			switch e.Name.Local {
			case "ZoneGroup":
				coordinator, members = attr(e, "Coordinator"), members[:0]
			case "ZoneGroupMember":
				if attr(e, "Invisible") == "1" {
					continue
				}
				h, id := hostOf(attr(e, "Location")), attr(e, "UUID")
				if h == "" || !isPlayer(h) || len(id) > maxRoomID {
					continue
				}
				members = append(members, member{id, short(attr(e, "ZoneName")), h, attr(e, "SoftwareVersion"),
					hasSub(attr(e, "HTSatChanMapSet") + ";" + attr(e, "ChannelMapSet"))})
			}
		case xml.EndElement:
			if e.Name.Local != "ZoneGroup" {
				continue
			}
			i := slices.IndexFunc(members, func(m member) bool { return m.id == coordinator })
			if i < 0 {
				continue // its coordinator isn't a player here: nothing to control
			}
			lead := members[i]
			g := room{ID: coordinator, Name: lead.name, Host: lead.host, Members: len(members) - 1, Own: lead.host}
			if g.Members > 0 {
				g.Name += " + " + strconv.Itoa(g.Members)
			}
			for _, m := range members {
				g.Players = append(g.Players, m.host)
				t.Rooms = append(t.Rooms, room{ID: m.id, Name: m.name, Host: lead.host, Own: m.host,
					Players: []string{m.host}, Sub: m.sub, Version: m.version})
				t.GroupOf[m.id] = coordinator
			}
			t.Groups = append(t.Groups, g)
			if len(t.Rooms) > maxDevices { // Sonos takes 32 players in a household
				return topology{}, errors.New("a household of too many rooms")
			}
		}
	}
	byName := func(a, b room) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID)) }
	slices.SortFunc(t.Groups, byName)
	slices.SortFunc(t.Rooms, byName)
	return t, nil
}

func attr(e xml.StartElement, name string) string {
	for _, a := range e.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

// device is a UPnP device as its description has it: a media server, or a Sonos player's own, which serves the
// household's music library and favorites.
type device struct {
	UDN, Name, Host string
	Control         string // its ContentDirectory's control URL
	Icon            string // its largest PNG icon up to 120 px, or ""
}

// readDevice reads the description at location; a device without a ContentDirectory is none (ok false). Only on the
// home network, and every URL in it on the device itself.
func readDevice(ctx context.Context, location string) (device, bool, error) {
	base, err := lanURL(location)
	if err != nil {
		return device{}, false, err
	}
	b, err := get(ctx, location)
	if err != nil {
		return device{}, false, err
	}
	if !plainXML(b) {
		return device{}, false, errors.New("description with a DTD")
	}
	var dv device
	var service, control, mime, iconURL, icon string
	width, best := 0, 0
	d := newXML(bytes.NewReader(b))
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return device{}, false, err
		}
		switch e := tok.(type) {
		case xml.StartElement:
			switch e.Name.Local {
			case "UDN", "friendlyName", "mimetype", "width", "url", "serviceType", "controlURL":
				s, ok := elementText(d)
				if !ok {
					return device{}, false, errors.New("bad description")
				}
				s = strings.TrimSpace(s)
				switch e.Name.Local {
				case "UDN":
					dv.UDN = cmp.Or(dv.UDN, s)
				case "friendlyName":
					dv.Name = cmp.Or(dv.Name, short(s))
				case "mimetype":
					mime = s
				case "width":
					width, _ = strconv.Atoi(s)
				case "url":
					iconURL = s
				case "serviceType":
					service = s
				case "controlURL":
					if control == "" && strings.Contains(service, ":ContentDirectory:") {
						control = s
					}
				}
			}
		case xml.EndElement:
			if e.Name.Local == "icon" {
				if mime == "image/png" && width > best && width <= 120 {
					best, icon = width, iconURL
				}
				mime, width, iconURL = "", 0, ""
			}
		}
	}
	dv.Host = base.Host
	dv.Control = onDevice(base, control)
	if dv.Control == "" {
		return device{}, false, nil
	}
	dv.Icon = onDevice(base, icon)
	dv.Name = cmp.Or(dv.Name, base.Hostname())
	return dv, true, nil
}

// onDevice resolves ref against base, when it stays on base's host; else "".
func onDevice(base *url.URL, ref string) string {
	if ref == "" {
		return ""
	}
	u, err := base.Parse(ref)
	if err != nil || u.Scheme != "http" || u.Host != base.Host {
		return ""
	}
	return u.String()
}

// readModel is the model of the player at host as the Sonos app names it, such as "Era 300": its description's
// displayName, else its modelName without "Sonos ". Only the player's own, not its parts'.
func readModel(ctx context.Context, host string) (string, error) {
	b, err := get(ctx, "http://"+host+"/xml/device_description.xml")
	if err != nil {
		return "", err
	}
	if !plainXML(b) {
		return "", errors.New("description with a DTD")
	}
	var model string
	d := newXML(bytes.NewReader(b))
	for {
		tok, err := d.Token()
		if err != nil {
			break
		}
		e, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch e.Name.Local {
		case "displayName":
			s, _ := elementText(d)
			return short(strings.TrimSpace(s)), nil
		case "modelName":
			if s, _ := elementText(d); model == "" {
				model = short(strings.TrimSpace(s))
			}
		case "deviceList":
			return strings.TrimPrefix(model, "Sonos "), nil // its media server and renderer follow, unnamed
		}
	}
	return strings.TrimPrefix(model, "Sonos "), nil
}

// product is the kind of Sonos product a model is, for its icon.
func product(model string) string {
	m := strings.ToLower(model)
	has := func(words ...string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(m, w) })
	}
	switch {
	case has("beam", "arc", "ray", "playbar", "playbase"):
		return "soundbar"
	case has("sub"):
		return "sub"
	case has("move", "roam"):
		return "portable"
	case has("amp", "port", "connect"):
		return "amp"
	}
	return "speaker"
}

// page is one page of a container's children; total tells whether more follow.
type page struct {
	Entries  []entry
	Returned int
	Total    int
	Update   string // the container's change counter (UpdateID), as the favorites' page follows them
	Counted  bool   // NumberReturned and TotalMatches were numbers: a reply without them is no proof of an empty list
}

// browseFilter is only what the rows and playback use: a server that honors it leaves genre and date off the wire.
const browseFilter = "dc:title,dc:creator,upnp:artist,upnp:album,upnp:class,upnp:albumArtURI," +
	"upnp:albumArtURI@dlna:profileID,upnp:originalTrackNumber,upnp:originalDiscNumber,res,res@protocolInfo," +
	"res@sampleFrequency,res@bitsPerSample,res@bitrate,res@duration,@childCount"

// browse reads a page of a ContentDirectory's container id; parse makes its entries.
func browse(ctx context.Context, control, id, filter string, start, count int, parse func(string) []entry) (page, error) {
	out, err := soap(ctx, control, "ContentDirectory", "Browse",
		"<ObjectID>"+esc(id)+"</ObjectID><BrowseFlag>BrowseDirectChildren</BrowseFlag><Filter>"+filter+
			"</Filter><StartingIndex>"+strconv.Itoa(start)+"</StartingIndex><RequestedCount>"+strconv.Itoa(count)+
			"</RequestedCount><SortCriteria></SortCriteria>",
		"Result", "NumberReturned", "TotalMatches", "UpdateID")
	if err != nil {
		return page{}, err
	}
	if !plainText(out[0]) {
		return page{}, errors.New("DIDL-Lite with a DTD")
	}
	returned, errR := strconv.Atoi(out[1])
	total, errT := strconv.Atoi(out[2])
	es := parse(out[0])
	if count > 0 && len(es) > count { // no more than asked for, whatever the server sends
		es = es[:count]
	}
	anyRate(ctx, es)
	ownFiles(ctx, es)
	return page{Entries: es, Returned: returned, Total: total, Update: out[3], Counted: errR == nil && errT == nil}, nil
}

// reader reads at most count entries of a level from start, as browse does. The caller owns the returned entries.
type reader func(ctx context.Context, start, count int) (page, error)

// browsing is browse for one container, for fullPage.
func browsing(control, id, filter string, parse func(string) []entry) reader {
	return func(ctx context.Context, start, count int) (page, error) {
		return browse(ctx, control, id, filter, start, count, parse)
	}
}

// fullPage reads count entries of a level from start, a hundred at a time at most, asking on from where a reply ended:
// a source may give fewer than asked. So a page starts where the one before it ends, a whole page on, and the way back
// finds it. In lanDeadline at most; a source that has no more, whatever it said, ends the level there. The change
// counter is the first reply's.
func fullPage(ctx context.Context, start, count int, read reader) (page, error) {
	ctx, cancel := context.WithTimeout(ctx, lanDeadline)
	defer cancel()
	var out page
	for {
		ask := min(count-out.Returned, pageSize)
		p, err := read(ctx, start+out.Returned, ask)
		if err != nil {
			return page{}, err
		}
		entries := p.Entries[:min(len(p.Entries), ask)]
		if out.Returned == 0 {
			out.Update, out.Entries = p.Update, entries
		} else {
			if p.Returned <= 0 {
				p.Total = start + out.Returned
			}
			out.Entries = append(out.Entries, entries...)
		}
		out.Total = p.Total
		out.Returned += max(0, min(p.Returned, ask)) // no more than asked for, whatever the source says
		if p.Returned <= 0 || out.Returned >= count || start+out.Returned >= out.Total {
			return out, nil
		}
	}
}

// metadata reads a container's own entry: its title, artist and parent, as a level lists them (browseFilter).
func metadata(ctx context.Context, control, id string, parse func(string) []entry) (entry, error) {
	out, err := soap(ctx, control, "ContentDirectory", "Browse",
		"<ObjectID>"+esc(id)+"</ObjectID><BrowseFlag>BrowseMetadata</BrowseFlag><Filter>"+browseFilter+"</Filter>"+
			"<StartingIndex>0</StartingIndex><RequestedCount>1</RequestedCount><SortCriteria></SortCriteria>", "Result")
	if err != nil {
		return entry{}, err
	}
	if !plainText(out[0]) {
		return entry{}, errors.New("DIDL-Lite with a DTD")
	}
	es := parse(out[0])
	if len(es) == 0 {
		return entry{}, errors.New("no such container")
	}
	return es[0], nil
}
