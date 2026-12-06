const DEFAULT_EXTENSIONS = "*";
const altPressedTabs = new Set();
const capturingDownloads = new Set();
const acceptedDownloads = new Set();
const requestHeadersByURL = new Map();
const REQUEST_HEADER_CACHE_TTL_MS = 15_000;
const MAX_CACHED_REQUEST_URLS = 512;
const FORWARDED_REQUEST_HEADERS = new Set(["cookie", "referer", "authorization", "user-agent"]);
const DNR_RULE_ID = 1;
const DNR_EXTENSIONS = [
  "zip","rar","7z","tar","gz","bz2","xz","exe","msi","msix","appx","iso",
  "dmg","pkg","torrent","mp4","m4v","mkv","mov","avi","webm","m3u8","mpd",
  "mp3","m4a","aac","flac","wav","ogg","pdf","apk","deb","rpm",
];
const tabMediaURLs = new Map();

function splitStoredList(value) {
  return String(value || "")
    .split(/[,\s]+/)
    .map((item) => item.trim().toLowerCase())
    .filter(Boolean);
}

async function updateSplixoDNRRules() {
  let ready = false;
  let ethifyURL = "";
  try {
    const stored = await chrome.storage.local.get({ ethifyURL: "" });
    ethifyURL = typeof stored.ethifyURL === "string" ? stored.ethifyURL : "";
    if (ethifyURL) ready = await ethifyIsReady(ethifyURL);
  } catch {}

  const removeRuleIds = ready ? [] : [DNR_RULE_ID];
  const addRules = [];
  if (ready) {
    const settings = await chrome.storage.local.get({
      enabled: true,
      extensions: "*",
      excludedSites: "",
    });
    if (!settings.enabled) ready = false;
    if (ready) {
      const allowed = splitStoredList(settings.extensions);
      const excludedSites = splitStoredList(settings.excludedSites)
        .map((site) => site.replace(/^\*\./, ""));
      const catchAll = allowed.includes("*") || allowed.length === 0;
      const types = catchAll
        ? DNR_EXTENSIONS
        : allowed.filter((value) => DNR_EXTENSIONS.includes(value) && !value.startsWith("!"));
      if (types.length > 0) {
        const base = chrome.runtime.getURL("handoff.html");
        addRules.push({
          id: DNR_RULE_ID,
          priority: 1,
          action: {
            type: "redirect",
            redirect: { regexSubstitution: `${base}?url=\\0` },
          },
          condition: {
            regexFilter: `^https?://[^?#]+\\.(${types.join("|")})(?:[?#]|$)`,
            resourceTypes: ["main_frame", "sub_frame", "other"],
            excludedInitiatorDomains: excludedSites,
          },
        });
      }
    }
  }
  await chrome.declarativeNetRequest.updateDynamicRules({
    removeRuleIds: removeRuleIds.length > 0 ? removeRuleIds : [DNR_RULE_ID],
    addRules,
  });
  return ready;
}

function pruneRequestHeaderCache(now = Date.now()) {
  for (const [url, cached] of requestHeadersByURL) {
    if (cached.expiresAt <= now) requestHeadersByURL.delete(url);
  }
  while (requestHeadersByURL.size > MAX_CACHED_REQUEST_URLS) {
    requestHeadersByURL.delete(requestHeadersByURL.keys().next().value);
  }
}

function cacheOutgoingHeaders(details) {
  const headers = {};
  for (const header of details.requestHeaders || []) {
    const name = header.name.toLowerCase();
    if (!FORWARDED_REQUEST_HEADERS.has(name) || typeof header.value !== "string") continue;
    headers[name] = name === "cookie" && headers[name]
      ? `${headers[name]}; ${header.value}`
      : header.value;
  }
  const now = Date.now();
  requestHeadersByURL.set(details.url, {
    headers,
    expiresAt: now + REQUEST_HEADER_CACHE_TTL_MS,
  });
  pruneRequestHeaderCache(now);
}

