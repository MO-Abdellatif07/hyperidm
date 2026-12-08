(() => {
  "use strict";

  let overlayBtn = null;
  let activeVideo = null;
  let hideTimer = null;
  let overlayEnabled = true;

  chrome.storage.local.get({ showVideoOverlay: true }, (res) => {
    overlayEnabled = res.showVideoOverlay !== false;
  });
  chrome.storage.onChanged.addListener((changes) => {
    if (changes.showVideoOverlay) {
      overlayEnabled = changes.showVideoOverlay.newValue !== false;
      if (!overlayEnabled && overlayBtn) overlayBtn.style.display = "none";
    }
  });

  function ensureButton() {
    if (overlayBtn) return overlayBtn;
    const btn = document.createElement("button");
    btn.type = "button";
    btn.textContent = "Download with HyperIDM";
    Object.assign(btn.style, {
      position: "fixed",
      zIndex: "2147483647",
      display: "none",
      padding: "6px 12px",
      borderRadius: "6px",
      border: "1px solid rgba(255,255,255,0.22)",
      background: "#0A84FF",
      color: "#FFFFFF",
      fontFamily: "Segoe UI, system-ui, sans-serif",
      fontSize: "12px",
      fontWeight: "600",
      cursor: "pointer",
      boxShadow: "0 6px 18px rgba(0,0,0,0.35)"
    });
    btn.addEventListener("mouseenter", () => clearTimeout(hideTimer));
    btn.addEventListener("mouseleave", () => scheduleHide());
    btn.addEventListener("click", (e) => {
      e.preventDefault();
      e.stopPropagation();
      if (!activeVideo) return;
      const src = activeVideo.currentSrc || activeVideo.src;
      if (!src || !/^https?:\/\//i.test(src)) return;
      btn.textContent = "Sent to HyperIDM";
      chrome.runtime.sendMessage(
        { type: "send_to_hyperidm", url: src, referer: window.location.href },
        () => {
          setTimeout(() => {
            btn.textContent = "Download with HyperIDM";
          }, 1500);
        }
      );
    });
    document.documentElement.appendChild(btn);
    overlayBtn = btn;
    return btn;
  }

  function positionOverVideo(video) {
    const src = video.currentSrc || video.src;
    if (!overlayEnabled || !src || !/^https?:\/\//i.test(src)) return;
    const rect = video.getBoundingClientRect();
    if (rect.width < 120 || rect.height < 80) return;

    const btn = ensureButton();
    activeVideo = video;
    btn.style.display = "block";
    btn.style.top = `${Math.max(8, rect.top + 10)}px`;
    btn.style.left = `${Math.max(8, rect.right - btn.offsetWidth - 12)}px`;
  }

  function scheduleHide() {
    clearTimeout(hideTimer);
    hideTimer = setTimeout(() => {
      if (overlayBtn) overlayBtn.style.display = "none";
      activeVideo = null;
    }, 350);
  }

  document.addEventListener(
    "mouseover",
    (e) => {
      const video = e.target && e.target.closest ? e.target.closest("video") : null;
      if (video) {
        clearTimeout(hideTimer);
        positionOverVideo(video);
      }
    },
    true
  );

  document.addEventListener(
    "mouseout",
    (e) => {
      if (activeVideo && e.target === activeVideo) {
        scheduleHide();
      }
    },
    true
  );
})();
