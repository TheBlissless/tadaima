/**
 * Tadaima presence: Miruro — www.miruro.tv and official mirrors.
 *
 * A presence is plain content-script code. The Tadaima host downloads it
 * from the presence store and the Tadaima browser extension registers it
 * for the site's hosts — no browser restart or extension reload needed.
 * It runs in the top-level page like any content script: it builds the
 * Discord activity for every page state and hands it to the extension's
 * background worker, which relays it to the local Tadaima host at
 * http://127.0.0.1:3721/activity (Chrome's Local Network Access policy
 * blocks page fetches to 127.0.0.1, but requests made by the extension
 * itself are local-to-local and always allowed).
 */
(function () {
  if (window !== window.top) return; // only the top frame drives the presence
  if (window.__TADAIMA_PRESENCE_MIRURO__) return; // never double-inject
  window.__TADAIMA_PRESENCE_MIRURO__ = true;

  const PLUGIN = 'miruro';
  // The Miruro mark (this repo) — the big image on browsing screens and the
  // small "website" image on watch pages.
  const MIRURO_LOGO =
    'https://cdn.jsdelivr.net/gh/TheBlissless/tadaima@main/presences/miruro/icon128.png';
  // Fallback cover for watch pages (kept from the original design).
  const DEFAULT_LARGE_IMAGE =
    'https://s4.anilist.co/file/anilistcdn/media/anime/cover/large/bx813-ZhnFNOeCU5dQ.png';

  const TICK_MS = 2000; // regular re-evaluation (SPA changes, late video)
  const RESEND_MS = 20000; // force resend so a restarted bridge catches up
  const IFRAME_VIDEO_MAX_AGE_MS = 5000; // ignore stale embedded player data
  // A paused player cannot resume on its own — resuming fires a "play"
  // event, which refreshes iframeVideo immediately. So while a report says
  // "paused" it stays trustworthy far past IFRAME_VIDEO_MAX_AGE_MS (hidden
  // tabs throttle the player frame's heartbeat timers); without this the
  // "(Paused)" presence vanished a few seconds after pausing.
  const IFRAME_PAUSED_MAX_AGE_MS = 5 * 60 * 1000;

  let browseStartedAt = Date.now(); // elapsed-time anchor for browsing states
  let iframeVideo = null; // latest video state reported by an embedded frame
  let boundVideo = null; // <video> element in this document we listen to
  let lastPayloadKey = '';
  let lastSentAt = 0;
  let stopped = false; // the background told us this presence is gone

  /* ── Page detection ─────────────────────────────────────── */

  function getPageKind() {
    const path = document.location.pathname;
    if (path.startsWith('/watch')) return 'watch';
    if (path.startsWith('/info') || path.startsWith('/anime')) return 'info';
    if (path.startsWith('/search')) return 'search';
    return 'browse';
  }

  // The "text below" line for each browsing section (the title line above
  // it is always the site name).
  function browseSection(path) {
    if (path.startsWith('/trending')) return 'Browsing trending';
    if (path.startsWith('/discover')) return 'Browsing discover';
    if (path.startsWith('/schedule')) return 'Browsing anime schedule';
    if (path.startsWith('/history')) return 'Browsing watch history';
    if (path.startsWith('/bookmarks')) return 'Browsing bookmarks';
    if (path.startsWith('/settings')) return 'Browsing settings';
    return '';
  }

  /* ── Metadata extraction ────────────────────────────────── */

  // Strip site noise: "Watch Dragon Ball Z Episode 12 - Miruro" -> "Dragon Ball Z"
  function cleanSeriesTitle(raw) {
    let clean = (raw || '').trim();
    // A leading site label ("Miruro.tv - Watch Dragon Ball Z") goes first, so
    // the "Watch …" strip below can see the real title.
    clean = clean.replace(/^Miruro(?:\.[a-z]{2,})\s*[-\u2013\u2014\u00b7|/]\s*/i, '').trim();
    clean = clean.replace(/\s*[-\u2013\u2014\u00b7|/]\s*Miruro(?:\.[a-z]{2,})?.*$/i, '').trim();
    clean = clean.replace(/^Watch(?:ing)?\s+/i, '').trim();
    clean = clean.replace(/\s+(?:[-\u2013\u2014\u00b7|]\s*)?(?:Episode|Ep\.?)\s*\d+.*$/i, '').trim();
    return clean;
  }

  function usableTitle(text) {
    const t = cleanSeriesTitle(text);
    if (!t || t.length < 2) return '';
    const lower = t.toLowerCase();
    // The service is only ever called "Miruro" in the presence: the bare
    // site name — with or without a domain suffix — is never a title.
    if (/^(?:www\.)?miruro(?:\.[a-z]{2,})?$/i.test(lower)) return '';
    if (lower.includes('free anime streaming') || lower.includes('stream sub & dub')) {
      return '';
    }
    return t.length > 128 ? t.slice(0, 125) + '...' : t;
  }

  // Episode-number-like text ("Episode 12", "12") is never a series title
  // and never an episode title.
  function looksLikeEpisodeNumber(t) {
    return /^(?:ep(?:isode)?\s*)?\d+$/i.test((t || '').trim());
  }

  function getAnimeTitle(preferDocumentTitle) {
    // 0. The anime details page's own title heading:
    //    <h1 id="anime-title" class="info-title ...">Josee, the Tiger and the Fish</h1>
    const detailH1 = document.querySelector('#anime-title, h1.info-title');
    const fromDetailH1 = detailH1 ? usableTitle(detailH1.textContent) : '';
    if (fromDetailH1) return fromDetailH1;

    // 1. Series link on the page (watch pages link back to the anime).
    //    Same-site links only: the AniList button points to
    //    anilist.co/anime/... which also matches a[href*="/anime/"] and
    //    was wrongly returned as the anime title.
    const seriesLink = Array.from(
      document.querySelectorAll('a[href*="/info/"], a[href*="/anime/"]')
    ).find((a) => {
      try {
        return new URL(a.href, document.location.href).host === document.location.host;
      } catch (_) {
        return false;
      }
    });
    const fromLink = seriesLink ? usableTitle(seriesLink.textContent) : '';
    if (fromLink) return fromLink;

    // On watch pages the h1 is the EPISODE title ("Global Training"), so
    // document.title ("Watch Dragon Ball Z Episode 12 - Miruro") is the
    // better series source there. On info pages the h1 is the anime itself.
    const fromTitle = usableTitle(document.title);
    const h1 = document.querySelector('h1');
    const fromH1 = h1 ? usableTitle(h1.textContent) : '';
    if (preferDocumentTitle) {
      if (fromTitle) return fromTitle;
      if (fromH1 && !looksLikeEpisodeNumber(fromH1)) return fromH1;
    } else {
      if (fromH1) return fromH1;
      if (fromTitle) return fromTitle;
    }
    return '';
  }

  function getEpisodeNumber() {
    const params = new URLSearchParams(document.location.search);
    const ep = params.get('ep') || params.get('episode');
    if (ep && /^\d+$/.test(ep)) return ep;

    const spans = Array.from(document.querySelectorAll('span'));
    const epSpan = spans.find((el) => /^Episode\s+\d+/i.test(el.textContent.trim()));
    if (epSpan) {
      const m = epSpan.textContent.trim().match(/\d+/);
      if (m) return m[0];
    }
    return '';
  }

  function getEpisodeTitle() {
    // The watch page marks the current episode title:
    // <span data-spoiler-title="">Family Sights</span>
    const spoiler = document.querySelector('span[data-spoiler-title]');
    if (spoiler) {
      const text = spoiler.textContent.trim();
      if (text && !looksLikeEpisodeNumber(text)) return text;
    }

    const h1 = document.querySelector('h1.line-clamp-2');
    if (h1) {
      const text = h1.textContent.trim();
      if (text && !looksLikeEpisodeNumber(text)) return text;
    }

    const activeCard = document.querySelector(
      '[class*="ring-primary"], [class*="bg-primary"], [aria-current="true"], [class*="active"]'
    );
    if (activeCard) {
      const titleEl = activeCard.querySelector(
        '[class*="font-bold"], [class*="font-semibold"], [class*="line-clamp"], h3, h4'
      );
      if (titleEl) {
        const text = titleEl.textContent.trim();
        if (text && !/^(?:ep(?:isode)?\s*)?\d+$/i.test(text)) return text;
      }
    }
    return '';
  }

  function getLargeImageUrl() {
    const anilistImg = document.querySelector('img[src*="anilist.co/file/anilistcdn/media/anime/cover/"]');
    if (anilistImg && anilistImg.getAttribute('src')) {
      return anilistImg.getAttribute('src').trim();
    }
    if (document.location.pathname.startsWith('/info') || document.location.pathname.startsWith('/anime')) {
      const poster = document.querySelector('[class*="poster"] img');
      if (poster && poster.getAttribute('src')) return poster.getAttribute('src').trim();
    }
    return '';
  }

  /* ── Video timing (the media line fix) ──────────────────── */

  // Finds a <video> anywhere in this document, including inside shadow roots.
  function findVideoElement(root) {
    const direct = root.querySelector('video');
    if (direct) return direct;
    for (const el of root.querySelectorAll('*')) {
      if (el.shadowRoot) {
        const found = findVideoElement(el.shadowRoot);
        if (found) return found;
      }
    }
    return null;
  }

  // HLS / MSE players can report duration = Infinity or 0. In that case the
  // seekable range end is the real episode length.
  function resolveDuration(video) {
    if (Number.isFinite(video.duration) && video.duration > 0) return video.duration;
    try {
      const seekable = video.seekable;
      if (seekable && seekable.length > 0) {
        const end = seekable.end(seekable.length - 1);
        if (Number.isFinite(end) && end > 0) return end;
      }
    } catch (_) {}
    return 0;
  }

  function readTiming(video) {
    const duration = resolveDuration(video);
    const currentTime = Math.max(video.currentTime || 0, 0);
    return {
      currentTime: duration > 0 ? Math.min(currentTime, duration) : currentTime,
      duration,
      paused: !!(video.paused || video.ended)
    };
  }

  // Direct <video> in this document wins; otherwise the freshest state
  // reported by an embedded player frame (iframe.js). A stale report that
  // said "paused" is still honored (a paused player cannot un-pause without
  // a "play" event, which refreshes the report) — otherwise the "(Paused)"
  // indicator disappeared seconds after pausing even though the player was
  // still paused.
  function getVideoTiming() {
    const video = findVideoElement(document);
    const direct = video ? readTiming(video) : null;
    if (direct) return direct;
    if (iframeVideo) {
      const age = Date.now() - iframeVideo.at;
      if (age <= IFRAME_VIDEO_MAX_AGE_MS || (iframeVideo.paused && age <= IFRAME_PAUSED_MAX_AGE_MS)) {
        return { currentTime: iframeVideo.currentTime, duration: iframeVideo.duration, paused: iframeVideo.paused };
      }
    }
    return null;
  }

  /* ── Activity building ─────────────────────────────────── */
  //
  // The Tadaima presence template (all sites):
  //
  //   screen          title line    text below              big image      small image
  //   homepage        site name     Browsing homepage       site icon      —
  //   schedule        site name     Browsing anime schedule site icon     —
  //   other sections  site name     Browsing trending, …    site icon      —
  //   search          site name     Searching "…"           site icon      —
  //   anime details   anime title   Viewing anime details   anime cover    site icon
  //   watching        anime title   ep9 - Episode Title     anime cover    site icon
  //
  // Every screen is a Watching activity with those two text lines.

  function buildActivity() {
    const kind = getPageKind();
    const path = document.location.pathname;

    /* Watch page: the episode design + timestamps for the media line */
    if (kind === 'watch') {
      const animeName = getAnimeTitle(true); // watch-page h1 is the episode title
      const episodeNumber = getEpisodeNumber();
      const episodeTitle = getEpisodeTitle();
      if (!animeName && !episodeNumber && !episodeTitle) return { clear: true, plugin: PLUGIN };

      const timing = getVideoTiming();
      const paused = !!(timing && timing.paused);

      // Anime title on the title line; "ep9 - Family Sights" below it.
      let state = '';
      if (episodeNumber) state = `ep${episodeNumber}`;
      if (episodeTitle) state = state ? `${state} - ${episodeTitle}` : episodeTitle;
      if (!state) state = 'Watching Episode';
      if (paused) state += ' (Paused)';

      const payload = {
        clear: false,
        plugin: PLUGIN,
        type: 3, // Watching
        details: animeName || 'Miruro',
        state,
        largeImageKey: getLargeImageUrl() || DEFAULT_LARGE_IMAGE,
        largeImageText: animeName || 'Miruro',
        // The anime cover is the large image; the Miruro mark rides along
        // as the small image in the corner.
        smallImageKey: MIRURO_LOGO,
        smallImageText: 'Miruro',
        statusDisplayType: 2 // member list shows the details line (anime title)
      };

      if (timing && !paused && timing.duration > 0) {
        // Anchors, not clocks: both stay constant while playing, so Discord's
        // media line renders elapsed AND remaining time correctly.
        const now = Date.now();
        payload.startTimestamp = Math.round(now - timing.currentTime * 1000);
        payload.endTimestamp = Math.round(now + (timing.duration - timing.currentTime) * 1000);
      }
      return payload;
    }

    /* Anime details page: anime title + cover, site mark in the corner */
    if (kind === 'info') {
      const animeName = getAnimeTitle(false); // prefers #anime-title, then same-site links
      return {
        clear: false,
        plugin: PLUGIN,
        type: 3, // Watching — browsing screens are watching activities too
        details: animeName || 'Miruro',
        state: 'Viewing anime details',
        largeImageKey: getLargeImageUrl() || MIRURO_LOGO,
        largeImageText: animeName || 'Miruro',
        smallImageKey: MIRURO_LOGO,
        smallImageText: 'Miruro',
        statusDisplayType: 2, // member list shows the details line (anime title)
        startTimestamp: browseStartedAt
      };
    }

    /* Search page */
    if (kind === 'search') {
      const params = new URLSearchParams(document.location.search);
      const query = params.get('q') || params.get('query') || '';
      return {
        clear: false,
        plugin: PLUGIN,
        type: 3,
        details: 'Miruro',
        state: query ? `Searching "${query}"` : 'Searching',
        largeImageKey: MIRURO_LOGO,
        largeImageText: 'Miruro',
        startTimestamp: browseStartedAt
      };
    }

    /* Homepage */
    if (path === '/' || path === '') {
      return {
        clear: false,
        plugin: PLUGIN,
        type: 3,
        details: 'Miruro',
        state: 'Browsing homepage',
        largeImageKey: MIRURO_LOGO,
        largeImageText: 'Miruro',
        startTimestamp: browseStartedAt
      };
    }

    /* Other sections: schedule, trending, … */
    const section = browseSection(path); // 'Browsing trending', 'Browsing anime schedule', …
    return {
      clear: false,
      plugin: PLUGIN,
      type: 3,
      details: 'Miruro',
      state: section || 'Browsing',
      largeImageKey: MIRURO_LOGO,
      largeImageText: 'Miruro',
      startTimestamp: browseStartedAt
    };
  }

  /* ── Sending (through the extension's background worker) ── */

  async function sendToBridge(body) {
    try {
      const res = await chrome.runtime.sendMessage({ type: 'TADAIMA_ACTIVITY', plugin: PLUGIN, body });
      if (res && res.stop) {
        // The presence was disabled or removed while this page was open —
        // stop the heartbeat; a fresh page load re-evaluates.
        stopped = true;
      }
      if (res && res.ok) {
        // console.info('[Tadaima] Miruro presence connected.');
      }
    } catch (_) {
      // The extension was reloaded (presence update) — our listener page is
      // now orphaned; the fresh registration takes over.
      stopped = true;
    }
  }

  async function pushActivity(force) {
    if (stopped) return;
    const payload = buildActivity();
    const key = JSON.stringify(payload);
    const now = Date.now();
    if (!force && key === lastPayloadKey && now - lastSentAt < RESEND_MS) return;
    lastPayloadKey = key;
    lastSentAt = now;
    await sendToBridge(key);
  }

  /* ── Direct <video> listeners (instant play/pause/seek sync) ── */

  function bindVideo(video) {
    if (!video || video === boundVideo) return;
    if (boundVideo) {
      for (const evt of ['play', 'pause', 'seeked', 'loadedmetadata', 'ratechange']) {
        boundVideo.removeEventListener(evt, onVideoEvent);
      }
    }
    boundVideo = video;
    for (const evt of ['play', 'pause', 'seeked', 'loadedmetadata', 'ratechange']) {
      video.addEventListener(evt, onVideoEvent);
    }
  }

  function onVideoEvent() {
    pushActivity(true);
  }

  /* ── Embedded player (iframe.js) video state ────────────── */

  window.addEventListener('message', (event) => {
    const msg = event.data;
    if (msg && msg.type === 'TADAIMA_VIDEO_STATE' && msg.data) {
      iframeVideo = {
        currentTime: msg.data.currentTime || 0,
        duration: msg.data.duration || 0,
        paused: !!msg.data.paused,
        at: Date.now()
      };
      pushActivity(false);
    }
  });

  // The background worker names the most recently opened presence tab the
  // presence owner. When that tab closes or navigates away, the worker tells
  // the next newest tab to take over immediately — no waiting for the next
  // 2-second heartbeat.
  chrome.runtime.onMessage.addListener((msg) => {
    if (msg && msg.type === 'TADAIMA_FORCE_PUSH') pushActivity(true);
    if (msg && msg.type === 'TADAIMA_STOP') stopped = true;
  });

  /* ── SPA navigation tracking ─────────────────────────────── */

  let lastHref = document.location.href;
  let lastTitle = document.title;

  function onNavigation() {
    if (document.location.href === lastHref) return;
    lastHref = document.location.href;
    lastTitle = document.title;
    browseStartedAt = Date.now();
    lastPayloadKey = ''; // force send on navigation
    pushActivity(true);
  }

  const originalPushState = history.pushState;
  history.pushState = function (...args) {
    const res = originalPushState.apply(this, args);
    onNavigation();
    return res;
  };
  const originalReplaceState = history.replaceState;
  history.replaceState = function (...args) {
    const res = originalReplaceState.apply(this, args);
    onNavigation();
    return res;
  };
  window.addEventListener('popstate', onNavigation);

  const domTarget = document.body || document.documentElement;
  if (domTarget) {
    const domObserver = new MutationObserver(() => {
      const video = findVideoElement(document);
      if (video) bindVideo(video);
      if (document.location.href !== lastHref || document.title !== lastTitle) {
        onNavigation();
      }
    });
    domObserver.observe(domTarget, { childList: true, subtree: true, characterData: true });
  }

  // Clear the presence when the tab is closed / navigated away. Sent through
  // the background relay (a page-context beacon to 127.0.0.1 would be
  // blocked by Chrome's Local Network Access policy).
  window.addEventListener('beforeunload', () => {
    const clear = JSON.stringify({ clear: true, plugin: PLUGIN });
    try {
      chrome.runtime.sendMessage({ type: 'TADAIMA_ACTIVITY', plugin: PLUGIN, body: clear });
    } catch (_) {}
  });

  /* ── Main loop ──────────────────────────────────────────── */

  setInterval(() => {
    if (stopped) return;
    const video = findVideoElement(document);
    if (video) bindVideo(video);
    pushActivity(false);
  }, TICK_MS);

  // When the user switches back to this tab, reclaim presence ownership.
  function notifyActive() {
    if (document.visibilityState !== 'visible') return;
    try {
      chrome.runtime.sendMessage({ type: 'TADAIMA_TAB_ACTIVE' }, () => { void chrome.runtime.lastError; });
    } catch (_) {}
    pushActivity(true);
  }
  document.addEventListener('visibilitychange', notifyActive);
  window.addEventListener('focus', notifyActive);

  bindVideo(findVideoElement(document));
  pushActivity(true);
  notifyActive();
})();
