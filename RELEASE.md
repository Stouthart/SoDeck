<!-- 1.1 - Copyright (C) 2026 Stouthart. All rights reserved. -->

# Release notes

Highlights per version, newest first.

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
