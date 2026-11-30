<!-- 1.5 - Copyright (C) 2026 Stouthart. All rights reserved. -->

# Release notes

Highlights per version, newest first.

## 1.5 - November 2026

- **A SoLite room that is closed leaves at once:** when SoLite is closed or turned off on its device, Deck notices at its next read of the room, within seconds, rather than at its next search of the network: the room leaves the rooms, and a page that had it moves on to the rooms there are, where it used to say the room isn't answering. A device that drops off the network without a word goes after three reads without an answer. The room is back at the next search once SoLite is on, or at once with **Search again**.
- **What a SoLite room's output does:** on Now Playing, the format's line ends with what SoLite's own screen says: `Direct output 96 kHz`, `Output 44.1 kHz`, or in orange, where the output runs at another rate than the track's, `Output 48 kHz`, with SoLite 1.1 on the device. It follows the device within seconds.
- **Why a SoLite room won't play something:** Deck names the reason by what it is, such as "Spotify plays on Sonos rooms only" or, for a station of a music service, "it comes from a music service, which only a Sonos room can open", where it said that only a music server's tracks and stations play there, stations included.
- **The Music library on a SoLite room:** where Deck runs on the machine that shares the library's folder, as on a router with the drive, the library's tracks play on a SoLite room: Deck hands the room each file by a signed address of its own, as it does a cover; a favorite that is such a file plays there too. It finds the shared folders in the machine's own file sharing settings, with nothing to set.
- **Search again from the sidebar:** Settings' row at the sidebar's foot has the search's icon at its end, under the pointer or the keyboard, and always on a touch screen: it searches the network for rooms and sources, turning until it's done, and the lists then show what there is, without opening Settings.
- **A volume slider that moves freely:** Now Playing's slider sets any level; **Volume step** is for − and +, on the page and from the keyboard, where it was the slider's step too.
- **A group's volume, right at once:** after − or + on a group the level shows where it went, with no level in between, and a second press right after counts from there. A group's leader is a moment behind its speakers' new levels, so for two seconds Deck goes by the level it set itself.
- **A line under the header:** the header has its bottom line back, a shade off the sidebar's color so it shows on the page: darker in light mode, lighter in dark mode.

## 1.4 - November 2026

- **SoLite rooms:** an Android phone or tablet that runs SoLite shows among the rooms under its own name, found at each search of the network. Tap it to play there, with the queue, seeking, Shuffle and Repeat as in any room. Its volume is the device's own media volume: where that has fewer levels than a hundred, − and + move it one of those levels. It plays on its own: it has no circle, and no room groups with it. A music server's tracks and internet radio stations play there; for anything else, such as a Spotify track or a Music library file, Deck says so and leaves the room's queue as it is.
- **Above 48 kHz:** a track at a higher rate, grayed out for a Sonos room, plays in a SoLite room, at its own rate.
- **About:** the last card of a room's settings tells what the speaker says of itself: its model, version, build, hardware, serial number and IP address, each to select and copy. A SoLite room's settings are that card alone, with the app's version and the device's address.

## 1.3 - November 2026

- **Sleep timer:** the first card of a room's settings stops the music after 5, 10, 15, 30 or 60 minutes, or Off, and shows what is left beside its name; the choice lit is the one that covers what is left, as a speaker tells how long it has, not what was set. While a timer runs, Now Playing says "Stops in 24 min" under the format; tap it for the card. The timer is the group's: in a group it stops every room there, and the card says so. A timer set in the Sonos app shows too, within half a minute for the room the device follows; another room's card counts down from what it read and reads again when the timer ends. A timer Deck can't read is shown as unavailable, not as Off.
- **The track that plays, in the lists too:** an album, a playlist or any other list of tracks marks the one playing in the room, as the Queue does, and follows it as the next one starts. The playing track's name is green now, in the Queue too. Deck knows it by its address; where a server gives a track another address each time, by its title, artist and album, when one row alone has them, so two tracks of one name are never both marked.
- **Rows of choices:** in Settings and a room's settings, each row of choices is one track, the chosen one a pill on it, which slides to the one you tap; a choice is no wider than three times its height, and five or six share a phone's row. Quick taps on a row go out one at a time, the last one last, so what the row shows is what was set. A room's settings that are on or off, such as Sub, Loudness or Night Sound, are rows of the same kind now, Off and On, under their names. Beside the sidebar, which has the version at its foot, Settings' last line has the copyright alone.
- **Sturdier:** the time zones are in every build, whatever its flags, so times can't fall back to UTC unnoticed.

