<!-- 5.1 - Copyright (C) 2026 Stouthart. All rights reserved. -->

# SoDeck, a web player for Sonos rooms

A player in one binary: it finds your **Sonos** rooms and your **UPnP music servers** on the home network, and serves them as a web app you can install on a phone, tablet or Mac. Browse a server such as MinimServer, the Sonos music library, your Sonos favorites and **Spotify**, and play on any room or group, with what plays shown live on every device. It's built to run on a small always-on box such as a home router, on the home network and over a VPN. No account, no cloud service in between: every request to a speaker or server goes from SoDeck, and the browser only talks to SoDeck.

<p align="center"><img src="docs/screenshot-mac.png" width="800" alt="SoDeck installed in the Dock on a Mac, in dark mode: the sidebar with Rooms, the Kitchen, an Era 300, the Living Room, a Beam Ultra, and two devices that run SoPlay, a Legion Tab, chosen, and an S25 Edge, their owner's name blurred, with no circles, as the chosen room plays on its own; Sources, with Favorites, MinimServer, chosen, the Music library and Spotify with its account name blurred; the sidebar's logo, and Settings, SoDeck 5.1, at its foot; then MinimServer's Artist level, with a back arrow, its title and its count, 104, and the view button at the header's end, above covers six across, each with its artist's name below, scrolled a little, the first row's covers showing through the header's glass; and at the foot the player, with its progress line, a small cover and the track that plays, its artists and album, Previous, Pause, Next, a capsule of Mute, minus, the volume at 67 and plus, and the heart, filled in green"></p>

This is **version 5.1**. The [release notes](RELEASE.md) list each version's highlights.

## What it does

