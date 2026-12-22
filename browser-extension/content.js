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
    btn.textContent = "Download Video • HyperIDM";
    Object.assign(btn.style, {
      position: "fixed",
      zIndex: "2147483647",
      display: "none",
      padding: "7px 13px",
      borderRadius: "6px",
      border: "1px solid rgba(255,255,255,0.22)",
      background: "#0A84FF",
      color: "#FFFFFF",
      fontFamily: "Segoe UI, system-ui, sans-serif",
      fontSize: "12px",
      fontWeight: "600",
      cursor: "pointer",
      boxShadow: "0 6px 18px rgba(0,0,0,0.40)"
    });
    btn.addEventListener("mouseenter", () => clearTimeout(hideTimer));
    btn.addEventListener("mouseleave", () => scheduleHide());
    btn.addEventListener("click", (e) => {
      e.preventDefault();
      e.stopPropagation();
      const videoSrc = activeVideo ? activeVideo.currentSrc || activeVideo.src || "" : "";
      btn.textContent = "Opening HyperIDM...";
      chrome.runtime.sendMessage(
        {
          type: "capture_page_video",
          videoSrc,
          pageUrl: window.location.href,
          title: document.title
        },
        (res) => {
          btn.textContent = res && res.accepted ? "Sent to HyperIDM" : "HyperIDM Offline";
          setTimeout(() => {
            btn.textContent = "Download Video • HyperIDM";
          }, 1800);
        }
      );
    });
    document.documentElement.appendChild(btn);
    overlayBtn = btn;
    return btn;
  }

  function positionOverVideo(video) {
    if (!overlayEnabled || document.fullscreenElement) return;
    const rect = video.getBoundingClientRect();
    if (rect.width < 160 || rect.height < 90) return;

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
    }, 450);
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

  // Also trigger when hovering player overlay containers common on YouTube / HTML5 players
  document.addEventListener(
    "mousemove",
    (e) => {
      if (!overlayEnabled || document.fullscreenElement) return;
      const target = e.target;
      if (!target || !target.closest) return;
      const player = target.closest(".html5-video-player, .video-js, .jwplayer, .plyr");
      if (player) {
        const video = player.querySelector("video");
        if (video) {
          clearTimeout(hideTimer);
          positionOverVideo(video);
        }
      }
    },
    { passive: true }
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

  document.addEventListener("fullscreenchange", () => {
    if (document.fullscreenElement && overlayBtn) {
      overlayBtn.style.display = "none";
    }
  });
})();
