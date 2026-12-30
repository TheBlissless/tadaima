/**
 * Tadaima — the universal browser extension's background worker.
 *
 * One extension, many presences (PreMiD-style): the Tadaima host downloads
 * presence scripts (plain content-script code) from the presence store and
 * writes them into this extension's own folder as presences/<id>/presence.js
 * plus a presences/index.json manifest. This worker:
 *
 *   - reads presences/index.json and registers each presence as a dynamic
 *     content script for its hosts (chrome.scripting.registerContentScripts
 *     picks the files up straight from disk — no extension reload needed);
 *   - injects freshly installed presences into tabs that are already open;
 *   - relays presence activities to the local Tadaima host at
 *     http://127.0.0.1:3721/activity (requests whose initiator is the
 *     extension itself are local-to-local and never blocked by Chrome's
 *     Local Network Access policy, unlike page fetches);
 *   - enforces tab arbitration: only the most recently opened/focused
 *     presence tab drives Discord;
 *   - registers itself with the host so the dashboard can show it as
 *     connected, and refreshes presences when the host's revision counter
 *     changes (dashboard pushes an instant refresh through
 *     externally_connectable, and a 1-minute alarm covers the rest).
 */
const BRIDGE_BASE = 'http://127.0.0.1:3721';
const BRIDGE_URL = BRIDGE_BASE + '/activity';
const OWNER_KEY = 'ownerTabId';
const REFRESH_ALARM = 'tadaima-refresh';

/* ── Presence registry ─────────────────────────────────── */

// presences: [{ id, hosts, version }] — only the ENABLED ones, exactly as
// the host wrote them into presences/index.json.
let presences = [];
let lastRev = null;

async function loadPresenceIndex() {
  try {
    const res = await fetch(chrome.runtime.getURL('presences/index.json'), { cache: 'no-store' });
    if (!res.ok) return null;
    const data = await res.json();
    return Array.isArray(data.presences) ? data.presences : null;
  } catch (_) {
    return null; // not a host-managed install (or no presences yet)
  }
}

function hostPatterns(hosts) {
  const patterns = [];
  for (const h of hosts || []) {
    if (!h) continue;
    patterns.push(`*://${h}/*`, `*://*.${h}/*`);
  }
  return patterns;
}

function scriptId(id) {
  return 'tadaima-p-' + id;
}

async function registerPresenceScripts() {
  const index = await loadPresenceIndex();
  if (index === null) return; // nothing to do (extension not host-managed yet)
  presences = index;

  let registered = [];
  try {
    registered = await chrome.scripting.getRegisteredContentScripts();
  } catch (_) {}
  const mine = registered.filter((s) => s.id && s.id.startsWith('tadaima-p-'));

  // Remove scripts for presences that disappeared (uninstalled/disabled).
  const wanted = new Set(presences.map((p) => scriptId(p.id)));
  for (const s of mine) {
    if (!wanted.has(s.id)) {
      try { await chrome.scripting.unregisterContentScripts({ ids: [s.id] }); } catch (_) {}
    }
  }

  // (Re-)register every current presence. Re-registering an unchanged
  // script is cheap and picks up updated files from disk.
  for (const p of presences) {
    const id = scriptId(p.id);
    try { await chrome.scripting.unregisterContentScripts({ ids: [id] }); } catch (_) {}
    try {
      await chrome.scripting.registerContentScripts([{
        id,
        matches: hostPatterns(p.hosts),
        js: [`presences/${p.id}/presence.js`],
        runAt: 'document_idle'
      }]);
    } catch (e) {
      console.warn('[Tadaima] could not register presence ' + p.id + ': ' + (e && e.message));
    }
  }

  // Stop any orphaned heartbeats in open tabs for presences that vanished.
  await stopStaleTabs();
  // Immediately inject into tabs that are already on a matching site.
  await injectIntoOpenTabs();
}