- **Rooms** in the sidebar, or on a phone or tablet in a panel behind the room's button in the header (its glyph and name, on a phone the glyph alone): tap one to play there, tap its circle to group it with the room you're on. In the sidebar, the room leading a group says how many more are in it, such as **Living Room + 1**. Before a room that plays something else joins, SoDeck asks. A grouping made here, on another device or in the Sonos app shows on every open page at once.
- **SoPlay rooms**: an Android phone or tablet that runs [SoPlay] with its **Sonos room** on is a room beside your Sonos rooms, under the device's own name. When the room is turned off there, SoPlay 3.1 or newer says it goes, and SoDeck drops it at once. When SoPlay is stopped without that word, as by an install, or the device drops off the network, SoDeck says the room isn't answering and keeps it for 60 seconds, so SoPlay can be installed again and opened, and the room is back with no search, though **Search again** drops it at once; after that the room leaves SoDeck's rooms within seconds, and a page that had it moves on to the rooms there are. It is back the moment it is on again, as SoPlay 3.1 or newer says so; an older SoPlay, at SoDeck's next search. It plays on its own: it has no circle, and no room groups with it; a single Sonos room beside it has no circle either, with nothing to group with. A music server's tracks and internet radio stations play there, at any sample rate, and so do the Music library's files where SoDeck runs on the machine that shares them (see [Music library files for a SoPlay room](#music-library-files-for-a-soplay-room)). Its volume is the device's own media volume: where that has fewer levels than a hundred, − and + move it one of those levels. For anything else SoDeck says why, and leaves the room's queue as it is: Spotify and a music service's stations, such as TuneIn's, play on Sonos rooms only, as a speaker fetches those in its own way. A DSD file (DSF or DFF) is grayed out for a SoPlay room, its format in the warning color, dark red in light mode and orange in dark: Android has no reader for DSD, so it can't play there; **Play all** and the other queue choices leave it out.
- **Sources**: your Sonos **Favorites**, every UPnP server on the network (two with the same name get a number), the Sonos **Music library**, and **Spotify** once linked. On the Music library's top level, **Scan for new content** has Sonos index its shares again, as the Sonos app does: the header's icon beside the sidebar, a row in View on a phone or tablet, turning in blue until it's done. As tiles or a list, a hundred per page, with **‹** and **›** for the rest. Without the sidebar the sources are tabs under the header: a line marks the chosen one, which is brought to the middle of the row.
- **Playing**: a tap on a track plays it, with the rest of its level queued around it. **Play all** plays a level from the top. A track's, album's or playlist's **⋮** offers the Sonos app's choices: **Play now**, **Play next**, **Add to end of queue** and **Replace queue**. With shuffle on, a tapped track or Play now plays that track, and Play all or Replace queue starts at a random one. A track above 48 kHz, which Sonos doesn't play, is grayed out, its format in the warning color; in a SoPlay room it plays.
- **Albums** show each track's number before its name. A track's line gives the artist, its length and its format, such as `FLAC 96 kHz 24-bit`, or with the bit rate for music that isn't lossless, where its server tells it, such as `MP3 320 kb/s 44.1 kHz`, and without a bit depth, as `MP3 44.1 kHz`; Now Playing shows the same. A file without a title tag, or a playlist file, shows its file name as a name: `Artist_-_Title.mp3` as **Artist - Title**.
- **The player** at the foot of every page: the cover and what plays, either of which opens Now Playing, Play/Pause, the volume (Mute, − and + around the level, in one capsule) and at the end the heart, where Now Playing has it (for what can't be a favorite, the controls move up to the end); the heart where four tiles fit across, Previous and Next from 680 pixels wide without the sidebar, and where four tiles fit across with it. On a phone, the cover, what plays and Play/Pause; where three tiles fit across, the heart too, and on a tablet the volume.
- **Now Playing**: the cover as large as the screen allows, what plays, where it comes from and in what format (in green when it's lossless), a bar to seek, Shuffle and Repeat, and **Quick skip** if you set it. While a sleep timer runs, a line under the format says when the music stops, such as "Stops in 24 min"; tap it for the timer's card. A button the speaker doesn't take for what plays, such as Pause, Next or Shuffle on the TV, is grayed out; for a stream that stops rather than pauses, Play/Pause shows **Stop**. At the foot, on every screen: the queue, Mute, a volume slider, which moves freely, with the level beside it, and the heart. On a phone or tablet, the **✕** at the top goes back to where it was opened from, as on the Queue, Settings and Room settings; only the browse pages have the source tabs.
- **Move to…**: the icon left of the room's button in Now Playing's header, or ⌥⇧M on any page, hands what plays on to another room, which plays on from where the first left: the same queue, the same track, the same second, the play mode too. The first room is stopped at that moment, so the music is in one room at a time, and keeps its queue, stopped; the browser then controls the new room. It works between Sonos rooms and SoPlay rooms, both ways: the files of this machine's shared folders, which a SoPlay room holds by SoDeck's own address, go to a speaker as the share's links again. A room that plays no queue (the TV, a station) has nothing to move, and the icon is not there; a track a room can't play, such as Spotify's in a SoPlay room, or above 48 kHz in a speaker, keeps the music where it is, and SoDeck says why. So does a song that is only available on a SoPlay device; such songs elsewhere in the queue stay behind, and the new room's next page says how many tracks it got. A queue with tracks of a music service other than Spotify stays too, as SoDeck can't queue those. From a group, the room you are in takes the music with it and leaves the group; the others stay as they were, stopped. Volume is left as it is. The speaker looks Spotify's tracks up before it takes them, so a long Spotify queue goes in batch by batch behind the first track, each given 15 seconds; if one still doesn't come in time, the music plays on, the play mode is carried over all the same, and the room's next page says how many tracks its queue got.
- **Quality**: for a track from a service's queue, such as Spotify's, or from the music library, Now Playing asks the speaker what it plays, such as `Lossless 44.1 kHz 24-bit`; for a soundbar's TV input, what the TV sends, such as `Dolby Atmos (MAT)`; for an internet radio station, what its stream says it sends, such as `MP3 192 kb/s 44.1 kHz`. A station whose stream tells no sample rate shows, in a room on a phone or tablet, the rate the device plays it at, such as `AAC 44.1 kHz`. For a SoPlay room, a line of its own below the source and format shows what the device's output does, in the words of SoPlay's own screen: in green `Direct 96 kHz` or `Output 44.1 kHz`, or in the warning color, where the output runs at another rate than the track's, `Output 48 kHz`; after the rate, in gray, the name Android has for what it plays to, such as `Direct 96 kHz · Cayin RU7`, and in the warning color how many times the output ran out of sound in this track, such as `· 2 underruns`, which shows only while there are any; it follows the device within seconds, as when its Bluetooth codec is set to another rate. A track a SoPlay room couldn't play says so where its format goes, `Couldn't play that`, in the warning color; SoPlay's own screen says why, where the error told it.
- **Queue**: the room's queue, with a tap to play a track, a **⊖** to take one out, and **Clear** in the header, which asks first. Changed elsewhere, as in the Sonos app, in SoPlay or by Shuffle, an open Queue page shows the new queue at once, and its last page when the queue got shorter than the page it was on. The track that plays has its name in green, and so it has in any list of tracks you browse, an album's or a playlist's, wherever SoDeck knows it: by its address, or by its title, artist and album for a server that gives a track another address each time. The Queue opens on the page that has that track, scrolled to it. While it shows, the list follows it as it moves on or back, just far enough, up or down: the Queue onto its next page or the one before too, a list you browse within its page. A list scrolled away from it stays where it is; with reduced motion, it moves at once.
- **Favorites**: the heart saves what plays as a Sonos favorite, as the Sonos app does (a track from a server, the music library or Spotify, or a station), and fills in green while it is one; a tap on the filled heart removes it. Favorites itself, in the sidebar and as a tab, is green while you're there and under the pointer, its heart an outline. On the Favorites page, a **⊖** takes one out. Saved elsewhere, a favorite shows at once.
- **Sort**: Custom (as the service sends it), Title or Artist, for Spotify's levels (an album's tracks keep the album's order) and for Favorites, per browser. A Spotify playlist's songs also have **Recently added**: the playlist's order the other way round, newest first for a playlist whose songs were only ever added at its end, as Spotify does (Sonos sends no dates, so SoDeck turns the order round). A playlist longer than 2,000 songs lists its newest 2,000 there (the other orders list its first 2,000). A playlist keeps its own choice, apart from the other lists of songs.
- **Room settings** (the sliders by each room, before its circle: in the sidebar under the pointer, in the rooms panel always; ⌃⌥R for the chosen room): first the **Sleep timer**, which stops the music after 5, 10, 15, 30 or 60 minutes, or Off, with what is left beside its name; it is the group's, so in a group it stops every room there. Then Trueplay, EQ (bass, treble, height level, loudness), Volume limit, Sub audio, Home theater (Speech Enhancement, Night Sound, TV dialog sync) and Hardware (Status Light, Touch controls), as far as the room has them. Last comes **About**: the speaker's model, version, build, hardware, serial number and IP address, as it tells them, each to select and copy, and its **Events**: `Enabled · live`, or why not and the polling instead, as `Refused · polling every 5 seconds` (the speaker sends none), `No answer` (a subscription or the room itself went unanswered) or `Not arriving` (they're stopped on the way, as by a firewall). For a room no page follows, SoDeck tries its speaker as the card opens: a subscription to what plays, ended at once; the answer counts for ten seconds, so a card opened again, or by many pages at once, asks no more. A SoPlay room's settings are that card alone, with the app's version, the device's address and its events.
- **Settings**: Network (Search again, and the covers SoDeck keeps), Spotify, Volume step, Quick skip, Appearance (System, Light or Dark), the sidebar's Logo, and the keyboard shortcuts. The choices are per browser. It's at the sidebar's foot, or on a phone or tablet the gear at the end of a browse page's header; Settings at the sidebar's foot, the **✕** in Settings' corner on a phone or tablet, or ⌃⌥, again, goes back to the page it was opened from. Under Settings at the sidebar's foot, where SoDeck's version is, **Sonos update available** shows in green when Sonos offers a software update that one of the rooms' speakers doesn't run yet; on a phone, at the foot of Settings. It goes by what the speakers already know, asked at each search and when the grouping changes: SoDeck never has them look for one.
- **Keyboard**: Space plays or pauses, ⌥ and the arrows skip tracks and change the volume, ⇧⌘↓ mutes, ⌥⇧J opens Now Playing and ⌥⇧Q the queue, from any page (again: back, as Esc), ⌥⇧R the rooms, ⌥⇧M Move to…, ⌥⇧B the heart, ⌃⌥P Play all, Esc closes a panel or goes up; Settings lists them all, and the buttons' tooltips name theirs. On Windows, ⌘ is Ctrl. Tab's first stop, **Skip to content**, goes past the header and the sidebar to the page's own content.

A server may offer a DSD track in another, playable form; a SoPlay room gets that form rather than losing the track. DSD favorites and shared files are held back too, with "DSD" shown when no other format details are available. On the seek bar, once you have touched it, the arrow keys move one second at a time (ten with ⇧, or with Page Up and Page Down), Home and End go to the track's ends, and a run of keys is one seek; switching to a drag cancels any waiting key seek. Its dot moves smoothly while a track plays, four times a second.

## Requirements

- **Go 1.27** or newer, to build it. It uses the standard library alone, so it cross-compiles without a C compiler.
- **Sonos speakers**, and SoDeck on the **same network** as they are: it finds them by a multicast search, which doesn't cross a VPN or a router. They send their [events](#how-it-talks-to-the-speakers) to SoDeck's port 8789 (`-events`), so a firewall on its machine has to let them reach it; a SoPlay room says it's on or goes to the multicast group on port 1900.
- A **UPnP music server** such as MinimServer, to browse your own files that way; the Sonos music library (shares indexed by Sonos) shows without one.
- For **Spotify**: Spotify linked to your Sonos system in the Sonos app.
- For a room on an Android phone or tablet: **[SoPlay] 1.1** or newer, with its Sonos room turned on; **3.1** or newer for the room to show the moment it is turned on.
- A machine to run it on: anything Go builds for, or Docker on Linux (see [Docker](#docker)). Developed on a Mac and run on a **GL.iNet Flint 2** router (OpenWrt, arm64).
- **HTTPS with a certificate your devices trust**, to install it as an app (see [Certificate](#certificate)). Without one it serves plain HTTP, which works in a browser tab.

[SoPlay]: https://github.com/Stouthart/SoPlay

## Building

```bash
git clone https://github.com/Stouthart/SoDeck.git
cd SoDeck
go test ./...                                  # the unit tests
go test -run '^$' -bench BenchmarkPages .      # how long its pages take, against fake speakers that answer at once
go build -o build.nosync/upnp-deck .           # for this machine
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags='-s -w' -o build.nosync/upnp-deck-linux-arm64 .
```

The second build is a static binary of about 11 MB for an arm64 Linux box such as the Flint 2. The web pages, styles, script and icons are built into the binary, and so is the time zone database, in every build, because OpenWrt has none.

## Running

```bash
./upnp-deck                                                    # plain HTTP on :8788, data in data.nosync
./upnp-deck -data /mnt/usb/deck/data -cert home.crt -key home.key
```

| Option    | Default       | What                                                                                       |
| --------- | ------------- | ------------------------------------------------------------------------------------------ |
| `-addr`   | `:8788`       | Address and port to listen on                                                              |
| `-events` | `:8789`       | Address and port the speakers send their [events](#how-it-talks-to-the-speakers) to, over plain HTTP, which is all a speaker sends |
| `-data`   | `data.nosync` | Folder for SoDeck's own data: the settings (the Spotify sign-in and the key that signs the cover addresses among them, [sealed](#sealed-settings)), the logo and the [cover copies](#cover-cache) |
| `-cert`   |               | TLS certificate (PEM); without it, plain HTTP                                              |
| `-key`    |               | TLS private key (PEM)                                                                      |
| `-seal`   | `seal.key` in the data folder | The file with the key that [seals](#sealed-settings) the settings; made when it isn't there |
| `-poll`   | `5s`          | How often a room open in a page is asked what plays while its speaker sends no [events](#how-it-talks-to-the-speakers), `1s` to `10s` |
| `-covers` | `1GB`         | Most the [cover copies](#cover-cache) may take, such as `500MB`; `0` for none              |
| `-quiet`  | off           | Log nothing once it's running; the start and why it stopped still show                     |

It stops cleanly on Ctrl+C or `SIGTERM`, finishing requests for up to 5 seconds. It logs to standard error: when it starts, what it found, and what a speaker or server refused; with `-quiet`, only when it starts and why it stopped.

## Certificate

Installing a web app needs HTTPS, and with HTTPS the browser needs a certificate it trusts. The simplest is a public one for a name of your own domain that resolves at home only, such as `deck.home.example.com`: Let's Encrypt issues it with a DNS challenge, so the name needs no public address, and every device trusts it without installing anything. One certificate for `*.home.example.com` covers every app at home; give each app its own name rather than one name with several ports, since browsers keep cookies per name, not per port. A renewed certificate needs no restart: SoDeck reads it again by itself, within a minute, for the connections that come after; one it can't read, or a file that's missing for a moment, leaves the one before in place, the log says so, and it's tried again every minute until it reads.

Over HTTPS, SoDeck tells the browser to keep to HTTPS for its name for a year (HSTS): an `http://` address you type goes to `https://` by itself. It holds for every port of that name, so keep anything that answers over plain HTTP off it, and a certificate error there can't be clicked past. An IP address is never kept to HTTPS.

## Docker

An image of SoDeck for `linux/amd64`, `linux/arm64` and `linux/arm/v7` (a PC or a NAS, a Raspberry Pi on a 64-bit or a 32-bit system) is at `ghcr.io/stouthart/sodeck`, tagged by version (such as `5.0`), by major version (`5`) and `latest`. It holds the program alone, runs as a user without rights (65532), and keeps all it writes in the volume `/data`.

It needs the host's own network: it finds the rooms by a multicast search, hears SoPlay rooms say they're on or go, and talks only to devices on the networks its machine is on, which in a network of Docker's own would be that network alone. So it runs on Linux, where a container can share the host's network:

```sh
docker run -d --name sodeck --network host -v sodeck:/data ghcr.io/stouthart/sodeck
```

Then open `http://<the machine>:8788`.

- **The options** of [Running](#running) go after the image's name, as in `docker run … ghcr.io/stouthart/sodeck -covers 500MB`. On the host's network there's no `-p`: `-addr :8790` gives it another port, and `-events :8791` the speakers' events another.
- **The speakers' events** come in on the host's port 8789 (`-events`): a firewall on the host has to let the speakers reach it.
- **The data** is the settings, the key that seals them, the logo and the cover copies, all in `/data`; the key and the settings are readable by user 65532 alone. A volume Docker makes has the right owner and is for that user alone; a folder of your own needs `chown 65532:65532` first.
- **HTTPS**, which installing the app needs: mount a folder with the certificate and the key, readable by user 65532, and name them, as in `-v /path/to/certs:/certs:ro … ghcr.io/stouthart/sodeck -cert /certs/home.crt -key /certs/home.key`. Mount the folder rather than the files: a certificate renewed in it is then read by itself (see [Certificate](#certificate)).
- **The time zone** of the log is UTC unless you give one: `-e TZ=Europe/Amsterdam`.
- **Updating** is pulling the newer image and starting the container from it; the volume keeps everything. `:5` follows the 5.x versions, a full version such as `:5.0` stays where it is.

With Docker Compose:

```yaml
services:
  sodeck:
    image: ghcr.io/stouthart/sodeck:5
    restart: unless-stopped
    network_mode: host
    volumes:
      - sodeck:/data
    environment:
      TZ: Europe/Amsterdam
volumes:
  sodeck:
```

`docker build -t sodeck .` in this repository builds the same image from the source, with BuildKit (buildx), which Docker on OpenWrt lacks: there, pull the image. A workflow builds the published ones on every version tag, and starts the image once before it publishes: it must answer with its version, run as that user, keep its key, its settings and a logo in the volume, readable by that user alone, have the certificates for HTTPS, stop cleanly, and open the same settings and serve the same logo from a new container.

## Installing it on your devices

Open SoDeck's address and install it:

| Device       | Install the app                      |
| ------------ | ------------------------------------ |
| Android      | Edge: ⋯ › Add to phone › **Install** |
| iPhone, iPad | Share › **Add to Home Screen**       |
| Mac          | Safari: File › **Add to Dock**       |

Each browser keeps its own choices: the room it plays, Appearance, Volume step, Quick skip, Tiles or List, the sort, and whether the logo shows. Spotify's sign-in and the logo itself are SoDeck's, for every browser.

On Android 17, a browser needs permission to reach the home network: allow **Nearby devices** (or **Local network**) in Settings › Apps › the browser › Permissions.

## How it talks to the speakers

- It searches for rooms and servers at start, every five minutes, and when you tap **Search again** in Settings; the grouping is read again at once when a speaker tells of a change to it, and otherwise when a page or a room's read needs it and it's older than ten seconds. When a search finds no Sonos rooms, as when the router has only just started, the next comes after 10 seconds, then 20, 40 and so on, up to the five minutes.
- SoPlay 3.1 or newer also announces when its room comes up, moves to a new address or is turned off. Open pages already following a room update their room lists. If you opened a page before any rooms were found, reload it to see the first room. A search still finds rooms whose announcements didn't get through.
- The rooms, the favorites and the Music library are read from the speaker that answers first: the one they were read from is asked alone for half a second, then the others too (at the first search, all together). When another speaker answers first, SoDeck reads from that one from then on.
- A source a search doesn't find stays listed for ten minutes, so one answer lost on a weak connection doesn't take it, and its pages, away. **Search again** lists only what it finds.
- A page waits half a second at most for the grouping, then goes on with the one it has, which is read again meanwhile. For what plays it waits up to another half second while a page follows the room and SoDeck read it lately, in the same group; then it shows that reading, and the stream corrects it. Otherwise it waits for the room's own answer. A page's own work, as browsing a source, takes what it takes.
- While at least one page follows a room (once however many pages do), SoDeck subscribes to its speaker's **events** (UPnP eventing): what plays, the volume, the group's volume and the queue, and at the speaker it reads the household from, the grouping and the favorites; a SoPlay room, what plays and the volume, and as it sends no event of its own for its queue, an event of what plays has SoDeck ask its queue's counter too, so an open Queue page follows a removal or Clear made in SoPlay. A speaker sends an event the moment something changes, whoever changed it: SoDeck, the Sonos app or the speaker itself. SoDeck then asks the room what plays, once for all the events of a change: half a second after what plays changed, as a track change or a seek sends two events while the speaker opens the new track, so the read comes once it plays; a quarter second after another change, so a volume dragged in the Sonos app is read about four times a second, not at every step; and at once after a change made from SoDeck. Those times count from the change's first event, and a read comes a second at least after the one before, so a speaker that sends on and on is read once a second at most; rooms followed in one group share their read. A read that finds the track's format, or a station's, not known yet is followed by another five seconds later, up to three times, as a speaker tells no event when it learns it. The event is a trigger alone: what it says is never read, the pages get what that read gives. Such a room is still read, and its queue's counter asked, once either is a minute old, at the next `-poll` interval, as an event can be lost on the way. A subscription lasts ten minutes and is renewed halfway: a speaker that started anew has forgotten it, and is then asked for another while the room is read again, so a change made meanwhile shows within five minutes; one that stops answering a read loses its subscriptions at once, and gets new ones as it answers again. While the grouping comes by events, a page reads it again after a minute rather than ten seconds. Once no page follows the room, it is ended. The pages get what plays as a stream (server-sent events) and move the progress themselves. A page in a tab behind others stops following.
- A room whose speaker sends no events is asked what plays every five seconds (`-poll`), counted from the start of each read: until the first of its events reaches SoDeck, while one of its subscriptions or the household's is refused, goes unanswered or has lapsed (asked again after 30 seconds, or five minutes after a refusal, as from a SoPlay room that sends no events), and when its events can't reach SoDeck at all, as through a firewall. Such a room is also asked every half second, up to eight times, while the track that plays has no length yet (a room only just told to play), so its bar comes as soon as the room knows it, and a second after the playing track should end, so the next one shows as it starts. A change made elsewhere shows at the next read; shuffle or repeat set there, a button a track allows or not, or a favorite saved there, within thirty seconds: those are asked when the track or the play state changes, after a change made from SoDeck, and every thirty seconds.
- A group's volume is every speaker's own, set to the same level. The group's leader counts the others' new level in a moment later and names a level in between meanwhile, so for two seconds after a change SoDeck goes by the level it set: for what shows, and for the next − or +.
- Changes to a room's queue take turns: a long list starts playing as soon as its tapped track is in, the rest following, and a play asked for later stops one that's filling. A Spotify album or playlist goes in whole, in one request, however long it is.
- A page acts on what it shows: its own room, whatever another tab or device chooses, and the queue and grouping as it read them. When another device or the Sonos app changes those in between, a removal, Clear or a grouping is refused, and the page shows the queue or the rooms as they are. A page whose room leaves the household reloads, with the rooms there are.
- Every request to a speaker or server goes to an address on the home network only, checked again when connecting. The only requests leaving it go to Sonos's Spotify service and Spotify's image servers, over HTTPS, and to an internet radio station's own server, for its format: once per station, on Now Playing, SoDeck opens its stream, reads the headers alone and closes it, at an address on the internet only, never the router's own or one on the home network. The Spotify sign-in goes to an HTTPS address on sonos.com alone, whatever a speaker names.

## Music library files for a SoPlay room

A Music library track is a file on a shared folder, which a Sonos speaker opens on the share itself. A SoPlay room fetches web addresses alone. Where SoDeck runs on the machine that shares the folder, as on a router with the drive, it hands such a room the file itself, by an address of its own.

- Nothing is set for it. SoDeck reads which folders the machine shares from its file sharing's own settings (OpenWrt's ksmbd or Samba, or Samba's `smb.conf`), at start and again when a SoPlay room needs them, at most every five seconds: settings written after SoDeck started, as OpenWrt's Samba writes them a few seconds after a boot, and a share added or removed later, need no restart. Its log says which shares it found. A Music library page that was open before SoDeck found them shows those songs unplayable for a SoPlay room until it is read again.
- A file's address carries SoDeck's signature, as a cover's does, so only a file SoDeck itself gave a SoPlay room can be fetched, never a path someone writes into an address. What it gives a room is what the room plays, and a favorite or a queue can name any file of a shared folder, which anyone on the home network can set: so any music file of a shared folder can be fetched this way, a password on the share or not. Only a file inside a shared folder, a link in the folder that leads out of it not followed; and only music, by its ending (MP3, FLAC, M4A, AAC, WAV, AIFF, Ogg, Opus, WMA), never another file of the share.
- A share counts as this machine's when the Music library has it by one of the machine's IP addresses, such as `//192.168.1.2/podcasts`. One added by the machine's name isn't recognized.
- The room fetches from SoDeck by the address the page that asked used, such as `https://deck.home.example.com:8788`, so the device needs to reach SoDeck by that name too. Over HTTPS, SoDeck's certificate has to be one Android trusts by itself: an exception made in a browser doesn't count for SoPlay.
- Anyone on the home network who has such an address can fetch that file without the share's password, for as long as SoDeck keeps its key: the address is in the room's queue, which the network can read.
- A favorite that is such a file plays there the same way, with the title, artist and cover Favorites shows for it. A favorite that is a library album or playlist doesn't.
- A library track's cover on a SoPlay room comes from a Sonos speaker, as the library's covers do.
- A share on another machine isn't SoDeck's to hand out: its tracks are refused for a SoPlay room, as before.

## Spotify

Spotify comes through your Sonos system's own Spotify service. **Link** in Settings signs SoDeck in with Spotify's sign-in page, as the Sonos app does; SoDeck keeps that sign-in in its data folder, [sealed](#sealed-settings), and **Unlink** forgets it (the Sonos app keeps its own). Your Spotify library shows as a source, with Play all, the **⋮** choices and Sort on every level. A track Spotify says can't play here, such as one gone from the service, is grayed out. A hearted Spotify track is saved as the Sonos app saves one, with Spotify's own cover, so it shows and plays there too.

## Cover cache

A cover comes through SoDeck: the first time a browser asks for one, SoDeck fetches it from the speaker, server or Spotify, keeps a copy in a `covers` folder in its data folder, and sends that. From then on any device gets the copy, so a speaker makes each cover once, rather than for every device every day.

- At most eight are fetched at a time, two at most from one device, and one cover once, however many pages ask for it together. A device has 10 seconds to start its answer.
- A Music library file's cover can come from any of your speakers: each keeps the library's index. SoDeck asks whichever speaker with a place free has been answering quickest, and keeps one copy, whichever sent it. When a speaker breaks a cover off or doesn't answer, another is asked; whether a file has a cover, the speaker whose list it came from decides. A speaker's record is forgotten five minutes after its last answer, so one that was slow, while it played for instance, gets another chance.
- A copy is kept for 30 days from when SoDeck fetched it, however often it shows. The copies take at most `-covers`, 1 GB unless you say otherwise: about 7,000 covers, at the 140 kB a server's large cover takes on average. Past it, the copies fetched longest ago go first.
- When the drive has less than 1 GB free, covers show without being kept. Pages asking together share the fetch even when no copy can be kept. Settings says how many SoDeck keeps, and their size.
- A cover the device hasn't got isn't asked for again at that address for a day, and one its device didn't answer for, for ten seconds, so the requests waiting for it don't each ask again.
- It keeps JPEG, PNG, GIF, WebP and AVIF, by their first bytes. Not SVG: it's a document, which can hold scripts.
- From a room on a phone or tablet SoDeck fetches one kind of cover: that of a file on the device itself, which the room's app serves. Any other cover of what plays there comes from a speaker or a server.
- A cover's address in a page carries SoDeck's signature, so only a cover SoDeck put in a page can be fetched through it, never an address someone else makes up.

## Sealed settings

`settings.json` holds the Spotify sign-in, so SoDeck keeps it **sealed**: encrypted with AES-256-GCM, with the key in a file of its own, `seal.key` in the data folder or the file `-seal` names. SoDeck makes the key at its first start, and seals settings an older SoDeck left as plain text at once. A copy of the settings alone, in a backup, on a drive that is lost, or pasted into a bug report, gives nothing away.

A key beside the settings protects only that. To keep the settings from a copy of the whole data folder, put the key elsewhere: `-seal /etc/deck/seal.key` (a folder SoDeck's user can read; the file must be readable by its owner alone, `chmod 600`). Move it with SoDeck stopped, and back it up apart from the data: without it the sign-in can't be opened.

SoDeck saves a new key before sealing the settings with it. If the key can't be written and flushed, startup reports the failure and leaves any existing settings alone.

Without its key, or with another one, a sealed `settings.json` is set aside as `settings.json.bad` and SoDeck starts without the settings: link Spotify again, or put the key back and rename the file. A `.bad` that is there already is never replaced: the next is `settings.json.bad.2`, then `.3`. A key file others can read, or that isn't a key, keeps SoDeck from starting, with the reason in the log. Sealing doesn't make SoDeck private: it still has [no login](#notes), and uses the sign-in itself. Going back to a SoDeck before 3.0 means linking Spotify again, as it can't read a sealed file.

## Notes

- **No login.** SoDeck is meant for your home network and VPN: anyone who can reach it can play, change the volume and the room settings, and edit the favorites. Its forms refuse what a browser sends them from another site's page, which keeps other sites out but isn't a login, and its pages run its own script alone; another site can't embed its pages, covers or files either.
- **Its own addresses alone.** Over plain HTTP SoDeck answers its IP address, or a name of the home network: one without a dot, or ending in `.local`, `.lan`, `.home`, `.home.arpa`, `.internal` or `.localhost`; any other name gets `421`. So another site can't point its own name at SoDeck's address and so pass for SoDeck (DNS rebinding). Over HTTPS the certificate already says which name is SoDeck's.
- **Limits against a device gone wrong.** A device's description is read up to 256 KB, and any answer of nested parts at most 64 deep; a server's page of tracks is cut at what was asked, and a title at 1 KB. One logo is taken at a time. A file goes to a SoPlay room 16 at once at most, and a room that takes none of it for a minute is let go: paused that long, it asks again from where it was.
- **The event port** (`-events`) takes plain HTTP, as a speaker can't send anything else: a NOTIFY to a path made anew at each start, with the id of a subscription SoDeck holds, from the speaker it holds it at, or from a speaker in the second after SoDeck asked it to subscribe, as its first event can come before its answer; from an address on the home network alone. Everything else is refused, and an event that gets through only has a room read again, so a forged one changes nothing.
- **One small script** makes the pages live (what plays, the player's buttons in place, the keys, the sliders, a note about an action going after ten seconds). Without it, every page works by its forms and links alone.
- Pages are compressed (gzip) and never cached: going back reads a page afresh, and opens it where it was left, as the way up does (the header's arrow, its trail, Esc); any other way in opens a page at its top. On the Flint 2, a page of a hundred tracks takes SoDeck 35 to 40 ms, most of it reading the server's answer and filling in the page. The stylesheet, the script and the icons are cached for good: their addresses change with every build. A page's first six covers load at once, the others as they come into view.
- The logo is kept in the data folder as `logo-<hash>.png` (or `.jpg`, `.webp`, `.svg`). A new one is saved whole before it replaces the old one, and an SVG logo is served so that a script in it never runs. The settings (`settings.json`: the Spotify sign-in, sealed) are on the drive before they replace the ones before; a settings file that can't be read, as after a power cut, or can't be opened, as without its key, is set aside as `settings.json.bad`, and SoDeck starts without it: link Spotify again.
- Build output and the data go to `build.nosync` and `data.nosync` folders, which iCloud Drive doesn't sync.

## Credits

The icons are Google's Material Icons `add`, `arrow_back`, `check_circle`, `chevron_left`, `chevron_right`, `close`, `favorite`, `favorite_border`, `folder`, `grid_view`, `library_music`, `more_vert`, `music_note`, `open_in_full`, `pause`, `person`, `play_arrow`, `playlist_add`, `playlist_play`, `queue_music`, `queue_play_next`, `radio_button_unchecked`, `refresh`, `remove`, `remove_circle_outline`, `repeat`, `repeat_one`, `replay`, `schedule`, `settings`, `shuffle`, `skip_next`, `skip_previous`, `sort`, `speaker`, `stop`, `swap_horiz`, `title`, `tune`, `view_list`, `volume_off` and `volume_up`, under the Apache License 2.0. The soundbar, sub, portable, amplifier and Spotify icons are SoDeck's own.

## License

Copyright (C) 2026 Stouthart. All rights reserved.

_The source code in this repository is free for personal use. However, it is NOT published under a software license. This implies - as stated in the [GitHub Docs] - that standard copyright law applies, meaning the owner retains all rights to the source code and no one may reproduce, distribute, or create derivative works from this work._

[GitHub Docs]: https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/customizing-your-repository/licensing-a-repository
