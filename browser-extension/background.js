const DEFAULT_CFG = {
  enabled: true,
  port: 16888,
  showVideoOverlay: true,
  minSizeKB: 0,
  extensions: [
    "zip", "rar", "7z", "tar", "gz", "xz", "bz2", "iso",
    "exe", "msi", "msix", "deb", "rpm", "dmg", "apk",
    "mp4", "mkv", "webm", "avi", "mov", "flv", "m4v",
    "mp3", "flac", "wav", "aac", "ogg", "m4a", "opus",
    "pdf", "doc", "docx", "xls", "xlsx", "ppt", "pptx", "epub"
  ]
};

const STREAMING_HOSTS = [
  "youtube.com", "youtu.be", "youtube-nocookie.com", "music.youtube.com",
  "vimeo.com", "tiktok.com", "twitch.tv", "x.com", "twitter.com",
  "instagram.com", "facebook.com", "fb.watch", "reddit.com", "v.redd.it",
  "dailymotion.com", "dai.ly", "bilibili.com", "b23.tv", "soundcloud.com",
  "rumble.com", "odysee.com", "streamable.com", "loom.com", "wistia.com",
  "ted.com", "kick.com", "nicovideo.jp", "ok.ru", "vk.com", "vkvideo.ru"
];

// Map<tabId, Array<{ url, fileName, contentType, protocol, size }>>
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

function isStreamingPlatformUrl(rawUrl) {
  try {
    const u = new URL(rawUrl);
    const host = u.hostname.toLowerCase().replace(/^(www|m)\./, "");
    return STREAMING_HOSTS.some((sh) => host === sh || host.endsWith("." + sh));
  } catch {
    return false;
  }
}

function isManifestUrl(rawUrl) {
  const lower = (rawUrl || "").toLowerCase();
  const path = lower.split("?")[0].split("#")[0];
  return (
    path.endsWith(".m3u8") ||
    path.endsWith(".mpd") ||
    path.endsWith(".f4m") ||
    path.includes(".ism/manifest") ||
    lower.includes(".m3u8?")
  );
}

function getExtFromUrlOrName(rawUrl, fileName) {
  const target = (fileName || "").trim() || rawUrl || "";
  const clean = target.split("?")[0].split("#")[0];
  const idx = clean.lastIndexOf(".");
  if (idx < 0 || idx === clean.length - 1) return "";
  return clean.slice(idx + 1).toLowerCase();
}

function classifyMediaProtocol(rawUrl, contentType) {
  const lowerUrl = (rawUrl || "").toLowerCase();
  const path = lowerUrl.split("?")[0].split("#")[0];
  const ct = (contentType || "").toLowerCase();
  const ext = getExtFromUrlOrName(rawUrl, "");

  // Skip raw adaptive media chunk spam
  if (
    lowerUrl.includes("googlevideo.com/videoplayback") ||
    ["ts", "m4s", "m4f", "cmfv", "cmfa"].includes(ext)
  ) {
    return null;
  }

  if (ct.includes("mpegurl") || path.endsWith(".m3u8") || lowerUrl.includes(".m3u8?")) {
    return "HLS";
  }
  if (ct.includes("dash+xml") || path.endsWith(".mpd")) {
    return "DASH";
  }
  if (ct.includes("vnd.ms-sstr+xml") || path.includes(".ism/manifest") || path.endsWith(".f4m")) {
    return "SMOOTH";
  }
  if (ct.startsWith("video/") || ["mp4", "mkv", "webm", "mov", "flv", "avi", "m4v"].includes(ext)) {
    return "VIDEO";
  }
  if (ct.startsWith("audio/") || ["mp3", "m4a", "flac", "aac", "ogg", "opus", "wav"].includes(ext)) {
    return "AUDIO";
  }
  return null;
}

