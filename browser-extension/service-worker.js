const DEFAULT_EXTENSIONS = "*";
const altPressedTabs = new Set();
const capturingDownloads = new Set();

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
    throw new Error(`Ethify Native Messaging host unavailable: ${detail}`);
  }
  if (!hostResult?.ok) {
    throw new Error(hostResult?.error || "Could not start Ethify");
  }
  const ethifyURL = hostResult.url;
  if (typeof ethifyURL !== "string" || !/^http:\/\/127\.0\.0\.1:\d+$/.test(ethifyURL)) {
    throw new Error("Ethify Native Messaging host returned an invalid service URL");
  }
  await chrome.storage.local.set({ ethifyURL });
  for (let attempt = 0; attempt < 30; attempt++) {
    try {
      if (await ethifyIsReady(ethifyURL)) return ethifyURL;
    } catch {
      // The service may still be starting.
    }
    await new Promise((resolve) => setTimeout(resolve, 200));
  }
  throw new Error("Ethify did not become ready; open Network / Diagnostics and register this extension ID");
}

async function browserHeaders(url, referer = "") {
  const cookies = await chrome.cookies.getAll({ url });
  const cookie = cookies.map(({ name, value }) => `${name}=${value}`).join("; ");
  return {
    cookie,
    "user-agent": navigator.userAgent,
    referer,
  };
}

async function captureDownload(item) {
  if (!item.url || !/^https?:\/\//i.test(item.url) || item.state !== "in_progress") return;
  if (capturingDownloads.has(item.id)) return;
  if (altPressedTabs.has(item.tabId) || !(await captureEnabledFor(item.filename || item.url))) return;
  capturingDownloads.add(item.id);
  try {
    const [latest] = await chrome.downloads.search({ id: item.id });
    const current = latest || item;
    await forwardToEthify(current.finalUrl || current.url || item.url, current.referrer || item.referrer, current);
  } finally {
    capturingDownloads.delete(item.id);
  }
}

async function forwardToEthify(url, referer = "", browserItem) {
  let acceptedDownloadID = "";
  try {
    const ethifyURL = await ensureEthify();
    const networksResponse = await fetch(`${ethifyURL}/api/download-networks`);
    if (!networksResponse.ok) throw new Error("Ethify could not read active adapters");
    const networks = await networksResponse.json();
    const interfaceIndices = networks.map((network) => network.interfaceIndex);
    if (interfaceIndices.length < 1) throw new Error("Connect at least one active adapter");

    const isTorrent = /\.torrent(?:$|[?#])/i.test(url) ||
      /\.torrent$/i.test(browserItem?.filename || "");
    const headers = isTorrent ? undefined : await browserHeaders(url, referer);
    const response = await fetch(`${ethifyURL}/api/${isTorrent ? "torrents" : "downloads"}`, {
      method: "POST",
      headers: { "Content-Type": "text/plain" },
      body: JSON.stringify(isTorrent
        ? { source: url, interfaceIndices }
        : { url, interfaceIndices, headers }),
    });
    const result = await response.json().catch(() => ({}));
    if (!response.ok) throw new Error(result.error || "Ethify could not capture this download");

    acceptedDownloadID = result.id || "";
    if (browserItem) {
      const [current] = await chrome.downloads.search({ id: browserItem.id });
      if (current?.state === "in_progress") {
        try {
          await chrome.downloads.cancel(browserItem.id);
        } catch (error) {
          if (acceptedDownloadID && !isTorrent) await cancelEthifyDownload(acceptedDownloadID, ethifyURL);
          throw error;
        }
      }
    }
    await setResult(`Captured ${result.name || (isTorrent ? "torrent" : "browser download")} in Ethify`);
    await reportConnection(ethifyURL);
  } catch (error) {
    const message = error instanceof Error ? error.message : "Could not capture browser download";
    await setResult(`${message}; browser download continues`, true);
  }
}

async function cancelEthifyDownload(id, ethifyURL) {
  const response = await fetch(`${ethifyURL}/api/downloads/cancel`, {
    method: "POST",
    headers: { "Content-Type": "text/plain" },
    body: JSON.stringify({ id }),
  });
  if (!response.ok && response.status !== 409) {
    throw new Error("Could not stop the temporary Ethify download");
  }
  for (let attempt = 0; attempt < 20; attempt++) {
    const downloadsResponse = await fetch(`${ethifyURL}/api/downloads`);
    if (!downloadsResponse.ok) throw new Error("Could not read Ethify download status");
    const downloads = await downloadsResponse.json();
    const task = downloads.find((download) => download.id === id);
    if (!task || task.state === "completed" || task.state === "cancelled") return;
    if (task.state === "paused" || task.state === "failed") {
      const discardResponse = await fetch(`${ethifyURL}/api/downloads/discard`, {
        method: "POST",
        headers: { "Content-Type": "text/plain" },
        body: JSON.stringify({ id }),
      });
      if (!discardResponse.ok) throw new Error("Could not discard the temporary Ethify download");
      return;
    }
    await new Promise((resolve) => setTimeout(resolve, 100));
  }
  throw new Error("Ethify did not stop the temporary download");
}

async function reportConnection(ethifyURL) {
  try {
    const baseURL = ethifyURL || await ensureEthify();
    const response = await fetch(`${baseURL}/api/browser-integration/heartbeat`, {
      method: "POST",
      headers: { "Content-Type": "text/plain" },
      body: JSON.stringify({ extensionId: chrome.runtime.id }),
    });
    if (!response.ok) throw new Error(`Ethify rejected the extension heartbeat (${response.status})`);
    await setResult(`Connected to Ethify at ${new URL(baseURL).host}`);
  } catch (error) {
    const detail = error instanceof Error ? error.message : String(error);
    await setResult(detail, true);
  }
}

chrome.runtime.onMessage.addListener((message, sender) => {
  if (message?.type === "ethify-alt-state" && Number.isInteger(sender.tab?.id)) {
    if (message.pressed) altPressedTabs.add(sender.tab.id);
    else altPressedTabs.delete(sender.tab.id);
  } else if (message?.type === "ethify-media-download" && typeof message.url === "string") {
    void forwardToEthify(message.url, message.referer || "");
  } else if (message?.type === "ethify-magnet" && typeof message.url === "string") {
    void forwardToEthify(message.url, message.referer || "");
  }
});

chrome.downloads.onCreated.addListener((item) => {
  void captureDownload(item);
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

chrome.tabs.onRemoved.addListener((tabId) => altPressedTabs.delete(tabId));