## 1.2 - November 2026

- **The room in the header:** on a phone or tablet the room that plays is a button in the header on every page, just before Settings' gear or the ✕: its glyph and name, the glyph alone below four tiles across. It opens the rooms, each with its Room settings. The player's line under the title has the artist and album, as with the sidebar.
- **The trail** in the header uses the room it has: the level above and the page's own name both show whole while they fit, and only then does the longer one end in …. On a phone or tablet the level above stays down to three tiles across, in the room the room's name leaves; with two, the page's own name alone.
- **A volume slider on Now Playing:** at its foot on every screen, the queue, Mute, a volume slider with its level and the heart; the slider moves in the device's Volume step. Without the script, − level + as before.
- **The player:** its heart at the end, in the same spot as on Now Playing; a tap on the title opens Now Playing, as the cover does. On a touch screen nothing flashes under a tap any more, anywhere in Deck.
- **Radio formats:** for an internet radio station, Now Playing shows what its stream sends, such as MP3 192 kb/s 44.1 kHz, in green for FLAC. Deck reads it from the station's own server once per station, the stream's headers alone, and only at an address on the internet, never the router's own or the home network's. A stream that names no type shows none, rather than OCTET-STREAM.
- **Keyboard:** pressed again, ⌥⇧J and ⌥⇧Q close Now Playing and the Queue, as Esc does.
- **Favorites in green:** in the sidebar and as a chip, Favorites is green while you're there and under the pointer, as the heart is, its heart an outline; the player's heart turns green under the pointer.
- **Clear:** the Queue's Clear queue is a pill in the header, named Clear.
- **Media controls** start with the room on every page Deck opens, such as Now Playing, once you've tapped Deck, rather than at each page's first tap.
- **A scan shows it's running:** the Music library's Scan for new content turns its icon, in blue, until it's done, in place of the notes that said so. Beside the sidebar that's the header's icon, on every level of the library; on a phone or tablet the row in View, whose panel stays open. A scan that fails still says so.
- **An address that leads nowhere** goes to Favorites, rather than to a bare "404 page not found"; a source Deck can't find at that moment says so once.
- **Alike throughout:** what can't be pressed dims the same everywhere and doesn't light up under the pointer; a control dims in the same short fade as a color changes, a note leaves in it too; and the fades show also on a device set to reduce motion.
- **Fewer requests to the speakers:** Shuffle and Repeat, what the buttons may do and the favorites' change counter are no longer asked at every read: when the track or the play state changes, after a change made from Deck, and every thirty seconds, so one set in the Sonos app shows within thirty seconds. The rest is read every five seconds, as before.
- **The seek bar keeps its place:** let go, it stays where you put it and moves on from there; it no longer goes back for some seconds while the speaker is a moment behind.
- **Sturdier:** a renewed certificate is read without a restart; a settings file a power cut left empty no longer keeps Deck from starting; a queue that stops filling says so in the log; a hand-over is seen through when its page leaves; a cover its device doesn't answer for is asked for once, not by every request waiting; and other sites can't embed Deck's pages or files.

## 1.1 - November 2026

