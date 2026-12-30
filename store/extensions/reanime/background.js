/**
 * Re:ANIME Discord Rich Presence — Background relay + tab arbitration.
 *
 * Chrome's Local Network Access policy blocks fetches made from public
 * pages (https://reanime.cz) to http://127.0.0.1 unless the user granted the
 * site a special permission — the request fails before it even reaches the
 * network. Requests whose initiator is the extension itself (like the ones
 * made from this service worker) are local-to-local and are never blocked,
 * so the content script hands the payload to this worker instead of
 * fetching directly.
 *
 * Multiple Re:ANIME tabs are common, and each tab has its own 2-second
 * heartbeat. Letting every tab POST would make Discord flip between them.
 * The "owner" is the Re:ANIME tab the user most recently opened or focused:
 * only its activity is relayed. A newly opened Re:ANIME tab becomes owner,
 * and switching back to an existing Re:ANIME tab reclaims ownership when it
 * becomes visible/focused. Owner state is kept in session storage so it
 * survives MV3 service-worker sleep.
 *
 * The worker is also the extension's link to the Tadaima dashboard:
 *   - Left-clicking the toolbar icon opens (or focuses) the dashboard at
 *     http://127.0.0.1:3721/.
 *   - It registers itself with the host (`/api/extension/register`) so the
 *     dashboard can show whether this extension is loaded in the browser.
 *   - The host's replies carry the extension's store state (`self`), which
 *     drives enable/disable and self-removal: when the extension was
 *     installed through the dashboard and is later removed there, the
 *     tombstone flag makes this worker uninstall itself cleanly. An
 *     extension that was never installed through the dashboard (loaded
 *     unpacked by hand) is left completely alone.
 *   - The dashboard (served from 127.0.0.1) may message the extension via
 *     externally_connectable to open chrome://extensions for it.
 */
const BRIDGE_BASE = 'http://127.0.0.1:3721';
const BRIDGE_URL = BRIDGE_BASE + '/activity';
const REANIME_URL_PATTERNS = [
  '*://*.reanime.cz/*',
  '*://*.reanime.bz/*',
  '*://*.reanime.wtf/*',
  '*://*.reanime.to/*',
  '*://*.reindex.to/*'
];
const OWNER_KEY = 'ownerTabId';

/* ── Dashboard / store integration (Tadaima v1.1.0) ───────── */

// True when this extension was installed through the Tadaima dashboard
// (downloaded into the host's extensions folder). Only then does the host
// manage enable/disable and removal for us.
let managedByHost = false;
let presenceEnabled = true; // last known host-side enabled state
let selfRemoved = false; // host says this extension was deleted — uninstall

async function applySelf(self) {
  if (!self || selfRemoved) return;
  if (self.uninstall) {
    selfRemoved = true;
    // Leave Discord clean, then remove ourselves from the browser.
    await postToBridge(JSON.stringify({ clear: true, plugin: 'reanime' }));
    try {
      await chrome.management.uninstallSelf({ showConfirmDialog: false });
    } catch (_) {}
    return;
  }
  managedByHost = !!self.managed;
  if (self.managed && typeof self.enabled === 'boolean') {
    presenceEnabled = self.enabled;
  }
}

function relayBlocked() {
  return selfRemoved || (managedByHost && !presenceEnabled);
}

// Tell the host which extension (id) is talking to it, so the dashboard can
// show "loaded in browser" and reach us back through the store protocol.
let lastRegisterAt = 0;
async function registerWithHost() {
  if (selfRemoved) return;
  const now = Date.now();
  if (now - lastRegisterAt < 45000) return; // throttle: the SW runs this on every wake
  lastRegisterAt = now;
  try {
    const manifest = chrome.runtime.getManifest();
    const res = await fetch(BRIDGE_BASE + '/api/extension/register', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        id: 'reanime',
        name: manifest.name,
        version: manifest.version,
        extension_id: chrome.runtime.id
      })
    });
    if (res.ok) {
      const data = await res.json().catch(() => null);
      await applySelf(data && data.self);
    }
  } catch (_) {
    // Host not running — retry on the next wake-up or alarm.
  }
}

async function checkSelf() {
  if (selfRemoved) return;
  try {
    const res = await fetch(BRIDGE_BASE + '/api/extension/self?id=reanime');
    if (res.ok) {
      const data = await res.json().catch(() => null);
      await applySelf(data && data.self);
    }
  } catch (_) {}
}

chrome.alarms.onAlarm.addListener((alarm) => {
  if (alarm.name === 'tadaima-self') {
    checkSelf();
    registerWithHost();
  }
});
chrome.alarms.create('tadaima-self', { periodInMinutes: 1 });

// Left-click on the toolbar icon: open the dashboard (or focus its tab).
async function openDashboard() {
  const tabs = await chrome.tabs.query({ url: 'http://127.0.0.1/*' });
  const existing = tabs.find((t) => t.url && t.url.startsWith(BRIDGE_BASE + '/'));
  if (existing) {
    try {
      if (!existing.active) await chrome.tabs.update(existing.id, { active: true });
      if (typeof existing.windowId === 'number') {
        await chrome.windows.update(existing.windowId, { focused: true });
      }
      return;
    } catch (_) {}
  }
  try {
    await chrome.tabs.create({ url: BRIDGE_BASE + '/' });
  } catch (_) {}
}
chrome.action.onClicked.addListener(openDashboard);

