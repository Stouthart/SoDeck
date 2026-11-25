// Deck's one script. What plays follows the room as it changes (server-sent events from /events), the progress moves
// every second, the player's buttons, the heart and a tap on a track or favorite act without a new page, Now Playing
// seeks, and the player has its keys. Without it, every page works by its forms and links alone, with their access
// keys.
"use strict";
(() => {
  const all = s => document.querySelectorAll(s);
  const pad = n => (n < 10 ? "0" : "") + n;
  const clock = s => {
    s = Math.max(0, Math.floor(s));
    const h = Math.floor(s / 3600), m = Math.floor(s / 60) % 60;
    return h ? h + ":" + pad(m) + ":" + pad(s % 60) : m + ":" + pad(s % 60);
  };
  const each = (sel, f) => { for (const e of all(sel)) f(e); };
  // sided: the sidebar shows, as on a desktop: it has the rooms, so there's no rooms panel.
  const sided = () => { const s = document.querySelector(".side"); return !!s && s.getClientRects().length > 0; };

  let st = null;     // the room's last state, as /events sent it
  let at = 0;        // when it came, to move the position on from
  let seeking = -1;  // the position the seek bar is dragged to, or -1
  let seekCanceled = false; // the drag under way was ended (cancelSeek): the rest of it moves nothing
  let seekPreview = null;    // a seek sent, { to, from, at, heard }: the bar shows it till the room has it (below)
  const seekHold = 11000;    // ms a seek the room took stays shown at most: past the longest polling interval
  const drift = 2;           // seconds a place may be off before the stream tells of it (liveDrift, live.go)
  let volTo = null, volBusy = false, volTimer = 0; // Now Playing's volume slider (below)
  let heartBusy = false;     // the heart's tap on its way: another one waits for its answer

  // sameItem: two states of the same thing playing, as far as the stream tells (it has no track's id).
  const sameItem = (a, b) => a === b || !!(a && b &&
    a.index === b.index && a.title === b.title && a.by === b.by && a.album === b.album &&
    a.source === b.source && a.length === b.length && a.groups === b.groups);

  // cancelSeek ends a drag without a seek: the track changed under it, the room no longer seeks, or the page was
  // read again.
  function cancelSeek() {
    if (seeking >= 0) seekCanceled = true;
    seeking = -1;
  }

  // place: where the room is, as heard, a seek on its way counted; pos: where the bar is, a drag first.
  const place = () => !st ? 0 : Math.min(st.length, (seekPreview?.to ?? st.elapsed) +
    (st.playing ? (performance.now() - (seekPreview?.at ?? at)) / 1000 : 0));
  const pos = () => !st ? 0 : seeking >= 0 ? seeking : place();

  // tick moves the bars and times on to where the track is now.
  function tick() {
    if (!st) return;
    const p = pos(), n = st.length;
    each(".dock progress", e => {
      if (e.hidden !== !n) e.hidden = !n;
      if (n) {
        if (e.max !== n) e.max = n;
        if (e.value !== p) e.value = p;
      }
    });
    each(".now-page progress:not([hidden])", e => e.hidden = true); // the seek bar stands in for it
    each(".seek", e => {
      if (e.hidden !== !n) e.hidden = !n;
      if (!n) return;
      if (+e.max !== n) e.max = n;
      if (seeking < 0 && +e.value !== Math.floor(p)) e.value = Math.floor(p);
      const time = clock(e.value) + " of " + clock(n);
      if (e.getAttribute("aria-valuetext") !== time) e.setAttribute("aria-valuetext", time);
      e.style.setProperty("--p", (p / n * 100) + "%");
    });
    each(".times", e => {
      if (e.hidden !== !n) e.hidden = !n;
      if (!n) return;
      const elapsed = clock(p), length = clock(n);
      if (e.firstElementChild.textContent !== elapsed) e.firstElementChild.textContent = elapsed;
      if (e.lastElementChild.textContent !== length) e.lastElementChild.textContent = length;
    });
  }

  const text = (sel, s) => each(sel, e => { if (e.textContent !== s) e.textContent = s; });
  const flag = (sel, cls, on) => each(sel, e => e.classList.toggle(cls, on));
  // label names a button for screen readers, and in its tooltip with its key, as the page wrote it.
  const label = (sel, s, key) => each(sel, e => { e.title = s + " · " + key; e.setAttribute("aria-label", s); });

  // hearts shows the heart: "on" filled, "off" outlined, "" hidden; a tap on it saves or removes accordingly.
  const hearts = h => each(".fave", e => {
    const on = h === "on", s = on ? "Remove from Favorites" : "Save to Favorites";
    e.hidden = !h;
    e.classList.toggle("on", on);
    e.value = on ? "remove" : "save";
    e.title = s + " · ⌥⇧B";
    e.setAttribute("aria-label", s);
  });

  // cover shows url in the cover el, over its glyph, or the glyph alone.
  function cover(el, url) {
    const img = el.querySelector("img");
    if (!url) { if (img) img.remove(); return; }
    if (img) { if (img.getAttribute("src") !== url) img.src = url; return; }
    const i = new Image();
    i.alt = "";
    i.decoding = "async";
    i.src = url;
    el.append(i);
  }

  // show puts a new state on the page; one that needs other parts (the room failing, answering again, or gone from
  // the household) a new page. Another track, or seeking no longer taken, ends a drag; the queue's row is marked
  // again when the track moves; the favorites are read again unless a new grouping has the page read already.
  function show(s) {
    const was = st;
    st = s;
    at = performance.now();
    // A seek stays shown till a state has the room there, unless this one is of another track or has the room nearer
    // where the seek went than where it was: an older place doesn't answer it, as the one read right after the seek,
    // the speaker a moment behind, or one sent for Mute say.
    if (seekPreview) {
      const moved = s.playing ? (at - seekPreview.at) / 1000 : 0, off = p => Math.abs(s.elapsed - p - moved);
      if (was && !sameItem(was, s) || off(seekPreview.to) < off(seekPreview.from)) seekPreview = null;
      else seekPreview.heard = true;
    }
    if (s.gone || was && (was.failed !== s.failed || was.hasMode !== s.hasMode)) { location.reload(); return; }
    if (!allowed("seek") || was && !sameItem(was, s)) cancelSeek();
    paintPlayer(s);
    if (!was || was.index !== s.index) markQueue(s.index);
    if (!regroup(s.groups)) favs(s.favs);
    controls(s);
  }

  // paintPlayer puts the state s on the player and Now Playing: show's, and again on a page read in place.
  function paintPlayer(s) {
    text(".dock .t, .now-page h2", s.failed ? s.room + " isn't answering" : s.title);
    flag(".dock .t, .now-page h2", "warn", s.failed);
    text(".where .rn", s.room);
    const by = [s.by, s.album].filter(Boolean).join(" · ");
    text(".dock .meta", by);
    each(".now-page .by", e => { e.textContent = by; e.hidden = !by; });
    each(".now-page .src", e => {
      e.hidden = !s.source && !s.format;
      e.firstElementChild.textContent = s.source + (s.source && s.format ? " · " : "");
      e.lastElementChild.textContent = s.format;
      e.lastElementChild.classList.toggle("good", s.lossless);
    });
    each(".dock .opens .art, .now-page .cover-fit .art", e => cover(e, s.cover));
    flag(".play", "on-air", s.playing);
    flag(".play", "stop-only", s.playing && !!s.stopOnly);
    label(".play", !s.playing ? "Play" : s.stopOnly ? "Stop" : "Pause", "Space");
    flag(".mute", "on", s.muted);
    label(".mute", s.muted ? "Unmute" : "Mute", "⇧⌘↓");
    // What the speaker takes now: the rest grays out, as the TV input's Pause, Previous and Next; the play mode is the
    // queue's alone. A state without it (an older Deck) leaves every button as it is.
    const can = s.can || {};
    each(".play", e => e.disabled = can.toggle === false);
    each("button[name=do][value=previous]", e => e.disabled = can.prev === false);
    each("button[name=do][value=next]", e => e.disabled = can.next === false);
    each(".quick", e => e.disabled = !s.length || can.seek === false);
    each(".seek", e => e.disabled = can.seek === false);
    each(".shuffle, .repeat", e => e.disabled = can.mode === false);
    each(".mute", e => e.setAttribute("aria-pressed", s.muted));
    paintVolume();
    flag(".shuffle", "on", s.shuffle);
    each(".shuffle", e => e.setAttribute("aria-pressed", s.shuffle));
    flag(".repeat", "on", !!s.repeat);
    flag(".repeat", "one", s.repeat === "one");
    each(".repeat", e => e.setAttribute("aria-pressed", !!s.repeat));
    hearts(s.heart);
    tick();
  }

  // The queue's page: the track playing marked, as the page marks it (index, from 1; 0 for one not from the queue).
  function markQueue(index) {
    each("form[action='/queue/jump'] .row", row => {
      const p = row.querySelector(".pick"), on = !!p && +p.value === index;
      row.classList.toggle("on", on);
      if (p) on ? p.setAttribute("aria-current", "true") : p.removeAttribute("aria-current");
    });
  }

  // paintVolume: the level and Now Playing's volume slider as the room has it, unless the slider is being moved here
  // or its last value went out just now (volTimer, below).
  function paintVolume() {
    if (!st) return;
    const v = st.volume;
    const local = volBusy || volTimer !== 0;
    if (!local || v < 0) text(".level", v >= 0 ? String(v) : "–");
    volumeBar(v >= 0);
    each(".vslide", e => { if (v >= 0 && !local) { e.value = v; fill(e); } });
  }

  // Media controls, on a device that chose them (Settings › Media controls; data-media on the page): what plays, its
  // cover and place, on the lock screen, in the media notification or Control Center, and on a keyboard's media keys;
  // their play, pause, previous, next and seeking go to the room. A device shows them only for a page that plays
  // audio, so the page plays silence (hush) while the room plays, and stops it while the room doesn't, so the device's
  // own audio is free then: the controls stay, paused, for as long as the device keeps them. The silence starts with
  // the room, as the page comes too: a browser allows that once Deck had a tap or key, also on the page before (Now
  // Playing from the player, a folder, Settings). One that refuses it has it start at the page's first tap or key.
  // Phones and tablets alone (a touch screen): a desktop has its own players' keys.
  const ms = "mediaSession" in navigator && document.documentElement.hasAttribute("data-media") &&
    matchMedia("(pointer: coarse)").matches && document.querySelector(".dock, .now-page") ? navigator.mediaSession : null;
  let hush = null, hushed = false; // hushed: the silence has played, so the device shows the controls
  let refused = false;             // the browser refused it (no tap or key yet): tried again at one, not before
  // mediaActs: each device button's [whether the speaker takes it now, what it does].
  const playing = () => !!st && st.playing;
  const mediaActs = {
    play: [() => !playing() && allowed("toggle"), () => { quiet(true, true); press("toggle"); }],
    pause: [() => playing() && !st.stopOnly && allowed("toggle"), () => { quiet(false); press("toggle"); }],
    stop: [() => playing() && !!st.stopOnly && allowed("toggle"), () => { quiet(false); press("toggle"); }],
    previoustrack: [() => allowed("previous"), () => press("previous")],
    nexttrack: [() => allowed("next"), () => press("next")],
    seekbackward: [() => allowed("back"), () => press("back")],
    seekforward: [() => allowed("forward"), () => press("forward")],
    seekto: [() => allowed("seek"), d => send("/control", { do: "seek", to: String(Math.floor(d.seekTime)), back: location.pathname })],
  };
  let mediaKey = null, metadataKey = null;
  // quiet plays the silence or stops it (on): with the room, or ahead of it, when the controls' Play or Pause is used.
  // Refused (no tap or key yet), it waits for one (tapped: wake, or the controls' own Play), rather than ask again at
  // the room's every change.
  function quiet(on, tapped) {
    if (!ms || !hush && !on) return;
    if (!hush) {
      hush = new Audio("/static/silence.m4a");
      hush.loop = true;
    }
    if (on && hush.paused) {
      if (refused && !tapped) return;
      hush.play().then(() => { hushed = true; refused = false; },
        e => { if (e.name === "NotAllowedError") refused = true; });
    } else if (!on && !hush.paused) hush.pause();
  }
  function controls(s) {
    if (!ms) return;
    const title = s.failed ? s.room + " isn't answering" : s.title, artist = s.by || s.room;
    const keyForMetadata = JSON.stringify([title, artist, s.album, s.cover]);
    if (keyForMetadata !== metadataKey) {
      ms.metadata = new MediaMetadata({
        title, artist, album: s.album,
        artwork: s.cover ? [{ src: new URL(s.cover, location.href).href, sizes: "512x512" }] : [],
      });
      metadataKey = keyForMetadata;
    }
    ms.playbackState = s.playing ? "playing" : "paused";
    try { if (ms.setPositionState) ms.setPositionState(s.length ? { duration: s.length, position: place(), playbackRate: 1 } : undefined); } catch { }
    // The device's buttons are the page's: one the speaker doesn't take now isn't there (no handler), and one asked
    // all the same sends nothing (mediaActs checks again). Set anew only when that changes.
    const on = Object.keys(mediaActs).filter(a => mediaActs[a][0]()), key = on.join();
    if (key !== mediaKey) {
      mediaKey = key;
      for (const a in mediaActs) {
        try { ms.setActionHandler(a, on.includes(a) ? d => { if (mediaActs[a][0]()) mediaActs[a][1](d); } : null); } catch { }
      }
    }
    quiet(s.playing);
  }
  if (ms) {
    // On a finger's lift, not its touch: a browser lets audio start there (pointerup, click), and on a key.
    const wake = () => quiet(playing(), true);
    for (const ev of ["pointerup", "click", "keydown"]) document.addEventListener(ev, wake, true);
  }

  // reread reads the page again and puts its main part, title and sidebar lists (with the logo) in place, as they
  // are now; a note showing stays. Asked while a read is under way, it reads once more after it, one read for all
  // asking then (followup), so what changed meanwhile isn't lost. false when it couldn't.
  let reading = null, followup = null, queueRemoving = false;
  const gone = new Set(); // favorites whose ✕ was tapped, while their removal is on its way: their rows stay gone
  function reread() {
    if (followup) return followup;
    if (reading) {
      followup = reading.then(() => {
        followup = null;
        return reread();
      });
      return followup;
    }
    reading = readPage().finally(() => { reading = null; });
    return reading;
  }

  // restRemovals: the queue's ✕ rest (busy) while a removal is on its way, on a page read again meanwhile too.
  function restRemovals(m, busy) {
    m.classList.toggle("busy-x", busy);
    for (const x of m.querySelectorAll("form[action='/queue/jump'] .x")) x.disabled = busy;
  }

  async function readPage() {
    try {
      // The page's own room, whatever another tab chose since; a page whose room is gone comes anew.
      const room = document.documentElement.dataset.room;
      const r = await fetch(location.href, room ? { headers: { "X-Deck-Room": room } } : {});
      const d = new DOMParser().parseFromString(await r.text(), "text/html");
      if (d.documentElement.dataset.room !== room) { location.reload(); return false; }
      const m = document.querySelector("main"), n = d.querySelector("main"), h = d.querySelector(".bar h1");
      // A page that's gone (its address leads to the favorites now) comes anew too, so the address is the page's.
      if (!r.ok || r.redirected || !m || !n || !h) { location.reload(); return false; }
      if (d.getElementById("unfav")) for (const id of gone) {
        n.querySelector(".x[value='" + CSS.escape(id) + "']")?.closest(".row")?.remove();
      }
      if (queueRemoving) restRemovals(n, true);
      cancelSeek();
      const note = document.getElementById("live-note");
      const focused = document.activeElement === m; // by Skip to content: the new main takes it, where it is
      m.replaceWith(document.adoptNode(n));
      if (focused) n.focus({ preventScroll: true });
      if (note) (n.querySelector(".cover-fit") || n).prepend(note); // where it was: Now Playing's on the cover
      document.querySelector(".bar h1").replaceWith(document.adoptNode(h));
      for (const sel of [".side-body", ".bar .chips", ".bar .actions"]) {
        const o = document.querySelector(sel), x = d.querySelector(sel);
        if (o && x && !o.isEqualNode(x)) o.replaceWith(document.adoptNode(x)); // as it is: a turning icon turns on
      }
      // The rooms panel's rows, in place: it stays open, if it is, and its head (a focused ✕) as it is.
      const ro = document.querySelector("#rooms > form"), rx = d.querySelector("#rooms > form");
      if (ro && rx) ro.replaceWith(document.adoptNode(rx));
      // The pager after main, and the hidden forms and Clear queue's question, as the page has them now (the queue's
      // change counter, the room): replaced, gone or new; an open question stays as it is.
      const po = document.querySelector("main + .pager"), px = d.querySelector("main + .pager");
      if (po && px) po.replaceWith(document.adoptNode(px));
      else if (po) po.remove();
      else if (px) document.querySelector("main").after(document.adoptNode(px));
      for (const id of ["play", "fav", "unfav", "clear", "order", "act"]) {
        const o = document.getElementById(id), x = d.getElementById(id);
        if (o && o.matches(":popover-open")) { // as it is, but for the library's scan: its row, as it starts and ends
          const scan = "form[action='/library/scan']", so = o.querySelector(scan), sx = x?.querySelector(scan);
          if (so && sx && !so.isEqualNode(sx)) so.replaceWith(document.adoptNode(sx));
          continue;
        }
        if (o && x) o.replaceWith(document.adoptNode(x));
        else if (o) o.remove();
        else if (x) document.body.append(document.adoptNode(x));
      }
      document.documentElement.dataset.groups = d.documentElement.dataset.groups;
      levels();
      if (st) {
        markQueue(st.index);
        paintPlayer(st);
      }
      return true;
    } catch {
      if (!document.getElementById("live-note")) note("Deck couldn't refresh this page.");
      return false;
    }
  }

  // The favorites' page, open while they change (by the heart, a ✕, or elsewhere, as in the Sonos app): its list
  // and count are read again; while a read is under way, after it (reread), as the stream sends a change once.
  function favs(rev) {
    if (rev && document.getElementById("unfav") && document.querySelector("main")?.dataset.favs !== rev) reread();
  }

  // The rooms, grouped anew here or elsewhere (another device, the Sonos app): the page's room lists and the parts
  // that follow them are read again, once more while a read was under way, as long as that grouping holds.
  function regroup(key) {
    const root = document.documentElement;
    if (!key || root.dataset.groups === key) return;
    reread().then(ok => { if (!ok && st && st.groups === key) setTimeout(() => regroup(key), 1000); });
    return true;
  }

  // The stream, while the page is in view: a page in a tab behind others doesn't keep its room being asked.
  let es = null, retry = 0;
  const young = 5000; // ms: a page this new, refused, asks once more before it comes anew
  const open = () => { // the page's own room, whatever another tab chose since
    const room = document.documentElement.dataset.room;
    if (es || !room || !document.querySelector(".dock, .now-page")) return;
    const src = es = new EventSource("/events?" + new URLSearchParams({ room }));
    src.onmessage = e => {
      if (es !== src) return;
      let s;
      try { s = JSON.parse(e.data); } catch { return; }
      if (s && typeof s.failed === "boolean" && typeof s.length === "number") show(s);
    };
    // Refused for good (204: the room is gone, maybe while the page was hidden and its stream closed): a new page,
    // with the rooms there are. A page just loaded asks once more first, once it's no longer new: a new page at
    // once would only come the same again. A lost connection the browser opens again itself.
    src.onerror = () => {
      if (src.readyState !== EventSource.CLOSED || es !== src) return;
      es = null;
      const age = performance.now();
      if (age > young) location.reload();
      else if (!retry) retry = setTimeout(() => { if (!document.hidden) open(); }, young - age + 100);
    };
  };
  const shut = () => { if (es) { es.close(); es = null; } };
  // Hidden, the stream closes, unless the media controls show what plays, paused too: then the lock screen needs it.
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) { if (!hushed) shut(); }
    else { open(); tick(); }
  });
  if (!document.hidden) open();
  setInterval(() => { if (!document.hidden && st?.playing && seeking < 0) tick(); }, 1000);

  // note shows what went wrong at the top of the page, as a note after a form does.
  let noteRev = 0;
  function note(msg) {
    noteRev++;
    let n = document.getElementById("live-note");
    if (!n) {
      n = document.createElement("p");
      n.id = "live-note";
      n.className = "note err";
      n.setAttribute("role", "alert");
      // On Now Playing, on the cover (see style.css); elsewhere at the page's top.
      (document.querySelector(".now-page .cover-fit") || document.querySelector("main") || document.body).prepend(n);
    }
    n.textContent = msg.trim();
    n.classList.remove("going");
    // On Now Playing it goes after a few seconds.
    if (n.closest(".now-page")) {
      clearTimeout(note.timer); // the fade's either stage, an earlier note's: this one stays its four seconds
      note.timer = setTimeout(() => {
        n.classList.add("going"); // then gone once it has faded: its fade's length is style.css's
        note.timer = setTimeout(() => n.remove(), parseFloat(getComputedStyle(n).transitionDuration) * 1000);
      }, 4000);
    }
  }

  // send posts a form's fields in place: the room's answer comes by the stream, or what went wrong as a note. It
  // gives Deck's answer once it's done (mostly none, ""), or null.
  async function send(url, fields, busy) {
    if (busy) busy.classList.add("busy");
    const oldNote = noteRev;
    const body = new URLSearchParams(fields);
    const room = document.documentElement.dataset.room; // the room the page shows, which it acts on
    if (room && !body.has("room")) body.set("room", room);
    try {
      const r = await fetch(url, { method: "POST", body, headers: { "X-Deck": "1" } });
      if (!r.ok) { note(await r.text()); return null; }
      const text = await r.text();
      if (noteRev === oldNote) document.getElementById("live-note")?.remove();
      return text;
    } catch {
      note("Deck didn't answer.");
      return null;
    } finally {
      if (busy) busy.classList.remove("busy");
    }
  }

  // The player's buttons, the heart, a track or favorite, a queue's track: in place. The heart turns at once, then
  // shows the favorites as Deck read them after the save, or as it was when it failed. Other forms (a room,
  // grouping, the view, Settings) still bring a new page.
  document.addEventListener("submit", async e => {
    const f = e.target, b = e.submitter;
    if (!f.matches(".ctl, .controls, #play, #fav, #save, #unfav, .set, .acts, form[action='/queue/jump'], " +
      "form[action='/library/scan']")) return;
    e.preventDefault();
    const fields = new FormData(f, b); // as tapped, before the heart turns
    // A queued track's ✕: the row goes at once, and the queue is read again after (its places and change counter
    // have moved), the other ✕ resting till then; when the speaker refused, why, and the queue as it is.
    if (b && b.matches(".x") && f.matches("form[action$='/queue/jump']")) {
      if (queueRemoving) return;
      queueRemoving = true;
      const m = document.querySelector("main");
      b.closest(".row").remove();
      restRemovals(m, true);
      try {
        await send(b.formAction, fields, null);
        if (!await reread()) location.reload();
      } finally {
        queueRemoving = false;
        restRemovals(document.querySelector("main"), false);
      }
      return;
    }
    // A favorite's ✕: the row goes at once; the list comes back as it is when the removal fails. The forms go by
    // their id attribute: the ✕ buttons, named id, shadow f.id.
    if (f.matches("#unfav") && b) {
      const id = b.value;
      if (gone.has(id)) return;
      gone.add(id);
      b.closest(".row").remove();
      await send(f.action, fields, null);
      gone.delete(id);
      reread();
      return;
    }
    // Room settings' switch or segment: it turns at once; the page is read again when the room refused, and after
    // Trueplay, which the Sub's phase follows.
    if (f.matches(".set") && b) {
      if (b.matches(".switch")) {
        const on = b.value === "1";
        b.classList.toggle("on", on);
        b.setAttribute("aria-pressed", on);
        b.value = on ? "0" : "1";
      } else for (const s of f.querySelectorAll(".seg")) {
        s.classList.toggle("on", s === b);
        s.setAttribute("aria-pressed", s === b);
      }
      if (await send(f.action, fields, null) === null || fields.get("key") === "Trueplay") reread();
      return;
    }
    // The Music library's scan: started in place, so a phone's panel stays open, and the page read again shows it
    // running: the icon turning, in the header or on the panel's row (readPage).
    if (f.matches("form[action='/library/scan']")) {
      if (await send(f.action, fields, b) !== null) reread();
      return;
    }
    // A queue choice from a ⋮: its panel closes once the room took it; what went wrong shows as a note.
    if (f.matches(".acts")) {
      const p = f.closest("[popover]");
      if (await send(f.action, fields, b) !== null && p) p.hidePopover();
      return;
    }
    // A queue's track: when the queue changed since the page showed it, the queue as it is now.
    if (f.matches("form[action$='/queue/jump']")) {
      if (await send(f.action, fields, b) === null) reread();
      return;
    }
    if (!f.matches("#save") || !b) { send(f.action, fields, b); return; }
    if (heartBusy) return;
    const item = st, was = b.value === "save" ? "off" : "on";
    heartBusy = true;
    hearts(was === "on" ? "off" : "on");
    const now = await send(f.action, fields, b);
    heartBusy = false;
    if (!sameItem(item, st)) { hearts(st?.heart ?? ""); return; }
    const heart = now ?? (st?.heart ?? was);
    if (st) st.heart = heart;
    hearts(heart);
  });

  // The rooms panel opens again after a room was grouped from it (not with the sidebar, which has the rooms).
  { const p = document.querySelector("[popover][data-open]"); if (p && !(p.id === "rooms" && sided())) p.showPopover(); }

  // allowed: whether the speaker takes the player's do now, as the page's buttons show it (grayed out or not): none
  // for a room not answering, seeking only with a length; all before the first state.
  function allowed(name) {
    if (!document.documentElement.dataset.room) return false;
    if (!st) return true;
    if (st.failed || st.gone) return false;
    const can = st.can || {};
    switch (name) {
      case "toggle": return can.toggle !== false;
      case "previous": return can.prev !== false;
      case "next": return can.next !== false;
      case "back": case "forward": case "seek": return st.length > 0 && can.seek !== false;
      case "shuffle": case "repeat": return can.mode !== false;
      default: return true;
    }
  }

  // press presses the player's button do, where the page has one (it fades until the room answers, as clicked), or
  // sends it; one the speaker doesn't take now (allowed) does nothing, as its grayed button.
  function press(name) {
    if (!allowed(name) || !document.querySelector(".ctl, .controls")) return;
    // what shows: on Now Playing the slider's Mute, not its fallback's (hidden); a key with no button there is sent
    const b = document.querySelector(
      ":is(.ctl:not([hidden]), .controls, .vbar:not([hidden])) button[value='" + name + "']");
    if (b) { if (!b.disabled) b.click(); return; }
    send("/control", { do: name, back: location.pathname + location.search });
  }

  const go = sel => { const a = document.querySelector(sel); if (a) location.href = a.href; return !!a; };

  // The player's keys, anywhere but in a field: ⌘ is Ctrl but on a Mac. Space
  // on a button or link is the browser's own, to press it.
  const mac = /Mac|iPhone|iPad/.test(navigator.platform);
  document.addEventListener("keydown", e => {
    if (e.defaultPrevented || e.isComposing || e.target.closest("input, textarea, select, [contenteditable]")) return;
    const cmd = mac ? e.metaKey : e.ctrlKey, alt = e.altKey, shift = e.shiftKey, k = e.code;
    if (mac ? e.ctrlKey : e.metaKey) return;
    if (k !== "Escape" && document.querySelector("dialog[open], #clear:popover-open")) return;
    let act = null;
    if (!cmd && !alt && !shift) {
      if (k === "Space" && !e.target.closest("button, a") && allowed("toggle") &&
          document.querySelector(".ctl, .controls")) act = () => { if (!e.repeat) press("toggle"); };
      else if (k === "Escape") { // an open panel or question closes first; then up a level
        const open = document.querySelector(":popover-open, dialog[open]");
        if (open) act = () => open.matches("dialog") ? open.close() : open.hidePopover();
        else if (document.querySelector(".bar .lead > a.icon")) act = () => go(".bar .lead > a.icon");
      }
    } else if (alt && !cmd && !shift) {
      const name = { ArrowRight: "next", ArrowLeft: "previous", ArrowUp: "up", ArrowDown: "down" }[k];
      if (name) act = () => press(name);
      else if ((k === "KeyS" || k === "KeyR") && document.querySelector(k === "KeyS" ? ".shuffle" : ".repeat"))
        act = () => document.querySelector(k === "KeyS" ? ".shuffle" : ".repeat").click();
    } else if (cmd && shift && !alt) {
      if ((k === "ArrowRight" || k === "ArrowLeft") && st && st.length) act = () => press(k === "ArrowRight" ? "forward" : "back");
      else if (k === "ArrowDown") act = () => press("mute");
    } else if (alt && shift && !cmd) {
      // ⌥⇧J and ⌥⇧Q open Now Playing and the Queue; on them, again, back where they were opened from, as Esc
      // goes.
      const on = p => location.pathname === p && document.querySelector(".bar .lead > a.icon");
      if (k === "KeyJ" && on("/now")) act = () => go(".bar .lead > a.icon");
      else if (k === "KeyJ" && document.querySelector(".dock a.now")) act = () => go(".dock a.now");
      else if (k === "KeyQ" && on("/queue")) act = () => go(".bar .lead > a.icon");
      else if (k === "KeyQ" && document.querySelector(".now-foot a[href^='/queue']")) act = () => go(".now-foot a[href^='/queue']");
      else if (k === "KeyR" && sided()) { // the sidebar's rooms: the room in use takes the keyboard, to pick or group
        const b = document.querySelector(".side .room.on .pick") || document.querySelector(".side .room .pick");
        if (b) act = () => b.focus();
      } else if (k === "KeyR" && document.getElementById("rooms")) act = () => document.getElementById("rooms").togglePopover();
      else if (k === "KeyB") { // the heart, where it shows
        const h = [...all(".fave")].find(e => !e.hidden && e.offsetParent);
        if (h) act = () => h.click();
      }
      else if (k === "KeyH") act = () => { location.href = "/"; };
    }
    if (!act) return;
    e.preventDefault();
    act();
  });

  // Settings' forms, in place: Volume step and Quick skip switch their segment where it is; the others (Search
  // again, Spotify, the logo) bring the page's parts again in place (reread), nothing moving; Appearance alone
  // reloads, as the theme is the page's own.
  document.addEventListener("submit", async e => {
    const f = e.target;
    if (!f.closest("main.cards") || f.matches(".set")) return;
    e.preventDefault();
    const b = e.submitter;
    if (b) b.classList.add("busy");
    try {
      const r = await fetch(f.action, { method: "POST", body: new FormData(f, b), headers: { "X-Deck": "1" } });
      if (!r.ok) { note(await r.text()); return; }
      if (b && f.matches(".segs") && /\/settings\/(step|skip)$/.test(f.action)) {
        for (const s of f.querySelectorAll(".seg")) {
          s.classList.toggle("on", s === b);
          s.setAttribute("aria-pressed", s === b);
        }
        return;
      }
      if (/\/settings\/(theme|media)$/.test(f.action)) location.reload(); // the page's own: its theme, its media controls
      else await reread();
    } catch {
      note("Deck didn't answer.");
    } finally {
      if (b) b.classList.remove("busy");
    }
  });

  // A page waiting on something (data-wait): a Spotify sign-in under way in Settings, or the Music library's scan.
  // Read again every few seconds, in place, until it's done; then Spotify is linked, or the library has what's new.
  setInterval(() => { if (!reading && !document.hidden && document.querySelector("[data-wait]")) reread(); }, 3000);

  // Room settings' levels: the value shows as the slider moves and goes out as it changes, one request at a time per
  // level, the latest value next (sending), so a drag sends where it is, not every step on the way. What the room
  // refused brings the page back as the room has it.
  const shown = (unit, v) => unit === "signed" && v > 0 ? "+" + v : unit === "percent" ? v + "%" : String(v);
  const fill = r => r.style.setProperty("--p", (r.value - r.min) / (r.max - r.min) * 100 + "%");
  function levels() { each(".lvl .range", fill); }
  levels();
  const sending = new WeakMap(); // a level's form → its value still to send, while one is on its way
  document.addEventListener("input", e => {
    const r = e.target;
    if (!r.matches(".lvl .range")) return;
    const f = r.form, busy = sending.has(f);
    fill(r);
    f.querySelector("output").textContent = shown(f.dataset.unit, +r.value);
    sending.set(f, r.value);
    if (busy) return;
    (async () => {
      for (let v; (v = sending.get(f)) !== undefined;) {
        const fields = new FormData(f);
        fields.set("v", v);
        const ok = await send(f.action, fields, null) !== null;
        if (!ok) { sending.delete(f); reread(); return; }
        if (sending.get(f) === v) sending.delete(f);
      }
    })();
  });

  // An album's, a playlist's or a track's ⋮: its queue choices in the page's panel, its id and name filled in, rather
  // than the page with them open, which the link is without the script.
  document.addEventListener("click", e => {
    const a = e.target.closest("a.more"), p = document.getElementById("act");
    if (!a || !p?.showPopover || e.defaultPrevented || e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    const f = p.querySelector("form");
    f.elements.namedItem("id").value = a.dataset.id;
    f.elements.namedItem("track").value = a.dataset.track;
    f.elements.namedItem("n").value = a.dataset.n; // where its row is, to find it there
    f.elements.namedItem("title").value = a.dataset.title;
    p.showPopover();
  });

  // Now Playing's volume slider: the level shows as it moves and goes out as it changes, one request at a time, the
  // latest value next, as Room settings' levels; the room's volume shows again 1.5s after the last value went out
  // (volTimer), whether or not the stream says anything, or at once when it was refused.
  each(".vslide", fill);

  // volumeBar: on Now Playing, Mute, the slider and its level while the room's volume is known, in place of the page's
  // own − level + (the way without the script, and while it isn't known). From the start, as the page has it (its
  // slider's data-known).
  function volumeBar(known) {
    each(".vbar", b => { b.hidden = !known; });
    each(".now-foot .ctl", f => { f.hidden = known; });
  }
  { const s = document.querySelector(".vslide"); if (s) volumeBar(s.hasAttribute("data-known")); }
  document.addEventListener("input", e => {
    const r = e.target;
    if (!r.matches(".vslide")) return;
    fill(r);
    text(".level", r.value);
    clearTimeout(volTimer);
    volTimer = 0;
    volTo = r.value;
    if (volBusy) return;
    volBusy = true;
    (async () => {
      let ok;
      for (let v; (v = volTo) !== null;) {
        volTo = null;
        ok = await send("/control", { do: "volume", to: v, back: location.pathname }) !== null;
      }
      volBusy = false;
      if (ok) volTimer = setTimeout(() => { volTimer = 0; paintVolume(); }, 1500);
      else paintVolume();
    })();
  });

  // Seeking: dragging shows where it would go; letting go (or a key) goes there. Listened for on the document, as a
  // page read again in place (reread) brings a new seek bar.
  document.addEventListener("pointerdown", e => { if (e.target.matches(".seek")) seekCanceled = false; });
  document.addEventListener("keydown", e => {
    if (e.target.matches(".seek") && !e.repeat && /^(Arrow|Home$|End$|Page)/.test(e.key)) seekCanceled = false;
  });
  document.addEventListener("pointercancel", e => { if (e.target.matches(".seek")) { cancelSeek(); tick(); } });
  document.addEventListener("input", e => {
    if (!e.target.matches(".seek") || !allowed("seek")) return;
    if (!seekCanceled) seeking = +e.target.value;
    tick();
  });
  // The bar shows the place sent (seekPreview) till a state has the room there: the one read right after the seek can
  // still have the old place, the speaker a moment behind, and the bar doesn't go back for it; the next read's ends
  // it (show), as another track's does, or seekHold, when the room's word counts if it has the room elsewhere.
  // Refused, the room's place again at once.
  document.addEventListener("change", async e => {
    if (!e.target.matches(".seek") || seeking < 0 || !allowed("seek")) return;
    const from = place(), preview = seekPreview = { to: seeking, from, at: performance.now() };
    seeking = -1;
    tick();
    const ok = await send("/control", { do: "seek", to: String(preview.to), back: location.pathname }) !== null;
    if (seekPreview !== preview) return;
    if (!ok) { seekPreview = null; tick(); return; }
    setTimeout(() => {
      if (seekPreview !== preview) return;
      // Nothing heard since, or the room within the stream's drift of the seek (it tells of no such move): the
      // seek's place stays; else the room's.
      const sought = place();
      seekPreview = null;
      if (st && (!preview.heard || Math.abs(place() - sought) <= drift)) { st.elapsed = preview.to; at = preview.at; }
      tick();
    }, seekHold);
  });
})();