- **Look and feel:** calmer and lighter. No lines frame the page: the sidebar, the header and the player are set apart by their grounds, and the cards by theirs, without an edge of their own; the lists in the sidebar and in a pop-up keep theirs. In a page's list the page's ground shows between the rows rather than a line. The sidebar's Rooms and Sources, every pop-up's name and every card's title in Settings and Room settings are as large as the rows; the sidebar's and the pop-ups' in the quieter gray, each starting where the pictures in the card below it do. Sources stands two gaps below the rooms, and the logo two gaps from the sources and from Settings. What changes under the pointer changes a little quicker, and all alike: a name with its picture. Every setting says what it does in a line, worded alike; the version below the Settings cards is as small as the sidebar's; and a pop-up's ✕ sits halfway between its top edge and what's below it. In Room settings, where a card holds several settings, its title is in the quieter gray, apart from them.
- **Wide screens:** beside the sidebar up to twelve tiles across, where six were the most, with the header as wide. The list, the Queue, Settings, Room settings, the player and Now Playing stay six tiles wide, centered: they read better narrower, and the player's controls stay together.
- **Fewer requests to the speakers:** a room open in a page is asked what plays every five seconds rather than two (`-poll`), and a second after its track should end, so a new track still shows as it starts. A page that opens on a room another page already follows shows where its track is now, not where it was at the last change. What you do in Deck is still read at once.
- **Groups in the sidebar:** the room leading a group says how many more are in it, such as Living Room + 1, as the player does on a phone.
- **Pop-ups:** one width, three tiles', or on a phone the content's less a margin either side, so a pop-up lies over the tiles without meeting the screen's edges; no edge of their own; each with its name and a ✕ in its head. They fade in and out, the page's dimming with them. View and Sort as rows, as the Queue's, Tiles first. Each room has its own Room settings, before its circle: in the rooms panel, and in the sidebar fading in under the pointer, where Rooms' own icon is gone.
- **A ✕ to close:** on a phone or tablet, Now Playing, the Queue, Settings and Room settings close with a round ✕ at the top, back to where they were opened from, and leave out the source chips; Settings' gear and the chips are on the browse pages.
- **Logo per device:** each device shows or hides the sidebar's logo for itself; uploading or removing it is still for every device.
- **Skip to content:** Tab's first stop, a blue pill over the header while it has the focus, goes past the header and the sidebar to the page's own content, and keeps it there when the page is read again in place, as when the favorites change.
- **US English:** "favorite" throughout, as Favorites already was: in Deck's messages, such as "That favorite is gone.", and in its notes.
- **Sturdier:** a new logo is saved whole before it replaces the old one, a newer copy that's cut short, or whose parts don't add up, never takes the place of the logo before it, Remove leaves no copy that could come back, and an SVG logo must be a plain SVG document. Of two copies of one cover found at a start, the older goes, and only the newer counts toward the covers' limit. A form other than the logo's may send 64 KB at most, and one that isn't well-formed is refused rather than read in part. The logo and the tab's icon answer a browser that asks whether they changed, so it needn't fetch them again.

## 1.0 - November 2026

The first version.

- **Rooms and grouping:** every Sonos room in the sidebar or a panel, with circles to group them; Deck asks before a room that plays something else joins. A grouping made anywhere shows on every open page within seconds.
- **Sources:** your Sonos Favorites, every UPnP server on the network, the Sonos music library and Spotify, as tiles or a list, a hundred per page.
- **Playing:** a tapped track plays with the rest of its level around it; Play all, and the Sonos app's Play now, Play next, Add to end of queue and Replace queue from a **⋮**. A Spotify album or playlist goes in whole, in one request. With shuffle on, a tapped track plays first; Play all and Replace queue start at a random one.
- **Now Playing:** the cover as large as the screen allows; the format, in green when lossless (for a service's or the library's tracks as the speaker plays them), and on a soundbar's TV input what the TV sends, such as Dolby Atmos; seeking, Shuffle, Repeat and Quick skip, grayed out where the source doesn't take them; at its foot the queue, the heart and the volume, with a slider on a wide screen.
- **Queue, Favorites and Sort:** a queue's tracks taken out with **✕**, Clear queue; a heart that saves what plays as a Sonos favorite, as the Sonos app does; Custom, Title or Artist order for Spotify's levels and the Favorites.
- **Room settings:** Trueplay, EQ, Volume limit, Sub audio, Home theater and Hardware.
- **Spotify:** linked through your Sonos system's own Spotify service; tracks that can't play are grayed out.
- **Media controls** on a phone's or tablet's lock screen, per device.
- **Live:** what plays, the heart and the grouping follow the rooms on every open page, also when changed in the Sonos app. A page keeps to its own room, whatever another tab chooses; a removal, Clear queue or grouping is refused when another device changes the queue or the rooms in between.
- **Cover cache:** each cover is fetched once, from its server, from Spotify, or, for the Music library, from whichever of your speakers answers quickest, and kept for every device for 30 days, up to 1 GB.
- **HTTPS:** a certificate of your own (`-cert`, `-key`), with HSTS; an installable app on Android, iPhone, iPad and Mac.
- **Fast on a small box:** on a home router, a page of a hundred tracks takes 35 to 40 ms, gzip included.