function cachedRequestHeaders(url) {
  const cached = requestHeadersByURL.get(url);
  if (!cached) return {};
  if (cached.expiresAt <= Date.now()) {
    requestHeadersByURL.delete(url);
    return {};
  }
  return { ...cached.headers };
}

chrome.webRequest.onBeforeSendHeaders.addListener(
  cacheOutgoingHeaders,
  { urls: ["http://*/*", "https://*/*"] },
  ["requestHeaders", "extraHeaders"],
);

async function setResult(message, failed = false) {
  await chrome.storage.local.set({ lastResult: message });
  await chrome.action.setBadgeText({ text: failed ? "!" : "" });
  if (failed) await chrome.action.setBadgeBackgroundColor({ color: "#b94c43" });
}

function extensionOf(value) {
  const name = value.split(/[?#]/, 1)[0].split(/[\\/]/).pop() || "";
  const index = name.lastIndexOf(".");
  return index < 0 ? "" : name.slice(index + 1).toLowerCase();
}

async function captureEnabledFor(value) {
  const settings = await chrome.storage.local.get({
    enabled: true,
    extensions: DEFAULT_EXTENSIONS,
  });
  if (!settings.enabled) return false;
  const allowed = settings.extensions
    .split(/[,\s]+/)
    .map((extension) => extension.replace(/^\./, "").toLowerCase())
    .filter(Boolean);
  const extension = extensionOf(value);
  return !extension || allowed.includes("*") || allowed.includes(extension);
}

async function ethifyIsReady(ethifyURL) {
  const response = await fetch(`${ethifyURL}/api/browser-integration`);
  if (!response.ok) return false;
  const status = await response.json();
  const allowedExtensionIDs = Array.isArray(status.extensionIds)
    ? status.extensionIds
    : [status.extensionId];
  return status.supported === true &&
    status.registered === true &&
    allowedExtensionIDs.includes(chrome.runtime.id);
}

async function ensureEthify() {
  let hostResult;
  try {
    hostResult = await chrome.runtime.sendNativeMessage("com.ethify.native_host", {
      action: "ensure-running",
      extensionId: chrome.runtime.id,
    });
  } catch (error) {
    const detail = error instanceof Error ? error.message : String(error);
    throw new Error(`Splixo Native Messaging host unavailable: ${detail}`);
  }
  if (!hostResult?.ok) {
    throw new Error(hostResult?.error || "Could not start Splixo");
  }
  const ethifyURL = hostResult.url;
  if (typeof ethifyURL !== "string" || !/^http:\/\/127\.0\.0\.1:\d+$/.test(ethifyURL)) {
    throw new Error("Splixo Native Messaging host returned an invalid service URL");
  }
  await chrome.storage.local.set({ ethifyURL });
  for (let attempt = 0; attempt < 30; attempt++) {
    try {
      if (await ethifyIsReady(ethifyURL)) {
        await updateSplixoDNRRules();
        return ethifyURL;
      }
    } catch {
      // The service may still be starting.
    }
    await new Promise((resolve) => setTimeout(resolve, 200));
  }
  await updateSplixoDNRRules();
  throw new Error("Splixo did not become ready; open Network / Diagnostics and register this extension ID");
}

async function browserHeaders(url, referer = "") {
  const headers = cachedRequestHeaders(url);
  if (!Object.prototype.hasOwnProperty.call(headers, "cookie")) {
    const cookies = await chrome.cookies.getAll({ url });
    const cookie = cookies.map(({ name, value }) => `${name}=${value}`).join("; ");
    if (cookie) headers.cookie = cookie;
  }
  if (!Object.prototype.hasOwnProperty.call(headers, "user-agent")) {
    headers["user-agent"] = navigator.userAgent;
  }
  if (!Object.prototype.hasOwnProperty.call(headers, "referer") && referer) {
    headers.referer = referer;
  }
  return headers;
}

function browserFilename(path) {
  return typeof path === "string" ? path.split(/[\\/]/).pop() || "" : "";
}

async function captureDownload(item, allowPending = false) {
  if (!item.url || !/^https?:\/\//i.test(item.url) ||
      (!allowPending && item.state !== "in_progress") ||
      acceptedDownloads.has(item.id)) return;
  if (capturingDownloads.has(item.id)) return;
  if (altPressedTabs.has(item.tabId) || !(await captureEnabledFor(item.filename || item.url))) return;
  capturingDownloads.add(item.id);
  try {
    const [latest] = await chrome.downloads.search({ id: item.id });
    const current = latest || item;
    const accepted = await forwardToEthify(
      current.finalUrl || current.url || item.url,
      current.referrer || item.referrer,
      current,
    );
    if (accepted) acceptedDownloads.add(item.id);
  } finally {
    capturingDownloads.delete(item.id);
  }
}

async function forwardToEthify(url, referer = "", browserItem, requestedFilename = "") {
  let acceptedDownloadID = "";
  let browserWasCanceled = false;
  try {
    const parsedURL = new URL(url);
    const isMagnet = parsedURL.protocol === "magnet:";
    if ((!isMagnet && !["http:", "https:"].includes(parsedURL.protocol)) ||
        (!isMagnet && (parsedURL.username || parsedURL.password))) {
      throw new Error("Splixo can only capture HTTP or HTTPS download links");
    }
    url = parsedURL.href;
    const ethifyURL = await ensureEthify();
    const networksResponse = await fetch(`${ethifyURL}/api/download-networks`);
    if (!networksResponse.ok) throw new Error("Splixo could not read active adapters");
    const networks = await networksResponse.json();
    const interfaceIndices = networks.map((network) => network.interfaceIndex);
    if (interfaceIndices.length < 1) throw new Error("Connect at least one active adapter");

    const isTorrent = isMagnet || /\.torrent(?:$|[?#])/i.test(url) ||
      /\.torrent$/i.test(requestedFilename || browserItem?.filename || "");
    const filename = browserFilename(requestedFilename || browserItem?.filename);
    const headers = isMagnet ? {} : await browserHeaders(url, referer);
    const size = Number.isFinite(browserItem?.totalBytes) && browserItem.totalBytes > 0
      ? Math.floor(browserItem.totalBytes)
      : 0;
    const response = await fetch(`${ethifyURL}/api/${isTorrent ? "torrents" : "downloads"}`, {
      method: "POST",
      headers: { "Content-Type": "text/plain" },
      body: JSON.stringify(isTorrent
        ? { source: url, interfaceIndices, headers }
        : { url, interfaceIndices, headers, size, ...(filename ? { filename } : {}) }),
    });
    let result = await response.json().catch(() => ({}));
    if (!response.ok && response.status === 409 && Array.isArray(result.duplicates)) {
      const pendingResponse = await fetch(`${ethifyURL}/api/browser-downloads/pending`, {
        method: "POST",
        headers: { "Content-Type": "text/plain" },
        body: JSON.stringify({ kind: isTorrent ? "torrent" : "download", url, filename, size, headers }),
      });
      const pendingResult = await pendingResponse.json().catch(() => ({}));
      if (!pendingResponse.ok) {
        throw new Error(pendingResult.error || "Splixo could not queue the duplicate decision");
      }
      result = { duplicatePending: true, name: filename || result.duplicates[0]?.name };
    } else if (!response.ok) {
      throw new Error(result.error || "Splixo could not capture this download");
    }
    if (!result.duplicatePending && (typeof result.id !== "string" || !result.id)) {
      throw new Error("Splixo accepted the request without returning a transfer ID");
    }

    acceptedDownloadID = result.id || "";
    let downloadAccepted = true;
    let historyWarning = "";
    if (browserItem) {
      const [current] = await chrome.downloads.search({ id: browserItem.id });
      if (current?.state === "in_progress") {
        try {
          await chrome.downloads.cancel(browserItem.id);
          browserWasCanceled = true;
        } catch (error) {
          if (acceptedDownloadID && !isTorrent) await cancelEthifyDownload(acceptedDownloadID, ethifyURL);
          throw error;
        }
        try {
          const erased = await chrome.downloads.erase({ id: browserItem.id });
          const eraseSucceeded = erased.includes(browserItem.id);
          await chrome.storage.local.set({ lastEraseSucceeded: eraseSucceeded });
          if (!eraseSucceeded) {
            historyWarning = "Brave's canceled history entry may still be visible.";
          }
        } catch (error) {
          const detail = error instanceof Error ? error.message : String(error);
          await chrome.storage.local.set({ lastEraseSucceeded: false, lastEraseError: detail });
          historyWarning = `Brave kept the canceled download in history: ${detail}`;
        }
      }
    }
    await reportConnection(ethifyURL);
    const captured = result.duplicatePending
      ? `Duplicate detected: ${result.name || "browser download"}. Choose an action in Splixo.`
      : `Captured ${result.name || (isTorrent ? "torrent" : "browser download")} in Splixo.`;
    await setResult(browserWasCanceled
      ? `${captured} ${historyWarning || "Removed the canceled Brave history entry."}`
      : captured);
    return downloadAccepted;
  } catch (error) {
    const message = error instanceof Error ? error.message : "Could not capture browser download";
    await setResult(browserWasCanceled
      ? `${message}; Brave's download was canceled after Splixo accepted it`
      : browserItem
        ? `${message}; the original browser download continues`
        : message, true);
    return false;
  }
}

async function cancelEthifyDownload(id, ethifyURL) {
  const response = await fetch(`${ethifyURL}/api/downloads/cancel`, {
    method: "POST",
    headers: { "Content-Type": "text/plain" },
    body: JSON.stringify({ id }),
  });
  if (!response.ok && response.status !== 409) {
    throw new Error("Could not stop the temporary Splixo download");
  }
  for (let attempt = 0; attempt < 20; attempt++) {
    const downloadsResponse = await fetch(`${ethifyURL}/api/downloads`);
    if (!downloadsResponse.ok) throw new Error("Could not read Splixo download status");
    const downloads = await downloadsResponse.json();
    const task = downloads.find((download) => download.id === id);
    if (!task || task.state === "completed" || task.state === "cancelled") return;
    if (task.state === "paused" || task.state === "failed") {
      const discardResponse = await fetch(`${ethifyURL}/api/downloads/discard`, {
        method: "POST",
        headers: { "Content-Type": "text/plain" },
        body: JSON.stringify({ id }),
      });
      if (!discardResponse.ok) throw new Error("Could not discard the temporary Splixo download");
      return;
    }
    await new Promise((resolve) => setTimeout(resolve, 100));
  }
  throw new Error("Splixo did not stop the temporary download");
}

async function reportConnection(ethifyURL) {
  try {
    if (!ethifyURL) {
      const stored = await chrome.storage.local.get({ ethifyURL: "" });
      ethifyURL = typeof stored.ethifyURL === "string" ? stored.ethifyURL : "";
    }
    if (!ethifyURL) {
      await updateSplixoDNRRules();
      await setResult("Splixo is not running.", true);
      return;
    }
    const baseURL = ethifyURL;
    const response = await fetch(`${baseURL}/api/browser-integration/heartbeat`, {
      method: "POST",
      headers: { "Content-Type": "text/plain" },
      body: JSON.stringify({ extensionId: chrome.runtime.id }),
    });
    if (!response.ok) throw new Error(`Splixo rejected the extension heartbeat (${response.status})`);
    await updateSplixoDNRRules();
    await setResult(`Connected to Splixo at ${new URL(baseURL).host}`);
  } catch (error) {
    const detail = error instanceof Error ? error.message : String(error);
    await setResult(detail, true);
  }
}

chrome.runtime.onMessage.addListener((message, sender) => {
  if (sender.id !== chrome.runtime.id || !Number.isInteger(sender.tab?.id)) return;
  if (message?.type === "ethify-alt-state") {
    if (message.pressed) altPressedTabs.add(sender.tab.id);
    else altPressedTabs.delete(sender.tab.id);
  } else if (message?.type === "ethify-link-download" &&
      typeof message.url === "string" && typeof message.referer === "string") {
    void forwardToEthify(message.url, message.referer, undefined, message.filename);
  } else if (message?.type === "ethify-media-download" && typeof message.url === "string") {
    void forwardToEthify(message.url, message.referer || "");
  } else if (message?.type === "ethify-magnet" && typeof message.url === "string") {
    void forwardToEthify(message.url, message.referer || "");
  }
});

chrome.runtime.onMessage.addListener((message, sender, sendResponse) => {
  if (sender.id !== chrome.runtime.id || message?.type !== "ethify-is-ready") return;
  chrome.storage.local.get({ ethifyURL: "" }).then(async (stored) => {
    const url = typeof stored.ethifyURL === "string" ? stored.ethifyURL : "";
    if (!url) {
      sendResponse({ ready: false });
      return;
    }
    const ready = await ethifyIsReady(url).catch(() => false);
    if (ready) await updateSplixoDNRRules();
    sendResponse({ ready });
  }).catch(() => sendResponse({ ready: false }));
  return true;
});

chrome.runtime.onMessage.addListener((message, sender, sendResponse) => {
  if (sender.id !== chrome.runtime.id || typeof message?.url !== "string" ||
      message.type !== "ethify-handoff") return;
  forwardToEthify(message.url, "", undefined).then((accepted) => {
    chrome.storage.local.set({
      lastHandoffAccepted: accepted,
      lastHandoffURL: accepted ? message.url : "",
    });
    sendResponse({ accepted });
  }).catch(() => sendResponse({ accepted: false }));
  return true;
});

chrome.downloads.onCreated.addListener((item) => {
  void captureDownload(item);
});

chrome.downloads.onDeterminingFilename.addListener((item, suggest) => {
  void captureDownload(item, true).catch((error) => {
    const detail = error instanceof Error ? error.message : String(error);
    void setResult(`Could not inspect browser download: ${detail}`, true);
  });
  suggest();
});

chrome.downloads.onChanged.addListener((delta) => {
  if (delta.state?.current !== "in_progress" && !delta.url?.current) return;
  void chrome.downloads.search({ id: delta.id })
    .then(([item]) => item && captureDownload(item))
    .catch((error) => {
      const detail = error instanceof Error ? error.message : String(error);
      void setResult(`Could not inspect browser download: ${detail}`, true);
    });
});

chrome.runtime.onInstalled.addListener(() => {
  chrome.alarms.create("ethify-browser-status", { periodInMinutes: 0.5 });
  void reportConnection();
});

chrome.runtime.onStartup.addListener(() => {
  chrome.alarms.create("ethify-browser-status", { periodInMinutes: 0.5 });
  void reportConnection();
});

chrome.alarms.onAlarm.addListener((alarm) => {
  if (alarm.name === "ethify-browser-status") void reportConnection();
});

chrome.alarms.create("ethify-browser-status", { periodInMinutes: 0.5 });
void reportConnection();

chrome.tabs.onRemoved.addListener((tabId) => {
  altPressedTabs.delete(tabId);
  tabMediaURLs.delete(tabId);
});

chrome.storage.onChanged.addListener((changes, areaName) => {
  if (areaName !== "local") return;
  if (changes.enabled || changes.extensions || changes.excludedSites) {
    void updateSplixoDNRRules();
  }
});

chrome.webRequest.onBeforeRequest.addListener(
  (details) => {
    if (!/^https?:\/\//i.test(details.url)) return;
    if (!/\.(?:m3u8|mpd|mp4)(?:$|[?#])/i.test(details.url)) return;
    tabMediaURLs.set(details.tabId, details.url);
  },
  { urls: ["http://*/*", "https://*/*"], types: ["xmlhttprequest", "media", "other"] },
);
