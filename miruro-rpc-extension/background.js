/**
 * Miruro Discord Rich Presence — Background relay + tab arbitration.
 *
 * Chrome's Local Network Access policy blocks fetches made from public
 * pages (https://miruro.cx) to http://127.0.0.1 unless the user granted the
 * site a special permission — the request fails before it even reaches the
 * network. Requests whose initiator is the extension itself (like the ones
 * made from this service worker) are local-to-local and are never blocked,
 * so the content script hands the payload to this worker instead of
 * fetching directly.
 *
 * Multiple Miruro tabs are common, and each tab has its own 2-second
 * heartbeat. Letting every tab POST would make Discord flip between them.
 * The "owner" is the Miruro tab the user most recently opened or focused:
 * only its activity is relayed. A newly opened Miruro tab becomes owner,
 * and switching back to an existing Miruro tab reclaims ownership when it
 * becomes visible/focused. Owner state is kept in session storage so it
 * survives MV3 service-worker sleep.
 */
const BRIDGE_URL = 'http://127.0.0.1:3721/activity';
const MIRURO_URL_PATTERNS = [
  '*://*.miruro.tv/*',
  '*://*.miruro.cx/*',
  '*://*.miruro.online/*',
  '*://*.miruro.to/*',
  '*://*.miruro.bz/*'
];
const OWNER_KEY = 'ownerTabId';

async function liveMiruroTabs() {
  try {
    return await chrome.tabs.query({ url: MIRURO_URL_PATTERNS });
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
      headers: { 'Content-Type': 'application/json' },
      body,
    });
    return !!res.ok;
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
  const tabs = await liveMiruroTabs();
  if (!tabs.some((t) => t.id === tabId)) return;
  await setOwnerTabId(tabId);
  try {
    await chrome.tabs.sendMessage(tabId, { type: 'MIRURO_FORCE_PUSH' });
  } catch (_) {
    // The tab will push on its next heartbeat anyway.
  }
}

chrome.runtime.onMessage.addListener((msg, sender, sendResponse) => {
  if (!msg || typeof msg.type !== 'string') return false;
  const tabId = sender && sender.tab ? sender.tab.id : null;

  if (msg.type === 'MIRURO_TAB_ACTIVE' && tabId !== null) {
    // A Miruro tab reports it became visible/focused. Only promote it if it is
    // actually the active tab right now (guards against spurious focus/visibility
    // events from background tabs, which would steal presence).
    (async () => {
      try {
        const tab = await chrome.tabs.get(tabId);
        const tabs = await liveMiruroTabs();
        if (tab && tab.active && tabs.some((t) => t.id === tabId)) {
          await promoteTab(tabId);
        }
      } catch (_) {}
    })().finally(() => {
      try { sendResponse({ ok: true }); } catch (_) {}
    });
    return true;
  }

  if (msg.type !== 'MIRURO_POST_ACTIVITY' || typeof msg.body !== 'string') return false;
  (async () => {
    if (tabId !== null) {
      const tabs = await liveMiruroTabs();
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
        // The owner is closing or leaving Miruro. If another Miruro tab is
        // still open, hand over to the newest remaining tab instead of
        // dropping (and later restoring) the presence.
        const others = tabs.filter((t) => t.id !== tabId);
        if (others.length > 0) {
          const next = newestTabId(others);
          await setOwnerTabId(next);
          try {
            await chrome.tabs.sendMessage(next, { type: 'MIRURO_FORCE_PUSH' });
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
    const tabs = await liveMiruroTabs();
    if (tabs.some((t) => t.id === activeInfo.tabId)) {
      await promoteTab(activeInfo.tabId);
    }
  } catch (_) {}
});

chrome.tabs.onRemoved.addListener(async (removedTabId) => {
  const remaining = await liveMiruroTabs();
  if (remaining.length === 0) {
    try { await chrome.storage.session.remove(OWNER_KEY); } catch (_) {}
    await postToBridge(JSON.stringify({ clear: true, plugin: 'miruro' }));
    return;
  }
  const owner = await getOwnerTabId(remaining.concat([{ id: removedTabId }]));
  if (owner === removedTabId) {
    const next = newestTabId(remaining);
    await setOwnerTabId(next);
    try {
      await chrome.tabs.sendMessage(next, { type: 'MIRURO_FORCE_PUSH' });
    } catch (_) {}
  }
});
