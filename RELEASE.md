<!-- 6.1 - Copyright (C) 2026 Stouthart. All rights reserved. -->

# Release notes

Highlights per version, newest first.

## 6.1 - January 2027

- **Sources open where you left them:** go from one source to another and back, by the sidebar, the tabs or ⌃⌥J and ⌃⌥K, and it opens at the same level, page and place in the list. A tap on the source you're in goes to its top, and Favorites always opens at its own. Each window remembers its own places until it's closed.
- **An Up arrow on a phone:** below a source's top level, the header starts with an arrow to the level above, or on a list's later page, in Favorites too, to the page before, in the place of SoDeck's icon, as the back swipe goes to the source before after a switch. The heart still goes to Favorites.
- **Lighter lists:** a full page of the Queue, an album or a list of albums takes about a tenth less memory to put together, and the Queue opens a little faster. Playing a list of more than 500 tracks from its first reads it once, not twice. On radio, which has no seek bar to move, an open page no longer works four times a second for nothing.
- **Favorites are safe from a damaged file:** a `favorites.json` that is damaged is set aside under a name of its own, never over an earlier one, and SoDeck fills the list again from the speakers. One that can't be read at all keeps SoDeck from starting, rather than be written over.
- **Fixed:** a Play overtaken by something newer could still empty the queue. A folder with its source's own name had no way up. Scrolling and tapping a link in the same moment lost the place in the list. A page opened while SoDeck was still searching for the first time stayed that way until it was reloaded; it now shows the rooms by itself.
- **Logo messages:** when a logo can't be saved or removed, Settings says why in the Logo card itself, beside what you pressed, and no longer at the top of the page.
- **A sturdier logo:** uploading a logo again always writes its file anew, so it repairs one that was damaged or deleted. A new logo and **Remove** delete logo files alone, never a folder or a link of such a name, and a logo file that can't be read at the start is left where it is.
- **Add to Favorites** is what an album's or playlist's **⋮** says, and the heart's tip, where they said Save to Favorites.

Upgrading from 6.0: nothing to do.

## 6.0 - December 2026

- **Qobuz without Sonos:** Link in Settings signs SoDeck in to Qobuz with no Sonos speaker on the network, as a household of its own, so Qobuz browses and plays in SoPlay rooms alone. A sign-in made through the speakers keeps working, and a Sonos room still plays Qobuz with the account added in the Sonos app.
- **SoDeck's own Favorites:** Favorites is SoDeck's own list, with a Sonos speaker or none: every Sonos favorite, in SoDeck's order, kept in step with the speakers both ways, a change made with no speaker going to them once one is back. What only a Sonos room plays, such as Spotify, shows dimmed in a SoPlay room, as **Plays on Sonos**. A Music library file's favorite keeps its cover, so it shows with no speaker.
- **A server's album as a favorite:** a music server's album or playlist, such as MinimServer's, can be saved by its ⋮; it stays in SoDeck alone, as Sonos has no link for it, plays in any room, and is found again by its title and artist when the server renumbers its albums, or as the server's only album of that title when every album of that title has been listed.
- **Spotify with Sonos alone:** Spotify, which plays on Sonos rooms only, is a source while SoDeck finds a Sonos speaker, as the Music library is, and not without one; its card in Settings goes with it.
- **When the speakers go:** with no Sonos speaker answering, the Sonos rooms leave the list after ten minutes, or at once with **Search again**, and the SoPlay rooms stay; a search then waits for none of them. A Sub, surround or Boost that is still on doesn't count as a speaker.
- **Qobuz albums in a SoPlay room:** a Qobuz album or playlist favorite plays there as its tracks, from the first.
- **Qobuz by name in any room:** Now Playing names Qobuz and shows its icon on the cover without asking a speaker, in a SoPlay room too.
- **A quicker heart:** the heart, **⊖** and **Save to** or **Remove from Favorites** answer as soon as SoDeck's list has the change; the speakers follow a moment later, without holding up the tap. A favorite the speakers refuse stays in SoDeck alone and no longer stops the rest from syncing, and a favorite saved with no cover no longer goes to the speakers with a made-up one. A speaker read for the first time, after a start or when another takes over, removes nothing from the list until a second read agrees, and a list that comes short, changes while it's read, or comes without its counts removes nothing at all.
- **Quicker pages:** a page no longer waits for the rooms to be read again when nothing says they changed, a favorite plays without a check of the speakers first, and the style sheet and script are compressed once at the start rather than at every fetch.
- **A SoPlay room rides out a Wi-Fi break:** a room that doesn't answer stays for three minutes, where it was one, so a tablet that leaves Wi-Fi for a minute while it plays, as it does when it signs in to the network again, no longer drops out of the rooms.
- **SoMac rooms:** a Mac running SoMac is a room like a SoPlay room; a DSD file refused there no longer says Android has no reader for it.
- **Wording:** every Move to… refusal starts with "Not moved:", the sleep timer's card says "Stops in 24 min" as Now Playing does, and the Music library is named with a capital M in its messages.

## 5.5 - December 2026

