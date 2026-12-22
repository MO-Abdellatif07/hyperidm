document.addEventListener("DOMContentLoaded", async () => {
  const chkEnabled = document.getElementById("chk-enabled");
  const chkOverlay = document.getElementById("chk-video-overlay");
  const inpPort = document.getElementById("inp-port");
  const connDot = document.getElementById("conn-dot");
  const connLabel = document.getElementById("conn-label");
  const mediaList = document.getElementById("media-list");
  const mediaCount = document.getElementById("media-count");
  const btnCaptureVideo = document.getElementById("btn-capture-video");
  const btnGrab = document.getElementById("btn-grab-page");

  const cfg = await chrome.storage.local.get({
    enabled: true,
    showVideoOverlay: true,
    port: 16888
  });

  chkEnabled.checked = cfg.enabled !== false;
  chkOverlay.checked = cfg.showVideoOverlay !== false;
  inpPort.value = cfg.port || 16888;

  async function checkHealth(port) {
    try {
      const res = await fetch(`http://127.0.0.1:${port}/api/health`);
      if (res.ok) {
        connDot.className = "dot online";
        connLabel.textContent = "Connected";
        return;
      }
    } catch {}
    connDot.className = "dot offline";
    connLabel.textContent = "HyperIDM Offline";
  }

  checkHealth(inpPort.value);

  chkEnabled.onchange = () => chrome.storage.local.set({ enabled: chkEnabled.checked });
  chkOverlay.onchange = () => chrome.storage.local.set({ showVideoOverlay: chkOverlay.checked });
  inpPort.onchange = () => {
    const p = Math.max(1024, Math.min(65535, Number(inpPort.value) || 16888));
    inpPort.value = p;
    chrome.storage.local.set({ port: p });
    checkHealth(p);
  };

  const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });

  btnCaptureVideo.onclick = () => {
    if (!tab || !tab.url) return;
    chrome.runtime.sendMessage(
      {
        type: "capture_page_video",
        tabId: tab.id,
        pageUrl: tab.url,
        title: tab.title || ""
      },
      () => window.close()
    );
  };

  btnGrab.onclick = () => {
    if (!tab || !tab.url) return;
    chrome.runtime.sendMessage({ type: "open_grabber", url: tab.url }, () => window.close());
  };

  if (tab && tab.id >= 0) {
    chrome.runtime.sendMessage({ type: "get_tab_media", tabId: tab.id }, (resp) => {
      const items = (resp && resp.items) || [];
      mediaCount.textContent = String(items.length);
      if (items.length === 0) {
        mediaList.innerHTML = '<li class="empty-media">No direct streams detected yet. Use "Download Video from This Page" above for YouTube &amp; embedded players.</li>';
        return;
      }
      mediaList.innerHTML = "";
      for (const it of items) {
        const li = document.createElement("li");
        li.className = "media-item";

        const left = document.createElement("div");
        left.className = "media-left";

        const proto = (it.protocol || "VIDEO").toUpperCase();
        const tag = document.createElement("span");
        tag.className = `proto-tag ${proto.toLowerCase()}`;
        tag.textContent = proto;

        const span = document.createElement("span");
        span.className = "media-name";
        span.textContent = it.fileName;
        span.title = it.url;

        left.append(tag, span);

        const btn = document.createElement("button");
        btn.className = "btn-dl";
        btn.textContent = "Download";
        const isStream = proto === "HLS" || proto === "DASH" || proto === "SMOOTH";
        btn.onclick = () => {
          btn.textContent = "Sent";
          chrome.runtime.sendMessage({
            type: "send_to_hyperidm",
            url: it.url,
            fileName: it.fileName,
            title: tab.title || "",
            referer: tab.url,
            mode: isStream ? "video" : "download"
          });
        };
        li.append(left, btn);
        mediaList.appendChild(li);
      }
    });
  }
});