// Tell presence scripts in open tabs to stop when their presence is gone.
async function stopStaleTabs() {
  const ids = new Set(presences.map((p) => p.id));
  try {
    const results = await chrome.scripting.executeScript({
      target: { allFrames: false },
      func: (known) => {
        for (const key of Object.keys(window)) {
          if (key.startsWith('__TADAIMA_PRESENCE_')) {
            const id = key.replace('__TADAIMA_PRESENCE_', '').toLowerCase();
            if (!known.includes(id)) window[key] = 'stopped';
          }
        }
      },
      args: [[...ids]]
    });
    void results;
  } catch (_) {
    // executeScript with no target needs an active tab — best effort only;
    // presence scripts also stop themselves when the extension reloads.
  }
}

// After installing/updating a presence, tabs already on a matching site
// don't get the (re)registered script until their next navigation — inject
// it directly.
async function injectIntoOpenTabs() {
  for (const p of presences) {
    const patterns = hostPatterns(p.hosts);
    let tabs = [];
    try {
      tabs = await chrome.tabs.query({ url: patterns });
    } catch (_) {}
    for (const tab of tabs) {
      if (tab.id === undefined) continue;
      try {
        await chrome.scripting.executeScript({
          target: { tabId: tab.id },
          files: [`presences/${p.id}/presence.js`]
        });
      } catch (_) {}
    }
  }
}

/* ── Host connection / revision ─────────────────────────── */

async function checkRevision() {
  try {
    const res = await fetch(BRIDGE_BASE + '/api/extension/state', { cache: 'no-store' });
    if (!res.ok) return;
    const data = await res.json();
    const rev = data.rev;
    if (typeof rev === 'number' && rev !== lastRev) {
      lastRev = rev;
      await registerPresenceScripts();
    }
  } catch (_) {}
}

async function registerWithHost() {
  try {
    const manifest = chrome.runtime.getManifest();
    const res = await fetch(BRIDGE_BASE + '/api/extension/register', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        id: 'tadaima',
        name: manifest.name,
        version: manifest.version,
        extension_id: chrome.runtime.id
      })
    });
    if (res.ok) {
      const data = await res.json().catch(() => null);
      if (data && typeof data.rev === 'number' && data.rev !== lastRev) {
        lastRev = data.rev;
        await registerPresenceScripts();
      }
    }
  } catch (_) {
    // Host not running — the alarm retries.
  }
}

/* ── Activity relay + tab arbitration ───────────────────── */

function enabledPresenceIds() {
  return new Set(presences.map((p) => p.id));
}

function allPresencePatterns() {
  const out = [];
  for (const p of presences) out.push(...hostPatterns(p.hosts));
  return out;
}