- **Covers for Spotify and Qobuz favorites:** a favorite from Spotify or Qobuz, an album and a playlist too, shows its cover in Favorites, from the service's image servers, as the service's own pages do.
- **The source on the cover:** Now Playing has the sidebar's icon for where the music comes from on the cover's bottom right corner: Spotify's, Qobuz's, the music library's, or a music server's own logo, its folder for one without a logo. The TV, line-in, AirPlay and radio have none; the line under the title names them, as it does every source.
- **Music services by name:** the line under the title names the service a track comes from, as your Sonos speakers list it: Qobuz, and others such as Apple Music or TIDAL.

## 5.4 - December 2026

- **A track in Favorites fills the queue:** a favorite that is a single track, from the music library, a music server, Spotify or Qobuz, replaces the queue and plays from it, as an album or playlist favorite does. A station plays on its own and leaves the queue as it is, in a SoPlay room under its favorite's name. Where something else is played while a favorite is on its way, the last tap counts, and the queue is left to it.
- **Sorted as in the Spotify app:** Title and Artist go without the A, An or The a name starts with, so The Beatles are under B, and by letters and numbers alone, as if spaces, punctuation and accents weren't there, numbers first, for Spotify, Qobuz and Favorites alike. Play all plays a list in that order.
- **The heart in a SoPlay room:** it's green for a track of the music library or Qobuz that is a favorite, and saves the track by the link a speaker opens, so the favorite plays in a Sonos room too. Now Playing names the Music library as the source of its tracks.
- **A song twice in a list:** a tap on either of its rows plays the list from that row, also in a long playlist some of whose tracks the speaker leaves out.
- **Every tap counts:** a heart, a ⊖, Next or a volume step tapped just before you leave the page is done all the same, and so is a click while the music library is being scanned.
- **Open pages agree:** what one page finds changed, as a sleep timer set in the Sonos app, shows on the room's other open pages at once, and a page opened at that moment is live from the start, where it could wait up to a minute.
- **New keys:** ⌃⌥H goes home, to Favorites, in place of ⌥⇧H; ⌃⌥J and ⌃⌥K go to the source before or after, in the sidebar's order; ⌥⇧S opens Sort, or View and sort without the sidebar, and closes it again. ⌥⇧R and ⌃⌥R are gone: each room has its own Room settings, and the room's button opens the rooms. ⌃⌥, no longer shows a focus ring on Settings at the sidebar's foot, and Settings lists the keys by where they go, what the page does, then the music.
- **By keyboard:** what Tab moves to lands clear of the header and the player, and the rooms panel, Move to…, the header's trail and Previous page and Next page keep your place as the page updates. To a screen reader, the sidebar's Rooms and Sources are no headings above the page's own, and name its two lists.
- **The arrow goes back a page:** on a later page of a long list, the header's arrow and Esc go to the page before, and from the first page to the level above; they left the list at once before. The name before the › still does. Favorites and a source's own top list have the arrow on their later pages too. Every page but the last is a whole hundred, also from a source that gives fewer at a time, as some of Spotify's lists do.
- **Back where you were, over plain HTTP too:** a page the browser kept as it was opens where you left it.
- **Tidier pages:** the source tabs are 16px apart, where they were 20; a long list keeps Previous page and Next page at its foot as the page updates; the mini player comes with the buttons the room allows, the others grayed out from the start; Now Playing stays in place as its seek bar comes in, and a page as you take hold of a slider; a track the room can't play shows its format whole, and what stands before it ends in "…" where the line is short; an album's › is centered in its row; and Settings' Covers card and a note above tiles keep the spacing of the rest.
- **SoDeck by name:** every request, to a speaker, a music server, Spotify, Qobuz or a station, names SoDeck and its version, rather than the language it's written in; a station's without Mozilla, so a SHOUTcast server sends its stream, not its status page.
- **Safer:** a device on the network can't fill SoDeck's memory or connections: a name is cut at 1 KB, a page ends at the number of entries asked for, and a household of more than 32 rooms isn't read. A pipe named like a song in a shared folder is turned away at once, rather than holding one of the places for files on their way.
- **Faster:** a page opened on a room that tells of its changes asks the room once what plays, and a cover goes out from SoDeck's copies with a buffer kept for the next, not a new one each time.
- **Icons asked again, not sent again:** the manifest and the icons it names, which a browser keeps a day, come back whole only where a build changed them; the others are answered unchanged.

Upgrading from 5.3: nothing to do.

## 5.3 - December 2026

