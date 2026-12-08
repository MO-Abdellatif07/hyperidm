const DEFAULT_CFG = {
  enabled: true,
  port: 16888,
  showVideoOverlay: true,
  minSizeKB: 0,
  extensions: [
    "zip", "rar", "7z", "tar", "gz", "xz", "bz2", "iso",
    "exe", "msi", "msix", "deb", "rpm", "dmg", "apk",
    "mp4", "mkv", "webm", "avi", "mov", "flv", "m4v",
    "mp3", "flac", "wav", "aac", "ogg", "m4a",
    "pdf", "doc", "docx", "xls", "xlsx", "ppt", "pptx", "epub"
  ]
};

// Map<tabId, Array<{ url, contentType, size, fileName }>>
const tabMedia = new Map();

async function getConfig() {
  const stored = await chrome.storage.local.get(DEFAULT_CFG);
  return { ...DEFAULT_CFG, ...stored };
}

function isLocalOrVirtual(rawUrl) {
  if (!rawUrl) return true;
  const lower = rawUrl.toLowerCase();
  if (lower.startsWith("blob:") || lower.startsWith("data:") || lower.startsWith("chrome") || lower.startsWith("edge:")) {
    return true;
  }
  try {
    const u = new URL(rawUrl);
    if (u.hostname === "127.0.0.1" || u.hostname === "localhost") {
      return true;
    }
    return u.protocol !== "http:" && u.protocol !== "https:";
  } catch {
    return true;
  }
}

function getExtFromUrlOrName(rawUrl, fileName) {
  const target = (fileName || "").trim() || rawUrl || "";
  const clean = target.split("?")[0].split("#")[0];
  const idx = clean.lastIndexOf(".");
  if (idx < 0 || idx === clean.length - 1) return "";
  return clean.slice(idx + 1).toLowerCase();
}

async function getCookieHeader(rawUrl) {
  try {
    const cookies = await chrome.cookies.getAll({ url: rawUrl });
    if (!cookies || cookies.length === 0) return "";
    return cookies.map((c) => `${c.name}=${c.value}`).join("; ");
  } catch {
    return "";
  }
}

async function sendToHyperIDM(payload, timeoutMs = 1200) {
  const cfg = await getConfig();
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), timeoutMs);
  try {
    const res = await fetch(`http://127.0.0.1:${cfg.port}/api/ext/intercept`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload),
      signal: controller.signal
    });
    if (!res.ok) return { accepted: false };
    return await res.json();
  } catch {
    return { accepted: false, offline: true };
  } finally {
    clearTimeout(timer);
  }
}

chrome.downloads.onCreated.addListener(async (item) => {
  const targetUrl = item.finalUrl || item.url;
  if (isLocalOrVirtual(targetUrl)) return;

  const cfg = await getConfig();
  if (!cfg.enabled) return;

  if (cfg.minSizeKB > 0 && item.totalBytes > 0 && item.totalBytes < cfg.minSizeKB * 1024) {
    return;
  }

  const ext = getExtFromUrlOrName(targetUrl, item.filename);
  const allowedExts = new Set((cfg.extensions || []).map((e) => e.toLowerCase().replace(/^\./, "")));
  if (ext && allowedExts.size > 0 && !allowedExts.has(ext)) {
    return;
  }

  const cookies = await getCookieHeader(targetUrl);
  const res = await sendToHyperIDM({
    url: targetUrl,
    fileName: item.filename ? item.filename.split(/[\\/]/).pop() : "",
    fileSize: item.totalBytes > 0 ? item.totalBytes : 0,
    cookies,
    referer: item.referrer || "",
    userAgent: navigator.userAgent
  });

  if (res && res.accepted) {
    try {
      await chrome.downloads.cancel(item.id);
      await chrome.downloads.erase({ id: item.id });
    } catch {
      // Ignore if download already finished or canceled
    }
  }
});

function setupContextMenus() {
  chrome.contextMenus.removeAll(() => {
    chrome.contextMenus.create({
      id: "hyperidm-download-link",
      title: "Download Link with HyperIDM",
      contexts: ["link"]
    });
    chrome.contextMenus.create({
      id: "hyperidm-download-media",
      title: "Download Media with HyperIDM",
      contexts: ["video", "audio", "image"]
    });
    chrome.contextMenus.create({
      id: "hyperidm-site-grabber",
      title: "Grab All Links on Page (HyperIDM Site Grabber)",
      contexts: ["page"]
    });
  });
}