async function livePresenceTabs() {
  try {
    return await chrome.tabs.query({ url: allPresencePatterns() });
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

async function postToBridge(body, plugin) {
  try {
    const res = await fetch(BRIDGE_URL, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-Tadaima-Plugin': plugin || '' },
      body
    });
    const data = await res.json().catch(() => null);
    if (data && typeof data.rev === 'number' && data.rev !== lastRev) {
      lastRev = data.rev;
      registerPresenceScripts(); // async on purpose — the relay is not delayed
    }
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

function parsePlugin(body, fallback) {
  try {
    const p = JSON.parse(body).plugin;
    return typeof p === 'string' ? p : fallback;
  } catch (_) {
    return fallback;
  }
}

async function promoteTab(tabId) {
  const tabs = await livePresenceTabs();
  if (!tabs.some((t) => t.id === tabId)) return;
  await setOwnerTabId(tabId);
  try {
    await chrome.tabs.sendMessage(tabId, { type: 'TADAIMA_FORCE_PUSH' });
  } catch (_) {
    // The tab will push on its next heartbeat anyway.
  }
}

chrome.runtime.onMessage.addListener((msg, sender, sendResponse) => {
  if (!msg || typeof msg.type !== 'string') return false;
  const tabId = sender && sender.tab ? sender.tab.id : null;

  if (msg.type === 'TADAIMA_TAB_ACTIVE' && tabId !== null) {
    // A presence tab reports it became visible/focused. Only promote it if
    // it is actually the active tab right now (guards against spurious
    // focus/visibility events from background tabs, which would steal
    // presence).
    (async () => {
      try {
        const tab = await chrome.tabs.get(tabId);
        const tabs = await livePresenceTabs();
        if (tab && tab.active && tabs.some((t) => t.id === tabId)) {
          await promoteTab(tabId);
        }
      } catch (_) {}
    })().finally(() => {
      try { sendResponse({ ok: true }); } catch (_) {}
    });
    return true;
  }

  if (msg.type !== 'TADAIMA_ACTIVITY' || typeof msg.body !== 'string') return false;
  (async () => {
    const plugin = typeof msg.plugin === 'string' ? msg.plugin : '';
    if (!enabledPresenceIds().has(plugin)) {
      // Uninstalled or disabled while its pages were open — tell it to stop.
      sendResponse({ ok: true, ignored: true, stop: true });
      return;
    }
    if (tabId !== null) {
      const tabs = await livePresenceTabs();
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
        // The owner is closing or leaving its site. If another presence tab
        // is still open, hand over to the newest remaining tab instead of
        // dropping (and later restoring) the presence.
        const others = tabs.filter((t) => t.id !== tabId);
        if (others.length > 0) {
          const next = newestTabId(others);
          await setOwnerTabId(next);
          try {
            await chrome.tabs.sendMessage(next, { type: 'TADAIMA_FORCE_PUSH' });
          } catch (_) {}
          sendResponse({ ok: true, ignored: true });
          return;
        }
      }
    }
    sendResponse({ ok: await postToBridge(msg.body, parsePlugin(msg.body, plugin)) });
  })();
  return true; // keep the channel open for the async sendResponse
});

chrome.tabs.onActivated.addListener(async (activeInfo) => {
  try {
    const tabs = await livePresenceTabs();
    if (tabs.some((t) => t.id === activeInfo.tabId)) {
      await promoteTab(activeInfo.tabId);
    }
  } catch (_) {}
});

chrome.tabs.onRemoved.addListener(async (removedTabId) => {
  const remaining = await livePresenceTabs();
  if (remaining.length === 0) {
    try { await chrome.storage.session.remove(OWNER_KEY); } catch (_) {}
    return; // nothing to clear — the last activity already said its goodbye
  }
  const owner = await getOwnerTabId(remaining.concat([{ id: removedTabId }]));
  if (owner === removedTabId) {
    const next = newestTabId(remaining);
    await setOwnerTabId(next);
    try {
      await chrome.tabs.sendMessage(next, { type: 'TADAIMA_FORCE_PUSH' });
    } catch (_) {}
  }
});

/* ── Dashboard integration ──────────────────────────────── */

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
// externally_connectable: instant presence refreshes after installs, and
// opening chrome://extensions (which a web page cannot navigate to).
chrome.runtime.onMessageExternal.addListener((msg, sender, sendResponse) => {
  if (!msg || typeof msg.type !== 'string') return false;
  if (msg.type === 'TADAIMA_PING') {
    const manifest = chrome.runtime.getManifest();
    sendResponse({ ok: true, id: 'tadaima', version: manifest.version });
    return false;
  }
  if (msg.type === 'TADAIMA_OPEN_EXTENSIONS') {
    chrome.tabs.create({ url: 'chrome://extensions' });
    sendResponse({ ok: true });
    return false;
  }
  if (msg.type === 'TADAIMA_REFRESH') {
    registerPresenceScripts().finally(() => {
      try { sendResponse({ ok: true }); } catch (_) {}
    });
    return true; // async response
  }
  return false; // unknown senders are ignored
});

/* ── Boot ──────────────────────────────────────────────── */

chrome.alarms.onAlarm.addListener(async (alarm) => {
  if (alarm.name === REFRESH_ALARM) {
    await checkRevision();
    await registerWithHost();
  }
});
chrome.alarms.create(REFRESH_ALARM, { periodInMinutes: 1 });

registerPresenceScripts();
registerWithHost();