- **A playlist file in Favorites fills the queue:** a favorite that is a playlist file of the music library, as an `.m3u`, goes into the queue and plays from its first track, as an album or playlist favorite does. It played as one stream before: Previous and Next stepped through its tracks, and the queue stayed empty. A SoPlay room plays it the same way, where SoDeck hands out the shared files.
- **Track numbers on every album:** Spotify's and Qobuz's albums, and the Music library's, show each track's number before its name, as a music server's albums do: by its place where the service sends none, or where the files' tags don't tell the tracks apart, as a podcast's episodes, which all say 1.
- **⊖ under the pointer:** in Favorites' List view and the Queue, beside the sidebar and with a mouse, a row's ⊖ shows while the pointer is over its row or the keyboard is in it, as a room's settings button in the sidebar does. On a phone or a tablet it stays.
- **A frosted sidebar:** the sidebar's head and foot are frosted glass, as the header and the player are, with the lists scrolling on underneath.
- **Qobuz in the quality the output takes:** a SoPlay room tells SoDeck the highest sample rate its output takes as it is, and SoDeck asks Qobuz for up to 24-bit 192 kHz above 96 kHz, else up to 24-bit 96 kHz. A room that asks in Qobuz's numbers, as before, still gets them.
- **Qobuz covers in a SoPlay room:** Now Playing, the player and the Queue show a Qobuz track's cover, from Qobuz's image servers, as the Qobuz pages do, and a Move to… takes the covers along.
- **A Qobuz album on a Sonos room from the first play:** while SoDeck doesn't know the number Sonos gives the household's Qobuz account yet, as after linking Qobuz, an album or playlist goes in the older way, where the speaker fills in its own, rather than ending in "nothing came in"; SoDeck then reads the number from that queue.
- **A SoPlay room's queue opens where it plays:** a room that sends its queue in shorter pages than asked still has its Queue open on the page with the track that plays, scrolled to it and marked.
- **No format for a Qobuz track in a SoPlay room's queue:** as in a Sonos room's, the queue shows none, as a service's track's format is known only once it plays; it read "MP3".
- **The output line, warning first:** in a SoPlay room, the output's name comes last, after the rate and any underruns, so a long name never hides the warning.
- **A stale ⊖ or heart does nothing:** in a SoPlay room, a ⊖ on a Queue page whose queue has changed since is refused with a note, rather than taking out the track now in that place. A heart tapped just as the track changes neither saves nor removes the next track's favorite.
- **Mute when its state can't be read:** a tap on Mute sends nothing and says so, rather than mute a room that may be muted already.
- **Rooms keep their icons:** a search no speaker answered, as in a moment of Wi-Fi trouble, no longer loses the speakers' models: their icons, whether a soundbar's TV comes over HDMI, and the model in Room settings.
- **A double tap adds once:** a second tap on the same ⋮ choice while the first is on its way, even from a ⋮ opened again after the page updated, no longer adds the album or track twice.
- **Tidier pages:** an error note with an address in it wraps rather than make the page wider than a phone's screen; at 360 px, Room settings' Speech Enhancement lines its five choices up, and a long room name ends in "…" before the buttons; a service's error in Settings lines up with its card's text; and in List view, the edge right of an album's › opens it too.
- **Safer:** a radio station, or a redirect it sends, can't reach devices on SoDeck's own network over IPv6, and a shortcut in a shared folder hands out a file only when the file it leads to has a music file's ending too.
- **Faster:** the hearts of a page are read in a quarter of the time, and a service's level and long lists take less work and memory.

Upgrading from 5.2: nothing to do.

## 5.2 - December 2026

