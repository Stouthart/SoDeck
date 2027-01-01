// Deck's one script. What plays follows the room as it changes (server-sent events from /events), the progress moves
// four times a second, the player's buttons, the heart and a tap on a track or favorite act without a new page, Now Playing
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

  // A page's place, kept as it's left (per address, in this window), is found again on coming back to it: by Back or
  // Forward, a reload, or the way back up (marked by upward): a link of class up (the header's arrow or ✕, its trail's
  // parent, a close that's lit, as Settings' row on Settings), or Esc. Any other way in opens a page at its top, as a
  // link does; so does a way back opened elsewhere, with ⌘, Ctrl or Shift.
  let here = location.pathname + location.search; // the queue's, as it follows its track onto another page too
  const upLinks = "a.up";
  const upward = to => { try { sessionStorage.setItem("up", to); } catch {} };
  const scroller = () => document.querySelector(".now-page") ?? document.scrollingElement; // Now Playing scrolls in itself
  history.scrollRestoration = "manual";
  const keepPlace = () => {
    try { const y = Math.round(scroller().scrollTop); y ? sessionStorage.setItem("y " + here, y) : sessionStorage.removeItem("y " + here); } catch {}
  };
  // As it's left, and as it's scrolled: Safari says nothing of a page left while its covers still load.
  addEventListener("pagehide", keepPlace);
  addEventListener("scrollend", keepPlace, true);
  // onSource keeps a source's page as the one it shows, as it opens, but one with a ⋮'s choices open (?act=).
  const onSource = () => {
    const a = document.querySelector(".side nav a.on");
    try { if (a && !/[?&]act=/.test(here)) sessionStorage.setItem("at " + a.pathname, here); } catch {}
  };
  onSource();
  addEventListener("pageshow", e => { // back to a page the browser kept as it was (over plain HTTP), at its top
    if (!e.persisted) return;
    onSource();
    try { scroller().scrollTop = sessionStorage.getItem("y " + here); } catch {}
  });
  try { // storage the browser keeps from the page throws, here as where it's written: the page opens at its top
    const nav = performance.getEntriesByType("navigation")[0]?.type;
    const back = nav === "back_forward" || nav === "reload" || sessionStorage.getItem("up") === here;
    sessionStorage.removeItem("up");
    const y = back && +sessionStorage.getItem("y " + here);
    if (y) scroller().scrollTop = y;
    else sessionStorage.removeItem("y " + here); // opened at its top: not where it was before
  } catch {}
  // A source opens where it was left in this window, at its place there: by its row, its tab, or ⌃⌥J and ⌃⌥K. The lit
  // one, a second tap, goes to its top; Favorites always opens at its own.
  const sourceLinks = ".side nav a:not(.on), .chips a:not(.on), a[accesskey='j'], a[accesskey='k']";
  document.addEventListener("click", e => {
    if (e.target.closest("a[href]")) keepPlace();
    const a = e.target.closest(upLinks + ", " + sourceLinks);
    if (!a || e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
    if (!a.matches(sourceLinks)) return upward(a.pathname + a.search);
    let left = null;
    try { left = a.pathname !== "/" && sessionStorage.getItem("at " + a.pathname); } catch {}
    if (!left) return;
    e.preventDefault();
    upward(left);
    location.href = left;
  });

  let st = null;     // the room's last state, as /events sent it
  let at = 0;        // when it came, to move the position on from
  let seeking = -1;  // the position the seek bar is dragged to, or -1
  let seekCanceled = false; // the drag under way was ended (cancelSeek): the rest of it moves nothing
  let seekPreview = null;    // a seek sent, { to, from, at, heard }: the bar shows it till the room has it (below)
  const seekHold = 11000;    // ms a seek the room took stays shown at most: past the longest polling interval
  // ms a change takes, as the stylesheet has it (--quick): how long a row's pill slides to a new choice
  const quick = parseFloat(getComputedStyle(document.documentElement).getPropertyValue("--quick")) * 1000 || 0;
  const drift = 2;           // seconds a place may be off before the stream tells of it (liveDrift, live.go)
  let volTo = null, volBusy = false, volTimer = 0; // Now Playing's volume slider (below)
  let heartBusy = false;     // the heart's tap on its way: another one waits for its answer
  const setting = new Map(); // a room's setting ("room key") → its value still to send, while one is on its way
  const acting = new Set();   // a ⋮'s choice for its item (its form's address and fields), while it's on its way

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

  // place: where the room is, as heard, a seek on its way counted; pos: where the bar is, a drag first. A track the
  // speaker is still opening (starting) doesn't move yet.
  const moving = s => s.playing && !s.starting;
  const place = () => !st ? 0 : Math.min(st.length, (seekPreview?.to ?? st.elapsed) +
    (moving(st) ? (performance.now() - (seekPreview?.at ?? at)) / 1000 : 0));
  const pos = () => !st ? 0 : seeking >= 0 ? seeking : place();

  // tick moves the bars and times on to where the track is now.
  function tick() {
    if (!st) return;
    const p = pos(), n = st.length;
    // The bar is for the eye alone (aria-hidden) while it shows; hidden, it needs no such word, as the page has it.
    each(".dock progress", e => {
      if (e.hidden !== !n) {
        e.hidden = !n;
        if (n) e.setAttribute("aria-hidden", "true"); else e.removeAttribute("aria-hidden");
      }
      if (n) {
        if (e.max !== n) e.max = n;
        if (e.value !== p) e.value = p;
      }
    });
    // the seek bar stands in for Now Playing's own bar
    each(".now-page progress:not([hidden])", e => { e.hidden = true; e.removeAttribute("aria-hidden"); });
    each(".seek", e => {
      if (e.hidden !== !n) e.hidden = !n;
      if (!n) return;
      if (+e.max !== n) e.max = n;
      if (seeking < 0 && +e.value !== p) e.value = p; // the dot where the fill is, not on the second before it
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
    const on = h === "on", s = on ? "Remove from Favorites" : "Add to Favorites";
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

  // show puts a new state on the page; only a room gone from the household needs a new page. A room that stops
  // answering, or answers again, has its buttons go and come in place (paintPlayer): the page has them either way,
  // hidden while it fails, so the first state after a page that came while it failed finds them too. Another track,
  // or seeking no longer taken, ends a drag; the queue's row is marked again when the track moves; the favorites are
  // read again unless a new grouping has the page read already.
  function show(s) {
    const was = st;
    // A Sonos room tells its place to the millisecond (ms): the bar takes it, unless it's within a few hundredths of
    // where the bar is, the same track moving on (no flicker). Else the speaker counts whole seconds: the same track,
    // moving on, moves the bar the least that has it in the second said (none when it's there already); else the bar
    // takes the middle of that second, where the room is on average; but the track it held while the speaker opened
    // it starts where it's read, as that room is read every quarter second meanwhile (live.go).
    const exact = s.ms >= 0;
    if (exact) s.elapsed = s.ms / 1000;
    const p = was && !seekPreview && moving(was) && moving(s) && sameItem(was, s) ? place() : -1;
    if (exact) { if (p >= 0 && Math.abs(p - s.elapsed) < 0.15) s.elapsed = p; }
    else if (p >= 0) s.elapsed = Math.min(Math.max(p, s.elapsed), s.elapsed + 0.99);
    else if (moving(s) && !(was?.starting && sameItem(was, s))) s.elapsed += 0.5;
    st = s;
    at = performance.now();
    // A seek stays shown till a state has the room there, unless this one is of another track or has the room nearer
    // where the seek went than where it was: an older place doesn't answer it, as the one read right after the seek,
    // the speaker a moment behind, or one sent for Mute say.
    if (seekPreview) {
      const moved = moving(s) ? (at - seekPreview.at) / 1000 : 0, off = p => Math.abs(s.elapsed - p - moved);
      if (was && !sameItem(was, s) || off(seekPreview.to) < off(seekPreview.from)) seekPreview = null;
      else seekPreview.heard = true;
    }
    if (s.gone) { location.reload(); return; }
    if (!allowed("seek") || was && !sameItem(was, s)) cancelSeek();
    paintPlayer(s);
    if (!was || was.index !== s.index) markQueue(s.index);
    if (!was || was.key !== s.key) markTracks(s.key);
    if (!regroup(s.groups)) { favs(s.favs); queue(s.queue); }
  }

  // paintPlayer puts the state s on the player and Now Playing: show's, and again on a page read in place.
  function paintPlayer(s) {
    text(".dock .t, .now-page h2", s.failed ? s.room + " isn't answering" : s.title);
    flag(".dock .t, .now-page h2", "warn", s.failed);
    each(".dock .ctl, .now-page .controls", e => { e.hidden = s.failed; });
    // Move to…, its button (Now Playing) and its panel (⌥⇧M, any page): off while there's nothing to move, the room
    // playing no queue (the TV, a station) or not answering.
    const still = s.failed || !(s.index > 0);
    each(".bar button[popovertarget='move']", e => { e.hidden = still; });
    document.getElementById("move")?.toggleAttribute("data-off", still);
    if (still) document.querySelector("#move:popover-open")?.hidePopover();
    each(".shuffle, .repeat", e => { e.hidden = !s.hasMode; });
    text(".where .rn", s.room);
    const by = [s.by, s.album].filter(Boolean).join(" · ");
    text(".dock .meta", by);
    each(".now-page .by", e => { e.textContent = by; e.hidden = !by; });
    each(".now-page .badge", e => { // the source's tile on the cover: its icon, or a server's logo over it
      e.hidden = !s.badge && !s.badgeArt;
      e.dataset.badge = s.badge;
      cover(e, s.badgeArt);
    });
    each(".now-page .src", e => {
      // The source and the format (green when lossless), with a dot between the two; in the format's place, in the
      // warning color, that a room on a phone couldn't play its track.
      const [src, fmt] = e.children;
      e.hidden = !s.source && !s.format;
      src.textContent = s.source + (s.source && s.format ? " · " : "");
      fmt.textContent = s.format;
      fmt.classList.toggle("good", s.lossless);
      fmt.classList.toggle("warn", !!s.playFailed);
    });
    each(".now-page .dev", e => {
      // For a room on a phone, on a line of its own: what its output does (green at the track's own rate, in the
      // warning color when it resamples), in the warning color how many times that output ran out of sound, and last
      // the name of what it plays to, as SoPlay's own screen: four parts, with the dots before the count and the name.
      const [out, dot, dry, name] = e.children;
      e.hidden = !s.output && !s.outputDry;
      out.textContent = s.output || "";
      out.classList.toggle("warn", !!s.outputWarn);
      out.classList.toggle("good", !s.outputWarn);
      name.textContent = s.outputName ? " · " + s.outputName : "";
      dot.textContent = s.output && s.outputDry ? " · " : "";
      dry.textContent = s.outputDry || "";
    });
    // The sleep timer: Now Playing's line while one runs, and its card in Room settings when that's this room's, with
    // what is left and the choice that covers it, as the page draws them. One that couldn't be read (-1, as a state
    // without it) is said so, with no choice lit: never shown as Off.
    const left = s.failed ? -1 : s.sleep ?? -1;
    each(".now-page .sleep", e => {
      e.hidden = left <= 0;
      e.querySelector("span").textContent = left > 0 ? left : "";
    });
    each("#sleep[data-live]", c => sleepCard(c, left));
    each(".dock .opens .art, .now-page .cover-fit .art", e => cover(e, s.cover));
    flag(".play", "on-air", s.playing);
    flag(".play", "stop-only", s.playing && !!s.stopOnly);
    label(".play", !s.playing ? "Play" : s.stopOnly ? "Stop" : "Pause", "Space");
    flag(".mute", "on", s.muted);
    // A switch keeps its name, its state is pressed or not; what a tap does now is the tooltip's.
    each(".mute", e => { e.title = (s.muted ? "Unmute" : "Mute") + " · ⇧⌘↓"; });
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
    each(".repeat", e => {
      e.setAttribute("aria-pressed", !!s.repeat);
      e.title = (s.repeat === "one" ? "Repeat one" : "Repeat") + " · ⌥R";
    });
    if (!heartBusy) hearts(s.heart); // a tap's heart stays until its answer
    each("#save [name=key]", e => { e.value = s.key; }); // the track the heart is for, which Deck checks
    tick();
  }

  // sleepCard shows a sleep timer's card with left minutes to go (-1: unread): what is left beside its title and the
  // choice that covers it lit, as the page draws them. While a choice of its own is on its way (sleepBusy) the one
  // tapped stays lit, whatever an older state says; what is left is shown still, as the room's state can tell of
  // the new timer before the form's answer is here.
  const sleepBusy = c => setting.has(c.querySelector("input[name=room]")?.value + " Sleep");
  function sleepCard(c, left) {
    const text = left < 0 ? "Unavailable" : left > 0 ? "Stops in " + left + " min" : "";
    const status = c.querySelector(".head .meta");
    if (status.textContent !== text) status.textContent = text;
    if (sleepBusy(c)) return;
    const segs = [...c.querySelectorAll(".seg")];
    const on = left < 0 ? null : segs.find(b => +b.value >= left) || segs.at(-1);
    light(segs, on?.value);
  }

  // Another room's sleep timer, on a card the room's state doesn't keep (not live): counted down here from the
  // seconds the speaker had left when the page was made (data-sleep-seconds), not the minutes shown, by the clock,
  // from when the card came (startSleepCountdown: the page's start, and each time it's read again). When it ends
  // the page is read again, once, for the room as it is then; when that fails the card says the timer is unread,
  // rather than keep minutes that are over.
  const sleeping = new WeakMap(); // such a card → when its timer ends; 0 once the page was read again for it
  function startSleepCountdown() {
    each("#sleep[data-sleep-seconds]", c => {
      if (!sleeping.has(c)) sleeping.set(c, Date.now() + Number(c.dataset.sleepSeconds) * 1000);
    });
  }
  startSleepCountdown();
  setInterval(() => each("#sleep[data-sleep-seconds]", c => {
    const ends = sleeping.get(c);
    if (!ends || sleepBusy(c)) return;
    const left = Math.ceil((ends - Date.now()) / 60000);
    if (left > 0) sleepCard(c, left);
    else {
      sleeping.set(c, 0);
      reread().then(read => { if (!read && c.isConnected) sleepCard(c, -1); });
    }
  }), 5000);

  // Following the track that plays: as it moves on or back, its row comes into view, the least way up or down, when
  // the one before showed (in part, between the header and the player); a list scrolled away from it stays where it
  // is. The row's margins (style.css) keep it clear of the header and the player.
  const shows = e => {
    if (!e) return false;
    const r = e.getBoundingClientRect(), top = document.querySelector(".bar")?.getBoundingClientRect().bottom ?? 0;
    const end = Math.min(document.querySelector(".dock, .now-foot")?.getBoundingClientRect().top ?? innerHeight, innerHeight);
    return r.bottom > top && r.top < end;
  };
  const bring = e => e.scrollIntoView({ block: "nearest", behavior: "smooth" });

  // The queue's page: the track playing marked, as the page marks it (index, from 1; 0 for one not from the queue),
  // and followed (above). One on another page of the queue: the page that has it, read in place, as the queue's
  // address without a start opens (the address follows).
  let followPage = false; // that page is being read, to bring its track into view
  function markQueue(index) {
    const rows = [...all("form[action='/queue/jump'] .row")], was = rows.find(r => r.classList.contains("on"));
    const read = followPage, follow = read || shows(was);
    followPage = false;
    let row = null;
    for (const r of rows) {
      const p = r.querySelector(".pick"), on = !!p && +p.value === index;
      r.classList.toggle("on", on);
      on ? r.id = "now" : r.removeAttribute("id");
      if (p) on ? p.setAttribute("aria-current", "true") : p.removeAttribute("aria-current");
      if (on) row = r;
    }
    // A page read to follow the track comes with its row marked already: brought into view all the same.
    if (!follow || !index || row === was && !read) return;
    if (row) { bring(row); return; }
    if (read) return; // read in place, and not there either: the queue changed meanwhile
    const u = new URL(location.href);
    u.searchParams.delete("start");
    here = u.pathname + u.search;
    history.replaceState(history.state, "", here);
    followPage = true;
    reread().then(ok => { if (!ok) followPage = false; });
  }

  // A list of tracks: the one that plays in the room marked, as the page marks it (markPlaying) and as the queue's is,
  // on its row or tile, and followed as the queue's is, within the page. A track goes by two short keys with a dot between, its address's and its names' (data-k; key
  // is the room's, "" for none): every row with the address is the one; with none, the row with the names, when one
  // row alone has them.
  function markTracks(key) {
    const [addr, names] = (key || "").split(".");
    const rows = [...all("[data-k]")], part = (e, i) => e.dataset.k.split(".")[i];
    const was = rows.find(e => e.classList.contains("on")), follow = shows(was);
    let on = addr ? rows.filter(e => part(e, 0) === addr) : [];
    if (!on.length && names) {
      const named = rows.filter(e => part(e, 1) === names);
      if (named.length === 1) on = named;
    }
    for (const e of rows) {
      const p = e.matches(".pick, button") ? e : e.querySelector(".pick"), is = on.includes(e);
      e.classList.toggle("on", is);
      if (p) is ? p.setAttribute("aria-current", "true") : p.removeAttribute("aria-current");
    }
    if (follow && on.length && !on.includes(was)) bring(on[0].querySelector(".art") ?? on[0]); // followed (above)
  }

  // paintVolume: the level and Now Playing's volume slider as the room has it, unless the slider is being moved here
  // or its last value went out just now (volTimer, below).
  function paintVolume() {
    if (!st) return;
    const v = st.volume;
    const local = volBusy || volTimer !== 0;
    if (!local || v < 0) text(".level", v >= 0 ? String(v) : "–");
    volumeBar(v >= 0, st.failed);
    each(".vslide", e => { if (v >= 0 && !local) { e.value = v; fill(e); } });
  }

  // reread reads the page again and puts its main part, title and sidebar lists (with the logo) in place, as they
  // are now; a note showing stays. Asked while a read is under way, it reads once more after it, one read for all
  // asking then (followup), so what changed meanwhile isn't lost. false when it couldn't.
  let reading = null, followup = null, queueRemoving = false;
  const gone = new Set(); // favorites whose ⊖ was tapped, while their removal is on its way: their rows stay gone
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

  // light lights the choice v of a row (segs), or none.
  const light = (segs, v) => {
    for (const s of segs) {
      s.classList.toggle("on", s.value === v);
      s.setAttribute("aria-pressed", s.value === v);
    }
  };

  // put sends a room's setting, a choice or a level (its form f), one request at a time: what's set while one is on
  // its way waits for it, the latest alone, so two never reach the speaker out of order. Then the page is read again
  // when the room refused, when asked (again), or when it was read in place meanwhile.
  async function put(f, fields, again) {
    const id = fields.get("room") + " " + fields.get("key"), busy = setting.has(id);
    setting.set(id, fields);
    if (busy) return;
    let ok = true;
    for (let next; ok && (next = setting.get(id));) {
      ok = await send(f.action, next, null) !== null;
      if (!ok || setting.get(id) === next) setting.delete(id);
    }
    if (!ok || again || reading || !f.isConnected) reread();
  }

  // restRemovals: the queue's ⊖ rest (busy) while a removal is on its way, on a page read again meanwhile too. A
  // resting ⊖ can't keep the focus: its row's Play takes it.
  function restRemovals(m, busy) {
    m.classList.toggle("busy-x", busy);
    for (const x of m.querySelectorAll("form[action='/queue/jump'] .x")) {
      if (busy && x === document.activeElement) x.closest(".row").querySelector(".pick")?.focus();
      x.disabled = busy;
    }
  }

  async function readPage() {
    try {
      // The page's own room, whatever another tab chose since; a page whose room is gone comes anew.
      const room = document.documentElement.dataset.room;
      const r = await fetch(location.href, room ? { headers: { "X-Deck-Room": room } } : {});
      const d = new DOMParser().parseFromString(await r.text(), "text/html");
      if (d.documentElement.dataset.room !== room) { location.reload(); return false; }
      const m = document.querySelector("main"), n = d.querySelector("main"), h = d.querySelector(".bar h1");
      const px = d.querySelector("main + .pager"); // while main is before it: it moves to this page
      // A page that's gone (its address leads to the favorites now) comes anew too, so the address is the page's.
      if (!r.ok || r.redirected || !m || !n || !h) { location.reload(); return false; }
      // A page that came with no room there, as during the first search, has no player at its foot, and none of
      // what goes with one, to bring up to date in place: once a room is there, it comes anew, the one time.
      const foot = ".dock, .now-foot";
      if (!document.querySelector(foot) && d.querySelector(foot)) { location.reload(); return false; }
      if (d.getElementById("unfav")) for (const id of gone) {
        n.querySelector(".x[value='" + CSS.escape(id) + "']")?.closest(".row")?.remove();
      }
      if (queueRemoving) restRemovals(n, true);
      if (!m.isEqualNode(n)) { // the same: left, with a click under way on it
        cancelSeek();
        const seen = m.querySelectorAll(transientNote);
        const focused = document.activeElement === m; // by Skip to content: the new main takes it, where it is
        const refocus = keep(m);
        m.replaceWith(document.adoptNode(n));
        const host = n.querySelector(".now-notes") || n;
        for (const x of n.querySelectorAll(transientNote)) fade(x);
        for (const x of [...seen].reverse()) { // keep the old notes' place and time, including a service's one-shot error
          const card = x.closest("[data-service]"), head = card && n.querySelector(`#${card.id} .head`);
          const logo = x.closest("#logo") && n.querySelector("#logo > .inline");
          if (head) head.after(x);
          else if (logo) logo.before(x);
          else host.prepend(x);
        }
        if (focused) n.focus({ preventScroll: true });
        else refocus(n);
      }
      // As they are, a turning icon turning on, and the keyboard's place in them kept; the sidebar's foot by its text
      // alone (Settings' line, or an update), so its link keeps the focus it has; the rooms panel's rows, so it stays
      // open, if it is, and its head as it is. What is the same is left as it is.
      const swap = (o, x) => {
        if (!o || !x || o.isEqualNode(x)) return;
        const back = keep(o);
        o.replaceWith(document.adoptNode(x));
        back(x);
      };
      for (const sel of [".side-body", ".side-foot .txt", ".bar .lead", ".bar .chips", ".bar .actions", "#rooms > form"]) {
        swap(document.querySelector(sel), d.querySelector(sel));
      }
      // The pager after main, likewise, gone or new; and the hidden forms and Clear queue's question, as the page has
      // them now (the queue's change counter, the room): replaced, gone or new; an open question stays as it is.
      const po = document.querySelector("main + .pager");
      if (po && px) swap(po, px);
      else if (po) po.remove();
      else if (px) document.querySelector("main").after(document.adoptNode(px));
      for (const id of ["play", "fav", "unfav", "clear", "order", "act", "move"]) {
        const o = document.getElementById(id), x = d.getElementById(id);
        if (id === "move" && o?.matches(":popover-open") && x) {
          swap(o.querySelector("form"), x.querySelector("form")); // the room in focus keeps it
          continue;
        }
        if (id !== "move" && o && o.matches(":popover-open")) { // as it is, but for the library's scan: its row, as it starts and ends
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
      startSleepCountdown();
      if (st) {
        markQueue(st.index);
        markTracks(st.key);
        paintPlayer(st);
      }
      return true;
    } catch {
      if (!document.getElementById("live-note")) note("SoDeck couldn't refresh this page.");
      return false;
    }
  }

  // The favorites' page, open while they change (by the heart, a ⊖, or elsewhere, as in the Sonos app): its list
  // and count are read again; while a read is under way, after it (reread), as the stream sends a change once.
  function favs(rev) {
    if (rev && document.getElementById("unfav") && document.querySelector("main")?.dataset.favs !== rev) reread();
  }

  // The queue's page, open while the queue changes elsewhere (the Sonos app, another device, Shuffle): read again, as
  // the favorites' page is. The speaker tells of the change (its event), the stream sends its new counter, once: a read
  // that failed is tried once more a second later, one for all that failed meanwhile.
  let queueAgain = 0;
  function queue(rev, again = true) {
    const q = document.querySelector("main")?.dataset.queue;
    if (rev && q !== undefined && q !== rev) reread().then(ok => {
      if (!ok && again && !queueAgain) queueAgain = setTimeout(() => {
        queueAgain = 0;
        if (!document.hidden) queue(st?.queue, false);
      }, 1000);
    });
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
    // since: the page's own reading, which an older one of the stream's would only set back
    const since = document.documentElement.dataset.read ?? 0;
    const src = es = new EventSource("/events?" + new URLSearchParams({ room, since }));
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
  // Hidden, the stream closes.
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) shut();
    else { open(); tick(); }
  });
  if (!document.hidden) open();
  setInterval(() => { if (!document.hidden && st?.length && moving(st) && seeking < 0) tick(); }, 250); // the dot moves, not once a second

  const transientNote = ".note:not(.standing)";
  // noteTime is how long a one-shot note stays, as Courant's.
  const noteTime = 10000;
  // fade lets a note go after noteTime: faded first (going), then gone once it has, the fade's length style.css's.
  function fade(n) {
    clearTimeout(n.timer); // either stage of an earlier text's
    n.classList.remove("going");
    n.timer = setTimeout(() => {
      n.classList.add("going");
      n.timer = setTimeout(() => n.remove(), parseFloat(getComputedStyle(n).transitionDuration) * 1000);
    }, noteTime);
  }

  // note shows what went wrong at the top of the page, as a note after a form does; about the logo, in its card.
  let noteRev = 0;
  function note(msg, logo) {
    noteRev++;
    const row = logo ? document.querySelector("#logo > .inline") : null;
    let n = document.getElementById("live-note");
    if (n && !!row !== !!n.closest("#logo")) { clearTimeout(n.timer); n.remove(); n = null; } // the other place's
    if (!n) {
      n = document.createElement("p");
      n.id = "live-note";
      n.className = "note err";
      n.setAttribute("role", "alert");
      // On Now Playing, on the cover (see style.css); elsewhere at the page's top.
      if (row) row.before(n);
      else (document.querySelector(".now-notes") || document.querySelector("main") || document.body).prepend(n);
    }
    n.textContent = msg.trim();
    fade(n);
  }

  // unsaid takes the note away once something was done after all, unless one came since (rev, noteRev before it).
  function unsaid(rev) {
    const n = noteRev === rev && document.getElementById("live-note");
    if (n) { clearTimeout(n.timer); n.remove(); }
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
      const r = await fetch(url, { method: "POST", body, headers: { "X-Deck": "1" }, keepalive: true }); // done also when the page is left
      if (!r.ok) { note(await r.text()); return null; }
      const text = await r.text();
      unsaid(oldNote);
      return text;
    } catch {
      note("SoDeck didn't answer.");
      return null;
    } finally {
      if (busy) busy.classList.remove("busy");
    }
  }

  // A control the keyboard reaches; what kind it is (its tag, first class, name and form), and the item it's for: a
  // link's address, a button's value (a track's place before its id left out: the id stays), in the queue, whose
  // values are places, its row's text (title, artist, length, format); a field's none (its value is what changes).
  const stop = "a[href], button:not(:disabled), input:not([type=hidden])";
  const kind = x => [x.localName, x.classList[0], x.name, x.getAttribute("form")].join(" ");
  const itemOf = x => x.localName === "input" ? ""
    : x.name === "n" ? x.closest(".row")?.querySelector(".txt")?.textContent
    : x.getAttribute("href") ?? x.value.replace(/^\d+ /, "");

  // keep notes the control in main the keyboard is on, for main read anew; what it returns puts the focus there in
  // the new main (n): on the same kind of control for the same item, the same one of them where there are more (a
  // track twice in the queue), else on the control now at its place.
  const keep = m => {
    const had = document.activeElement;
    if (had === m || !m.contains(had)) return () => {};
    const k = kind(had), i = itemOf(had), like = all => all.filter(x => kind(x) === k && itemOf(x) === i);
    const old = [...m.querySelectorAll(stop)], at = old.indexOf(had), nth = like(old).indexOf(had);
    return n => {
      const all = [...n.querySelectorAll(stop)], same = like(all);
      (same[nth] ?? same.at(-1) ?? all[at])?.focus({ preventScroll: true });
    };
  };

  // leave moves the focus off row, about to go, as the keyboard had it there: to the same kind of control in the
  // next row (the last row's: the one before), else to that row's first; with no row left, to main, as Skip to
  // content has it. It gives the row back.
  const leave = row => {
    const had = document.activeElement;
    if (row.contains(had)) {
      let to;
      for (const r of [row.nextElementSibling, row.previousElementSibling]) {
        const all = r?.matches(".row") ? [...r.querySelectorAll(stop)] : [];
        if ((to = all.find(x => kind(x) === kind(had)) ?? all[0])) break;
      }
      (to ?? row.closest("main")).focus();
    }
    return row;
  };

  // The player's buttons, the heart, a track or favorite, a queue's track: in place. The heart turns at once, then
  // shows the favorites as Deck read them after the save, or as it was when it failed. Other forms (a room,
  // grouping, the view, Settings) still bring a new page.
  document.addEventListener("submit", async e => {
    const f = e.target, b = e.submitter;
    if (!f.matches(".ctl, .controls, #play, #fav, #save, #unfav, .set, [popover] .acts, form[action='/queue/jump'], " +
      "form[action='/library/scan']")) return;
    e.preventDefault();
    const fields = new FormData(f, b); // as tapped, before the heart turns
    // A queued track's ⊖: the row goes at once, and the queue is read again after (its places and change counter
    // have moved), the other ⊖ resting till then; when the speaker refused, why, and the queue as it is.
    if (b && b.matches(".x") && f.matches("form[action$='/queue/jump']")) {
      if (queueRemoving) return;
      queueRemoving = true;
      const m = document.querySelector("main");
      leave(b.closest(".row")).remove();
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
    // A favorite's ⊖: the row goes at once; the list comes back as it is when the removal fails. The forms go by
    // their id attribute: the ⊖ buttons, named id, shadow f.id.
    if (f.matches("#unfav") && b) {
      const id = b.value;
      if (gone.has(id)) return;
      gone.add(id);
      leave(b.closest(".row")).remove();
      await send(f.action, fields, null);
      gone.delete(id);
      reread();
      return;
    }
    // Room settings' row of choices: its pill slides to the one tapped at once; the page is read again when the
    // room refused (put), after Trueplay, which the Sub's phase follows, and after the sleep timer of a room this page
    // doesn't follow, for what is left (the followed room's comes with its state).
    if (f.matches(".set") && b) {
      light(f.querySelectorAll(".seg"), b.value);
      const key = fields.get("key");
      put(f, fields, key === "Trueplay" || key === "Sleep" && !f.closest("[data-live]"));
      return;
    }
    // The Music library's scan: started in place, so a phone's panel stays open, and the page read again shows it
    // running: the icon turning, in the header or on the panel's row (readPage).
    if (f.matches("form[action='/library/scan']")) {
      if (await send(f.action, fields, b) !== null) reread();
      return;
    }
    // A queue choice from a ⋮, or its Add to or Remove from Favorites: its panel closes once the room or the
    // favorites answered, so what went wrong shows as a note; the ⋮ it was for then says the item's new heart, as
    // the page has that ⋮ now (read again meanwhile), and while another ⋮ opened meanwhile, its panel stays.
    // The page's own panel alone: one of a page opened with it (?act=) sends its form as without the script.
    if (f.matches("[popover] .acts")) {
      // The same choice for the same item while it's on its way, also from a panel the page read again meanwhile,
      // would add the item twice: it's dropped; another choice, or another item's, goes. The item by its id, not its
      // row (n), which a page read again may have moved.
      const p = f.closest("[popover]"), a = actFor, key = new URLSearchParams(fields);
      key.delete("n");
      const id = f.action + "?" + key;
      if (acting.has(id)) return;
      acting.add(id);
      const ok = await send(f.action, fields, b) !== null; // send doesn't throw: what went wrong is its note
      acting.delete(id);
      if (ok && f.matches(".faves") && a) {
        const now = a.isConnected ? a :
          document.querySelector(`a.more[data-n="${CSS.escape(a.dataset.n)}"][data-id="${CSS.escape(a.dataset.id)}"]`);
        if (now) now.dataset.fav = b?.value === "save" ? "on" : "off";
      }
      if (actFor === a) p?.hidePopover();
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
  const transport = ".ctl:not([hidden]), .controls:not([hidden]), .vbar:not([hidden])";
  function press(name) {
    if (!allowed(name) || !document.querySelector(transport)) return;
    // what shows: on Now Playing the slider's Mute, not its fallback's (hidden); a key with no button there is sent
    const b = document.querySelector(
      ":is(" + transport + ") button[value='" + name + "']:not([hidden])");
    if (b) { if (!b.disabled) b.click(); return; }
    send("/control", { do: name });
  }

  const go = sel => {
    const a = document.querySelector(sel);
    if (!a) return false;
    keepPlace();
    if (a.matches(upLinks)) upward(a.pathname + a.search);
    location.href = a.href;
    return true;
  };

  // The player's keys, anywhere but in a field: ⌘ is Ctrl but on a Mac. Space
  // on a button or link is the browser's own, to press it. A slider is no field:
  // it keeps its plain keys, and the player's work while it has the focus.
  const mac = /Mac|iPhone|iPad/.test(navigator.platform);
  document.addEventListener("keydown", e => {
    if (e.defaultPrevented || e.isComposing) return;
    if (e.target.closest("input:not([type=range]), textarea, select, [contenteditable]")) return;
    const cmd = mac ? e.metaKey : e.ctrlKey, alt = e.altKey, shift = e.shiftKey, k = e.code;
    if (mac ? e.ctrlKey : e.metaKey) return;
    if (k !== "Escape" && document.querySelector("dialog[open], #clear:popover-open")) return;
    let act = null;
    if (!cmd && !alt && !shift) {
      if (k === "Space" && !e.target.closest("button, a, .pop") && allowed("toggle") &&
          document.querySelector(transport)) act = () => { if (!e.repeat) press("toggle"); };
      else if (k === "Escape") { // an open panel or question closes first; then as the arrow
        const open = document.querySelector(":popover-open, dialog[open]");
        // A page's own question (?act=) by its ✕, which goes back where the page came from.
        const x = open?.matches("dialog") && open.querySelector("a.close");
        if (x) act = () => x.click();
        else if (open) act = () => open.matches("dialog") ? open.close() : open.hidePopover();
        else if (document.querySelector(".bar .lead > a.icon")) act = () => go(".bar .lead > a.icon");
      }
    } else if (alt && !cmd && !shift) {
      const name = { ArrowRight: "next", ArrowLeft: "previous", ArrowUp: "up", ArrowDown: "down" }[k];
      if (name) act = () => press(name);
      else if (k === "KeyS" || k === "KeyR") {
        const b = document.querySelector(k === "KeyS" ? ".controls:not([hidden]) .shuffle:not([hidden])" :
          ".controls:not([hidden]) .repeat:not([hidden])");
        if (b) act = () => b.click();
      }
    } else if (cmd && shift && !alt) {
      if ((k === "ArrowRight" || k === "ArrowLeft") && st && st.length) act = () => press(k === "ArrowRight" ? "forward" : "back");
      else if (k === "ArrowDown") act = () => press("mute");
    } else if (alt && shift && !cmd) {
      // ⌥⇧J and ⌥⇧Q open Now Playing and the Queue, from any page with a room; on them, again, back where they
      // were opened from, as Esc goes.
      const on = p => location.pathname === p && document.querySelector(".bar .lead > a.icon");
      if (k === "KeyJ" && on("/now")) act = () => go(".bar .lead > a.icon");
      else if (k === "KeyJ" && document.querySelector(".dock a.now")) act = () => go(".dock a.now");
      else if (k === "KeyQ" && on("/queue")) act = () => go(".bar .lead > a.icon");
      else if (k === "KeyQ" && document.querySelector(".now-foot a[href^='/queue']")) act = () => go(".now-foot a[href^='/queue']");
      else if (k === "KeyQ" && document.querySelector(".dock")) act = () => { keepPlace(); location.href = "/queue?back=" + encodeURIComponent(here) + "#now"; };
      else if (k === "KeyM" && document.querySelector("#move:not([data-off])"))
        act = () => document.getElementById("move").togglePopover();
      else if (k === "KeyS") { // Sort, or without the sidebar View and sort: by the button that shows, as a click on it
        const b = [...all('[popovertarget="order"]')].find(e => e.offsetParent);
        if (b) act = () => b.click();
      }
      else if (k === "KeyB") { // the heart, where it shows
        const h = [...all(".fave")].find(e => !e.hidden && e.offsetParent);
        if (h) act = () => h.click();
      }
    }
    if (!act) return;
    e.preventDefault();
    act();
  });

  // Settings' forms, in place. A row of choices has its pill slide to the one tapped at once, and back to the last
  // one Deck took when it doesn't take this one; Volume step and Quick skip need no more. The others (Search again,
  // a service's, the logo) bring the page's parts again in place (reread), nothing else moving; Appearance reloads,
  // as the theme is the page's own, once the pill is there. A row's
  // choices go out one at a time, as a room's do: one tapped while another is on its way, while the pill slides or
  // while the page is read again waits for that, the latest alone (picking), so the choice shown is the last one
  // Deck got. A tap keeps what its own form sends, and the choice is lit on the row the page has now (shown), as
  // the page read again has a new form.
  const picking = new Map(); // a row's address → its latest tap, while one is on its way or being rounded off
  document.addEventListener("submit", async e => {
    const f = e.target;
    if (!f.closest("main.cards") || f.matches(".set")) return;
    e.preventDefault();
    const b = e.submitter, action = f.action, row = !!b && f.matches(".segs"), logo = !!f.closest("#logo");
    const segs = row ? [...f.querySelectorAll(".seg")] : [];
    let took = segs.find(s => s.classList.contains("on"))?.value; // the choice Deck has
    let tap = { b, body: new FormData(f, b), at: performance.now() };
    const shown = () => {
      const now = row && [...all("main.cards form.segs")].find(x => x.action === action);
      return now ? [...now.querySelectorAll(".seg")] : [];
    };
    if (row) {
      light(segs, b.value);
      const busy = picking.has(action);
      picking.set(action, tap);
      if (busy) return;
    }
    // newer: a tap that came since the one in hand, which then takes its place.
    const newer = () => {
      const n = picking.get(action);
      if (!n || n === tap) return false;
      tap = n;
      return true;
    };
    try {
      for (;;) {
        do {
          const oldNote = noteRev;
          let r;
          try {
            if (tap.b) tap.b.classList.add("busy");
            r = await fetch(action, { method: "POST", body: tap.body, headers: { "X-Deck": "1" } });
          } finally {
            if (row && tap.b) tap.b.classList.remove("busy");
          }
          if (!r.ok) { // refused: what waits is dropped, also one tapped while the reason is read
            const why = await r.text();
            light(shown(), took);
            note(why, logo);
            return;
          }
          unsaid(oldNote);
          if (row) took = tap.b.value;
        } while (newer());
        light(shown(), took);
        if (/\/settings\/(step|skip)$/.test(action)) return;
        if (row) {
          await new Promise(done => setTimeout(done, Math.max(0, tap.at + quick - performance.now())));
          if (newer()) continue;
        }
        if (/\/settings\/theme$/.test(action)) { location.reload(); return; }
        await reread();
        if (!newer()) return;
      }
    } catch {
      light(shown(), took);
      note("SoDeck didn't answer.", logo);
    } finally {
      picking.delete(action);
      if (b) b.classList.remove("busy");
    }
  });

  // A page waiting on something (data-wait): Deck's first search, a service's sign-in under way in Settings, or the
  // Music library's scan. Read again every few seconds, in place, until it's done; then the rooms are there, the service
  // is linked, or the library has what's new.
  setInterval(() => { if (!reading && !document.hidden && document.querySelector("[data-wait]")) reread(); }, 3000);

  // Room settings' levels: the value shows as the slider moves and goes out as it changes (put), so a drag sends where
  // it is, not every step on the way.
  const shown = (unit, v) => unit === "signed" && v > 0 ? "+" + v : unit === "percent" ? v + "%" : String(v);
  const fill = r => r.style.setProperty("--p", (r.value - r.min) / (r.max - r.min) * 100 + "%");
  function levels() { each(".lvl .range", fill); }
  levels();
  document.addEventListener("input", e => {
    const r = e.target;
    if (!r.matches(".lvl .range")) return;
    const f = r.form;
    fill(r);
    f.querySelector("output").textContent = shown(f.dataset.unit, +r.value);
    put(f, new FormData(f));
  });

  // An album's, a playlist's or a track's ⋮: its queue choices in the page's panel, its id and name filled in, rather
  // than the page with them open, which the link is without the script; for one that can be a Sonos favorite
  // (data-fav), its Favorites too, as its heart is: Add to, or Remove from while it's one.
  let actFor = null; // the ⋮ whose panel is open
  document.addEventListener("click", e => {
    const a = e.target.closest("a.more"), p = document.getElementById("act");
    if (!a || !p?.showPopover || e.defaultPrevented || e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    const f = p.querySelector("form");
    f.elements.namedItem("id").value = a.dataset.id;
    f.elements.namedItem("track").value = a.dataset.track;
    f.elements.namedItem("n").value = a.dataset.n; // where its row is, to find it there
    f.elements.namedItem("title").value = a.dataset.title;
    const fav = a.dataset.fav || "", on = fav === "on", ff = p.querySelector("form.faves");
    each(".faves", el => { if (p.contains(el)) el.hidden = !fav; });
    if (ff) {
      ff.elements.namedItem("id").value = a.dataset.id;
      ff.elements.namedItem("n").value = a.dataset.n;
      const r = ff.querySelector(".fav");
      r.classList.toggle("saved", on);
      r.value = on ? "remove" : "save";
      r.querySelector(".t").textContent = on ? "Remove from Favorites" : "Add to Favorites";
    }
    actFor = a;
    p.showPopover();
  });

  // Now Playing's volume slider: the level shows as it moves and goes out as it changes, one request at a time, the
  // latest value next, as Room settings' levels; the room's volume shows again 1.5s after the last value went out
  // (volTimer), whether or not the stream says anything, or at once when it was refused.
  each(".vslide", fill);

  // volumeBar: on Now Playing, Mute, the slider and its level while the room's volume is known, in place of the page's
  // own − level + (the way without the script, and while it isn't known). From the start, as the page has it (its
  // slider's data-known).
  function volumeBar(known, failed = false) {
    each(".vbar", b => { b.hidden = failed || !known; });
    each(".now-foot .ctl", f => { f.hidden = failed || known; });
  }
  {
    const s = document.querySelector(".vslide");
    if (s && document.querySelector(".now-foot .ctl:not([hidden])")) volumeBar(s.hasAttribute("data-known"));
  }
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
        ok = await send("/control", { do: "volume", to: v }) !== null;
      }
      volBusy = false;
      if (ok) volTimer = setTimeout(() => { volTimer = 0; paintVolume(); }, 1500);
      else paintVolume();
    })();
  });

  // Seeking: dragging shows where it would go; letting go (or a key) goes there. Listened for on the document, as a
  // page read again in place (reread) brings a new seek bar.
  let keyTimer = 0;
  document.addEventListener("pointerdown", e => {
    if (!e.target.matches(".seek")) return;
    clearTimeout(keyTimer);
    cancelSeek();
    seekCanceled = false;
    tick();
  });
  // A slider has the keyboard once it is touched, the seek bar and the levels, the volume's among them: a browser
  // leaves a slider without focus after a drag, and its arrow keys then go nowhere.
  document.addEventListener("pointerup", e => {
    if (e.target.matches(".seek, .range") && document.activeElement !== e.target) e.target.focus({ preventScroll: true });
  });
  // The keys on the bar, made here and not by the browser's steps, which for a bar that takes any place are a percent
  // of the track (a second on a short one, half a minute on a long one): ← → one second, with ⇧, or Page, ten; Home and
  // End the track's ends. ⌘⇧← → are Deck's own: Quick skip's step, or 5 seconds while it's off. A run of keys is one
  // seek, a moment after the last.
  document.addEventListener("keydown", e => {
    if (!e.target.matches(".seek") || e.metaKey || e.ctrlKey || e.altKey || !allowed("seek") || !st?.length) return;
    const by = { ArrowRight: 1, ArrowUp: 1, ArrowLeft: -1, ArrowDown: -1, PageUp: 10, PageDown: -10 }[e.key];
    let to;
    if (by !== undefined) to = Math.round(pos()) + (e.shiftKey && Math.abs(by) === 1 ? 10 * by : by);
    else if (e.key === "Home") to = 0;
    else if (e.key === "End") to = st.length;
    else return;
    e.preventDefault();
    seekCanceled = false;
    seeking = Math.min(st.length, Math.max(0, to));
    const bar = e.target;
    bar.value = seeking;
    tick();
    clearTimeout(keyTimer);
    keyTimer = setTimeout(() => { if (bar.isConnected) bar.dispatchEvent(new Event("change", { bubbles: true })); }, 350);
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
    if (!e.target.matches(".seek")) return;
    if (seeking < 0 || !allowed("seek")) return;
    const to = Math.round(seeking); // the bar takes any place; a seek goes to the second
    const from = place(), preview = seekPreview = { to, from, at: performance.now() };
    seeking = -1;
    tick();
    const ok = await send("/control", { do: "seek", to: String(preview.to) }) !== null;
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

  each(transientNote, fade); // what a form said, as the page came
})();