async function getCookieBundle(rawUrl) {
  const byKey = new Map();
  const collectFor = async (url) => {
    try {
      const list = await chrome.cookies.getAll({ url });
      for (const c of list || []) {
        byKey.set(`${c.domain}|${c.path}|${c.name}`, {
          domain: c.domain || "",
          path: c.path || "/",
          secure: Boolean(c.secure),
          expirationDate: c.expirationDate || 0,
          name: c.name,
          value: c.value,
          hostOnly: Boolean(c.hostOnly)
        });
      }
    } catch {}
  };

  if (rawUrl && /^https?:\/\//i.test(rawUrl)) {
    await collectFor(rawUrl);
    if (isStreamingPlatformUrl(rawUrl) && rawUrl.toLowerCase().includes("youtu")) {
      await collectFor("https://www.youtube.com");
    }
  }

  const entries = Array.from(byKey.values());
  const header = entries.map((c) => `${c.name}=${c.value}`).join("; ");
  return { header, entries };
}

async function sendToHyperIDM(payload, timeoutMs = 2000) {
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

async function handleCapturePageVideo(msg, tabId) {
  const pageUrl = msg.pageUrl || "";
  const videoSrc = msg.videoSrc || "";
  const title = msg.title || "";

  let targetUrl = "";
  let mode = "video";

  if (isStreamingPlatformUrl(pageUrl)) {
    targetUrl = pageUrl;
    mode = "video";
  } else if (videoSrc && /^https?:\/\//i.test(videoSrc) && !isLocalOrVirtual(videoSrc)) {
    targetUrl = videoSrc;
    mode = isManifestUrl(videoSrc) ? "video" : "download";
  } else {
    // Player uses blob: / MSE (HLS.js, Dash.js, Video.js, JWPlayer, etc.)
    const sniffed = tabMedia.get(tabId) || [];
    const bestManifest =
      sniffed.find((x) => x.protocol === "HLS") ||
      sniffed.find((x) => x.protocol === "DASH") ||
      sniffed.find((x) => x.protocol === "SMOOTH") ||
      sniffed.find((x) => x.protocol === "VIDEO");
    if (bestManifest) {
      targetUrl = bestManifest.url;
      mode = "video";
    } else if (pageUrl && /^https?:\/\//i.test(pageUrl)) {
      targetUrl = pageUrl;
      mode = "video";
    }
  }

  if (!targetUrl) return { accepted: false, error: "No video URL found" };

  const cookies = await getCookieBundle(isStreamingPlatformUrl(pageUrl) ? pageUrl : targetUrl);
  return await sendToHyperIDM({
    url: targetUrl,
    title,
    pageUrl,
    cookies: cookies.header,
    cookieEntries: cookies.entries,
    referer: pageUrl,
    userAgent: navigator.userAgent,
    mode,
    forceStart: true
  }, 3000);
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

  const cookies = await getCookieBundle(targetUrl);
  const res = await sendToHyperIDM({
    url: targetUrl,
    fileName: item.filename ? item.filename.split(/[\\/]/).pop() : "",
    fileSize: item.totalBytes > 0 ? item.totalBytes : 0,
    cookies: cookies.header,
    cookieEntries: cookies.entries,
    referer: item.referrer || "",
    userAgent: navigator.userAgent
  }, 1500);

  if (res && res.accepted) {
    try {
      await chrome.downloads.cancel(item.id);
      await chrome.downloads.erase({ id: item.id });
    } catch {}
  }
});

function setupContextMenus() {
  chrome.contextMenus.removeAll(() => {
    chrome.contextMenus.create({
      id: "hyperidm-download-page-video",
      title: "Download Page Video with HyperIDM (Select Quality)",
      contexts: ["page", "video"]
    });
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
      title: "Grab All Links on Page (Site Grabber)",
      contexts: ["page"]
    });
  });
}

chrome.runtime.onInstalled.addListener(setupContextMenus);
chrome.runtime.onStartup.addListener(setupContextMenus);