- **Qobuz:** link Qobuz in Settings, as Spotify, and your Qobuz library is a source beside it, with Play all, the ⋮ choices and Sort (Recently added is Spotify's alone: Qobuz's playlists are put together in their editors' order). A Sonos room plays it through Qobuz's own service for Sonos; a SoPlay room too, by SoDeck's own address, which sends the room on to Qobuz's stream, in the quality the room asks for, up to 24-bit 192 kHz; SoDeck keeps that address for an hour, so a seek asks Qobuz nothing. Move to… takes a Qobuz queue between Sonos rooms and SoPlay rooms, both ways. The heart saves a Qobuz track as a Sonos favorite, as the Sonos app does.
- **A Qobuz or Spotify album or playlist goes in fast:** SoDeck adds it as the Sonos app does, by the speaker's newer local API, so "New in Jazz" (80 tracks) plays after about 2 seconds rather than 8; Play all, Play next and Add to end of queue alike, and a track tapped in one while it's in its own order (Custom), which starts there. A speaker that refuses it gets the older request.
- **The progress line to the millisecond:** a Sonos room tells SoDeck its place in the track exactly, where it told whole seconds, so the bar moves with the music.
- **The progress line starts with the music:** after Previous or Next it holds at the track's start while the speaker opens the track, read every quarter second meanwhile, rather than starting at once and again a moment later; and a reading within the second it shows no longer sets it back.
- **No "isn't answering" while a playlist goes in:** a speaker that takes a Qobuz or Spotify album or playlist in whole answers nothing else until it's in; SoDeck now waits for it, rather than show the room not answering or the Queue page an error.
- **Room for twice as many covers:** the copies SoDeck keeps may take 2 GB unless `-covers` says otherwise, rather than 1 GB, as Spotify's and Qobuz's covers are larger than a server's. Below 1 GB free on the drive, new covers still aren't saved. The Covers line in Settings turns orange from 90% of the limit, as the oldest covers then go early: time for a larger `-covers`.
- **A withdrawn album says so:** an album, playlist, artist or track the service no longer has, as one a favorites list still holds, reads "Qobuz no longer has this album. It may have been withdrawn, or replaced by another edition." rather than "Qobuz didn't answer: Server.ServiceUnknownError."
- **Mute as the heart:** muted, the crossed-out speaker is in the warning color, orange in dark and dark red in light, as nothing sounds, and brightens under the pointer; not muted, it turns blue under the pointer, as the Queue, − and + beside it do, rather than showing a gray circle; in the player's capsule and on Now Playing alike.
- **Settings in plainer English:** every card's text is rewritten, and the covers SoDeck keeps have a card of their own, apart from Network.
- **Three queue choices, Play all first:** a ⋮ offers Play all, Play next and Add to end of queue. Play all replaces the queue and plays, as the bar's Play all does; a track's plays its list from that track, as a tap on it. Play now, which put the tracks in the middle of the queue, and Replace queue, now Play all, are gone: Play next and then Next does what Play now did.
- **Save an album or playlist to Favorites:** its ⋮ has Save to Favorites under Favorites, as the heart says it, for Spotify, Qobuz and the Music library (an album, or an imported playlist), saved as the Sonos app saves one, so it plays from Favorites here and in the Sonos app; while it is one, its heart is filled in green and the row says Remove from Favorites. A server's album (MinimServer) can't be one: Sonos has no link for it.

- **A tapped track in a long playlist plays:** a speaker may take a long Qobuz or Spotify playlist in more than one step; a track tapped past the first step is now waited for and plays, rather than the playlist from its first track. A speaker that took a playlist in but answered late no longer gets it twice, and a Play or Clear made while the tapped track is looked for is the one that counts.
- **A favorite plays though you leave the page:** tapped just before the page changes, it still plays, as Play all already did.
- **Favorites saved as the Sonos app saves them:** an album or playlist saved from its ⋮ carries your account, as one saved in the Sonos app; two services' albums with the same number are two favorites, so Remove takes the right one; and saving one that's a favorite already, or removing one that's gone already, is done rather than an error.
- **Pages don't wait on the hearts:** a page waits half a second at most for its ⋮s' hearts, so it doesn't hang while a speaker takes a playlist in.
- **The exact place, more often:** the progress line keeps its millisecond place while a speaker takes a playlist in; a room that's stopped or on its TV is asked again at the next read, not a minute later; and a page opened while a track is still being opened shows it at its start.
- **"No longer has" from Play and the ⋮ too:** a service's withdrawn album says so wherever it's asked for, not only on its page.
- **Play all where folders come first:** a level with folders and then tracks has Play all for its tracks.
- **Clear:** the Clear queue panel's button says Clear, as the Queue's own button does, not Clear all. The View and Clear queue panels start on their titles for the keyboard, as Queue does; Esc closes a ⋮ opened as its own page.
- **Wording:** the Covers line in Settings, the shortcut list (on Windows, ⌥ is Alt and ⇧ is Shift) and Quick skip's Forward button ("10 seconds forward", where it said "10 seconds on") read as plain English.
- **Faster:** a page's hearts are worked out four times as fast, a Qobuz or Spotify level about 20% faster, a list of tracks or albums about 18% faster, and every page a little.
- **Safer:** another site's page can't have your browser fetch from SoDeck, as an image or a script would ("Not for another site's page."); a link to SoDeck still opens. Over HTTPS, SoDeck's cookies are ones only SoDeck itself can set (`__Host-`). An album or playlist id can't add to the link the speaker gets. A logo sent while another is on its way is refused before it's parsed or stored.

Upgrading from 5.1: over HTTPS, each browser's choices (its room, theme, sorts, views and steps) start afresh once, as SoDeck's cookies have new names. For Qobuz on a Sonos room, add Qobuz in the Sonos app as well.

## 5.1 - December 2026

- **A SoPlay room shows the moment it's on:** SoPlay 3.1 tells the network that its room is here as it comes up, and as the device's address changes, and that it goes as it's turned off. SoDeck listens, and lists the room or drops it at once, rather than at its next search, or 60 seconds after it stopped answering; every open page shows it. A room that went without a word, as the device dropping off the network, is kept for 60 seconds as before; an older SoPlay, or a room whose announcement didn't get through, is found at the next search.
- **Search again is in Settings alone:** the sidebar's foot is Settings' row, with no button at its end; Settings' Network card searches as before. Room settings' About says a room's events are `Enabled · live`, where it said `On`.
- **The track that plays stays in view:** the Queue opens on the page that has it, scrolled to it, rather than at the top of the first. While it shows, the Queue and a list of tracks follow it as it moves on or back, the Queue onto its next page or the one before too; a list you scrolled away from it stays where it is.

Upgrading from 5.0: nothing to do.

## 5.0 - December 2026

- **Changes show at once:** a speaker tells SoDeck the moment something changes (UPnP events), and every open page shows it: play and pause, the track, a seek, the volume and Mute, shuffle and repeat, the buttons a track allows, the sleep timer, the TV's format, a grouping, a favorite saved or removed, made from SoDeck, the Sonos app or the speaker itself. A room whose speaker tells of its changes is asked what plays once a minute rather than every five seconds, in case an event is lost on the way, and a change is read once, when it settled: not while a speaker opens the next track, nor at every step of a volume dragged in the Sonos app. A speaker that started anew, and forgot what it was to tell, is found within five minutes, and the room read again. A room whose speaker doesn't tell, as a SoPlay room before 2.3, or whose events can't reach SoDeck, is asked as before.
- **The Queue page follows the queue:** changed elsewhere, as in the Sonos app or by Shuffle, an open Queue page shows the new queue at once.
- **Events, in About:** Room settings' About says a room's events: `On · live`, or why not and the polling instead, as `Refused · polling every 5 seconds`, `No answer` or `Not arriving`.
- **⌥⇧Q and ⌥⇧M from any page:** the Queue opens from any page with a room, not from Now Playing alone, and ⌥⇧Q again goes back there; ⌥⇧M opens Move to… where you are.
- **Back where you were:** going back, or up a level by the header's arrow or ✕, its trail, Esc, or Settings or Room settings closed by their own lit icon, opens a page where you left it rather than at its top.
- **Sonos update available:** in green, where SoDeck's version is, under Settings at the sidebar's foot, or on a phone at the foot of Settings, when Sonos offers a software update that one of the rooms' speakers doesn't run yet.
- **Quick skip on a narrow phone:** Now Playing's seven controls fit a phone from 320 px wide, their gaps narrowing, rather than moving the page sideways.
- **Safer on the home network:** over plain HTTP, SoDeck answers only its IP address or a name of the home network, such as `deck.local` or a name without a dot, so a web page elsewhere can't pass for it by pointing its own name at SoDeck's address. A device that answers with a huge or endlessly nested description, a flood of logo uploads, or a player that holds a file without taking it, can no longer run SoDeck out of memory or connections.
- **`-events`:** the address and port the speakers send their events to, `:8789` unless given; plain HTTP, as a speaker sends nothing else, and taken only from a speaker SoDeck holds a subscription at.
- **Smaller fixes:** Now Playing of a room that isn't answering stands in the middle of the page, as any other, no longer at its foot.

Upgrading from 4.3: where a firewall guards SoDeck's machine, let the speakers reach port 8789. Over plain HTTP, open SoDeck by its IP address or a home network name (`.local`, `.lan`, `.home.arpa`, or one without a dot): another name now gets `421`. HTTPS is as it was. With Docker, `:4` stays at the 4.x versions: use `:5`.

## 4.3 - December 2026

- **SoDeck's name on a phone:** a source's page shows SoDeck in green, with its count where it fits too, as the source's tab says where you are. Now Playing and Settings show SoDeck before their own name, as `SoDeck › Settings`, where all of it fits, else their own name alone. The Queue, Room settings and the levels inside a source are as they were.

## 4.2 - December 2026

- **Container image:** SoDeck as a Docker image, for `linux/amd64`, `linux/arm64` and `linux/arm/v7`, at `ghcr.io/stouthart/sodeck`. It runs on the host's network, as a user without rights, with its data in a volume; the README's Docker section says how.
- **A track a SoPlay room couldn't play** no longer looks merely stopped: Now Playing says `Couldn't play that` in the warning color where the format goes; SoPlay's own screen says why, where the error told it.
- **No focus ring after a tap:** Move to…, a ⋮'s choices and the question before grouping a room open with the focus on their title, which shows no ring, so Tab goes on inside them.

Upgrading from 4.1: nothing to do.

## 4.1 - December 2026

- **No waiting on a slow speaker:** a speaker on a weak Wi-Fi link no longer holds up every page. A page waits half a second at most for the grouping, and for what plays while a page follows the room; the stream brings the rest.
- **The quickest speaker:** the rooms, the favorites and the Music library come from the speaker they came from before while it answers within half a second, else from the one that answers first.
- **Sources that stay:** a source one search misses, as when its answer is lost on a weak link, stays listed for ten minutes, and its pages with it. **Search again** lists only what it finds.
- **Rooms found sooner after a reboot:** when SoDeck starts before the speakers can be reached, it searches again after 10 seconds, then 20, 40 and so on, rather than five minutes later.
- **A grouping you just changed stays:** a slower read from before the change can no longer put the old grouping back for a moment.
- **Favorites that stay:** Favorites no longer go missing until the next search when a search doesn't get a speaker's description.
- **Quicker pages:** a page needs less memory, and the heart's check of the favorites runs beside the room's own reading rather than after it.
- **Taps beside a question:** under the question before grouping a room, or a ⋮'s choices without the script, the dimmed page no longer takes a tap.
- **No step back as a page opens:** a page that opens just after a change made elsewhere, as in the Sonos app, no longer shows what was there before for a moment, until the next reading.
- **Keyboard and screen readers:** the focus stays where it was when a page is read again in place, as during a scan or Spotify's sign-in, on the same track also where the queue has it twice, and moves to the next row when a ⊖ takes its own away, or to the page when no row is left; a ⋮'s choices and Move to… take the focus as they open; Mute keeps its name, pressed or not, and Repeat says when it repeats one.
- **Smaller fixes:** the heart at the player's end, and Now Playing's queue button, sit in their round buttons' room, right under the header's buttons; a phone's page of tiles no longer moves sideways by 2 px; the keyboard's focus ring shows whole on a panel's rows and a list's ⋮; a tapped heart stays as tapped until its answer; without the script, Now Playing's notes lie on the cover too; a SoPlay room is handed music files alone from a shared folder; an address longer than 16 KB is refused.

Upgrading from 4.0: nothing to do.

## 4.0 - December 2026

- **UPnP Deck is now SoDeck:** the same app under a new name, in the title, the sidebar, Settings, its messages and the name it gives Sonos when you link Spotify.
- **"In this browser":** Settings says where each choice is kept as it is: in this browser, as a cookie, so another browser on the same device keeps its own.
- **A smaller SVG logo:** an SVG logo goes compressed, as the pages do, and a download of it that's resumed gets the whole logo again rather than a broken one.
- **Settings' shortcut, as it works:** the list of keys says ⌃⌥, opens Settings and, pressed again, goes back where you were.

Upgrading from 3.2: nothing to do. The address, the settings, the Spotify link, the logo and each browser's choices stay as they are. An app installed before may keep "UPnP Deck" under its icon until you add it again.

## 3.2 - December 2026

- **A quiet log, if you like:** with `-quiet`, Deck logs nothing once it's running: only the start and why it stopped. The searches for rooms and sources no longer fill a small system log, such as a router's.

## 3.1 - December 2026

- **Sources as tabs:** without the sidebar, the sources under the header are tabs, with a line under the chosen one, and a tap opens the source at once, with no slide first; the header is 16 px lower. Favorites keeps its heart and its green.
- **The chosen tab in the middle, in Safari too:** the tab of the source you opened scrolls itself to the middle of its row, where only some browsers did.
- **Lighter names in the sidebar:** rooms and sources are in a regular weight.
- **No gap in the player without a heart:** for what can't be a favorite, as the TV, the controls of the player at the foot move to the end instead of leaving the heart's place empty.
- **Recently added:** a Spotify playlist's songs can be put the other way round, as Spotify's own Recently added: Spotify puts a song you add at the end of a playlist and Sonos sends no dates, so a playlist you haven't rearranged is turned from its newest song to its oldest; one of more than 2,000 songs lists its newest 2,000. Play all and a song's ⋮ follow the order shown. A playlist keeps its own choice per device (Custom, Recently added, Title or Artist), apart from Liked Songs and the Favorites, which keep theirs.
- **Move to… and a song only on a SoPlay device:** no other room can fetch it, so a move that would start with it says "Not moved: that song is only available on Living Room." and leaves the music where it is, where a speaker used to answer with an error. Such songs elsewhere in the queue stay behind, as the new room's next page says ("Kitchen has 2 of 3 tracks in its queue: the others can't be moved."), and the song playing is still found by its place in the queue, also when the same song comes twice.
- **One voice in the notes:** a room or source that gives no reply "didn't answer", a room that has left "isn't there anymore", a song is a song and never a file, and the notes and the log use contractions throughout (can't, isn't).
- **Music library shares after a reboot:** Samba writes its settings a few seconds after Deck starts, so a song of the library was refused for a SoPlay room until Deck was restarted. Deck now looks again when a SoPlay room needs the shares, at most every five seconds, and so also takes up a share that is added or removed, with no restart. A library page that was already open shows its songs playable once it is read again.
- **Notes go by themselves:** a note about what went wrong with an action leaves the page after ten seconds, on every page; on Now Playing it went after four seconds, elsewhere it stayed until you left the page. Two at once lie one under the other on Now Playing, and a live refresh of the page no longer takes one away early. An error that is the page's own content, a room or source that didn't answer, stays.
- **A logo that is too large:** the refusal comes on Settings, where the logo was sent from, as it does for any other logo it refuses, not on Favorites.
- **Upgrading from 3.0:** nothing to do. A playlist's Title or Artist choice, made with the other lists of songs, starts again at Custom.

## 3.0 - December 2026

- **Move to…:** the swap arrows left of the room's button in Now Playing's header (⌥⇧M) open a panel of the other rooms, and a tap moves the music there, Sonos or SoPlay, both ways (files of the shared folders, which SoPlay holds by Deck's own address, go back to a speaker as the share's links): the new room gets the queue and plays the same track from the same second, with the same shuffle and repeat. The first room is stopped right before the new one starts, and keeps its queue. Nothing changes in SoPlay or the speakers. What a room can't play (Spotify in a SoPlay room, a track above 48 kHz in a speaker, another music service's tracks, which only the Sonos app can queue) keeps the music where it is, with the reason. From a group, the room you are in takes the music and leaves the group. A speaker has 15 seconds (it was 10) for each batch of Spotify's tracks, a batch that was queued after Deck stopped waiting is counted, and a queue that still stops short is said on the room's next page, as "Kitchen has 48 of 130 tracks in its queue", with the play mode carried over.
- **Sealed settings:** the Spotify sign-in, with the rest of `settings.json`, is encrypted (AES-256-GCM) with a key kept in a file of its own, `seal.key` in the data folder or where the new `-seal` option says. A copy of the settings alone, in a backup, on a lost drive or pasted into a bug report, can't be read. Put the key outside the data folder, and a copy of the folder doesn't give the sign-in away either.
- **Sturdier:** the note of a queue that stopped short waits for the next page when another message shows on this one, instead of being lost; `-covers` above 1 GB is no longer cut back to 1 GB at every start; a `settings.json.bad` is never replaced by a later one (the next is `.bad.2`); the data folder and the covers folder are made for Deck's user alone; a note and the rooms panel that opens again last the browser's session, not ten years. A move that a newer request overtook, or whose first room can't say what it plays, is said and leaves the music where it was, instead of switching your device to the new room; a new key is on the drive before the settings are sealed with it; a Spotify batch that timed out is counted as queued only when its own tracks are in the queue at the place they were sent to; the guard on Deck's requests also needs the address itself to be a private or link-local one, whatever mask an interface has; the Move to… button comes and goes with the queue on an open page, and closes its panel when it goes; a HEAD request no longer takes the note of a short queue.
- **Upgrading from 2.x:** nothing to do. The key is made at the first start and the settings are sealed at once; Spotify stays linked. Going back to 2.x means linking Spotify again, as it can't read a sealed file.
- **Without its key:** a sealed `settings.json` whose key is gone, or isn't its key, is set aside as `settings.json.bad` and Deck starts with the defaults (link Spotify again, or put the key back and rename the file). A key file that others can read, or that isn't a key, keeps Deck from starting, with the reason in the log.

## 2.2 - December 2026

- **Covers of a device's own files:** a room on a phone or tablet whose app plays files from the device itself, and serves their covers, shows them in Deck: on Now Playing, in the player at the foot and in the queue. Deck fetches them through its cover copies, as a speaker's. From such a room it fetches the cover of a file on the device and nothing else.
- **Sources on one track:** without the sidebar, the sources under the header share one track, each as wide as its name, and the chosen one is the pill on it, as a chosen setting is. A tap on another source slides the pill there, and then its page comes. Favorites keeps its heart and its green.
- **The chosen source in the middle:** without the sidebar, the chip of the source you opened scrolls itself to the middle of its row, with its neighbors on both sides, as far as the row's ends allow, in a browser that supports it, as Edge does.
- **The output on a line of its own:** for a room on a phone or tablet, Now Playing has what the output does, the name of what it plays to and any underruns on a line below the source and format, as the device's own screen does.
- **A green rate for an output at the track's own rate:** for a room on a phone or tablet, Now Playing's `Direct 96 kHz` or `Output 44.1 kHz` is green, as it is on the device's own screen; orange stays for an output that resamples. The name of what it plays to, after the rate, is gray.
- **A station's rate from the device that plays it:** where an internet radio station's stream tells no sample rate, a room on a phone or tablet gives the rate it plays the station at, and Now Playing shows `AAC 44.1 kHz`, as the device's own screen does, in place of `AAC` alone.
- **A bit rate for music that isn't lossless:** where a server, or a device that plays its own files, tells a track's bit rate, the format line has it in place of a bit depth, such as `MP3 320 kb/s 44.1 kHz`: in a track's line and on Now Playing. Without a bit rate such a line has no depth either, as `MP3 44.1 kHz`: a depth there is only what the decoder puts out.
- **A minus to take out:** a queue's track and a favorite are taken out with a minus in a circle, so a ✕ only ever closes.
- **A capsule for the header's buttons:** on a browse page, Play all, Sort and View are one capsule (without the sidebar, Play all and the ⋮ View); Scan for new content is a circle of its own before it.
- **A panel's button stays lit:** a phone's rooms button and the Queue's Clear keep the chosen look for as long as their panel is open, as Sort and View do. The rooms button isn't on the Settings page; Room settings, the lists, the Queue and Now Playing have it.
- **The player's volume in a capsule:** Mute, −, the level and + are one capsule in the player at the foot, with the same gap between every control there. Previous and Next show from 680 pixels wide without the sidebar (it was 763), and from 1029 pixels with it (it was 1195).

## 2.1 - December 2026

- **The bar's dot where the fill is:** the dot of Now Playing's bar sat on the whole second before the blue fill it belongs to, up to a second behind, which a short track showed plainly. It is now where the fill is, and moves four times a second while the track plays. A drag still seeks to the second, and the arrow keys on the bar move one second each (ten with ⇧ or Page Up and Page Down), even on a short track; the keyboard's focus shows as a soft ring on the dot, on the volume and the other levels too, not as a frame around the bar; the volume and the levels take the keyboard once touched, as the bar does. Starting a drag cancels any key seek that has not gone out yet.
- **The bar comes sooner with a SoPlay room:** a room that has only just been told to play has no length for a moment, and Deck read it again only at its next interval, so the bar could come five seconds late. While a track that plays has no length yet, Deck reads the room again every half second, up to eight times; a Sonos room that starts slowly gains from it too.
- **DSD isn't offered to a SoPlay room:** Android has no reader for DSD, so a DSF or DFF file grays out for a SoPlay room with its format in the warning color, as a track too high for a Sonos room does, and the queue choices leave it out. If the server offers a playable form of that track, Deck uses it. Favorites and shared files keep the same guard; a file known only by its extension still shows "DSD" as the reason. A Sonos room is as it was.
- **Chosen source in view:** without the sidebar, the chip of the source you opened scrolls itself into view in a browser that supports it, as Edge does, rather than waiting past the end of the row. Elsewhere the row starts at the left, as before.

## 2.0 - November 2026

- **Sturdier:** two presses of the volume count twice on a single Sonos room too; pages waiting for the same cover share it even when it can't be kept; a Spotify sign-in that runs out of time while awaiting a reply ends as it should. A renamed room in a group updates on open pages, and the sleep timer's group note shows with two rooms too.
- **No media controls:** Deck no longer shows what plays on a phone's lock screen or in its media notification. It had to play silence on the device to do so, which paused the device's other audio and took over its volume buttons; a controller isn't a player, and SoPlay, which is, has media controls of its own. Settings loses the card.
- **A SoPlay room is kept for a minute:** when the room is turned off on its device, SoPlay is stopped, or the device drops off the network, Deck says the room isn't answering and keeps it for 60 seconds, long enough to install SoPlay again and open it, when the room is back with no search; Deck's own search every five minutes in that minute doesn't send it away, but **Search again** does. After the minute Deck notices at its next read, within seconds, rather than at its next search of the network: the room leaves the rooms, and a page that had it moves on to the rooms there are. The room is back at the next search once it is on again, or at once with **Search again**.
- **More of what a SoPlay room's output does:** the line on Now Playing also names what the music plays to, after the rate, such as `Direct 96 kHz · Cayin RU7`, and in orange how many times the output ran out of sound in this track, such as `2 underruns`, only while there are any. The line is shorter too: `Direct 96 kHz`, where it read `Direct output 96 kHz`.

## 1.5 - November 2026

- **A SoPlay room that is closed leaves at once:** when the room is turned off on its device or SoPlay is stopped, Deck notices at its next read of the room, within seconds, rather than at its next search of the network: the room leaves the rooms, and a page that had it moves on to the rooms there are, where it used to say the room isn't answering. A device that drops off the network without a word goes after three reads without an answer. The room is back at the next search once it is on again, or at once with **Search again**.
- **What a SoPlay room's output does:** on Now Playing, the format's line ends with what SoPlay's own screen says: `Direct output 96 kHz`, `Output 44.1 kHz`, or in orange, where the output runs at another rate than the track's, `Output 48 kHz`. It follows the device within seconds.
- **Why a SoPlay room won't play something:** Deck names the reason by what it is, such as "Spotify plays on Sonos rooms only" or, for a station of a music service, "it comes from a music service, which only a Sonos room can open", where it said that only a music server's tracks and stations play there, stations included.
- **The Music library on a SoPlay room:** where Deck runs on the machine that shares the library's folder, as on a router with the drive, the library's tracks play on a SoPlay room: Deck hands the room each file by a signed address of its own, as it does a cover; a favorite that is such a file plays there too. It finds the shared folders in the machine's own file sharing settings, with nothing to set.
- **Search again from the sidebar:** Settings' row at the sidebar's foot has the search's icon at its end, under the pointer or the keyboard, and always on a touch screen: it searches the network for rooms and sources, turning until it's done, and the lists then show what there is, without opening Settings.
- **A volume slider that moves freely:** Now Playing's slider sets any level; **Volume step** is for − and +, on the page and from the keyboard, where it was the slider's step too.
- **A group's volume, right at once:** after − or + on a group the level shows where it went, with no level in between, and a second press right after counts from there. A group's leader is a moment behind its speakers' new levels, so for two seconds Deck goes by the level it set itself.
- **A line under the header:** the header has its bottom line back, a shade off the sidebar's color so it shows on the page: darker in light mode, lighter in dark mode.

## 1.4 - November 2026

- **SoPlay rooms:** an Android phone or tablet that runs SoPlay with its Sonos room on shows among the rooms under its own name, found at each search of the network. Tap it to play there, with the queue, seeking, Shuffle and Repeat as in any room. Its volume is the device's own media volume: where that has fewer levels than a hundred, − and + move it one of those levels. It plays on its own: it has no circle, and no room groups with it. A music server's tracks and internet radio stations play there; for anything else, such as a Spotify track or a Music library file, Deck says so and leaves the room's queue as it is.
- **Above 48 kHz:** a track at a higher rate, grayed out for a Sonos room, plays in a SoPlay room, at its own rate.
- **About:** the last card of a room's settings tells what the speaker says of itself: its model, version, build, hardware, serial number and IP address, each to select and copy. A SoPlay room's settings are that card alone, with the app's version and the device's address.

## 1.3 - November 2026

- **Sleep timer:** the first card of a room's settings stops the music after 5, 10, 15, 30 or 60 minutes, or Off, and shows what is left beside its name; the choice lit is the one that covers what is left, as a speaker tells how long it has, not what was set. While a timer runs, Now Playing says "Stops in 24 min" under the format; tap it for the card. The timer is the group's: in a group it stops every room there, and the card says so. A timer set in the Sonos app shows too, within half a minute for the room the device follows; another room's card counts down from what it read and reads again when the timer ends. A timer Deck can't read is shown as unavailable, not as Off.
- **The track that plays, in the lists too:** an album, a playlist or any other list of tracks marks the one playing in the room, as the Queue does, and follows it as the next one starts. The playing track's name is green now, in the Queue too. Deck knows it by its address; where a server gives a track another address each time, by its title, artist and album, when one row alone has them, so two tracks of one name are never both marked.
- **Rows of choices:** in Settings and a room's settings, each row of choices is one track, the chosen one a pill on it, which slides to the one you tap; a choice is no wider than three times its height, and five or six share a phone's row. Quick taps on a row go out one at a time, the last one last, so what the row shows is what was set. A room's settings that are on or off, such as Sub, Loudness or Night Sound, are rows of the same kind now, Off and On, under their names. Beside the sidebar, which has the version at its foot, Settings' last line has the copyright alone.
- **Sturdier:** the time zones are in every build, whatever its flags, so times can't fall back to UTC unnoticed.

## 1.2 - November 2026

- **The room in the header:** on a phone or tablet the room that plays is a button in the header on every page, just before Settings' gear or the ✕: its glyph and name, the glyph alone below four tiles across. It opens the rooms, each with its Room settings. The player's line under the title has the artist and album, as with the sidebar.
- **The trail** in the header uses the room it has: the level above and the page's own name both show whole while they fit, and only then does the longer one end in …. On a phone or tablet the level above stays down to three tiles across, in the room the room's name leaves; with two, the page's own name alone.
- **A volume slider on Now Playing:** at its foot on every screen, the queue, Mute, a volume slider with its level and the heart; the slider moves in the device's Volume step. Without the script, − level + as before.
- **The player:** its heart at the end, in the same spot as on Now Playing; a tap on the title opens Now Playing, as the cover does. On a touch screen nothing flashes under a tap anymore, anywhere in Deck.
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