// The dashboard is served from 127.0.0.1 and allowed to talk to us through
// externally_connectable — mainly to open chrome://extensions (which a web
// page cannot navigate to on its own) right after a store install.
chrome.runtime.onMessageExternal.addListener((msg, sender, sendResponse) => {
  if (!msg || typeof msg.type !== 'string') return false;
  if (msg.type === 'TADAIMA_PING') {
    const manifest = chrome.runtime.getManifest();
    sendResponse({ ok: true, id: 'reanime', version: manifest.version });
    return false;
  }
  if (msg.type === 'TADAIMA_OPEN_EXTENSIONS') {
    chrome.tabs.create({ url: 'chrome://extensions' });
    sendResponse({ ok: true });
    return false;
  }
  return false; // unknown senders are ignored
});

registerWithHost(); // runs on every service-worker wake

/* ── Tab arbitration + activity relay ───────────────────── */

async function liveReanimeTabs() {
  try {
    return await chrome.tabs.query({ url: REANIME_URL_PATTERNS });
  } catch (_) {
    return [];
  }
}

function newestTabId(tabs) {
  let newest = -1;
  for (const tab of tabs) {
    if (tab.id > newest) newest = tab.id;
  }
  return newest;
}

async function getOwnerTabId(tabs) {
  try {
    const stored = await chrome.storage.session.get(OWNER_KEY);
    const owner = stored[OWNER_KEY];
    if (typeof owner === 'number' && tabs.some((t) => t.id === owner)) return owner;
  } catch (_) {}
  return newestTabId(tabs);
}

async function setOwnerTabId(tabId) {
  try {
    await chrome.storage.session.set({ [OWNER_KEY]: tabId });
  } catch (_) {}
}

async function postToBridge(body) {
  try {
    const res = await fetch(BRIDGE_URL, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-Tadaima-Plugin': 'reanime' },
      body
    });
    const data = await res.json().catch(() => null);
    if (data && data.ext) applySelf(data.ext); // instant enable/disable/removal pickup
    return !!(res.ok && data && data.ok);
  } catch (_) {
    return false;
  }
}

function parseClear(body) {
  try {
    return !!JSON.parse(body).clear;
  } catch (_) {
    return false;
  }
}

async function promoteTab(tabId) {
  const tabs = await liveReanimeTabs();
  if (!tabs.some((t) => t.id === tabId)) return;
  await setOwnerTabId(tabId);
  try {
    await chrome.tabs.sendMessage(tabId, { type: 'REANIME_FORCE_PUSH' });
  } catch (_) {
    // The tab will push on its next heartbeat anyway.
  }
}

chrome.runtime.onMessage.addListener((msg, sender, sendResponse) => {
  if (!msg || typeof msg.type !== 'string') return false;
  const tabId = sender && sender.tab ? sender.tab.id : null;

  if (msg.type === 'REANIME_TAB_ACTIVE' && tabId !== null) {
    // A Re:ANIME tab reports it became visible/focused. Only promote it if it
    // is actually the active tab right now (guards against spurious
    // focus/visibility events from background tabs, which would steal presence).
    (async () => {
      try {
        const tab = await chrome.tabs.get(tabId);
        const tabs = await liveReanimeTabs();
        if (tab && tab.active && tabs.some((t) => t.id === tabId)) {
          await promoteTab(tabId);
        }
      } catch (_) {}
    })().finally(() => {
      try { sendResponse({ ok: true }); } catch (_) {}
    });
    return true;
  }

  if (msg.type !== 'REANIME_POST_ACTIVITY' || typeof msg.body !== 'string') return false;
  (async () => {
    if (relayBlocked()) {
      // Presence disabled or extension removed via the dashboard — the host
      // is the source of truth; stay quiet until told otherwise.
      sendResponse({ ok: true, ignored: true });
      return;
    }
    if (tabId !== null) {
      const tabs = await liveReanimeTabs();
      let owner = await getOwnerTabId(tabs);
      if (owner === -1) {
        owner = tabId;
        await setOwnerTabId(tabId);
      }
      if (owner !== tabId) {
        // A non-owner tab's heartbeat must never steal the presence.
        sendResponse({ ok: true, ignored: true });
        return;
      }
      if (parseClear(msg.body)) {
        // The owner is closing or leaving Re:ANIME. If another Re:ANIME tab
        // is still open, hand over to the newest remaining tab instead of
        // dropping (and later restoring) the presence.
        const others = tabs.filter((t) => t.id !== tabId);
        if (others.length > 0) {
          const next = newestTabId(others);
          await setOwnerTabId(next);
          try {
            await chrome.tabs.sendMessage(next, { type: 'REANIME_FORCE_PUSH' });
          } catch (_) {}
          sendResponse({ ok: true, ignored: true });
          return;
        }
      }
    }
    sendResponse({ ok: await postToBridge(msg.body) });
  })();
  return true; // keep the channel open for the async sendResponse
});

chrome.tabs.onActivated.addListener(async (activeInfo) => {
  try {
    const tabs = await liveReanimeTabs();
    if (tabs.some((t) => t.id === activeInfo.tabId)) {
      await promoteTab(activeInfo.tabId);
    }
  } catch (_) {}
});

chrome.tabs.onRemoved.addListener(async (removedTabId) => {
  const remaining = await liveReanimeTabs();
  if (remaining.length === 0) {
    try { await chrome.storage.session.remove(OWNER_KEY); } catch (_) {}
    await postToBridge(JSON.stringify({ clear: true, plugin: 'reanime' }));
    return;
  }
  const owner = await getOwnerTabId(remaining.concat([{ id: removedTabId }]));
  if (owner === removedTabId) {
    const next = newestTabId(remaining);
    await setOwnerTabId(next);
    try {
      await chrome.tabs.sendMessage(next, { type: 'REANIME_FORCE_PUSH' });
    } catch (_) {}
  }
});
