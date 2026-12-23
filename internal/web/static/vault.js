// Progressive enhancements for /vault: lightbox preview for photos and streaming videos,
// one-time recovery key copy/print, auto-lock countdown, submit loading spinners, drag-and-drop
// upload dropzones with live XHR progress, and delete confirmation.
// Nothing here polls the server, so the idle lock timer always counts down honestly.
(function () {
  window.addEventListener("pageshow", function (e) {
    if (e.persisted) window.location.reload();
  });

  wireCopyButtons();
  wirePrintButtons();
  wireConfirmForms();
  wireLoadingForms();
  wireDropzones();
  wireCountdown();
  wireLightbox();

  function wireCopyButtons() {
    document.querySelectorAll("[data-copy-target]").forEach((button) => {
      button.addEventListener("click", async () => {
        const target = document.getElementById(button.dataset.copyTarget);
        const status = document.getElementById("vault-copy-status");
        if (!target) return;
        try {
          await navigator.clipboard.writeText(target.textContent.trim());
          if (status) status.textContent = "Recovery key copied to the clipboard.";
        } catch {
          if (status) status.textContent = "Could not copy automatically — select the key and copy it manually.";
        }
      });
    });
  }

  function wirePrintButtons() {
    document.querySelectorAll("[data-print-page]").forEach((button) => {
      button.addEventListener("click", () => window.print());
    });
  }

  function wireConfirmForms() {
    document.querySelectorAll("form[data-confirm]").forEach((form) => {
      form.addEventListener("submit", (event) => {
        if (!window.confirm(form.dataset.confirm)) {
          event.preventDefault();
        }
      });
    });
  }

  function setButtonLoading(btn, loading, label) {
    if (!btn) return;
    if (loading) {
      if (btn.dataset.origHtml === undefined) btn.dataset.origHtml = btn.innerHTML;
      btn.disabled = true;
      btn.classList.add("vault-btn-loading");
      btn.innerHTML = `<span class="vault-spinner" aria-hidden="true"></span><span>${escapeHTML(label || "Working…")}</span>`;
    } else {
      btn.disabled = false;
      btn.classList.remove("vault-btn-loading");
      if (btn.dataset.origHtml !== undefined) btn.innerHTML = btn.dataset.origHtml;
    }
  }

  function wireLoadingForms() {
    document.querySelectorAll("form[data-loading-form]").forEach((form) => {
      form.addEventListener("submit", () => {
        const btn = form.querySelector("button[type=submit]");
        if (btn && !btn.disabled) {
          setButtonLoading(btn, true, btn.dataset.loadingText || "Working…");
        }
      });
    });
  }

  function escapeHTML(str) {
    return String(str).replace(/[&<>"']/g, (ch) => (
      { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[ch]
    ));
  }

  function formatBytes(bytes) {
    if (!Number.isFinite(bytes) || bytes < 0) return "0 B";
    if (bytes < 1024) return `${bytes} B`;
    const units = ["KB", "MB", "GB", "TB"];
    let val = bytes / 1024;
    let idx = 0;
    while (val >= 1024 && idx < units.length - 1) {
      val /= 1024;
      idx += 1;
    }
    return `${val < 10 ? val.toFixed(1) : Math.round(val)} ${units[idx]}`;
  }

  function wireDropzones() {
    const objectURLs = new Set();
    window.addEventListener("beforeunload", () => {
      objectURLs.forEach((u) => URL.revokeObjectURL(u));
      objectURLs.clear();
    });

    document.querySelectorAll("form[data-dropzone-form]").forEach((form) => {
      const zone = form.querySelector("[data-dropzone]");
      const input = form.querySelector(".dropzone-input");
      const list = form.querySelector("[data-dropzone-list]");
      const meta = form.querySelector("[data-dropzone-meta]");
      const summary = form.querySelector("[data-dropzone-summary]");
      const clearBtn = form.querySelector("[data-dropzone-clear]");
      const progWrap = form.querySelector("[data-dropzone-progress]");
      const barFill = form.querySelector("[data-dropzone-bar-fill]");
      const statusEl = form.querySelector("[data-dropzone-status]");
      const errEl = form.querySelector("[data-dropzone-error]");
      const submitBtn = form.querySelector("button[type=submit]");
      if (!zone || !input || !list || !meta || !summary) return;

      let selected = [];
      let fileURLs = [];
      let uploading = false;

      function revokePreviews() {
        fileURLs.forEach((u) => {
          URL.revokeObjectURL(u);
          objectURLs.delete(u);
        });
        fileURLs = [];
      }

      function showError(msg) {
        if (!errEl) return;
        errEl.textContent = msg;
        errEl.hidden = !msg;
      }

      function renderFiles() {
        revokePreviews();
        list.innerHTML = "";
        if (selected.length === 0) {
          list.hidden = true;
          meta.hidden = true;
          return;
        }
        let totalBytes = 0;
        selected.forEach((file, idx) => {
          totalBytes += file.size || 0;
          const li = document.createElement("li");
          li.className = "dropzone-item";

          if (file.type && file.type.startsWith("image/")) {
            const img = document.createElement("img");
            const u = URL.createObjectURL(file);
            fileURLs.push(u);
            objectURLs.add(u);
            img.src = u;
            img.alt = "";
            img.className = "dropzone-thumb";
            li.append(img);
          } else {
            const icon = document.createElement("span");
            icon.className = "dropzone-thumb dropzone-thumb-icon";
            icon.setAttribute("aria-hidden", "true");
            icon.textContent = file.type && file.type.startsWith("video/") ? "▶" : "DOC";
            li.append(icon);
          }

          const info = document.createElement("div");
          info.className = "dropzone-item-info";
          const name = document.createElement("span");
          name.className = "dropzone-item-name";
          name.textContent = file.name;
          const size = document.createElement("span");
          size.className = "small muted";
          size.textContent = formatBytes(file.size);
          info.append(name, size);
          li.append(info);

          const rm = document.createElement("button");
          rm.type = "button";
          rm.className = "dropzone-remove";
          rm.setAttribute("aria-label", `Remove ${file.name}`);
          rm.textContent = "×";
          rm.disabled = uploading;
          rm.addEventListener("click", () => {
            if (uploading) return;
            selected.splice(idx, 1);
            syncInputFiles();
            renderFiles();
          });
          li.append(rm);
          list.append(li);
        });

        summary.textContent = `${selected.length} ${selected.length === 1 ? "file" : "files"} · ${formatBytes(totalBytes)}`;
        list.hidden = false;
        meta.hidden = false;
      }

      function syncInputFiles() {
        try {
          const dt = new DataTransfer();
          selected.forEach((f) => dt.items.add(f));
          input.files = dt.files;
        } catch {
          // Some older browsers forbid assigning input.files; XHR uses selected[] directly.
        }
      }

      function addFiles(fileList) {
        if (uploading || !fileList || fileList.length === 0) return;
        showError("");
        for (const f of fileList) {
          selected.push(f);
        }
        syncInputFiles();
        renderFiles();
      }

      input.addEventListener("change", () => {
        if (input.files && input.files.length > 0) {
          selected = Array.from(input.files);
          showError("");
          renderFiles();
        }
      });

      if (clearBtn) {
        clearBtn.addEventListener("click", () => {
          if (uploading) return;
          selected = [];
          input.value = "";
          showError("");
          renderFiles();
        });
      }

      ["dragenter", "dragover"].forEach((evt) => {
        zone.addEventListener(evt, (event) => {
          event.preventDefault();
          if (!uploading) zone.classList.add("dropzone-over");
        });
      });
      ["dragleave", "dragend"].forEach((evt) => {
        zone.addEventListener(evt, (event) => {
          if (!zone.contains(event.relatedTarget)) {
            zone.classList.remove("dropzone-over");
          }
        });
      });
      zone.addEventListener("drop", (event) => {
        event.preventDefault();
        zone.classList.remove("dropzone-over");
        if (event.dataTransfer && event.dataTransfer.files) {
          addFiles(event.dataTransfer.files);
        }
      });

      form.addEventListener("submit", (event) => {
        if (typeof XMLHttpRequest === "undefined" || typeof FormData === "undefined") return;
        event.preventDefault();
        if (uploading) return;
        const files = selected.length > 0 ? selected : Array.from(input.files || []);
        if (files.length === 0) {
          showError("Choose at least one file first.");
          return;
        }

        showError("");
        uploading = true;
        zone.classList.add("dropzone-busy");
        if (progWrap) progWrap.hidden = false;
        if (barFill) barFill.style.width = "0%";
        if (statusEl) statusEl.textContent = "Preparing upload…";
        setButtonLoading(submitBtn, true, submitBtn ? submitBtn.dataset.loadingText : "Uploading…");

        const data = new FormData();
        const notes = form.querySelector('[name="notes"]');
        const tags = form.querySelector('[name="tags"]');
        const albumID = form.querySelector('[name="album_id"]');
        if (notes) data.append("notes", notes.value);
        if (tags) data.append("tags", tags.value);
        if (albumID && albumID.value) data.append("album_id", albumID.value);
        for (const f of files) {
          data.append("files", f, f.name);
        }

        const xhr = new XMLHttpRequest();
        xhr.open("POST", form.action, true);
        xhr.upload.addEventListener("progress", (pe) => {
          if (!pe.lengthComputable || pe.total === 0) return;
          const pct = Math.min(100, Math.round((pe.loaded / pe.total) * 100));
          if (barFill) barFill.style.width = `${pct}%`;
          if (statusEl) {
            if (pct >= 100) {
              statusEl.textContent = "Encrypting & sealing into vault…";
            } else {
              statusEl.textContent = `Uploading ${pct}% (${formatBytes(pe.loaded)} / ${formatBytes(pe.total)})`;
            }
          }
        });
        xhr.upload.addEventListener("load", () => {
          if (barFill) barFill.style.width = "100%";
          if (statusEl) statusEl.textContent = "Encrypting & sealing into vault…";
        });
        xhr.addEventListener("load", () => {
          if (xhr.status >= 200 && xhr.status < 300) {
            const dest = xhr.responseURL || "/vault";
            revokePreviews();
            window.location.assign(dest);
            return;
          }
          uploading = false;
          zone.classList.remove("dropzone-busy");
          setButtonLoading(submitBtn, false);
          if (progWrap) progWrap.hidden = true;
          let msg = `Upload failed (HTTP ${xhr.status}).`;
          try {
            const doc = new DOMParser().parseFromString(xhr.responseText, "text/html");
            const banner = doc.querySelector(".banner.danger");
            if (banner && banner.textContent.trim()) msg = banner.textContent.trim();
          } catch {
            // Keep generic message.
          }
          showError(msg);
          renderFiles();
        });
        xhr.addEventListener("error", () => {
          uploading = false;
          zone.classList.remove("dropzone-busy");
          setButtonLoading(submitBtn, false);
          if (progWrap) progWrap.hidden = true;
          showError("Network error during upload. Check your connection and try again.");
          renderFiles();
        });
        xhr.send(data);
      });
    });
  }

  function wireCountdown() {
    const el = document.getElementById("vault-countdown");
    if (!el) return;
    let remaining = Number(el.dataset.remaining || "0");
    if (!Number.isFinite(remaining) || remaining <= 0) return;

    const timer = window.setInterval(() => {
      remaining -= 1;
      if (remaining <= 0) {
        window.clearInterval(timer);
        el.textContent = "locked";
        window.location.replace("/vault");
        return;
      }
      const mins = Math.floor(remaining / 60);
      const secs = remaining % 60;
      if (mins === 0) {
        el.textContent = `${secs}s`;
      } else if (secs === 0) {
        el.textContent = `${mins}m`;
      } else {
        el.textContent = `${mins}m ${secs}s`;
      }
    }, 1000);
  }

  function wireLightbox() {
    const grid = document.getElementById("vault-grid");
    if (!grid) return;

    const cells = Array.from(grid.querySelectorAll(".vault-cell"));
    let showing = -1;
    let framed = null;
    let scale = 1;
    let panX = 0;
    let panY = 0;
    const furthestIn = 6;
    const dragSlop = 3;

    const dialog = document.createElement("dialog");
    dialog.className = "vault-viewer";
    dialog.innerHTML =
      '<button type="button" class="vault-viewer-close" data-close aria-label="Close">×</button>' +
      '<button type="button" class="vault-viewer-step vault-viewer-back" data-step="-1" aria-label="Previous">‹</button>' +
      '<button type="button" class="vault-viewer-step vault-viewer-on" data-step="1" aria-label="Next">›</button>' +
      '<figure>' +
      '<div class="vault-viewer-stage"></div>' +
      '<figcaption class="vault-viewer-caption"></figcaption>' +
      '<p class="vault-viewer-counter small"></p>' +
      '<div class="vault-viewer-actions"><a class="btn" data-download href="#">Download</a></div>' +
      '</figure>';
    document.body.append(dialog);

    const stage = dialog.querySelector(".vault-viewer-stage");
    const caption = dialog.querySelector(".vault-viewer-caption");
    const counter = dialog.querySelector(".vault-viewer-counter");
    const download = dialog.querySelector("[data-download]");
    const stepButtons = dialog.querySelectorAll("[data-step]");

    function zoomable() {
      return framed instanceof HTMLImageElement;
    }

    function within(value, limit) {
      return Math.min(limit, Math.max(-limit, value));
    }

    function hold() {
      if (!framed) return;
      const spare = (extent, frame) => Math.max(0, (extent * scale - frame) / 2);
      panX = within(panX, spare(framed.offsetWidth, stage.clientWidth));
      panY = within(panY, spare(framed.offsetHeight, stage.clientHeight));
      framed.style.transform = `translate(${panX}px, ${panY}px) scale(${scale})`;
    }

    function fit() {
      scale = 1;
      panX = 0;
      panY = 0;
      hold();
    }

    function zoomAbout(by, clientX, clientY) {
      if (!zoomable()) return;
      const next = Math.min(furthestIn, Math.max(1, scale * by));
      const growth = next / scale;
      const shown = framed.getBoundingClientRect();
      panX += (1 - growth) * (clientX - (shown.left + shown.width / 2));
      panY += (1 - growth) * (clientY - (shown.top + shown.height / 2));
      scale = next;
      hold();
    }

    function present(index) {
      if (cells.length === 0) return;
      showing = (index + cells.length) % cells.length;
      const cell = cells[showing];
      const id = encodeURIComponent(cell.dataset.id);
      const filename = cell.dataset.filename || "Item";
      const fileURL = `/vault/file/${id}`;
      download.href = `${fileURL}?download=1`;

      const details = [filename, cell.dataset.date, cell.dataset.size].filter(Boolean).join(" · ");
      caption.textContent = cell.dataset.notes ? `${details} — ${cell.dataset.notes}` : details;
      counter.textContent = cells.length > 1 ? `${showing + 1} of ${cells.length}` : "";
      stepButtons.forEach((btn) => { btn.hidden = cells.length <= 1; });

      if (cell.dataset.kind === "video") {
        const video = document.createElement("video");
        video.src = fileURL;
        video.controls = true;
        video.playsInline = true;
        video.setAttribute("playsinline", "");
        video.autoplay = true;
        framed = video;
      } else {
        const img = document.createElement("img");
        img.src = fileURL;
        img.alt = filename;
        img.draggable = false;
        framed = img;
      }

      stage.replaceChildren(framed);
      fit();
      if (!dialog.open) dialog.showModal();
    }

    function step(by) {
      if (cells.length <= 1) return;
      present(showing + by);
    }

    const touches = new Map();
    let pinch = null;
    let dragFrom = null;
    let touchStart = null;
    let touchMoved = false;
    let suppressClickUntil = 0;
    let lastTap = { x: 0, y: 0, time: 0 };

    function suppressSyntheticClick() {
      suppressClickUntil = performance.now() + 350;
    }

    function twoTouchGeometry() {
      const [a, b] = Array.from(touches.values());
      return {
        dist: Math.hypot(b.x - a.x, b.y - a.y) || 1,
        midX: (a.x + b.x) / 2,
        midY: (a.y + b.y) / 2,
      };
    }

    dialog.addEventListener("pointerdown", (event) => {
      if (event.pointerType !== "touch") return;
      if (!event.target.closest(".vault-viewer-stage") || event.target.closest("video")) return;
      touches.set(event.pointerId, { x: event.clientX, y: event.clientY });
      if (touches.size === 2 && zoomable()) {
        const geo = twoTouchGeometry();
        pinch = { dist: geo.dist, midX: geo.midX, midY: geo.midY, scale, panX, panY };
        touchStart = null;
        dragFrom = null;
        touchMoved = true;
      } else if (touches.size === 1) {
        touchStart = { x: event.clientX, y: event.clientY };
        touchMoved = false;
        if (scale > 1) dragFrom = { x: event.clientX, y: event.clientY, panX, panY };
      }
    });

    dialog.addEventListener("pointermove", (event) => {
      if (event.pointerType !== "touch" || !touches.has(event.pointerId)) return;
      touches.set(event.pointerId, { x: event.clientX, y: event.clientY });
      if (pinch && touches.size >= 2 && zoomable()) {
        const geo = twoTouchGeometry();
        const nextScale = Math.min(furthestIn, Math.max(1, pinch.scale * (geo.dist / pinch.dist)));
        const growth = nextScale / pinch.scale;
        const box = stage.getBoundingClientRect();
        const centerX = box.left + box.width / 2;
        const centerY = box.top + box.height / 2;
        panX = pinch.panX + (1 - growth) * (pinch.midX - (centerX + pinch.panX)) + (geo.midX - pinch.midX);
        panY = pinch.panY + (1 - growth) * (pinch.midY - (centerY + pinch.panY)) + (geo.midY - pinch.midY);
        scale = nextScale;
        touchMoved = true;
        hold();
        return;
      }
      if (dragFrom && scale > 1) {
        panX = dragFrom.panX + event.clientX - dragFrom.x;
        panY = dragFrom.panY + event.clientY - dragFrom.y;
        if (Math.hypot(event.clientX - dragFrom.x, event.clientY - dragFrom.y) > dragSlop) {
          touchMoved = true;
        }
        hold();
        return;
      }
      if (touchStart && scale === 1 && framed) {
        const dx = event.clientX - touchStart.x;
        const dy = event.clientY - touchStart.y;
        if (Math.hypot(dx, dy) > 8) touchMoved = true;
        if (Math.abs(dx) > Math.abs(dy) && Math.abs(dx) > 10) {
          framed.style.transform = `translate(${dx * 0.45}px, 0px) scale(1)`;
        } else if (dy > 10 && dy > Math.abs(dx) * 1.2) {
          framed.style.transform = `translate(0px, ${dy * 0.65}px) scale(1)`;
        }
      }
    });

    const letGo = (event) => {
      if (event.pointerType !== "touch" || !touches.has(event.pointerId)) return;
      const start = touchStart;
      const wasPinch = Boolean(pinch);
      const moved = touchMoved;
      touches.delete(event.pointerId);

      if (touches.size < 2 && pinch) {
        pinch = null;
        if (scale < 1.05) fit();
        suppressSyntheticClick();
      }
      if (touches.size === 0) {
        dragFrom = null;
        touchStart = null;
        if (!wasPinch && start && scale === 1) {
          const dx = event.clientX - start.x;
          const dy = event.clientY - start.y;
          if (cells.length > 1 && Math.abs(dx) >= 50 && Math.abs(dy) < 80) {
            suppressSyntheticClick();
            step(dx < 0 ? 1 : -1);
            return;
          }
          if (dy >= 90 && Math.abs(dx) < 80) {
            suppressSyntheticClick();
            dialog.close();
            return;
          }
          hold();
          if (!moved && zoomable() && event.target === framed) {
            const now = Date.now();
            if (now - lastTap.time < 320 && Math.hypot(event.clientX - lastTap.x, event.clientY - lastTap.y) < 35) {
              lastTap = { x: 0, y: 0, time: 0 };
              suppressSyntheticClick();
              zoomAbout(2.5, event.clientX, event.clientY);
              return;
            }
            lastTap = { x: event.clientX, y: event.clientY, time: now };
            suppressSyntheticClick();
            return;
          }
        } else if (!wasPinch && start && scale > 1 && !moved && zoomable() && event.target === framed) {
          const now = Date.now();
          if (now - lastTap.time < 320 && Math.hypot(event.clientX - lastTap.x, event.clientY - lastTap.y) < 35) {
            lastTap = { x: 0, y: 0, time: 0 };
            suppressSyntheticClick();
            fit();
            return;
          }
          lastTap = { x: event.clientX, y: event.clientY, time: now };
          suppressSyntheticClick();
        } else if (moved) {
          suppressSyntheticClick();
        }
      }
    };
    dialog.addEventListener("pointerup", letGo);
    dialog.addEventListener("pointercancel", letGo);

    dialog.addEventListener("click", (event) => {
      if (performance.now() < suppressClickUntil) {
        suppressClickUntil = 0;
        return;
      }
      const stepper = event.target.closest("[data-step]");
      if (stepper) return step(Number(stepper.dataset.step));
      if (!event.target.closest("figure") || event.target === stage || event.target.closest("[data-close]")) {
        dialog.close();
      }
    });

    dialog.addEventListener("keydown", (event) => {
      if (event.key === "ArrowRight") step(1);
      if (event.key === "ArrowLeft") step(-1);
      if (event.key === "0") fit();
    });

    dialog.addEventListener("close", () => {
      suppressClickUntil = 0;
      stage.replaceChildren();
      framed = null;
      fit();
    });

    grid.addEventListener("click", (event) => {
      const trigger = event.target.closest("[data-vault-open]");
      if (!trigger) return;
      const cell = trigger.closest(".vault-cell");
      if (!cell) return;
      present(cells.indexOf(cell));
    });
  }
})();