chrome.runtime.onInstalled.addListener(setupContextMenus);
chrome.runtime.onStartup.addListener(setupContextMenus);

chrome.contextMenus.onClicked.addListener(async (info, tab) => {
  if (info.menuItemId === "hyperidm-download-link" && info.linkUrl) {
    const cookies = await getCookieHeader(info.linkUrl);
    await sendToHyperIDM({
      url: info.linkUrl,
      cookies,
      referer: info.pageUrl || (tab && tab.url) || "",
      userAgent: navigator.userAgent,
      forceStart: true
    }, 2500);
  } else if (info.menuItemId === "hyperidm-download-media" && info.srcUrl) {
    const cookies = await getCookieHeader(info.srcUrl);
    await sendToHyperIDM({
      url: info.srcUrl,
      cookies,
      referer: info.pageUrl || (tab && tab.url) || "",
      userAgent: navigator.userAgent,
      forceStart: true
    }, 2500);
  } else if (info.menuItemId === "hyperidm-site-grabber") {
    const pageUrl = info.pageUrl || (tab && tab.url) || "";
    if (!pageUrl) return;
    const cookies = await getCookieHeader(pageUrl);
    await sendToHyperIDM({
      url: pageUrl,
      cookies,
      mode: "grabber",
      forceStart: true
    }, 2500);
  }
});

// Passive Media Sniffer per tab
chrome.webRequest.onHeadersReceived.addListener(
  (details) => {
    if (details.tabId < 0 || isLocalOrVirtual(details.url)) return;
    const headers = details.responseHeaders || [];
    let ct = "";
    let cl = -1;
    for (const h of headers) {
      const name = (h.name || "").toLowerCase();
      if (name === "content-type") ct = (h.value || "").toLowerCase();
      if (name === "content-length") cl = parseInt(h.value || "-1", 10);
    }

    const ext = getExtFromUrlOrName(details.url, "");
    const isMedia =
      ct.startsWith("video/") ||
      ct.startsWith("audio/") ||
      ct.includes("mpegurl") ||
      ["mp4", "mkv", "webm", "mp3", "m4a", "flac", "m3u8", "mov"].includes(ext);

    if (!isMedia) return;

    const list = tabMedia.get(details.tabId) || [];
    if (list.some((x) => x.url === details.url)) return;

    const cleanName = details.url.split("?")[0].split("/").pop() || `media.${ext || "bin"}`;
    list.push({
      url: details.url,
      fileName: cleanName,
      contentType: ct,
      size: Number.isFinite(cl) ? cl : -1
    });
    if (list.length > 40) list.shift();
    tabMedia.set(details.tabId, list);

    chrome.action.setBadgeText({ tabId: details.tabId, text: String(list.length) }).catch(() => {});
    chrome.action.setBadgeBackgroundColor({ tabId: details.tabId, color: "#0A84FF" }).catch(() => {});
  },
  { urls: ["http://*/*", "https://*/*"] },
  ["responseHeaders"]
);

chrome.tabs.onRemoved.addListener((tabId) => {
  tabMedia.delete(tabId);
});

chrome.tabs.onUpdated.addListener((tabId, changeInfo) => {
  if (changeInfo.status === "loading" && changeInfo.url) {
    tabMedia.delete(tabId);
    chrome.action.setBadgeText({ tabId, text: "" }).catch(() => {});
  }
});

chrome.runtime.onMessage.addListener((msg, sender, sendResponse) => {
  if (msg && msg.type === "get_tab_media") {
    sendResponse({ items: tabMedia.get(msg.tabId) || [] });
    return true;
  }
  if (msg && msg.type === "send_to_hyperidm") {
    (async () => {
      const cookies = await getCookieHeader(msg.url);
      const res = await sendToHyperIDM({
        url: msg.url,
        fileName: msg.fileName || "",
        cookies,
        referer: msg.referer || (sender.tab && sender.tab.url) || "",
        userAgent: navigator.userAgent,
        forceStart: true
      }, 2500);
      sendResponse(res);
    })();
    return true;
  }
  if (msg && msg.type === "open_grabber") {
    (async () => {
      const cookies = await getCookieHeader(msg.url);
      const res = await sendToHyperIDM({
        url: msg.url,
        cookies,
        mode: "grabber",
        forceStart: true
      }, 2500);
      sendResponse(res);
    })();
    return true;
  }
  return false;
});
