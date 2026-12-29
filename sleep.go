package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// The sleep timer: what plays stops after a while. It's the group's, kept by its coordinator (AVTransport), so a
// room in a group sets it for every room there. Room settings has its card, the first; Now Playing says how long is
// left while one runs.

// sleepKey is the timer's key in Room settings' form; sleepChoices are its choices in minutes, 0 for off.
const sleepKey = "Sleep"

var sleepChoices = []int{0, 5, 10, 15, 30, 60}

// sleepLeft asks g's coordinator how long its sleep timer has left, in seconds: 0 with none set, -1 when it doesn't
// say (no answer, a fault, or something that isn't a time), which the pages don't show as Off. With none set a
// speaker sends an empty duration beside the timer's generation, a number; a reply with neither says nothing of the
// timer, so that isn't none.
func sleepLeft(ctx context.Context, g room) int {
	if g.Lone {
		return -1
	}
	out, err := avt(ctx, g.Host, "GetRemainingSleepTimerDuration", "", "RemainingSleepTimerDuration",
		"CurrentSleepTimerGeneration")
	if err != nil {
		return -1
	}
	value := strings.TrimSpace(out[0])
	if value == "" {
		if strings.TrimSpace(out[1]) == "" {
			return -1
		}
		return 0
	}
	secs, ok := parseUPnPTime(value)
	if !ok {
		return -1
	}
	return secs
}

// setSleep sets g's sleep timer to minutes from now; 0 ends it.
func setSleep(ctx context.Context, g room, minutes int) error {
	d := ""
	if minutes > 0 {
		d = fmt.Sprintf("%02d:%02d:00", minutes/60, minutes%60)
	}
	_, err := avt(ctx, g.Host, "ConfigureSleepTimer", "<NewSleepTimerDuration>"+d+"</NewSleepTimerDuration>")
	return err
}

// sleepMinutes is secs left as the pages show it: whole minutes, a started one counted; 0 for none.
func sleepMinutes(secs int) int { return (max(secs, 0) + 59) / 60 }

// sleepRemaining is the minutes left (sleepMinutes) of a timer that had secs left age ago; -1 for one unread.
func sleepRemaining(secs int, age time.Duration) int {
	if secs < 0 {
		return -1
	}
	return sleepMinutes(secs - int(age/time.Second))
}

// sleepCard is the timer's card for the room roomID with left minutes to go: its row of choices, the one lit that
// covers what is left (Off with none), since the speaker tells what is left, not what was set; what is left beside
// the title. One that couldn't be read (-1) says so there, with no choice lit. grouped says so on the card, as the
// timer stops every room of the group; live marks the card of the room the page follows, which the script keeps as
// that room has it.
func sleepCard(left int, grouped, live bool, roomID, back string) rsCard {
	c := rsCard{ID: "sleep", Title: "Sleep timer", Live: live}
	if left < 0 {
		c.Left = "Unavailable"
	} else if left > 0 {
		c.Left = "Stops in " + strconv.Itoa(left) + " min"
	}
	if grouped {
		c.Note = "This room is grouped: the timer stops every room in the group."
	}
	it := rsItem{Kind: "segs", Key: sleepKey, Name: "Stop the music after (minutes)",
		V: sleepChoices[len(sleepChoices)-1], Room: roomID, Card: c.ID, Title: c.Title, Back: back}
	for i, m := range sleepChoices {
		name := strconv.Itoa(m)
		if m == 0 {
			name = "Off"
		}
		it.Segs = append(it.Segs, rsSeg{m, name})
		if m >= left && (i == 0 || sleepChoices[i-1] < left) {
			it.V = m
		}
	}
	if left < 0 {
		it.V = -1
	}
	c.Items = []rsItem{it}
	return c
}