chrome.contextMenus.onClicked.addListener(async (info, tab) => {
  const tabId = tab && typeof tab.id === "number" ? tab.id : -1;
  const pageUrl = info.pageUrl || (tab && tab.url) || "";
  const title = (tab && tab.title) || "";

  if (info.menuItemId === "hyperidm-download-page-video") {
    await handleCapturePageVideo({ pageUrl, videoSrc: info.srcUrl || "", title }, tabId);
  } else if (info.menuItemId === "hyperidm-download-link" && info.linkUrl) {
    const cookies = await getCookieBundle(info.linkUrl);
    await sendToHyperIDM({
      url: info.linkUrl,
      cookies: cookies.header,
      cookieEntries: cookies.entries,
      referer: pageUrl,
      userAgent: navigator.userAgent,
      forceStart: true
    }, 2500);
  } else if (info.menuItemId === "hyperidm-download-media" && info.srcUrl) {
    if (info.srcUrl.startsWith("blob:") || isStreamingPlatformUrl(pageUrl)) {
      await handleCapturePageVideo({ pageUrl, videoSrc: "", title }, tabId);
    } else {
      const cookies = await getCookieBundle(info.srcUrl);
      await sendToHyperIDM({
        url: info.srcUrl,
        cookies: cookies.header,
        cookieEntries: cookies.entries,
        referer: pageUrl,
        userAgent: navigator.userAgent,
        mode: isManifestUrl(info.srcUrl) ? "video" : "download",
        forceStart: true
      }, 2500);
    }
  } else if (info.menuItemId === "hyperidm-site-grabber" && pageUrl) {
    const cookies = await getCookieBundle(pageUrl);
    await sendToHyperIDM({
      url: pageUrl,
      cookies: cookies.header,
      mode: "grabber",
      forceStart: true
    }, 2500);
  }
});

// Multi-protocol passive media sniffer per tab (HLS, DASH, Smooth, MP4/WebM, Audio)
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

    const protocol = classifyMediaProtocol(details.url, ct);
    if (!protocol) return;

    // Ignore tiny non-manifest media pings/tracking files
    if ((protocol === "VIDEO" || protocol === "AUDIO") && cl > 0 && cl < 32 * 1024) {
      return;
    }

    const list = tabMedia.get(details.tabId) || [];
    if (list.some((x) => x.url === details.url)) return;

    const cleanName = details.url.split("?")[0].split("/").pop() || `stream.${protocol.toLowerCase()}`;
    const entry = {
      url: details.url,
      fileName: cleanName,
      contentType: ct,
      protocol,
      size: Number.isFinite(cl) ? cl : -1
    };

    // Prioritize manifests at the top of the list
    if (protocol === "HLS" || protocol === "DASH" || protocol === "SMOOTH") {
      list.unshift(entry);
    } else {
      list.push(entry);
    }
    if (list.length > 40) list.pop();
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
  const senderTabId = sender && sender.tab ? sender.tab.id : -1;
  if (msg && msg.type === "get_tab_media") {
    sendResponse({ items: tabMedia.get(msg.tabId) || [] });
    return true;
  }
  if (msg && msg.type === "capture_page_video") {
    (async () => {
      const targetTabId = typeof msg.tabId === "number" ? msg.tabId : senderTabId;
      const res = await handleCapturePageVideo(msg, targetTabId);
      sendResponse(res);
    })();
    return true;
  }
  if (msg && msg.type === "send_to_hyperidm") {
    (async () => {
      const cookies = await getCookieBundle(msg.url);
      const isStream = msg.mode === "video" || isManifestUrl(msg.url) || isStreamingPlatformUrl(msg.url);
      const res = await sendToHyperIDM({
        url: msg.url,
        fileName: msg.fileName || "",
        title: msg.title || "",
        cookies: cookies.header,
        cookieEntries: cookies.entries,
        referer: msg.referer || (sender.tab && sender.tab.url) || "",
        userAgent: navigator.userAgent,
        mode: isStream ? "video" : "download",
        forceStart: true
      }, 2500);
      sendResponse(res);
    })();
    return true;
  }
  if (msg && msg.type === "open_grabber") {
    (async () => {
      const cookies = await getCookieBundle(msg.url);
      const res = await sendToHyperIDM({
        url: msg.url,
        cookies: cookies.header,
        mode: "grabber",
        forceStart: true
      }, 2500);
      sendResponse(res);
    })();
    return true;
  }
  return false;
});
