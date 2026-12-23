(() => {
  "use strict";

  const state = {
    tasks: [],
    queues: [],
    categories: [],
    settings: {},
    speedHistory: [],
    globalSpeedBps: 0,
    filterType: "category", // "category" | "status" | "queue"
    filterValue: "all",
    searchQuery: "",
    sortKey: "created",
    sortDir: "desc",
    selectedIds: new Set(),
    focusedId: null,
    detailsTaskId: null,
    refreshTaskId: null,
    activeQueueId: "main",
    schedEditId: "main",
    grabItems: [],
    grabCategoryFilter: "All",
    clipboardURL: "",
    lastProbedURL: "",
    lastProbeResult: null,
    updateStatus: null,
    dismissedUpdateVersion: "",
    playlistEntries: [],
    playlistFilter: "",
  };

  const $ = (id) => document.getElementById(id);

  function formatBytes(bytes) {
    if (bytes === undefined || bytes === null || bytes < 0) return "Unknown";
    if (bytes === 0) return "0 B";
    const units = ["B", "KB", "MB", "GB", "TB"];
    let val = bytes;
    let i = 0;
    while (val >= 1024 && i < units.length - 1) {
      val /= 1024;
      i++;
    }
    return `${val >= 100 || i === 0 ? val.toFixed(0) : val.toFixed(2)} ${units[i]}`;
  }

  function formatSpeed(bps) {
    if (!bps || bps <= 0) return "0 B/s";
    return `${formatBytes(bps)}/s`;
  }

  function formatETA(sec) {
    if (sec === undefined || sec === null || sec < 0) return "--";
    if (sec === 0) return "0s";
    const h = Math.floor(sec / 3600);
    const m = Math.floor((sec % 3600) / 60);
    const s = Math.floor(sec % 60);
    if (h > 0) return `${h}h ${m}m`;
    if (m > 0) return `${m}m ${s}s`;
    return `${s}s`;
  }

  function escapeHTML(str) {
    return String(str ?? "")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;");
  }

  async function api(path, opts = {}) {
    const res = await fetch(path, {
      headers: { "Content-Type": "application/json", ...(opts.headers || {}) },
      ...opts,
    });
    const text = await res.text();
    let data = null;
    try {
      data = text ? JSON.parse(text) : {};
    } catch {
      data = { error: text };
    }
    if (!res.ok) {
      throw new Error((data && data.error) || `HTTP ${res.status}`);
    }
    return data;
  }

  let toastTimer = null;
  function showStatusToast(msg, isError = false) {
    const el = $("status-toast");
    el.textContent = msg;
    el.style.borderColor = isError ? "var(--coral)" : "var(--border)";
    el.style.color = isError ? "var(--coral)" : "var(--text-primary)";
    el.classList.remove("hidden");
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => el.classList.add("hidden"), 3200);
  }

  function applyTheme(theme) {
    const t = theme === "light" ? "light" : "dark";
    document.documentElement.setAttribute("data-theme", t);
    $("theme-icon-sun").classList.toggle("hidden", t === "light");
    $("theme-icon-moon").classList.toggle("hidden", t === "dark");
  }

  function categoryIconSVG(catName) {
    const c = (catName || "").toLowerCase();
    if (c === "compressed") return '<svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="2"><path d="M21 8v13H3V8M1 3h22v5H1zM10 12h4"/></svg>';
    if (c === "video") return '<svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="2"><rect x="2" y="4" width="20" height="16" rx="2"/><path d="m10 9 5 3-5 3z" fill="currentColor" stroke="none"/></svg>';
    if (c === "music") return '<svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="2"><path d="M9 18V5l12-2v13"/><circle cx="6" cy="18" r="3"/><circle cx="18" cy="16" r="3"/></svg>';
    if (c === "programs") return '<svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="2"><path d="M12 2 2 7l10 5 10-5-10-5zM2 17l10 5 10-5M2 12l10 5 10-5"/></svg>';
    if (c === "documents") return '<svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="2"><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z"/><path d="M14 2v6h6M8 13h8M8 17h6"/></svg>';
    return '<svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="2"><path d="M13 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V9z"/></svg>';
  }

  function applySnapshot(snap) {
    state.tasks = snap.tasks || [];
    state.queues = snap.queues || [];
    state.categories = snap.categories || [];
    state.settings = snap.settings || {};
    state.speedHistory = snap.speedHistory || [];
    state.globalSpeedBps = snap.globalSpeedBps || 0;

    if (state.settings.theme) {
      applyTheme(state.settings.theme);
    }
    syncHeaderControls();
    renderSidebar();
    renderTable();
    renderInspector();
    if (!$("modal-details").classList.contains("hidden") && state.detailsTaskId) {
      renderDetailsModal();
    }
  }

  function upsertTask(task) {
    if (!task || !task.id) return;
    const idx = state.tasks.findIndex((t) => t.id === task.id);
    if (idx >= 0) {
      state.tasks[idx] = task;
    } else {
      state.tasks.unshift(task);
    }
    renderSidebar();
    renderTable();
    renderInspector();
    if (!$("modal-details").classList.contains("hidden") && state.detailsTaskId === task.id) {
      renderDetailsModal();
    }
  }

  function syncHeaderControls() {
    $("global-speed-badge").textContent = formatSpeed(state.globalSpeedBps);
    const chkLimit = $("chk-speed-limit");
    const inpLimit = $("input-speed-limit-kbps");
    if (document.activeElement !== inpLimit) {
      const kbps = Math.max(16, Math.round((state.settings.globalSpeedLimitBps || 512 * 1024) / 1024));
      inpLimit.value = kbps;
    }
    chkLimit.checked = Boolean(state.settings.speedLimitEnabled);

    const activeQ = state.queues.find((q) => q.id === state.activeQueueId) || state.queues[0];
    if (activeQ) {
      $("btn-queue-toggle-label").textContent = activeQ.running ? "Stop Queue" : "Start Queue";
      $("btn-queue-toggle").title = activeQ.running ? `Stop ${activeQ.name}` : `Start ${activeQ.name}`;
    }

    const port = state.settings.port || 16888;
    $("server-status-text").textContent = `Engine Listening :${port}`;
  }

  function filteredTasks() {
    let list = state.tasks.slice();

    if (state.filterType === "category" && state.filterValue !== "all") {
      list = list.filter((t) => (t.category || "General").toLowerCase() === state.filterValue.toLowerCase());
    } else if (state.filterType === "status") {
      if (state.filterValue === "active") {
        list = list.filter((t) => ["downloading", "probing", "verifying", "merging"].includes(t.status));
      } else if (state.filterValue === "unfinished") {
        list = list.filter((t) => t.status !== "completed");
      } else if (state.filterValue === "finished") {
        list = list.filter((t) => t.status === "completed");
      } else if (state.filterValue === "queued") {
        list = list.filter((t) => t.status === "queued");
      } else if (state.filterValue === "errors") {
        list = list.filter((t) => t.status === "error" || t.status === "canceled");
      }
    } else if (state.filterType === "queue") {
      list = list.filter((t) => t.queueId === state.filterValue);
    }

    if (state.searchQuery) {
      const q = state.searchQuery.toLowerCase();
      list = list.filter(
        (t) =>
          (t.fileName || "").toLowerCase().includes(q) ||
          (t.url || "").toLowerCase().includes(q) ||
          (t.category || "").toLowerCase().includes(q)
      );
    }

    const dir = state.sortDir === "asc" ? 1 : -1;
    list.sort((a, b) => {
      switch (state.sortKey) {
        case "name":
          return dir * (a.fileName || "").localeCompare(b.fileName || "");
        case "size":
          return dir * ((a.totalSize || 0) - (b.totalSize || 0));
        case "progress": {
          const pa = a.totalSize > 0 ? a.downloaded / a.totalSize : 0;
          const pb = b.totalSize > 0 ? b.downloaded / b.totalSize : 0;
          return dir * (pa - pb);
        }
        case "speed":
          return dir * ((a.speedBps || 0) - (b.speedBps || 0));
        case "eta":
          return dir * ((a.etaSeconds || 0) - (b.etaSeconds || 0));
        default:
          return dir * (new Date(a.createdAt).getTime() - new Date(b.createdAt).getTime());
      }
    });

    return list;
  }

  function renderSidebar() {
    const catList = $("nav-categories");
    const counts = { all: state.tasks.length };
    for (const t of state.tasks) {
      const c = (t.category || "General").toLowerCase();
      counts[c] = (counts[c] || 0) + 1;
    }

    const cats = [{ id: "all", name: "All Downloads" }, ...state.categories];
    catList.innerHTML = cats
      .map((c) => {
        const val = c.id === "all" ? "all" : c.name;
        const cnt = c.id === "all" ? counts.all : counts[(c.name || "").toLowerCase()] || 0;
        const active = state.filterType === "category" && state.filterValue.toLowerCase() === val.toLowerCase();
        return `<li class="nav-item ${active ? "active" : ""}" data-filter-type="category" data-filter-val="${escapeHTML(val)}">
          <span class="nav-item-left">${categoryIconSVG(c.name)}<span class="nav-item-label">${escapeHTML(c.name)}</span></span>
          <span class="count-pill">${cnt}</span>
        </li>`;
      })
      .join("");

    const statusDefs = [
      { id: "active", label: "Active", fn: (t) => ["downloading", "probing", "verifying"].includes(t.status) },
      { id: "unfinished", label: "Unfinished", fn: (t) => t.status !== "completed" },
      { id: "finished", label: "Finished", fn: (t) => t.status === "completed" },
      { id: "queued", label: "Queued", fn: (t) => t.status === "queued" },
      { id: "errors", label: "Errors", fn: (t) => t.status === "error" || t.status === "canceled" },
    ];
    $("nav-statuses").innerHTML = statusDefs
      .map((s) => {
        const cnt = state.tasks.filter(s.fn).length;
        const active = state.filterType === "status" && state.filterValue === s.id;
        return `<li class="nav-item ${active ? "active" : ""}" data-filter-type="status" data-filter-val="${s.id}">
          <span class="nav-item-left"><span class="nav-item-label">${s.label}</span></span>
          <span class="count-pill">${cnt}</span>
        </li>`;
      })
      .join("");

    $("nav-queues").innerHTML = state.queues
      .map((q) => {
        const cnt = state.tasks.filter((t) => t.queueId === q.id).length;
        const active = state.filterType === "queue" && state.filterValue === q.id;
        return `<li class="nav-item ${active ? "active" : ""}" data-filter-type="queue" data-filter-val="${escapeHTML(q.id)}">
          <span class="nav-item-left">
            <span class="queue-dot ${q.running ? "running" : ""}"></span>
            <span class="nav-item-label">${escapeHTML(q.name)}</span>
          </span>
          <span class="count-pill">${cnt}</span>
        </li>`;
      })
      .join("");

    // Bind sidebar clicks
    document.querySelectorAll("#sidebar .nav-item").forEach((el) => {
      el.onclick = () => {
        state.filterType = el.dataset.filterType;
        state.filterValue = el.dataset.filterVal;
        if (state.filterType === "queue") {
          state.activeQueueId = state.filterValue;
          syncHeaderControls();
        }
        $("view-heading").textContent = el.querySelector(".nav-item-label").textContent;
        renderSidebar();
        renderTable();
      };
    });
  }

  function renderTable() {
    const list = filteredTasks();
    $("view-count-badge").textContent = String(list.length);
    $("empty-state").classList.toggle("hidden", list.length > 0);

    const tbody = $("downloads-tbody");
    tbody.innerHTML = list
      .map((t) => {
        const checked = state.selectedIds.has(t.id);
        const pct = t.totalSize > 0 ? Math.min(100, (t.downloaded / t.totalSize) * 100) : t.status === "completed" ? 100 : 0;
        const sizeLabel =
          t.totalSize > 0
            ? t.status === "completed"
              ? formatBytes(t.totalSize)
              : `${formatBytes(t.downloaded)} / ${formatBytes(t.totalSize)}`
            : formatBytes(t.downloaded);

        let fillClass = "";
        if (t.status === "completed") fillClass = "completed";
        else if (t.status === "paused" || t.status === "queued") fillClass = "paused";
        else if (t.status === "error" || t.status === "canceled") fillClass = "error";

        const queueObj = state.queues.find((q) => q.id === t.queueId);
        const queueName = queueObj ? queueObj.name : t.queueId;
        const threadsText =
          t.status === "downloading"
            ? `${t.activeConnections || 0}/${t.maxConnections || 1}`
            : `${t.maxConnections || 1}`;

        return `<tr data-id="${escapeHTML(t.id)}" class="${checked || state.focusedId === t.id ? "selected" : ""}">
          <td class="col-check"><input type="checkbox" class="row-check" data-id="${escapeHTML(t.id)}" ${checked ? "checked" : ""} /></td>
          <td>
            <div class="file-cell">
              <div class="file-cat-badge">${categoryIconSVG(t.category)}</div>
              <div class="file-meta">
                <div class="file-name" title="${escapeHTML(t.targetPath || t.fileName)}">${escapeHTML(t.fileName)}</div>
                <div class="file-sub">${t.protocol === "hls" ? '<span class="proto-badge hls">HLS</span>' : t.protocol === "dash" ? '<span class="proto-badge dash">DASH</span>' : t.protocol === "ytdlp" ? '<span class="proto-badge">STREAM</span>' : ""}${escapeHTML(t.error || t.category || "General")}</div>
              </div>
            </div>
          </td>
          <td class="mono">${escapeHTML(sizeLabel)}</td>
          <td>
            <div class="progress-cell">
              <div class="progress-top">
                <span class="status-pill status-${escapeHTML(t.status)}">${escapeHTML(t.status)}</span>
                <span class="mono">${pct.toFixed(1)}%</span>
              </div>
              <div class="progress-track">
                <div class="progress-fill ${fillClass}" style="width:${pct.toFixed(1)}%"></div>
              </div>
            </div>
          </td>
          <td class="mono">${t.status === "downloading" ? formatSpeed(t.speedBps) : "--"}</td>
          <td class="mono">${t.status === "downloading" ? formatETA(t.etaSeconds) : "--"}</td>
          <td>${t.acceptRanges ? '<span class="resume-yes">Yes</span>' : '<span class="resume-no">No</span>'}</td>
          <td class="mono">${escapeHTML(threadsText)}</td>
          <td>${escapeHTML(queueName)}</td>
        </tr>`;
      })
      .join("");

    // Bind row interactions
    tbody.querySelectorAll("tr").forEach((row) => {
      const id = row.dataset.id;
      row.onclick = (e) => {
        if (e.target.classList.contains("row-check")) return;
        state.focusedId = id;
        if (!e.ctrlKey && !e.metaKey) {
          state.selectedIds.clear();
          state.selectedIds.add(id);
        } else if (state.selectedIds.has(id)) {
          state.selectedIds.delete(id);
        } else {
          state.selectedIds.add(id);
        }
        updateToolbarButtons();
        renderTable();
        renderInspector();
      };
      row.ondblclick = () => openDetailsModal(id);
      row.oncontextmenu = (e) => {
        e.preventDefault();
        state.focusedId = id;
        if (!state.selectedIds.has(id)) {
          state.selectedIds.clear();
          state.selectedIds.add(id);
        }
        updateToolbarButtons();
        renderTable();
        renderInspector();
        showContextMenu(e.clientX, e.clientY, id);
      };
    });

    tbody.querySelectorAll(".row-check").forEach((chk) => {
      chk.onchange = () => {
        const id = chk.dataset.id;
        if (chk.checked) {
          state.selectedIds.add(id);
          state.focusedId = id;
        } else {
          state.selectedIds.delete(id);
        }
        updateToolbarButtons();
        renderTable();
        renderInspector();
      };
    });

    $("chk-select-all").checked = list.length > 0 && list.every((t) => state.selectedIds.has(t.id));
    updateToolbarButtons();
  }

  function updateToolbarButtons() {
    const selTasks = state.tasks.filter((t) => state.selectedIds.has(t.id));
    const hasSel = selTasks.length > 0;
    $("btn-delete-sel").disabled = !hasSel;
    $("btn-resume-sel").disabled = !selTasks.some((t) => ["paused", "queued", "error", "canceled"].includes(t.status));
    $("btn-pause-sel").disabled = !selTasks.some((t) => ["downloading", "probing", "queued"].includes(t.status));
    $("btn-open-details").disabled = !getFocusedTask();
  }

  function getFocusedTask() {
    if (state.focusedId) {
      const found = state.tasks.find((t) => t.id === state.focusedId);
      if (found) return found;
    }
    const firstSel = Array.from(state.selectedIds)[0];
    if (firstSel) return state.tasks.find((t) => t.id === firstSel) || null;
    return state.tasks.find((t) => t.status === "downloading") || state.tasks[0] || null;
  }

  function renderByteMap(container, task) {
    if (!task || !task.totalSize || task.totalSize <= 0 || !task.segments || task.segments.length === 0) {
      if (task && task.status === "completed") {
        container.innerHTML = `<div class="bytemap-seg-done" style="left:0%;width:100%"></div>`;
      } else {
        container.innerHTML = "";
      }
      return;
    }
    const total = task.totalSize;
    let html = "";
    for (const seg of task.segments) {
      const startPct = (seg.start / total) * 100;
      const donePct = Math.max(0, ((seg.current - seg.start) / total) * 100);
      if (donePct > 0) {
        html += `<div class="bytemap-seg-done" style="left:${startPct.toFixed(2)}%;width:${donePct.toFixed(2)}%" title="Segment #${seg.id}: ${formatBytes(seg.current - seg.start)}"></div>`;
      }
      if (seg.state === "downloading" && seg.end > seg.current) {
        const curPct = (seg.current / total) * 100;
        const activeWidth = Math.min(1.5, ((seg.end - seg.current) / total) * 100);
        html += `<div class="bytemap-seg-active" style="left:${curPct.toFixed(2)}%;width:${Math.max(0.5, activeWidth).toFixed(2)}%"></div>`;
      }
    }
    container.innerHTML = html;
  }

  function renderSpeedChart() {
    const canvas = $("speed-chart");
    if (!canvas) return;
    const rect = canvas.getBoundingClientRect();
    const dpr = window.devicePixelRatio || 1;
    const w = Math.max(240, Math.floor(rect.width || 420));
    const h = 108;
    if (canvas.width !== w * dpr || canvas.height !== h * dpr) {
      canvas.width = w * dpr;
      canvas.height = h * dpr;
    }
    const ctx = canvas.getContext("2d");
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, w, h);

    const hist = state.speedHistory || [];
    const maxVal = Math.max(1024, ...hist.map((s) => s.speedBps || 0)) * 1.15;
    $("inspector-peak-speed").textContent = `Peak: ${formatSpeed(Math.max(0, ...hist.map((s) => s.speedBps || 0)))}`;

    const isDark = document.documentElement.getAttribute("data-theme") !== "light";
    const gridColor = isDark ? "rgba(148, 163, 184, 0.14)" : "rgba(15, 23, 42, 0.08)";
    const textColor = isDark ? "#64748B" : "#64748B";

    ctx.strokeStyle = gridColor;
    ctx.lineWidth = 1;
    ctx.font = "10px monospace";
    ctx.fillStyle = textColor;

    for (let i = 1; i <= 3; i++) {
      const y = (h / 4) * i;
      ctx.beginPath();
      ctx.moveTo(0, y);
      ctx.lineTo(w, y);
      ctx.stroke();
    }
    ctx.fillText(formatSpeed(maxVal), 6, 12);

    if (hist.length < 2) return;

    const padX = 2;
    const stepX = (w - padX * 2) / Math.max(1, 59);
    const offset = Math.max(0, 60 - hist.length);

    ctx.beginPath();
    hist.forEach((sample, idx) => {
      const x = padX + (offset + idx) * stepX;
      const y = h - 4 - ((sample.speedBps || 0) / maxVal) * (h - 14);
      if (idx === 0) ctx.moveTo(x, y);
      else ctx.lineTo(x, y);
    });

    ctx.strokeStyle = "#0A84FF";
    ctx.lineWidth = 2;
    ctx.stroke();

    const lastX = padX + (offset + hist.length - 1) * stepX;
    const firstX = padX + offset * stepX;
    ctx.lineTo(lastX, h);
    ctx.lineTo(firstX, h);
    ctx.closePath();

    const grad = ctx.createLinearGradient(0, 0, 0, h);
    grad.addColorStop(0, "rgba(10, 132, 255, 0.30)");
    grad.addColorStop(1, "rgba(10, 132, 255, 0.01)");
    ctx.fillStyle = grad;
    ctx.fill();
  }

  function renderInspector() {
    renderSpeedChart();
    const task = getFocusedTask();
    $("btn-open-details").disabled = !task;

    if (!task) {
      $("inspector-selected-name").textContent = "Global Activity";
      $("inspector-seg-summary").textContent = "No download selected";
      $("inspector-bytemap").innerHTML = "";
      $("inspector-threads").innerHTML = "";
      return;
    }

    $("inspector-selected-name").textContent = task.fileName;
    const segs = task.segments || [];
    $("inspector-seg-summary").textContent = `${segs.length} segment(s) • ${formatBytes(task.downloaded)} / ${formatBytes(task.totalSize)}`;
    renderByteMap($("inspector-bytemap"), task);

    $("inspector-threads").innerHTML = segs
      .map((s) => {
        const segLen = Math.max(1, s.end - s.start);
        const pct = Math.min(100, Math.max(0, ((s.current - s.start) / segLen) * 100));
        return `<div class="thread-chip">
          <div class="thread-chip-top">
            <span class="mono">#${s.id} (${escapeHTML(s.state)})</span>
            <span class="mono">${s.state === "downloading" ? formatSpeed(s.speedBps) : `${pct.toFixed(0)}%`}</span>
          </div>
          <div class="progress-track">
            <div class="progress-fill ${s.state === "completed" ? "completed" : ""}" style="width:${pct.toFixed(1)}%"></div>
          </div>
        </div>`;
      })
      .join("");
  }

  // Context Menu
  function showContextMenu(x, y, taskId) {
    const menu = $("context-menu");
    const task = state.tasks.find((t) => t.id === taskId);
    if (!task) return;

    $("ctx-open-file").classList.toggle("hidden", task.status !== "completed");
    $("ctx-resume").classList.toggle("hidden", !["paused", "queued", "error", "canceled"].includes(task.status));
    $("ctx-pause").classList.toggle("hidden", !["downloading", "probing"].includes(task.status));
    $("ctx-refresh-url").classList.toggle("hidden", task.status === "completed");

    menu.dataset.taskId = taskId;
    menu.classList.remove("hidden");

    const mw = menu.offsetWidth || 215;
    const mh = menu.offsetHeight || 280;
    const left = Math.min(x, window.innerWidth - mw - 8);
    const top = Math.min(y, window.innerHeight - mh - 8);
    menu.style.left = `${Math.max(4, left)}px`;
    menu.style.top = `${Math.max(4, top)}px`;
  }

  function hideContextMenu() {
    $("context-menu").classList.add("hidden");
  }

  function formatDuration(sec) {
    if (!sec || sec <= 0) return "";
    const h = Math.floor(sec / 3600);
    const m = Math.floor((sec % 3600) / 60);
    const s = Math.floor(sec % 60);
    const pad = (n) => String(n).padStart(2, "0");
    return h > 0 ? `${h}:${pad(m)}:${pad(s)}` : `${m}:${pad(s)}`;
  }

  function setAddModalPlaylistMode(isPlaylist) {
    const card = document.querySelector("#modal-add .modal-card");
    if (card) {
      card.classList.toggle("modal-lg", isPlaylist);
      card.classList.toggle("modal-md", !isPlaylist);
    }
    $("add-playlist-panel").classList.toggle("hidden", !isPlaylist);
    $("add-filename-row").classList.toggle("hidden", isPlaylist);
    if (isPlaylist) {
      $("add-video-panel").classList.add("hidden");
      updatePlaylistSelectionUI();
    } else {
      $("btn-add-queue").textContent = "Download Later (Queue)";
      $("btn-add-start").textContent = "Start Download";
    }
  }

  function applySelectedPlaylistFormat() {
    const vp = state.lastVideoProbe;
    if (!vp || !vp.isPlaylist) return;
    const sel = $("add-playlist-format-select");
    const chosen = (vp.formats || []).find((f) => f.id === sel.value) || (vp.formats || [])[0];
    if (!chosen) return;
    const catName = chosen.audioOnly ? "Music" : "Video";
    const catOpts = Array.from($("add-category-select").options).map((o) => o.value);
    if (catOpts.includes(catName)) {
      $("add-category-select").value = catName;
    }
    if (state.settings.baseDownloadDir) {
      const sep = state.settings.baseDownloadDir.includes("\\") ? "\\" : "/";
      $("add-savedir-input").value = `${state.settings.baseDownloadDir}${sep}${catName}`;
    }
  }

  function visiblePlaylistEntries() {
    const q = (state.playlistFilter || "").trim().toLowerCase();
    if (!q) return state.playlistEntries;
    return state.playlistEntries.filter(
      (e) =>
        (e.title || "").toLowerCase().includes(q) ||
        (e.uploader || "").toLowerCase().includes(q) ||
        String(e.index).includes(q)
    );
  }

  function updatePlaylistSelectionUI() {
    const selected = state.playlistEntries.filter((e) => !e.unavailable && e._checked).length;
    $("add-playlist-selected-label").textContent = `${selected} selected`;
    if (!$("add-playlist-panel").classList.contains("hidden")) {
      $("btn-add-queue").textContent = `Queue Selected (${selected})`;
      $("btn-add-start").textContent = `Download Selected (${selected})`;
    }
  }

  function renderPlaylistEntries() {
    const container = $("add-playlist-entries");
    const visible = visiblePlaylistEntries();
    if (visible.length === 0) {
      container.innerHTML = `<div class="playlist-entry-row unavailable"><span></span><span></span><span class="playlist-entry-title">No matching videos</span><span></span></div>`;
      updatePlaylistSelectionUI();
      return;
    }
    container.innerHTML = visible
      .map((e) => {
        const disabledAttr = e.unavailable ? "disabled" : "";
        const checkedAttr = !e.unavailable && e._checked ? "checked" : "";
        const dur = e.unavailable ? "N/A" : formatDuration(e.durationSec) || "--";
        return `<label class="playlist-entry-row ${e.unavailable ? "unavailable" : ""}">
          <input type="checkbox" class="playlist-entry-chk" data-url="${escapeHTML(e.url)}" data-idx="${e.index}" ${checkedAttr} ${disabledAttr} />
          <span class="playlist-entry-idx mono">#${e.index}</span>
          <span class="playlist-entry-title" title="${escapeHTML(e.title)}">${escapeHTML(e.title)}</span>
          <span class="playlist-entry-dur mono">${escapeHTML(dur)}</span>
        </label>`;
      })
      .join("");

    container.querySelectorAll(".playlist-entry-chk").forEach((chk) => {
      chk.onchange = () => {
        const idx = Number(chk.dataset.idx);
        const targetURL = chk.dataset.url;
        const item = state.playlistEntries.find((e) => e.index === idx && e.url === targetURL);
        if (item && !item.unavailable) {
          item._checked = chk.checked;
        }
        updatePlaylistSelectionUI();
      };
    });
    updatePlaylistSelectionUI();
  }

  // Modal: Add New Download
  function openAddModal(prefill = {}) {
    $("add-url-input").value = prefill.url || "";
    $("add-filename-input").value = prefill.fileName || "";
    $("add-filename-input").dataset.autoFilled = prefill.fileName ? "false" : "true";
    $("add-cookies").value = prefill.cookies || "";
    $("add-referer").value = prefill.referer || "";
    $("add-useragent").value = prefill.userAgent || "";
    $("add-username").value = "";
    $("add-password").value = "";
    $("add-speedlimit-kbps").value = "0";
    $("add-checksum").value = "";
    $("add-probe-status").classList.add("hidden");
    $("add-video-panel").classList.add("hidden");
    $("btn-load-companion-playlist").classList.add("hidden");
    $("add-format-select").innerHTML = "";
    $("add-subtitle-select").innerHTML = `<option value="">None</option>`;
    $("add-embed-subs").checked = true;
    $("add-subtitles-row").classList.add("hidden");
    $("add-playlist-format-select").innerHTML = "";
    $("add-playlist-subtitle-select").value = "";
    $("add-playlist-embed-subs").checked = true;
    $("add-playlist-filter").value = "";
    $("add-playlist-entries").innerHTML = "";
    state.playlistEntries = [];
    state.playlistFilter = "";
    state.lastProbedURL = "";
    state.lastProbeResult = null;
    state.lastVideoProbe = null;
    state.pendingCookieEntries = Array.isArray(prefill.cookieEntries) ? prefill.cookieEntries : [];
    state.pendingVideoTitle = prefill.title || "";
    setAddModalPlaylistMode(false);

    const defThreads = state.settings.defaultConnections || 8;
    $("add-threads-range").value = defThreads;
    $("add-threads-value").textContent = String(defThreads);

    $("add-category-select").innerHTML = state.categories
      .map((c) => `<option value="${escapeHTML(c.name)}">${escapeHTML(c.name)}</option>`)
      .join("");
    $("add-queue-select").innerHTML = state.queues
      .map((q) => `<option value="${escapeHTML(q.id)}">${escapeHTML(q.name)}</option>`)
      .join("");
    $("add-savedir-input").value = state.settings.baseDownloadDir || "";

    $("modal-add").classList.remove("hidden");
    setTimeout(() => $("add-url-input").focus(), 30);

    if (prefill.url) {
      if (prefill.isVideoStream) {
        probeVideoStreamURL(prefill.url);
      } else {
        probeAddURL();
      }
    }
  }

  function applySelectedVideoFormat() {
    const vp = state.lastVideoProbe;
    if (!vp) return;
    const sel = $("add-format-select");
    const chosen = (vp.formats || []).find((f) => f.id === sel.value) || (vp.formats || [])[0];
    if (!chosen) return;

    const ext = chosen.ext || (chosen.audioOnly ? "mp3" : "mp4");
    const baseName = ($("add-filename-input").value.trim() || vp.suggestedFileName || "video.mp4").replace(/\.[^.\/\\]+$/, "");
    $("add-filename-input").value = `${baseName}.${ext}`;
    $("add-filename-input").dataset.autoFilled = "true";

    const proto = chosen.protocol || vp.protocol || "ytdlp";
    $("add-subtitles-row").classList.toggle("hidden", proto !== "ytdlp" || Boolean(chosen.audioOnly));

    const catName = chosen.audioOnly ? "Music" : "Video";
    const catOpts = Array.from($("add-category-select").options).map((o) => o.value);
    if (catOpts.includes(catName)) {
      $("add-category-select").value = catName;
    }
    if (state.settings.baseDownloadDir) {
      const sep = state.settings.baseDownloadDir.includes("\\") ? "\\" : "/";
      $("add-savedir-input").value = `${state.settings.baseDownloadDir}${sep}${catName}`;
    }
  }

  async function probeVideoStreamURL(url, opts = {}) {
    url = (url || $("add-url-input").value || "").trim();
    if (!url || !/^https?:\/\//i.test(url)) return;

    const banner = $("add-probe-status");
    banner.className = "probe-banner";
    banner.textContent = opts.includePlaylist
      ? "Loading playlist episodes..."
      : "Extracting video stream formats & qualities (first run may download yt-dlp)...";
    banner.classList.remove("hidden");
    $("add-video-panel").classList.add("hidden");
    $("btn-load-companion-playlist").classList.add("hidden");
    setAddModalPlaylistMode(false);

    try {
      const vp = await api("/api/video/probe", {
        method: "POST",
        body: JSON.stringify({
          url,
          title: state.pendingVideoTitle || "",
          cookies: $("add-cookies").value.trim(),
          cookieEntries: state.pendingCookieEntries || [],
          referer: $("add-referer").value.trim(),
          userAgent: $("add-useragent").value.trim(),
          includePlaylist: Boolean(opts.includePlaylist),
        }),
      });
      state.lastProbedURL = url;
      state.lastVideoProbe = vp;
      state.lastProbeResult = null;

      if (vp.isPlaylist) {
        $("add-playlist-title").textContent = vp.title || "Playlist";
        $("add-playlist-count").textContent = `${vp.playlistCount || (vp.entries || []).length} videos`;
        $("add-playlist-uploader").textContent = vp.uploader || "";
        const plSel = $("add-playlist-format-select");
        plSel.innerHTML = (vp.formats || [])
          .map((f) => `<option value="${escapeHTML(f.id)}">${escapeHTML(f.label)}</option>`)
          .join("");
        plSel.onchange = applySelectedPlaylistFormat;
        state.playlistEntries = (vp.entries || []).map((e) => ({ ...e, _checked: !e.unavailable }));
        state.playlistFilter = "";
        $("add-playlist-filter").value = "";
        applySelectedPlaylistFormat();
        setAddModalPlaylistMode(true);
        renderPlaylistEntries();
        banner.textContent = `Playlist detected (${vp.playlistCount || state.playlistEntries.length} videos) — pick episodes & shared quality below`;
        return;
      }

      setAddModalPlaylistMode(false);
      const panel = $("add-video-panel");
      $("add-video-title").textContent = vp.title || "Video Stream";
      const badge = $("add-video-proto-badge");
      badge.textContent = vp.extractor || (vp.protocol === "hls" ? "HLS" : vp.protocol === "dash" ? "DASH" : "STREAM");
      badge.className = `proto-badge ${vp.protocol === "hls" ? "hls" : vp.protocol === "dash" ? "dash" : ""}`;
      $("add-video-duration").textContent = formatDuration(vp.durationSec);
      $("add-video-uploader").textContent = vp.uploader || "";

      const companionBtn = $("btn-load-companion-playlist");
      if (vp.hasPlaylist && vp.playlistUrl) {
        companionBtn.classList.remove("hidden");
        companionBtn.onclick = () => {
          $("add-url-input").value = vp.playlistUrl;
          probeVideoStreamURL(vp.playlistUrl, { includePlaylist: true });
        };
      } else {
        companionBtn.classList.add("hidden");
      }

      const thumb = $("add-video-thumb");
      if (vp.thumbnail) {
        thumb.src = vp.thumbnail;
        thumb.classList.remove("hidden");
      } else {
        thumb.classList.add("hidden");
      }

      const sel = $("add-format-select");
      sel.innerHTML = (vp.formats || [])
        .map((f) => {
          const szText = f.sizeApprox > 0 ? ` • ~${formatBytes(f.sizeApprox)}` : "";
          return `<option value="${escapeHTML(f.id)}">${escapeHTML(f.label + szText)}</option>`;
        })
        .join("");
      sel.onchange = applySelectedVideoFormat;

      const subSel = $("add-subtitle-select");
      if (vp.protocol === "ytdlp") {
        const subs = vp.subtitles || [];
        let subOpts = `<option value="">None</option>`;
        if (subs.length > 0) {
          subOpts += subs
            .map((s) => `<option value="${escapeHTML(s.lang)}|${s.auto ? "1" : "0"}">${escapeHTML(s.label)}</option>`)
            .join("");
          subOpts += `<option value="all|0">All manual subtitles (all)</option>`;
        } else {
          subOpts += `<option value="en|1">English (en, auto fallback)</option>`;
        }
        subSel.innerHTML = subOpts;
        $("add-subtitles-row").classList.remove("hidden");
      } else {
        subSel.innerHTML = `<option value="">None</option>`;
        $("add-subtitles-row").classList.add("hidden");
      }

      $("add-filename-input").value = vp.suggestedFileName || "video.mp4";
      $("add-filename-input").dataset.autoFilled = "true";
      applySelectedVideoFormat();

      panel.classList.remove("hidden");
      banner.textContent = `Video stream ready (${(vp.formats || []).length} formats detected) — choose quality below`;
    } catch (err) {
      state.lastVideoProbe = null;
      setAddModalPlaylistMode(false);
      banner.className = "probe-banner error";
      banner.textContent = `Stream detection failed: ${err.message}`;
    }
  }

  async function probeAddURL() {
    const url = $("add-url-input").value.trim();
    if (!url || !/^https?:\/\//i.test(url)) return;

    const banner = $("add-probe-status");
    banner.className = "probe-banner";
    banner.textContent = "Probing remote server...";
    banner.classList.remove("hidden");
    $("add-video-panel").classList.add("hidden");
    $("btn-load-companion-playlist").classList.add("hidden");
    setAddModalPlaylistMode(false);
    state.lastVideoProbe = null;

    try {
      const res = await api("/api/probe", {
        method: "POST",
        body: JSON.stringify({
          url,
          cookies: $("add-cookies").value.trim(),
          cookieEntries: state.pendingCookieEntries || [],
          referer: $("add-referer").value.trim(),
          userAgent: $("add-useragent").value.trim(),
          username: $("add-username").value,
          password: $("add-password").value,
        }),
      });
      state.lastProbedURL = url;
      state.lastProbeResult = res;

      if (res.isStream) {
        await probeVideoStreamURL(url);
        return;
      }

      if (!$("add-filename-input").value.trim() || $("add-filename-input").dataset.autoFilled === "true") {
        $("add-filename-input").value = res.fileName || "";
        $("add-filename-input").dataset.autoFilled = "true";
      }
      $("add-category-select").value = res.category || "General";
      $("add-savedir-input").value = res.saveDir || state.settings.baseDownloadDir || "";

      if (res.isWebPage) {
        banner.innerHTML = `<div class="probe-banner-row"><span>This URL returned an HTML webpage.</span><button id="btn-detect-page-video" class="btn btn-primary btn-mini" type="button">Detect Video Stream</button></div>`;
        const detBtn = $("btn-detect-page-video");
        if (detBtn) detBtn.onclick = () => probeVideoStreamURL(url);
        return;
      }

      const rangeText = res.acceptRanges ? "Multi-connection Resume Supported" : "Single Stream (No Range)";
      banner.textContent = `Ready • Size: ${formatBytes(res.totalSize)} • ${rangeText} • HTTP ${res.statusCode}`;
    } catch (err) {
      state.lastProbeResult = null;
      banner.className = "probe-banner error";
      banner.innerHTML = `<div class="probe-banner-row"><span>Probe failed: ${escapeHTML(err.message)}</span><button id="btn-try-video-probe" class="btn btn-subtle btn-mini" type="button">Try Video Extractor</button></div>`;
      const tvBtn = $("btn-try-video-probe");
      if (tvBtn) tvBtn.onclick = () => probeVideoStreamURL(url);
    }
  }

  async function submitAddDownload(startNow) {
    const url = $("add-url-input").value.trim();
    if (!url) {
      showStatusToast("Please enter a valid download URL.", true);
      return;
    }

    if (state.lastVideoProbe && state.lastVideoProbe.isPlaylist && state.lastProbedURL === url) {
      const selected = state.playlistEntries
        .filter((e) => !e.unavailable && e._checked)
        .map((e) => ({
          index: e.index,
          url: e.url,
          title: e.title,
          thumbnailUrl: e.thumbnail || "",
          durationSec: e.durationSec || 0,
        }));
      if (selected.length === 0) {
        showStatusToast("Select at least one playlist episode.", true);
        return;
      }
      const plFormatId = $("add-playlist-format-select").value || "best";
      const plSubLang = $("add-playlist-subtitle-select").value;
      const plIsAudio = plFormatId === "audio-mp3" || plFormatId === "audio-m4a";
      try {
        const res = await api("/api/downloads/playlist", {
          method: "POST",
          body: JSON.stringify({
            playlistTitle: state.lastVideoProbe.title || "",
            items: selected,
            formatId: plFormatId,
            protocol: "ytdlp",
            queueId: $("add-queue-select").value,
            category: $("add-category-select").value,
            saveDir: $("add-savedir-input").value.trim(),
            createSubdir: $("add-playlist-subdir").checked,
            prefixIndex: $("add-playlist-prefix").checked,
            maxConnections: Number($("add-threads-range").value) || 8,
            speedLimitBps: Math.max(0, Number($("add-speedlimit-kbps").value || 0)) * 1024,
            startQueue: startNow,
            subtitleLang: !plIsAudio && plSubLang ? plSubLang : "",
            embedSubtitles: !plIsAudio && Boolean(plSubLang) && $("add-playlist-embed-subs").checked,
            autoSubtitles: !plIsAudio && Boolean(plSubLang),
            cookies: $("add-cookies").value.trim(),
            cookieEntries: state.pendingCookieEntries || [],
            referer: $("add-referer").value.trim(),
            userAgent: $("add-useragent").value.trim(),
          }),
        });
        $("modal-add").classList.add("hidden");
        const snap = await api("/api/state");
        applySnapshot(snap);
        showStatusToast(startNow ? `Started playlist (${res.count} videos)` : `Queued ${res.count} playlist videos`);
      } catch (err) {
        showStatusToast(err.message, true);
      }
      return;
    }

    const payload = {
      url,
      fileName: $("add-filename-input").value.trim(),
      saveDir: $("add-savedir-input").value.trim(),
      category: $("add-category-select").value,
      queueId: $("add-queue-select").value,
      maxConnections: Number($("add-threads-range").value) || 8,
      speedLimitBps: Math.max(0, Number($("add-speedlimit-kbps").value || 0)) * 1024,
      startNow,
      cookies: $("add-cookies").value.trim(),
      cookieEntries: state.pendingCookieEntries || [],
      referer: $("add-referer").value.trim(),
      userAgent: $("add-useragent").value.trim(),
      username: $("add-username").value,
      password: $("add-password").value,
      expectedChecksum: $("add-checksum").value.trim(),
      checksumAlgo: $("add-checksum-algo").value,
    };

    if (state.lastVideoProbe && state.lastProbedURL === url) {
      const vp = state.lastVideoProbe;
      const chosenId = $("add-format-select").value;
      const chosenFmt = (vp.formats || []).find((f) => f.id === chosenId);
      payload.protocol = (chosenFmt && chosenFmt.protocol) || vp.protocol || "ytdlp";
      payload.formatId = chosenId || "best";
      payload.videoTitle = vp.title || "";
      payload.thumbnailUrl = vp.thumbnail || "";
      payload.durationSec = vp.durationSec || 0;

      const subRaw = $("add-subtitle-select").value;
      if (subRaw && payload.protocol === "ytdlp" && !(chosenFmt && chosenFmt.audioOnly)) {
        const [subLang, autoFlag] = subRaw.split("|");
        payload.subtitleLang = subLang || "";
        payload.autoSubtitles = autoFlag === "1";
        payload.embedSubtitles = $("add-embed-subs").checked;
      }
    } else if (state.lastProbeResult && state.lastProbedURL === url) {
      payload.knownTotalSize = state.lastProbeResult.totalSize;
      payload.knownAcceptRanges = state.lastProbeResult.acceptRanges;
      payload.knownContentType = state.lastProbeResult.contentType;
      payload.knownFinalUrl = state.lastProbeResult.finalUrl;
    }

    try {
      const task = await api("/api/downloads", { method: "POST", body: JSON.stringify(payload) });
      $("modal-add").classList.add("hidden");
      state.focusedId = task.id;
      upsertTask(task);
      showStatusToast(startNow ? `Started ${task.fileName}` : `Queued ${task.fileName}`);
    } catch (err) {
      showStatusToast(err.message, true);
    }
  }

  // Modal: Details Dialog
  async function openDetailsModal(id) {
    state.detailsTaskId = id;
    $("modal-details").classList.remove("hidden");
    try {
      const task = await api(`/api/downloads/${encodeURIComponent(id)}`);
      upsertTask(task);
    } catch {
      // Fallback to cached task
    }
    renderDetailsModal();
  }

  function renderDetailsModal() {
    const task = state.tasks.find((t) => t.id === state.detailsTaskId);
    if (!task) return;

    $("details-title").textContent = task.fileName;
    $("details-url-sub").textContent = task.url;
    $("details-status").textContent = task.status;
    $("details-size").textContent = formatBytes(task.totalSize);
    $("details-downloaded").textContent = formatBytes(task.downloaded);
    $("details-speed").textContent = task.status === "downloading" ? formatSpeed(task.speedBps) : "0 B/s";
    $("details-eta").textContent = task.status === "downloading" ? formatETA(task.etaSeconds) : "--";
    $("details-resume").textContent = task.acceptRanges ? "Yes (HTTP Range)" : "No";

    const pct = task.totalSize > 0 ? Math.min(100, (task.downloaded / task.totalSize) * 100) : task.status === "completed" ? 100 : 0;
    const fill = $("details-progress-fill");
    fill.style.width = `${pct.toFixed(1)}%`;
    fill.className = `progress-fill ${task.status === "completed" ? "completed" : task.status === "error" ? "error" : task.status === "paused" ? "paused" : ""}`;
    $("details-percent").textContent = `${pct.toFixed(1)}%`;

    const segs = task.segments || [];
    $("details-seg-count").textContent = `${segs.length} segment(s)`;
    renderByteMap($("details-bytemap"), task);

    $("details-threads-body").innerHTML = segs
      .map((s) => {
        const len = Math.max(1, s.end - s.start);
        const spct = Math.min(100, Math.max(0, ((s.current - s.start) / len) * 100));
        return `<tr>
          <td class="mono">#${s.id}</td>
          <td class="mono">${formatBytes(s.start)} – ${s.end > 0 ? formatBytes(s.end) : "?"}</td>
          <td class="mono">${spct.toFixed(1)}% (${formatBytes(s.current - s.start)})</td>
          <td class="mono">${s.state === "downloading" ? formatSpeed(s.speedBps) : "--"}</td>
          <td><span class="status-pill status-${s.state === "completed" ? "completed" : s.state === "downloading" ? "downloading" : s.state === "error" ? "error" : "paused"}">${escapeHTML(s.state)}</span></td>
        </tr>`;
      })
      .join("");

    $("details-logs-list").innerHTML = (task.logs || [])
      .map((l) => {
        const ts = new Date(l.time).toLocaleTimeString();
        return `<div class="log-line-${escapeHTML(l.level)}">[${ts}] ${escapeHTML(l.message)}</div>`;
      })
      .join("");

    $("details-target-path").value = task.targetPath || "";
    $("details-sha256").value = task.computedSha256 || "";
    $("details-md5").value = task.computedMd5 || "";

    const badge = $("details-checksum-badge");
    if (task.checksumVerified === true) {
      badge.className = "badge ok";
      badge.textContent = "Checksum Verified";
      badge.classList.remove("hidden");
    } else if (task.checksumVerified === false) {
      badge.className = "badge fail";
      badge.textContent = "Checksum Mismatch";
      badge.classList.remove("hidden");
    } else {
      badge.classList.add("hidden");
    }

    const prBtn = $("btn-details-pause-resume");
    if (task.status === "completed") {
      prBtn.textContent = "Open File";
      prBtn.onclick = () => api(`/api/downloads/${encodeURIComponent(task.id)}/open-file`, { method: "POST" }).catch((e) => showStatusToast(e.message, true));
    } else if (task.status === "downloading" || task.status === "probing") {
      prBtn.textContent = "Pause";
      prBtn.onclick = () => api(`/api/downloads/${encodeURIComponent(task.id)}/pause`, { method: "POST" }).catch((e) => showStatusToast(e.message, true));
    } else {
      prBtn.textContent = "Resume";
      prBtn.onclick = () => api(`/api/downloads/${encodeURIComponent(task.id)}/resume`, { method: "POST" }).catch((e) => showStatusToast(e.message, true));
    }
  }

  // Modal: Refresh URL
  function openRefreshModal(id) {
    const task = state.tasks.find((t) => t.id === id);
    if (!task) return;
    state.refreshTaskId = id;
    $("refresh-info-banner").textContent = `Preserving ${formatBytes(task.downloaded)} already downloaded for "${task.fileName}".`;
    $("refresh-new-url").value = task.url || "";
    $("refresh-referer").value = task.referer || "";
    $("refresh-cookies").value = task.cookies || "";
    $("modal-refresh-url").classList.remove("hidden");
  }

  // Modal: Batch & Grabber
  function openBatchGrabberModal(tabName = "batch", grabURL = "") {
    $("batch-queue-select").innerHTML = state.queues
      .map((q) => `<option value="${escapeHTML(q.id)}">${escapeHTML(q.name)}</option>`)
      .join("");
    $("batch-threads").value = state.settings.defaultConnections || 8;
    switchBatchTab(tabName);
    if (grabURL) {
      $("grab-url-input").value = grabURL;
    }
    $("modal-batch-grabber").classList.remove("hidden");
  }

  function switchBatchTab(name) {
    $("tab-btn-batch").classList.toggle("active", name === "batch");
    $("tab-btn-grabber").classList.toggle("active", name === "grabber");
    $("tab-pane-batch").classList.toggle("active", name === "batch");
    $("tab-pane-grabber").classList.toggle("active", name === "grabber");
  }

  function expandBatchPatternClient(pattern, from, to, padWidth) {
    pattern = (pattern || "").trim();
    if (!pattern) return [];

    const numMatch = pattern.match(/\[(\d+)-(\d+)\]/);
    if (numMatch) {
      const startStr = numMatch[1];
      const endStr = numMatch[2];
      const startVal = parseInt(startStr, 10);
      const endVal = parseInt(endStr, 10);
      if (Number.isNaN(startVal) || Number.isNaN(endVal) || startVal > endVal) {
        throw new Error("Invalid numeric range in pattern");
      }
      if (endVal - startVal + 1 > 500) {
        throw new Error("Expanded batch exceeds maximum limit of 500 URLs");
      }
      const shouldPad = startStr.startsWith("0") || (startStr.length > 1 && startStr.length === endStr.length);
      const width = shouldPad ? startStr.length : 0;
      const out = [];
      for (let i = startVal; i <= endVal; i++) {
        const token = width > 0 ? String(i).padStart(width, "0") : String(i);
        out.push(pattern.replace(numMatch[0], token));
      }
      return out;
    }

    const charMatch = pattern.match(/\[([a-zA-Z])-([a-zA-Z])\]/);
    if (charMatch) {
      const startCh = charMatch[1].charCodeAt(0);
      const endCh = charMatch[2].charCodeAt(0);
      if (startCh > endCh) throw new Error("Character range start must be <= end");
      if (endCh - startCh + 1 > 500) throw new Error("Expanded batch exceeds maximum limit of 500 URLs");
      const out = [];
      for (let c = startCh; c <= endCh; c++) {
        out.push(pattern.replace(charMatch[0], String.fromCharCode(c)));
      }
      return out;
    }

    if (pattern.includes("*")) {
      if (from > to) throw new Error("'From' must be <= 'To'");
      if (to - from + 1 > 500) throw new Error("Expanded batch exceeds maximum limit of 500 URLs");
      const pad = Math.max(0, padWidth || 0);
      const out = [];
      for (let i = from; i <= to; i++) {
        const token = pad > 0 ? String(i).padStart(pad, "0") : String(i);
        out.push(pattern.replace("*", token));
      }
      return out;
    }

    return [pattern];
  }

  function previewBatch() {
    const pattern = $("batch-pattern-input").value.trim();
    const rawLines = $("batch-urls-textarea")
      .value.split(/\r?\n/)
      .map((s) => s.trim())
      .filter(Boolean);
    try {
      const from = Number($("batch-from").value) || 0;
      const to = Number($("batch-to").value) || 0;
      const padWidth = Number($("batch-pad").value) || 0;
      const urls = [];
      const seen = new Set();
      const addUnique = (u) => {
        if (u && !seen.has(u)) {
          seen.add(u);
          urls.push(u);
        }
      };
      if (pattern) {
        expandBatchPatternClient(pattern, from, to, padWidth).forEach(addUnique);
      }
      rawLines.forEach(addUnique);
      $("batch-preview-count").textContent = `${urls.length} URLs`;
      $("batch-preview-list").innerHTML = urls.map((u) => `<div>${escapeHTML(u)}</div>`).join("");
    } catch (err) {
      $("batch-preview-count").textContent = "0 URLs";
      $("batch-preview-list").innerHTML = "";
      showStatusToast(err.message, true);
    }
  }

  async function submitBatch(startNow) {
    const pattern = $("batch-pattern-input").value.trim();
    const rawLines = $("batch-urls-textarea")
      .value.split(/\r?\n/)
      .map((s) => s.trim())
      .filter(Boolean);
    try {
      const res = await api("/api/downloads/batch", {
        method: "POST",
        body: JSON.stringify({
          pattern,
          from: Number($("batch-from").value) || 1,
          to: Number($("batch-to").value) || 10,
          padWidth: Number($("batch-pad").value) || 0,
          urls: rawLines,
          queueId: $("batch-queue-select").value,
          maxConnections: Number($("batch-threads").value) || 8,
          startNow,
        }),
      });
      $("modal-batch-grabber").classList.add("hidden");
      showStatusToast(`Added ${res.count} batch download(s)`);
      const snap = await api("/api/state");
      applySnapshot(snap);
    } catch (err) {
      showStatusToast(err.message, true);
    }
  }

  async function runSiteGrabber() {
    const url = $("grab-url-input").value.trim();
    if (!url) {
      showStatusToast("Enter a webpage URL to scan.", true);
      return;
    }
    $("grab-count-label").textContent = "Scanning webpage...";
    try {
      const res = await api("/api/grabber", {
        method: "POST",
        body: JSON.stringify({
          url,
          probeSizes: $("grab-probe-sizes").checked,
        }),
      });
      state.grabItems = (res.items || []).map((it, idx) => ({ ...it, _idx: idx, _checked: it.category !== "Images" }));
      state.grabCategoryFilter = "All";
      renderGrabberResults();
    } catch (err) {
      $("grab-count-label").textContent = "Scan failed";
      showStatusToast(err.message, true);
    }
  }

  function renderGrabberResults() {
    const cats = ["All", "Video", "Music", "Compressed", "Documents", "Programs", "Images", "Other"];
    const counts = { All: state.grabItems.length };
    for (const it of state.grabItems) {
      counts[it.category] = (counts[it.category] || 0) + 1;
    }
    $("grab-filter-pills").innerHTML = cats
      .filter((c) => c === "All" || counts[c] > 0)
      .map(
        (c) => `<button class="filter-pill ${state.grabCategoryFilter === c ? "active" : ""}" data-cat="${c}">${c} (${counts[c] || 0})</button>`
      )
      .join("");

    $("grab-filter-pills").querySelectorAll(".filter-pill").forEach((btn) => {
      btn.onclick = () => {
        state.grabCategoryFilter = btn.dataset.cat;
        renderGrabberResults();
      };
    });

    const visible = state.grabItems.filter((it) => state.grabCategoryFilter === "All" || it.category === state.grabCategoryFilter);
    $("grab-count-label").textContent = `${visible.length} shown (${state.grabItems.filter((i) => i._checked).length} selected)`;

    $("grab-results-body").innerHTML = visible
      .map(
        (it) => `<tr>
        <td><input type="checkbox" class="grab-item-chk" data-idx="${it._idx}" ${it._checked ? "checked" : ""} /></td>
        <td title="${escapeHTML(it.url)}">${escapeHTML(it.fileName)}</td>
        <td>${escapeHTML(it.category)}</td>
        <td class="mono">${it.size >= 0 ? formatBytes(it.size) : "Unknown"}</td>
      </tr>`
      )
      .join("");

    $("grab-results-body").querySelectorAll(".grab-item-chk").forEach((chk) => {
      chk.onchange = () => {
        const idx = Number(chk.dataset.idx);
        const item = state.grabItems.find((i) => i._idx === idx);
        if (item) item._checked = chk.checked;
        $("grab-count-label").textContent = `${visible.length} shown (${state.grabItems.filter((i) => i._checked).length} selected)`;
      };
    });
  }

  // Modal: Scheduler
  function openSchedulerModal() {
    if (!state.queues.find((q) => q.id === state.schedEditId)) {
      state.schedEditId = (state.queues[0] && state.queues[0].id) || "main";
    }
    renderSchedulerModal();
    $("modal-scheduler").classList.remove("hidden");
  }

  function renderSchedulerModal() {
    $("sched-queue-list").innerHTML = state.queues
      .map(
        (q) => `<li class="sched-item ${q.id === state.schedEditId ? "active" : ""}" data-id="${escapeHTML(q.id)}">
        <span>${escapeHTML(q.name)}</span>
        <span class="queue-dot ${q.running ? "running" : ""}"></span>
      </li>`
      )
      .join("");

    $("sched-queue-list").querySelectorAll(".sched-item").forEach((el) => {
      el.onclick = () => {
        state.schedEditId = el.dataset.id;
        renderSchedulerModal();
      };
    });

    const q = state.queues.find((x) => x.id === state.schedEditId) || state.queues[0];
    if (!q) return;
    $("sched-name").value = q.name || "";
    $("sched-max-concurrent").value = q.maxConcurrent || 4;
    $("sched-enabled").checked = Boolean(q.scheduleEnabled);
    $("sched-start-time").value = q.startTime || "01:00";
    $("sched-stop-time").value = q.stopTime || "06:00";
    $("sched-auto-stop").checked = Boolean(q.autoStopAtEnd);
    $("btn-sched-delete").disabled = q.id === "main" || q.id === "night";

    const dayNames = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];
    const activeDays = new Set(q.daysOfWeek || [0, 1, 2, 3, 4, 5, 6]);
    $("sched-days").innerHTML = dayNames
      .map(
        (d, idx) => `<label class="day-chip"><input type="checkbox" class="sched-day-chk" value="${idx}" ${activeDays.has(idx) ? "checked" : ""}/> ${d}</label>`
      )
      .join("");
  }

  function renderToolchainStatus(tc) {
    if (!tc) return;
    $("opt-toolchain-ytdlp").textContent = tc.ytDlpInstalled
      ? `Installed${tc.ytDlpVersion ? ` (${tc.ytDlpVersion})` : ""}`
      : "Auto-installs on first video";
    $("opt-toolchain-ytdlp").style.color = tc.ytDlpInstalled ? "var(--emerald)" : "var(--amber)";
    $("opt-toolchain-ffmpeg").textContent = tc.ffmpegInstalled
      ? "Installed"
      : "Auto-installs when needed";
    $("opt-toolchain-ffmpeg").style.color = tc.ffmpegInstalled ? "var(--emerald)" : "var(--amber)";
    $("opt-toolchain-msg").textContent = tc.message || "";
    const btn = $("btn-install-toolchain");
    if (btn) {
      btn.disabled = Boolean(tc.installing);
      btn.textContent = tc.installing ? "Working..." : "Install / Update";
    }
  }

  async function refreshToolchainStatus() {
    try {
      const tc = await api("/api/toolchain");
      renderToolchainStatus(tc);
    } catch {}
  }

  function renderUpdateStatus(u) {
    if (!u) return;
    state.updateStatus = u;
    $("opt-app-version").textContent = u.currentVersion ? `v${u.currentVersion}` : "-";

    const latestEl = $("opt-latest-version");
    const msgEl = $("opt-update-msg");
    const dlBtn = $("btn-download-update");
    const notesLink = $("link-release-notes");

    if (u.updateAvailable && u.latestVersion) {
      latestEl.textContent = `v${u.latestVersion} (available)`;
      latestEl.style.color = "var(--emerald)";
      msgEl.textContent = u.assetName
        ? `Ready to download ${u.assetName}${u.assetSize > 0 ? ` (${formatBytes(u.assetSize)})` : ""}.`
        : "A newer release is available on GitHub.";
      dlBtn.classList.toggle("hidden", !u.assetUrl);
      if (u.releaseUrl) {
        notesLink.href = u.releaseUrl;
        notesLink.classList.remove("hidden");
      } else {
        notesLink.classList.add("hidden");
      }

      if (u.latestVersion !== state.dismissedUpdateVersion) {
        $("update-toast-version").textContent = `v${u.currentVersion} → v${u.latestVersion}`;
        const toastNotes = $("link-update-toast-notes");
        if (u.releaseUrl) {
          toastNotes.href = u.releaseUrl;
          toastNotes.classList.remove("hidden");
        } else {
          toastNotes.classList.add("hidden");
        }
        $("btn-update-toast-download").classList.toggle("hidden", !u.assetUrl);
        $("update-toast").classList.remove("hidden");
      }
    } else if (u.checkedAt && u.latestVersion) {
      latestEl.textContent = `v${u.latestVersion} (up to date)`;
      latestEl.style.color = "var(--text-secondary)";
      msgEl.textContent = "You are running the latest version of HyperIDM.";
      dlBtn.classList.add("hidden");
      if (u.releaseUrl) {
        notesLink.href = u.releaseUrl;
        notesLink.classList.remove("hidden");
      } else {
        notesLink.classList.add("hidden");
      }
      $("update-toast").classList.add("hidden");
    } else {
      latestEl.textContent = "Not checked";
      latestEl.style.color = "";
      msgEl.textContent = "";
      dlBtn.classList.add("hidden");
      notesLink.classList.add("hidden");
    }
  }

  async function refreshUpdateStatus() {
    try {
      const u = await api("/api/updates");
      renderUpdateStatus(u);
    } catch {}
  }

  async function checkUpdatesNow() {
    const btn = $("btn-check-updates");
    btn.disabled = true;
    btn.textContent = "Checking...";
    $("opt-update-msg").textContent = "Querying GitHub Releases...";
    try {
      state.dismissedUpdateVersion = "";
      const u = await api("/api/updates/check", { method: "POST" });
      renderUpdateStatus(u);
      showStatusToast(u.updateAvailable ? `Update v${u.latestVersion} available!` : "HyperIDM is up to date");
    } catch (e) {
      $("opt-update-msg").textContent = `Update check failed: ${e.message}`;
      showStatusToast(e.message, true);
    } finally {
      btn.disabled = false;
      btn.textContent = "Check for Updates";
    }
  }

  async function downloadUpdateNow() {
    try {
      const task = await api("/api/updates/download", { method: "POST" });
      $("update-toast").classList.add("hidden");
      $("modal-options").classList.add("hidden");
      if (task && task.id) {
        state.focusedId = task.id;
        upsertTask(task);
      }
      showStatusToast(`Downloading update ${task.fileName || ""}`);
    } catch (e) {
      showStatusToast(e.message, true);
    }
  }

  // Modal: Options
  function openOptionsModal() {
    const s = state.settings;
    $("opt-download-dir").value = s.baseDownloadDir || "";
    $("opt-default-threads").value = s.defaultConnections || 8;
    $("opt-ext-min-kb").value = s.minInterceptSizeKb || 0;
    $("opt-proxy-url").value = s.proxyUrl || "";
    $("opt-user-agent").value = s.defaultUserAgent || "";
    $("opt-ext-list").value = (s.monitoredExtensions || []).join(", ");
    $("opt-clipboard-monitor").checked = Boolean(s.clipboardMonitor);
    $("opt-ext-capture").checked = Boolean(s.autoCaptureExt);
    $("opt-ext-dialog").checked = Boolean(s.autoShowDialogOnIntercept);
    $("opt-auto-resume").checked = Boolean(s.autoResumeOnStartup);
    $("opt-close-to-tray").checked = s.closeToTray !== false;
    $("opt-win-startup").checked = Boolean(s.launchOnWindowsStartup);
    $("opt-auto-updates").checked = s.autoCheckUpdates !== false;
    $("modal-options").classList.remove("hidden");
    refreshToolchainStatus();
    refreshUpdateStatus();
  }

  // Event Stream (SSE)
  function connectSSE() {
    const es = new EventSource("/api/events");
    es.addEventListener("snapshot", (ev) => {
      try {
        applySnapshot(JSON.parse(ev.data));
      } catch {}
    });
    es.addEventListener("task_update", (ev) => {
      try {
        upsertTask(JSON.parse(ev.data));
      } catch {}
    });
    es.addEventListener("speed_tick", (ev) => {
      try {
        const d = JSON.parse(ev.data);
        state.globalSpeedBps = d.globalSpeedBps || 0;
        state.speedHistory.push({ ts: d.ts, speedBps: state.globalSpeedBps });
        if (state.speedHistory.length > 60) state.speedHistory.shift();
        $("global-speed-badge").textContent = formatSpeed(state.globalSpeedBps);
        renderSpeedChart();
      } catch {}
    });
    es.addEventListener("clipboard_url", (ev) => {
      try {
        const d = JSON.parse(ev.data);
        if (d.url && d.url !== state.clipboardURL) {
          state.clipboardURL = d.url;
          $("clipboard-toast-filename").textContent = d.url;
          $("clipboard-toast").classList.remove("hidden");
        }
      } catch {}
    });
    es.addEventListener("open_add_modal", (ev) => {
      try {
        openAddModal(JSON.parse(ev.data));
      } catch {}
    });
    es.addEventListener("open_grabber_modal", (ev) => {
      try {
        const d = JSON.parse(ev.data);
        openBatchGrabberModal("grabber", d.url || "");
        if (d.url) runSiteGrabber();
      } catch {}
    });
    es.addEventListener("toolchain_status", (ev) => {
      try {
        const tc = JSON.parse(ev.data);
        renderToolchainStatus(tc);
        if (tc.message && !$("modal-add").classList.contains("hidden") && tc.installing) {
          const banner = $("add-probe-status");
          banner.className = "probe-banner";
          banner.textContent = tc.message;
          banner.classList.remove("hidden");
        }
      } catch {}
    });
    es.addEventListener("update_status", (ev) => {
      try {
        renderUpdateStatus(JSON.parse(ev.data));
      } catch {}
    });
    es.onerror = () => {
      $("server-status-dot").classList.add("offline");
    };
    es.onopen = () => {
      $("server-status-dot").classList.remove("offline");
    };
  }

  // Bind UI Listeners
  function bindEvents() {
    $("btn-add-url").onclick = () => openAddModal();
    $("btn-empty-add").onclick = () => openAddModal();
    $("btn-add-close").onclick = () => $("modal-add").classList.add("hidden");
    $("btn-add-cancel").onclick = () => $("modal-add").classList.add("hidden");
    $("btn-add-probe").onclick = probeAddURL;
    $("btn-install-toolchain").onclick = async () => {
      try {
        await api("/api/toolchain/install", { method: "POST" });
        showStatusToast("Installing / updating yt-dlp & FFmpeg...");
        refreshToolchainStatus();
      } catch (e) {
        showStatusToast(e.message, true);
      }
    };
    $("btn-check-updates").onclick = checkUpdatesNow;
    $("btn-download-update").onclick = downloadUpdateNow;
    $("btn-update-toast-download").onclick = downloadUpdateNow;
    $("btn-update-toast-dismiss").onclick = () => {
      if (state.updateStatus && state.updateStatus.latestVersion) {
        state.dismissedUpdateVersion = state.updateStatus.latestVersion;
      }
      $("update-toast").classList.add("hidden");
    };
    $("btn-add-start").onclick = () => submitAddDownload(true);
    $("btn-add-queue").onclick = () => submitAddDownload(false);
    $("add-threads-range").oninput = () => {
      $("add-threads-value").textContent = $("add-threads-range").value;
    };
    $("add-filename-input").oninput = () => {
      $("add-filename-input").dataset.autoFilled = "false";
    };
    $("add-playlist-filter").oninput = () => {
      state.playlistFilter = $("add-playlist-filter").value;
      renderPlaylistEntries();
    };
    $("btn-playlist-sel-all").onclick = () => {
      visiblePlaylistEntries().forEach((e) => {
        if (!e.unavailable) e._checked = true;
      });
      renderPlaylistEntries();
    };
    $("btn-playlist-sel-none").onclick = () => {
      visiblePlaylistEntries().forEach((e) => {
        e._checked = false;
      });
      renderPlaylistEntries();
    };

    let probeDebounce = null;
    $("add-url-input").oninput = () => {
      clearTimeout(probeDebounce);
      probeDebounce = setTimeout(probeAddURL, 450);
    };

    $("btn-resume-sel").onclick = async () => {
      const ids = Array.from(state.selectedIds);
      await api("/api/downloads/bulk", { method: "POST", body: JSON.stringify({ action: "resume_selected", ids }) });
    };
    $("btn-pause-sel").onclick = async () => {
      const ids = Array.from(state.selectedIds);
      await api("/api/downloads/bulk", { method: "POST", body: JSON.stringify({ action: "pause_selected", ids }) });
    };
    $("btn-stop-sel").onclick = async () => {
      await api("/api/downloads/bulk", { method: "POST", body: JSON.stringify({ action: "pause_all" }) });
      showStatusToast("Paused all active downloads");
    };
    $("btn-delete-sel").onclick = async () => {
      const ids = Array.from(state.selectedIds);
      await api("/api/downloads/bulk", { method: "POST", body: JSON.stringify({ action: "delete_selected", ids, deleteFiles: false }) });
      state.selectedIds.clear();
      const snap = await api("/api/state");
      applySnapshot(snap);
    };
    $("btn-resume-all").onclick = () => api("/api/downloads/bulk", { method: "POST", body: JSON.stringify({ action: "resume_all" }) });
    $("btn-clear-completed").onclick = async () => {
      await api("/api/downloads/bulk", { method: "POST", body: JSON.stringify({ action: "clear_completed" }) });
      const snap = await api("/api/state");
      applySnapshot(snap);
    };

    $("btn-batch-grabber").onclick = () => openBatchGrabberModal("batch");
    $("btn-batch-close").onclick = () => $("modal-batch-grabber").classList.add("hidden");
    $("tab-btn-batch").onclick = () => switchBatchTab("batch");
    $("tab-btn-grabber").onclick = () => switchBatchTab("grabber");
    $("btn-batch-preview").onclick = previewBatch;
    $("btn-batch-start").onclick = () => submitBatch(true);
    $("btn-batch-queue").onclick = () => submitBatch(false);
    $("btn-grab-scan").onclick = runSiteGrabber;
    $("btn-grab-sel-all").onclick = () => {
      state.grabItems.forEach((it) => {
        if (state.grabCategoryFilter === "All" || it.category === state.grabCategoryFilter) it._checked = true;
      });
      renderGrabberResults();
    };
    $("btn-grab-sel-none").onclick = () => {
      state.grabItems.forEach((it) => {
        if (state.grabCategoryFilter === "All" || it.category === state.grabCategoryFilter) it._checked = false;
      });
      renderGrabberResults();
    };
    $("btn-grab-download").onclick = async () => {
      const urls = state.grabItems.filter((i) => i._checked).map((i) => i.url);
      if (urls.length === 0) {
        showStatusToast("Select at least one file to download.", true);
        return;
      }
      await api("/api/downloads/batch", { method: "POST", body: JSON.stringify({ urls, startNow: true }) });
      $("modal-batch-grabber").classList.add("hidden");
      showStatusToast(`Started ${urls.length} grabbed download(s)`);
    };

    $("btn-queue-toggle").onclick = async () => {
      const q = state.queues.find((x) => x.id === state.activeQueueId) || state.queues[0];
      if (!q) return;
      await api(`/api/queues/${encodeURIComponent(q.id)}/${q.running ? "stop" : "start"}`, { method: "POST" });
    };

    $("btn-scheduler").onclick = openSchedulerModal;
    $("btn-sidebar-new-queue").onclick = openSchedulerModal;
    $("btn-sched-close").onclick = () => $("modal-scheduler").classList.add("hidden");
    $("btn-sched-new").onclick = async () => {
      try {
        const created = await api("/api/queues", {
          method: "POST",
          body: JSON.stringify({ name: `Queue ${state.queues.length + 1}`, maxConcurrent: 2, startTime: "02:00", stopTime: "06:00", daysOfWeek: [0, 1, 2, 3, 4, 5, 6] }),
        });
        state.schedEditId = created.id;
        const snap = await api("/api/state");
        applySnapshot(snap);
        renderSchedulerModal();
      } catch (e) {
        showStatusToast(e.message, true);
      }
    };
    $("btn-sched-save").onclick = async () => {
      const days = Array.from(document.querySelectorAll(".sched-day-chk:checked")).map((c) => Number(c.value));
      try {
        await api(`/api/queues/${encodeURIComponent(state.schedEditId)}`, {
          method: "PUT",
          body: JSON.stringify({
            id: state.schedEditId,
            name: $("sched-name").value.trim(),
            maxConcurrent: Number($("sched-max-concurrent").value) || 2,
            scheduleEnabled: $("sched-enabled").checked,
            startTime: $("sched-start-time").value,
            stopTime: $("sched-stop-time").value,
            daysOfWeek: days,
            autoStopAtEnd: $("sched-auto-stop").checked,
          }),
        });
        showStatusToast("Queue schedule saved");
      } catch (e) {
        showStatusToast(e.message, true);
      }
    };
    $("btn-sched-start").onclick = () => api(`/api/queues/${encodeURIComponent(state.schedEditId)}/start`, { method: "POST" });
    $("btn-sched-stop").onclick = () => api(`/api/queues/${encodeURIComponent(state.schedEditId)}/stop`, { method: "POST" });
    $("btn-sched-delete").onclick = async () => {
      try {
        await api(`/api/queues/${encodeURIComponent(state.schedEditId)}`, { method: "DELETE" });
        state.schedEditId = "main";
        const snap = await api("/api/state");
        applySnapshot(snap);
        renderSchedulerModal();
      } catch (e) {
        showStatusToast(e.message, true);
      }
    };

    $("btn-options").onclick = openOptionsModal;
    $("btn-options-close").onclick = () => $("modal-options").classList.add("hidden");
    $("btn-options-cancel").onclick = () => $("modal-options").classList.add("hidden");
    $("btn-options-save").onclick = async () => {
      const updated = {
        ...state.settings,
        baseDownloadDir: $("opt-download-dir").value.trim(),
        defaultConnections: Number($("opt-default-threads").value) || 8,
        minInterceptSizeKb: Number($("opt-ext-min-kb").value) || 0,
        proxyUrl: $("opt-proxy-url").value.trim(),
        defaultUserAgent: $("opt-user-agent").value.trim(),
        monitoredExtensions: $("opt-ext-list")
          .value.split(",")
          .map((s) => s.trim())
          .filter(Boolean),
        clipboardMonitor: $("opt-clipboard-monitor").checked,
        autoCaptureExt: $("opt-ext-capture").checked,
        autoShowDialogOnIntercept: $("opt-ext-dialog").checked,
        autoResumeOnStartup: $("opt-auto-resume").checked,
        closeToTray: $("opt-close-to-tray").checked,
        launchOnWindowsStartup: $("opt-win-startup").checked,
        autoCheckUpdates: $("opt-auto-updates").checked,
      };
      try {
        await api("/api/settings", { method: "PUT", body: JSON.stringify(updated) });
        $("modal-options").classList.add("hidden");
        showStatusToast("Options saved");
      } catch (e) {
        showStatusToast(e.message, true);
      }
    };

    // Speed Limiter Controls
    const pushSpeedLimit = async () => {
      const enabled = $("chk-speed-limit").checked;
      const kbps = Math.max(16, Number($("input-speed-limit-kbps").value) || 512);
      try {
        await api("/api/speed-limit", {
          method: "PUT",
          body: JSON.stringify({ enabled, bytesPerSec: kbps * 1024 }),
        });
        showStatusToast(enabled ? `Speed limited to ${kbps} KB/s` : "Speed limit disabled");
      } catch (e) {
        showStatusToast(e.message, true);
      }
    };
    $("chk-speed-limit").onchange = pushSpeedLimit;
    $("btn-apply-speed-limit").onclick = pushSpeedLimit;
    $("input-speed-limit-kbps").onkeydown = (e) => {
      if (e.key === "Enter") {
        e.preventDefault();
        pushSpeedLimit();
      }
    };

    // Theme Switch
    $("btn-theme-toggle").onclick = async () => {
      const next = document.documentElement.getAttribute("data-theme") === "dark" ? "light" : "dark";
      applyTheme(next);
      try {
        await api("/api/settings", { method: "PUT", body: JSON.stringify({ ...state.settings, theme: next }) });
      } catch {}
    };

    // Search & Sorting & Select All
    $("input-search").oninput = () => {
      state.searchQuery = $("input-search").value.trim();
      renderTable();
    };
    $("chk-select-all").onchange = () => {
      const list = filteredTasks();
      if ($("chk-select-all").checked) list.forEach((t) => state.selectedIds.add(t.id));
      else state.selectedIds.clear();
      renderTable();
    };
    document.querySelectorAll("#downloads-table thead th.sortable").forEach((th) => {
      th.onclick = () => {
        const key = th.dataset.sort;
        if (state.sortKey === key) state.sortDir = state.sortDir === "asc" ? "desc" : "asc";
        else {
          state.sortKey = key;
          state.sortDir = "asc";
        }
        renderTable();
      };
    });

    // Inspector & Details
    $("btn-toggle-inspector").onclick = () => {
      const ins = $("inspector");
      ins.classList.toggle("collapsed");
      $("btn-toggle-inspector").textContent = ins.classList.contains("collapsed") ? "Show" : "Hide";
    };
    $("btn-open-details").onclick = () => {
      const t = getFocusedTask();
      if (t) openDetailsModal(t.id);
    };
    $("btn-details-close").onclick = () => $("modal-details").classList.add("hidden");
    ["transfer", "log", "checksum"].forEach((tab) => {
      $(`tab-btn-details-${tab}`).onclick = () => {
        ["transfer", "log", "checksum"].forEach((x) => {
          $(`tab-btn-details-${x}`).classList.toggle("active", x === tab);
          $(`tab-details-${x}`).classList.toggle("active", x === tab);
        });
      };
    });
    $("btn-details-refresh-url").onclick = () => openRefreshModal(state.detailsTaskId);
    $("btn-details-open-folder").onclick = () =>
      api(`/api/downloads/${encodeURIComponent(state.detailsTaskId)}/open-folder`, { method: "POST" }).catch((e) => showStatusToast(e.message, true));
    $("btn-run-checksum").onclick = async () => {
      try {
        const task = await api(`/api/downloads/${encodeURIComponent(state.detailsTaskId)}/checksum`, {
          method: "POST",
          body: JSON.stringify({ expectedChecksum: $("details-expected-sum").value.trim() }),
        });
        upsertTask(task);
        renderDetailsModal();
      } catch (e) {
        showStatusToast(e.message, true);
      }
    };

    // Refresh URL modal
    $("btn-refresh-close").onclick = () => $("modal-refresh-url").classList.add("hidden");
    $("btn-refresh-cancel").onclick = () => $("modal-refresh-url").classList.add("hidden");
    $("btn-refresh-submit").onclick = async () => {
      try {
        await api(`/api/downloads/${encodeURIComponent(state.refreshTaskId)}/refresh-url`, {
          method: "POST",
          body: JSON.stringify({
            url: $("refresh-new-url").value.trim(),
            referer: $("refresh-referer").value.trim(),
            cookies: $("refresh-cookies").value.trim(),
            autoResume: true,
          }),
        });
        $("modal-refresh-url").classList.add("hidden");
        showStatusToast("Download URL refreshed and resumed");
      } catch (e) {
        showStatusToast(e.message, true);
      }
    };

    // Context menu actions
    document.addEventListener("click", (e) => {
      if (!e.target.closest("#context-menu")) hideContextMenu();
    });
    $("ctx-open-file").onclick = () => {
      const id = $("context-menu").dataset.taskId;
      hideContextMenu();
      api(`/api/downloads/${encodeURIComponent(id)}/open-file`, { method: "POST" }).catch((e) => showStatusToast(e.message, true));
    };
    $("ctx-open-folder").onclick = () => {
      const id = $("context-menu").dataset.taskId;
      hideContextMenu();
      api(`/api/downloads/${encodeURIComponent(id)}/open-folder`, { method: "POST" }).catch((e) => showStatusToast(e.message, true));
    };
    $("ctx-resume").onclick = () => {
      const id = $("context-menu").dataset.taskId;
      hideContextMenu();
      api(`/api/downloads/${encodeURIComponent(id)}/resume`, { method: "POST" }).catch((e) => showStatusToast(e.message, true));
    };
    $("ctx-pause").onclick = () => {
      const id = $("context-menu").dataset.taskId;
      hideContextMenu();
      api(`/api/downloads/${encodeURIComponent(id)}/pause`, { method: "POST" }).catch((e) => showStatusToast(e.message, true));
    };
    $("ctx-cancel").onclick = () => {
      const id = $("context-menu").dataset.taskId;
      hideContextMenu();
      api(`/api/downloads/${encodeURIComponent(id)}/cancel`, { method: "POST" }).catch((e) => showStatusToast(e.message, true));
    };
    $("ctx-refresh-url").onclick = () => {
      const id = $("context-menu").dataset.taskId;
      hideContextMenu();
      openRefreshModal(id);
    };
    $("ctx-verify-checksum").onclick = async () => {
      const id = $("context-menu").dataset.taskId;
      hideContextMenu();
      await openDetailsModal(id);
      $("tab-btn-details-checksum").click();
      $("btn-run-checksum").click();
    };
    $("ctx-details").onclick = () => {
      const id = $("context-menu").dataset.taskId;
      hideContextMenu();
      openDetailsModal(id);
    };
    $("ctx-delete-entry").onclick = async () => {
      const id = $("context-menu").dataset.taskId;
      hideContextMenu();
      await api(`/api/downloads/${encodeURIComponent(id)}?deleteFile=false`, { method: "DELETE" });
      const snap = await api("/api/state");
      applySnapshot(snap);
    };
    $("ctx-delete-file").onclick = async () => {
      const id = $("context-menu").dataset.taskId;
      hideContextMenu();
      await api(`/api/downloads/${encodeURIComponent(id)}?deleteFile=true`, { method: "DELETE" });
      const snap = await api("/api/state");
      applySnapshot(snap);
    };

    // Extension guide & clipboard toast
    $("btn-ext-guide").onclick = () => $("modal-ext-guide").classList.remove("hidden");
    $("btn-ext-guide-close").onclick = () => $("modal-ext-guide").classList.add("hidden");
    $("btn-ext-guide-ok").onclick = () => $("modal-ext-guide").classList.add("hidden");

    $("btn-clipboard-add").onclick = () => {
      $("clipboard-toast").classList.add("hidden");
      openAddModal({ url: state.clipboardURL });
    };
    $("btn-clipboard-dismiss").onclick = () => $("clipboard-toast").classList.add("hidden");

    // Keyboard shortcuts
    document.addEventListener("keydown", (e) => {
      if (e.key === "Escape") {
        hideContextMenu();
        document.querySelectorAll(".modal-backdrop").forEach((m) => m.classList.add("hidden"));
      } else if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "n") {
        e.preventDefault();
        openAddModal();
      }
    });
  }

  async function init() {
    bindEvents();
    try {
      const snap = await api("/api/state");
      applySnapshot(snap);
    } catch (err) {
      showStatusToast("Connecting to HyperIDM engine...", true);
    }
    connectSSE();
    const params = new URLSearchParams(window.location.search);
    const addUrl = params.get("add");
    if (addUrl) {
      openAddModal({ url: addUrl });
    }
  }

  init();
})();
