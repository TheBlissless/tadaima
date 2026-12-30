/**
 * Re:ANIME Discord Rich Presence — Content Script
 *
 * Runs in the top-level Re:ANIME page only (reanime.cz and its official
 * backup domains). It builds the complete Discord activity for every page
 * state:
 *   - /watch/<slug>?ep=N -> anime title, episode line, cover, start & end
 *                           timestamps (Discord media line with elapsed and
 *                           remaining episode time)
 *   - /anime/<slug>      -> "browsing anime" screen with title + cover
 *   - /search?q=         -> searching screen with the query
 *   - everything else    -> "browsing Re:ANIME" screen with the section name
 *                           (Home, Schedule, Community, News, ...)
 *
 * The site's localized routes ("/it/...", "/si/...") are treated as their
 * English equivalents. The finished activity is POSTed as ONE request to the
 * local Tadaima host at http://127.0.0.1:3721/activity — through the
 * extension's background service worker (background.js), because Chrome's
 * Local Network Access policy blocks fetches made from public pages to
 * 127.0.0.1. The player mounts a <video> inside #player-wrapper in this
 * document, but if a player is embedded in a cross-origin iframe, iframe.js
 * relays its video state to us via postMessage instead.
 */
(function () {
  if (window !== window.top) return; // only the top frame drives the presence

  const BRIDGE_URL = 'http://127.0.0.1:3721/activity';
  // The Re:ANIME mark (this repo), used for browsing screens and as the
  // small "website" image on watch pages.
  const REANIME_LOGO =
    'https://cdn.jsdelivr.net/gh/TheBlissless/tadaima@main/store/extensions/reanime/icons/icon128.png';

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

  /* ── Page detection ─────────────────────────────────────── */

  // Localized routes ("/it/search", "/si/watch/...") map to the same pages.
  function sitePath() {
    const path = document.location.pathname;
    const m = path.match(/^\/(?:it|si)(?=\/)/);
    return m ? path.slice(3) : path;
  }

  function getPageKind() {
    const path = sitePath();
    if (path.startsWith('/watch/')) return 'watch';
    if (path.startsWith('/anime/')) return 'info';
    if (path.startsWith('/search')) return 'search';
    return 'browse';
  }

  function browseSection(path) {
    if (path === '/' || path === '' || path === '/home') return 'Home';
    if (path.startsWith('/schedule')) return 'Schedule';
    if (path.startsWith('/community')) return 'Community';
    if (path.startsWith('/news')) return 'News';
    if (path.startsWith('/watch2gether')) return 'Watch2gether';
    if (path.startsWith('/leaderboard')) return 'Leaderboard';
    if (path.startsWith('/requests')) return 'Requests';
    if (path.startsWith('/random')) return 'Random Anime';
    if (path.startsWith('/profile')) return 'Profile';
    if (path.startsWith('/support')) return 'Support';
    if (path.startsWith('/guides') || path.startsWith('/guidelines')) return 'Guides';
    return 'Exploring';
  }

  /* ── Metadata extraction ────────────────────────────────── */

  // Strip site noise: "JUJUTSU KAISEN - Episode 1 | Re:ANIME" -> "JUJUTSU KAISEN"
  function cleanSeriesTitle(raw) {
    let clean = (raw || '').trim();
    // The site suffix ("| Re:ANIME") goes first, so the episode strip below
    // can see the full " - Episode N" tail.
    clean = clean.replace(/\s*[-\u2013\u2014\u00b7|/]\s*Re:?\s?ANIME(?:\.[a-z]{2,})?\s*$/i, '').trim();
    clean = clean.replace(/\s*[-\u2013\u2014]\s*(?:Episode|Ep\.?)\s*\d+.*$/i, '').trim();
    clean = clean.replace(/^Watch\s+/i, '').trim();
    return clean;
  }

  function usableTitle(text) {
    const t = cleanSeriesTitle(text);
    if (!t || t.length < 2) return '';
    const lower = t.toLowerCase();
    // The service is only ever called "Re:ANIME" in the presence: the bare
    // site name — with or without a domain suffix — is never a title.
    if (/^(?:www\.)?re:?anime(?:\.[a-z]{2,})?$/i.test(lower)) return '';
    if (/^(?:stream|watch)\s+anime\s+(?:free\s+)?online$/i.test(lower)) return '';
    return t.length > 128 ? t.slice(0, 125) + '...' : t;
  }

  // Episode-number-like text ("Episode 12", "12") is never a series title.
  function looksLikeEpisodeNumber(t) {
    return /^(?:ep(?:isode)?\s*)?\d+$/i.test((t || '').trim());
  }

  function getAnimeTitle(preferDocumentTitle) {
    // 0. The details page's own title heading:
    //    <h1 class="...">JUJUTSU KAISEN</h1>
    const h1 = document.querySelector('h1');
    const fromH1 = h1 ? usableTitle(h1.textContent) : '';

    // 1. Same-site links back to the anime ("/anime/jujutsu-kaisen-zz5yzt").
    //    The watch page's breadcrumb and details page link the current
    //    anime; related-anime cards come later in the DOM, so the first
    //    usable link wins.
    let fromLink = '';
    for (const a of document.querySelectorAll('a[href*="/anime/"]')) {
      const t = usableTitle(a.textContent);
      if (t) {
        fromLink = t;
        break;
      }
    }

    // 2. document.title: "JUJUTSU KAISEN - Episode 1 | Re:ANIME" on watch
    //    pages, "JUJUTSU KAISEN (2020) - Watch Online Free | Re:ANIME" on
    //    details pages. On watch pages the h1 is "Watch JUJUTSU KAISEN
    //    Episode 1" (also fine after cleaning); on details pages the h1 is
    //    the anime itself.
    const fromTitle = usableTitle(document.title);

    if (preferDocumentTitle) {
      if (fromTitle) return fromTitle;
      if (fromLink) return fromLink;
      if (fromH1 && !looksLikeEpisodeNumber(fromH1)) return fromH1;
    } else {
      if (fromH1) return fromH1;
      if (fromLink) return fromLink;
      if (fromTitle) return fromTitle;
    }
    return '';
  }

  function getEpisodeNumber() {
    const params = new URLSearchParams(document.location.search);
    const ep = params.get('ep') || params.get('episode');
    if (ep && /^\d+$/.test(ep)) return ep;

    // Breadcrumb chip under the player: <span class="...text-primary...">Episode 1</span>
    const spans = Array.from(document.querySelectorAll('span'));
    const epSpan = spans.find((el) => /^Episode\s+\d+$/i.test(el.textContent.trim()));
    if (epSpan) {
      const m = epSpan.textContent.trim().match(/\d+/);
      if (m) return m[0];
    }

    // Active episode thumbnail: <img alt="Episode 1" class="...opacity-100...">
    const activeThumb = document.querySelector('img[alt^="Episode "][class*="opacity-100"]');
    if (activeThumb) {
      const m = (activeThumb.getAttribute('alt') || '').match(/\d+/);
      if (m) return m[0];
    }
    return '';
  }

  function getLargeImageUrl() {
    // Cover art comes straight from AniList's CDN; the first cover image in
    // the document is the current anime's card (the hero card sits above
    // the related-anime rows).
    const img = document.querySelector('img[src*="anilist.co"][src*="/cover/"]');
    if (img) {
      const src = img.getAttribute('src');
      if (src) return src.trim();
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

  /* ── Activity building (the episode design, like Miruro) ── */

  function buildActivity() {
    const kind = getPageKind();
    const path = sitePath();

    /* Watch page: the episode design + timestamps for the media line */
    if (kind === 'watch') {
      const animeName = getAnimeTitle(true); // watch-page h1 mixes the episode in
      const episodeNumber = getEpisodeNumber();
      if (!animeName && !episodeNumber) return { clear: true };

      const timing = getVideoTiming();
      const paused = !!(timing && timing.paused);

      let state = episodeNumber ? `Episode ${episodeNumber}` : 'Watching Episode';
      if (paused) state += ' (Paused)';

      const payload = {
        clear: false,
        plugin: 'reanime',
        type: 3, // Watching
        details: animeName || 'Re:ANIME',
        state,
        largeImageKey: getLargeImageUrl() || REANIME_LOGO,
        largeImageText: animeName || 'Re:ANIME',
        // The anime cover is the large image; the Re:ANIME mark rides along
        // as the small image in the corner.
        smallImageKey: REANIME_LOGO,
        smallImageText: 'Re:ANIME',
        statusDisplayType: 2 // member list shows the anime name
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

    /* Anime details page: "browsing anime" screen */
    if (kind === 'info') {
      const animeName = getAnimeTitle(false); // prefers the details page h1
      return {
        clear: false,
        plugin: 'reanime',
        type: 0, // Playing (browsing)
        details: animeName || 'Re:ANIME',
        state: 'Browsing Anime Details',
        largeImageKey: getLargeImageUrl() || REANIME_LOGO,
        largeImageText: animeName || 'Re:ANIME',
        startTimestamp: browseStartedAt
      };
    }

    /* Search page */
    if (kind === 'search') {
      const params = new URLSearchParams(document.location.search);
      const query = params.get('q') || params.get('query') || '';
      return {
        clear: false,
        plugin: 'reanime',
        type: 0,
        details: 'Searching Re:ANIME',
        state: query ? `"${query}"` : 'Browsing search',
        largeImageKey: REANIME_LOGO,
        largeImageText: 'Re:ANIME',
        startTimestamp: browseStartedAt
      };
    }

    /* Homepage & the rest: "browsing Re:ANIME" screen */
    if (path === '/' || path === '' || path === '/home') {
      return {
        clear: false,
        plugin: 'reanime',
        type: 0,
        details: 'Browsing Homepage',
        state: 'Home',
        largeImageKey: REANIME_LOGO,
        largeImageText: 'Re:ANIME',
        startTimestamp: browseStartedAt
      };
    }

    return {
      clear: false,
      plugin: 'reanime',
      type: 0,
      details: 'Browsing Re:ANIME',
      state: browseSection(path),
      largeImageKey: REANIME_LOGO,
      largeImageText: 'Re:ANIME',
      startTimestamp: browseStartedAt
    };
  }

  /* ── Sending ─────────────────────────────────────────────── */

  let bridgeOk = null; // last known bridge state (logged on change only)

  function noteBridge(ok) {
    if (bridgeOk === ok) return;
    bridgeOk = ok;
    if (ok) console.info('[Re:ANIME RPC] Connected to Tadaima.');
    else
      console.warn(
        '[Re:ANIME RPC] Cannot reach Tadaima (127.0.0.1:3721). ' +
          'Start Tadaima, and make sure this extension folder is the current one (chrome://extensions → reload).'
      );
  }

  // The POST is made by the background service worker (background.js):
  // fetches from a public page to 127.0.0.1 are blocked by Chrome's Local
  // Network Access policy, but requests initiated by the extension itself
  // are local-to-local and always allowed. We do not fall back to a direct
  // page fetch because it bypasses tab arbitration (and is blocked by Chrome
  // on https pages anyway).
  async function sendToBridge(body) {
    try {
      const res = await chrome.runtime.sendMessage({ type: 'REANIME_POST_ACTIVITY', body });
      if (res && res.ignored) return; // non-owner tab; background intentionally skipped it
      noteBridge(!!(res && res.ok));
    } catch (_) {
      noteBridge(false);
    }
  }

  async function pushActivity(force) {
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
    if (msg && msg.type === 'REANIME_VIDEO_STATE' && msg.data) {
      iframeVideo = {
        currentTime: msg.data.currentTime || 0,
        duration: msg.data.duration || 0,
        paused: !!msg.data.paused,
        at: Date.now()
      };
      pushActivity(false);
    }
  });

  // The background worker names the most recently opened Re:ANIME tab the
  // presence owner. When that tab closes or navigates away, the worker tells
  // the next newest tab to take over immediately — no waiting for the next
  // 2-second heartbeat.
  chrome.runtime.onMessage.addListener((msg) => {
    if (msg && msg.type === 'REANIME_FORCE_PUSH') pushActivity(true);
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
  // blocked by Chrome's Local Network Access policy); the sendBeacon is only
  // a fallback for when messaging is unavailable.
  window.addEventListener('beforeunload', () => {
    const clear = JSON.stringify({ clear: true, plugin: 'reanime' });
    try {
      chrome.runtime.sendMessage({ type: 'REANIME_POST_ACTIVITY', body: clear });
    } catch (_) {
      // text/plain is a CORS-safelisted type, so the beacon needs no preflight.
      try {
        navigator.sendBeacon(BRIDGE_URL, new Blob([clear], { type: 'text/plain' }));
      } catch (_) {}
    }
  });

  /* ── Main loop ──────────────────────────────────────────── */

  setInterval(() => {
    const video = findVideoElement(document);
    if (video) bindVideo(video);
    pushActivity(false);
  }, TICK_MS);

  // When the user switches back to this Re:ANIME tab, reclaim presence ownership.
  function notifyActive() {
    if (document.visibilityState !== 'visible') return;
    try {
      chrome.runtime.sendMessage({ type: 'REANIME_TAB_ACTIVE' }, () => { void chrome.runtime.lastError; });
    } catch (_) {}
    pushActivity(true);
  }
  document.addEventListener('visibilitychange', notifyActive);
  window.addEventListener('focus', notifyActive);

  bindVideo(findVideoElement(document));
  pushActivity(true);
  notifyActive();
})();
