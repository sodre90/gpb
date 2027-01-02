// Progressive enhancements for /vault: lightbox preview for photos and streaming videos,
// one-time recovery key copy/print, auto-lock countdown, submit loading spinners, drag-and-drop
// upload dropzones with live XHR progress, and delete confirmation.
// Nothing here polls the server, so the idle lock timer always counts down honestly.
(function () {
  window.addEventListener("pageshow", function (e) {
    if (e.persisted) window.location.reload();
  });

  let activeUploads = 0;
  let countdownRemaining = 0;
  let countdownEl = null;
  let countdownTimer = null;

  wireCopyButtons();
  wirePrintButtons();
  wireConfirmForms();
  wireVaultStars();
  wireLoadingForms();
  wireDropzones();
  wireThumbShimmer();
  wireCountdown();
  const openEditDialogFor = wireEditDialog();
  wireVaultTimeline();
  wireLightbox(openEditDialogFor);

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
    document.addEventListener("submit", (event) => {
      const target = event.target;
      if (!(target instanceof Element)) return;
      const form = target.closest("form[data-confirm]");
      if (!form) return;
      if (!window.confirm(form.dataset.confirm)) {
        event.preventDefault();
      }
    });
  }

  // The star saves in place and updates itself, because a grid of encrypted thumbnails should
  // not reload just to draw one glyph. A filter showing only favourites drops a cell whose star
  // was taken away, so that case reloads.
  function wireVaultStars() {
    document.addEventListener("click", (event) => {
      const target = event.target;
      if (!(target instanceof Element)) return;
      const button = target.closest("[data-vault-star]");
      if (!button) return;
      const form = button.closest("form");
      if (!form) return;
      event.preventDefault();

      const wasFavourite = button.getAttribute("aria-pressed") === "true";
      const filename = button.closest(".vault-cell, .vault-file")?.dataset.filename || "item";
      button.disabled = true;

      fetch(form.action, {
        method: "POST",
        headers: { Accept: "application/json" },
        body: new URLSearchParams(new FormData(form)),
      })
        .then((response) => {
          if (response.status === 401) {
            if (window.gpb && window.gpb.signInAgain) window.gpb.signInAgain();
            else window.location.replace("/login");
            return null;
          }
          if (response.status === 403) {
            window.location.replace("/vault");
            return null;
          }
          if (!response.ok) throw new Error(`HTTP ${response.status}`);
          return response.json();
        })
        .then((answer) => {
          if (!answer) return;
          const now = Boolean(answer.favourite);
          if (favouriteFilterActive() && wasFavourite && !now) {
            window.location.reload();
            return;
          }
          button.setAttribute("aria-pressed", String(now));
          button.textContent = now ? "★" : "☆";
          button.setAttribute("aria-label", `${now ? "Unfavourite" : "Favourite"} ${filename}`);
          const input = form.querySelector('input[name="favourite"]');
          if (input) input.value = now ? "no" : "yes";
          button.disabled = false;
        })
        .catch((error) => {
          button.disabled = false;
          window.alert(`Could not update favourite (${error.message}).`);
        });
    });
  }

  function favouriteFilterActive() {
    return new URLSearchParams(window.location.search).get("favourites") === "only";
  }

  function wireThumbShimmer() {
    document.querySelectorAll("img.vault-thumb.loading").forEach((img) => {
      if (img.complete && img.naturalWidth > 0) {
        img.classList.remove("loading");
      }
    });
    const clearLoading = (event) => {
      const target = event.target;
      if (target instanceof HTMLImageElement && target.classList.contains("vault-thumb")) {
        target.classList.remove("loading");
      }
    };
    document.addEventListener("load", clearLoading, true);
    document.addEventListener("error", clearLoading, true);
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

  function albumNameForRelPath(relPath) {
    if (!relPath) return "";
    const cleaned = String(relPath).replace(/[\x00-\x1f\x7f]/g, "").replace(/\\/g, "/").trim();
    if (!cleaned || cleaned.startsWith("/") || /^[A-Za-z]:/.test(cleaned)) return "";
    const parts = cleaned.split("/");
    if (parts.length < 2) return "";
    if (parts.some((p) => p.trim() === "..")) return "";
    const last = parts[parts.length - 1].trim();
    if (!last || last === "." || last === "..") return "";
    const dirs = [];
    for (let i = 0; i < parts.length - 1; i += 1) {
      const seg = parts[i].trim();
      if (!seg || seg === ".") continue;
      dirs.push(seg);
    }
    if (dirs.length === 0) return "";
    const joined = dirs.join(" / ");
    const chars = Array.from(joined);
    return chars.length > 200 ? chars.slice(0, 200).join("").trim() : joined;
  }

  function isOSJunkFileName(name) {
    const norm = String(name || "").replace(/\\/g, "/");
    const idx = norm.lastIndexOf("/");
    const base = idx >= 0 ? norm.slice(idx + 1) : norm;
    if (base.startsWith("._")) return true;
    const lower = base.toLowerCase();
    return lower === ".ds_store" || lower === "thumbs.db" || lower === "desktop.ini";
  }

  function isOSJunkDirName(name) {
    return String(name || "").toLowerCase() === "__macosx";
  }

  function isOSJunkPath(relPath, fileName) {
    const norm = String(relPath || "").replace(/\\/g, "/");
    const parts = norm.split("/");
    if (parts.length < 2 || !albumNameForRelPath(relPath)) return false;
    for (let i = 0; i < parts.length - 1; i += 1) {
      if (isOSJunkDirName(parts[i])) return true;
    }
    return isOSJunkFileName(parts[parts.length - 1]) || isOSJunkFileName(fileName);
  }

  function readAllDirectoryEntries(reader) {
    return new Promise((resolve, reject) => {
      const collected = [];
      function readBatch() {
        reader.readEntries(
          (entries) => {
            if (!entries || entries.length === 0) {
              resolve(collected);
              return;
            }
            for (const entry of entries) collected.push(entry);
            readBatch();
          },
          (err) => reject(err)
        );
      }
      readBatch();
    });
  }

  function readFileEntry(entry) {
    return new Promise((resolve, reject) => {
      entry.file(resolve, reject);
    });
  }

  async function collectEntryItems(entry, prefix, stats) {
    if (!entry) return [];
    if (entry.isDirectory) {
      if (isOSJunkDirName(entry.name)) return [];
      const nextPrefix = prefix ? `${prefix}/${entry.name}` : entry.name;
      const children = await readAllDirectoryEntries(entry.createReader());
      const out = [];
      for (const child of children) {
        const nested = await collectEntryItems(child, nextPrefix, stats);
        for (const item of nested) out.push(item);
      }
      return out;
    }
    if (entry.isFile) {
      const full = entry.fullPath ? String(entry.fullPath).replace(/^\/+/, "") : "";
      const relPath = prefix ? `${prefix}/${entry.name}` : (full.includes("/") ? full : "");
      let file;
      try {
        file = await readFileEntry(entry);
      } catch {
        if (stats) stats.unreadable += 1;
        return [];
      }
      if (isOSJunkPath(relPath, file.name)) return [];
      return [{ file, relativePath: relPath }];
    }
    return [];
  }

  function wireDropzones() {
    const MAX_PREVIEW_ITEMS = 100;
    const MAX_PREVIEW_THUMBS = 40;
    const canXHRUpload = typeof XMLHttpRequest !== "undefined" && typeof FormData !== "undefined";
    const objectURLs = new Set();
    window.addEventListener("beforeunload", () => {
      objectURLs.forEach((u) => URL.revokeObjectURL(u));
      objectURLs.clear();
    });

    document.querySelectorAll("form[data-dropzone-form]").forEach((form) => {
      const zone = form.querySelector("[data-dropzone]");
      const input = form.querySelector("[data-dropzone-file-input]") || form.querySelector(".dropzone-input");
      const dirInput = form.querySelector("[data-dropzone-dir-input]");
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

      const mode = zone.dataset.dropzoneMode || "upload";
      let selected = [];
      let fileURLs = [];
      let uploading = false;
      let scanning = false;

      function setControlsDisabled(disabled) {
        input.disabled = disabled;
        if (dirInput) dirInput.disabled = disabled;
        if (clearBtn) clearBtn.disabled = disabled;
        if (submitBtn) submitBtn.disabled = disabled;
        list.querySelectorAll(".dropzone-remove").forEach((btn) => { btn.disabled = disabled; });
      }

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
        let thumbCount = 0;
        const albumNames = [];
        const seenAlbums = new Set();

        selected.forEach((item, idx) => {
          const { file, relativePath } = item;
          totalBytes += file.size || 0;
          const album = albumNameForRelPath(relativePath);
          if (album) {
            const key = album.toLowerCase();
            if (!seenAlbums.has(key)) {
              seenAlbums.add(key);
              albumNames.push(album);
            }
          }
          if (idx >= MAX_PREVIEW_ITEMS) return;

          const li = document.createElement("li");
          li.className = "dropzone-item";

          if (file.type && file.type.startsWith("image/") && thumbCount < MAX_PREVIEW_THUMBS) {
            const img = document.createElement("img");
            const u = URL.createObjectURL(file);
            fileURLs.push(u);
            objectURLs.add(u);
            thumbCount += 1;
            img.src = u;
            img.alt = "";
            img.className = "dropzone-thumb";
            li.append(img);
          } else {
            const icon = document.createElement("span");
            icon.className = "dropzone-thumb dropzone-thumb-icon";
            icon.setAttribute("aria-hidden", "true");
            icon.textContent = file.type && file.type.startsWith("video/") ? "▶" : (file.type && file.type.startsWith("image/") ? "IMG" : "DOC");
            li.append(icon);
          }

          const info = document.createElement("div");
          info.className = "dropzone-item-info";
          const name = document.createElement("span");
          name.className = "dropzone-item-name";
          name.textContent = file.name;
          const size = document.createElement("span");
          size.className = "small muted";
          size.textContent = album ? `${album} · ${formatBytes(file.size)}` : formatBytes(file.size);
          info.append(name, size);
          li.append(info);

          const rm = document.createElement("button");
          rm.type = "button";
          rm.className = "dropzone-remove";
          rm.setAttribute("aria-label", `Remove ${file.name}`);
          rm.textContent = "×";
          rm.disabled = uploading || scanning;
          rm.addEventListener("click", () => {
            if (uploading || scanning) return;
            selected.splice(idx, 1);
            renderFiles();
          });
          li.append(rm);
          list.append(li);
        });

        if (selected.length > MAX_PREVIEW_ITEMS) {
          const remaining = selected.length - MAX_PREVIEW_ITEMS;
          const more = document.createElement("li");
          more.className = "dropzone-item-more";
          more.textContent = `…and ${remaining} more ${remaining === 1 ? "file" : "files"}`;
          list.append(more);
        }

        const parts = [
          `${selected.length} ${selected.length === 1 ? "file" : "files"}`,
          formatBytes(totalBytes),
        ];
        if (albumNames.length === 1) {
          parts.push(`album “${albumNames[0]}”${mode === "seal" ? " on unlock" : ""}`);
        } else if (albumNames.length > 1) {
          parts.push(`${albumNames.length} folder albums${mode === "seal" ? " on unlock" : ""}`);
        }
        summary.textContent = parts.join(" · ");
        list.hidden = false;
        meta.hidden = false;
      }

      function appendFileList(fileList, isFolderSelection) {
        if (uploading || scanning || !fileList || fileList.length === 0) return;
        const incoming = Array.from(fileList);
        const kept = [];
        for (const f of incoming) {
          const relPath = f.webkitRelativePath || "";
          if (isOSJunkPath(relPath, f.name)) continue;
          kept.push({ file: f, relativePath: relPath });
        }
        if (isFolderSelection && kept.length === 0) {
          showError("That folder did not contain any uploadable files.");
          return;
        }
        if (kept.length === 0) return;
        showError("");
        for (const item of kept) selected.push(item);
        renderFiles();
      }

      function handleInputChange(el, isFolderSelection) {
        el.addEventListener("change", () => {
          if (el.files && el.files.length > 0) {
            appendFileList(el.files, isFolderSelection);
            if (canXHRUpload) {
              el.value = "";
            }
          }
        });
      }

      handleInputChange(input, false);
      if (dirInput) {
        handleInputChange(dirInput, true);
      }

      if (clearBtn) {
        clearBtn.addEventListener("click", () => {
          if (uploading || scanning) return;
          selected = [];
          input.value = "";
          if (dirInput) dirInput.value = "";
          showError("");
          renderFiles();
        });
      }

      ["dragenter", "dragover"].forEach((evt) => {
        zone.addEventListener(evt, (event) => {
          event.preventDefault();
          if (!uploading && !scanning) zone.classList.add("dropzone-over");
        });
      });
      ["dragleave", "dragend"].forEach((evt) => {
        zone.addEventListener(evt, (event) => {
          if (!zone.contains(event.relatedTarget)) {
            zone.classList.remove("dropzone-over");
          }
        });
      });
      zone.addEventListener("drop", async (event) => {
        event.preventDefault();
        zone.classList.remove("dropzone-over");
        if (uploading || scanning) return;

        const dt = event.dataTransfer;
        if (!dt) return;

        // Extract entries synchronously before any await because DataTransferItemList clears.
        const entries = [];
        let hadDirectory = false;
        if (dt.items && dt.items.length > 0) {
          for (const item of Array.from(dt.items)) {
            if (item.kind && item.kind !== "file") continue;
            if (typeof item.webkitGetAsEntry === "function") {
              const entry = item.webkitGetAsEntry();
              if (entry) {
                entries.push(entry);
                if (entry.isDirectory) hadDirectory = true;
              }
            }
          }
        }

        if (entries.length === 0) {
          if (dt.files && dt.files.length > 0) {
            appendFileList(dt.files, false);
          }
          return;
        }

        showError("");
        scanning = true;
        zone.classList.add("dropzone-busy");
        setControlsDisabled(true);
        if (hadDirectory && progWrap) {
          progWrap.hidden = false;
          if (barFill) barFill.style.width = "0%";
          if (statusEl) statusEl.textContent = "Scanning dropped folder…";
        }
        let collected = [];
        let scanErr = null;
        const stats = { unreadable: 0 };
        try {
          for (const entry of entries) {
            const nested = await collectEntryItems(entry, "", stats);
            for (const item of nested) collected.push(item);
          }
        } catch (err) {
          scanErr = err;
        } finally {
          scanning = false;
          zone.classList.remove("dropzone-busy");
          setControlsDisabled(false);
          if (!uploading && progWrap) progWrap.hidden = true;
        }

        if (scanErr && collected.length === 0) {
          showError("Could not read dropped folder. Try Choose folder instead.");
          return;
        }
        if (collected.length === 0) {
          if (stats.unreadable > 0) {
            showError("Could not read files from that folder. Try Choose folder instead.");
          } else if (hadDirectory) {
            showError("That folder did not contain any uploadable files.");
          }
          return;
        }
        for (const item of collected) selected.push(item);
        if (stats.unreadable > 0) {
          showError(`Skipped ${stats.unreadable} unreadable ${stats.unreadable === 1 ? "file" : "files"} in that folder.`);
        }
        renderFiles();
      });

      form.addEventListener("submit", (event) => {
        if (!canXHRUpload) return;
        event.preventDefault();
        if (uploading || scanning) return;

        let items = selected;
        if (items.length === 0) {
          const fallback = [];
          for (const f of Array.from(input.files || [])) {
            fallback.push({ file: f, relativePath: f.webkitRelativePath || "" });
          }
          if (dirInput) {
            for (const f of Array.from(dirInput.files || [])) {
              const relPath = f.webkitRelativePath || "";
              if (!isOSJunkPath(relPath, f.name)) {
                fallback.push({ file: f, relativePath: relPath });
              }
            }
          }
          items = fallback;
        }
        if (items.length === 0) {
          showError("Choose at least one file or folder first.");
          return;
        }

        showError("");
        uploading = true;
        activeUploads += 1;
        zone.classList.add("dropzone-busy");
        setControlsDisabled(true);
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
        for (const item of items) {
          if (item.relativePath) {
            data.append("relative_path", item.relativePath);
          }
          data.append("files", item.file, item.file.name);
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
          activeUploads = Math.max(0, activeUploads - 1);
          if (xhr.status >= 200 && xhr.status < 300) {
            const dest = xhr.responseURL || "/vault";
            revokePreviews();
            window.location.assign(dest);
            return;
          }
          uploading = false;
          zone.classList.remove("dropzone-busy");
          setControlsDisabled(false);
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
          activeUploads = Math.max(0, activeUploads - 1);
          uploading = false;
          zone.classList.remove("dropzone-busy");
          setControlsDisabled(false);
          setButtonLoading(submitBtn, false);
          if (progWrap) progWrap.hidden = true;
          showError("Network error during upload. Check your connection and try again.");
          renderFiles();
        });
        xhr.send(data);
      });
    });
  }

  function formatRemaining(secs) {
    const mins = Math.floor(secs / 60);
    const rem = secs % 60;
    if (mins === 0) return `${rem}s`;
    if (rem === 0) return `${mins}m`;
    return `${mins}m ${rem}s`;
  }

  function updateVaultCountdown(remainingSeconds) {
    const parsed = Number(remainingSeconds);
    if (!Number.isFinite(parsed) || parsed < 0 || !countdownEl) return;
    countdownRemaining = Math.floor(parsed);
    countdownEl.dataset.remaining = String(countdownRemaining);
    if (countdownRemaining <= 0) {
      if (countdownTimer !== null) {
        window.clearInterval(countdownTimer);
        countdownTimer = null;
      }
      countdownEl.textContent = "locked";
      window.location.replace("/vault");
      return;
    }
    countdownEl.textContent = formatRemaining(countdownRemaining);
  }

  function wireCountdown() {
    countdownEl = document.getElementById("vault-countdown");
    if (!countdownEl) return;
    countdownRemaining = Number(countdownEl.dataset.remaining || "0");
    if (!Number.isFinite(countdownRemaining) || countdownRemaining <= 0) return;

    countdownTimer = window.setInterval(() => {
      if (activeUploads > 0) {
        return;
      }
      countdownRemaining -= 1;
      if (countdownRemaining <= 0) {
        window.clearInterval(countdownTimer);
        countdownTimer = null;
        countdownEl.textContent = "locked";
        window.location.replace("/vault");
        return;
      }
      countdownEl.textContent = formatRemaining(countdownRemaining);
    }, 1000);
  }

  function itemDataFromElement(el) {
    if (!el) return null;
    return {
      id: el.dataset.id || "",
      filename: el.dataset.filename || "",
      notes: el.dataset.notes || "",
      tags: el.dataset.tags || "",
      albumIds: el.dataset.albumIds || "",
      fromLib: el.dataset.fromLib || "",
      returnAlbum: el.dataset.returnAlbum || "",
    };
  }

  function wireEditDialog() {
    const editDialog = document.getElementById("vault-edit-dialog");
    if (!editDialog) return null;

    const titleEl = document.getElementById("vault-edit-title");
    const editForm = document.getElementById("vault-edit-form");
    const notesInput = document.getElementById("vault-edit-notes");
    const tagsInput = document.getElementById("vault-edit-tags");
    const returnAlbumInput = document.getElementById("vault-edit-return-album");
    const deleteForm = document.getElementById("vault-edit-delete-form");
    const deleteReturnAlbumInput = document.getElementById("vault-edit-delete-return-album");
    const unexcludeWrap = document.getElementById("vault-edit-unexclude-wrap");
    const unexcludeInput = document.getElementById("vault-edit-unexclude");

    function openEditDialogFor(data) {
      if (!data || !data.id) return;
      const encodedID = encodeURIComponent(data.id);
      const filename = data.filename || "item";
      if (titleEl) titleEl.textContent = `Edit ${filename}`;
      if (editForm) editForm.action = `/vault/item/${encodedID}/meta`;
      if (notesInput) notesInput.value = data.notes || "";
      if (tagsInput) tagsInput.value = data.tags || "";
      if (returnAlbumInput) returnAlbumInput.value = data.returnAlbum || "";

      const selectedAlbums = new Set(
        (data.albumIds || "").split(",").map((s) => s.trim()).filter(Boolean)
      );
      editForm?.querySelectorAll('input[name="album_ids"]').forEach((box) => {
        box.checked = selectedAlbums.has(box.value);
      });

      if (deleteForm) {
        deleteForm.action = `/vault/item/${encodedID}/delete`;
        deleteForm.dataset.confirm = `Permanently delete ${filename} from the vault? This cannot be undone.`;
      }
      if (deleteReturnAlbumInput) deleteReturnAlbumInput.value = data.returnAlbum || "";
      if (unexcludeWrap) unexcludeWrap.hidden = data.fromLib !== "1";
      if (unexcludeInput) unexcludeInput.checked = false;

      if (!editDialog.open) editDialog.showModal();
    }

    document.addEventListener("click", (event) => {
      const target = event.target;
      if (!(target instanceof Element)) return;
      const trigger = target.closest("[data-vault-edit]");
      if (!trigger) return;
      const holder = trigger.closest(".vault-cell, .vault-file");
      if (!holder) return;
      event.preventDefault();
      openEditDialogFor(itemDataFromElement(holder));
    });

    editDialog.addEventListener("click", (event) => {
      const target = event.target;
      if (target instanceof Element && target.closest("[data-edit-close]")) {
        editDialog.close();
        return;
      }
      if (target === editDialog) {
        const rect = editDialog.getBoundingClientRect();
        const outside =
          event.clientX < rect.left || event.clientX > rect.right ||
          event.clientY < rect.top || event.clientY > rect.bottom;
        if (outside) editDialog.close();
      }
    });

    return openEditDialogFor;
  }

  function wireVaultTimeline() {
    const grid = document.getElementById("vault-grid");
    if (!grid || !grid.dataset.cells || !grid.dataset.months || Number(grid.dataset.total) <= 0) return;

    const settleDelay = 150;
    const keptWindows = 40;
    const overscan = 1.0;
    const nearby = 0.25;
    const labelClearance = 22;
    const monthNames = ["January", "February", "March", "April", "May", "June", "July", "August",
      "September", "October", "November", "December"];

    const total = Number(grid.dataset.total);
    const windowSize = Number(grid.dataset.window);
    const cellsURL = grid.dataset.cells;
    let bands;
    try {
      bands = JSON.parse(grid.dataset.months);
    } catch {
      return;
    }
    if (!total || !Array.isArray(bands) || bands.length === 0 || !windowSize) return;

    let start = 0;
    bands.forEach((band) => {
      band.start = start;
      band.name = nameOf(band.month);
      start += band.count;
    });

    const windows = new Map();
    const pageCells = Array.from(grid.querySelectorAll(".vault-cell"));
    const pageOffset = Number(grid.dataset.offset || "0");
    if (pageCells.length > 0 && pageOffset % windowSize === 0) {
      keep(pageOffset / windowSize, pageCells);
    }

    document.querySelectorAll("nav.pager[data-vault-media-pager]").forEach((pager) => pager.remove());
    grid.classList.add("timeline");
    parkImages(grid);
    grid.replaceChildren();

    const now = document.createElement("div");
    now.className = "timeline-now";
    now.setAttribute("aria-hidden", "true");
    grid.append(now);

    const rail = buildRail();
    document.body.append(rail.element);

    let rows = [];
    let columns = 0;
    let metrics = null;
    let laidOutAt = 0;
    const mounted = new Map();
    let settleTimer = null;
    let dragging = false;
    let frame = 0;

    layout();
    if (pageOffset > 0) scrollToIndex(pageOffset);
    render();
    fetchPending();

    window.addEventListener("scroll", scheduleRender, { passive: true });
    const watcher = new ResizeObserver(() => {
      if (grid.offsetWidth !== laidOutAt) relayout();
    });
    watcher.observe(grid);

    grid.gpbVaultTimeline = {
      length: total,
      at: cellAt,
      indexOf: (cell) => Number(cell.dataset.index),
      cells: cachedCells,
    };

    function measure() {
      const probeRow = document.createElement("div");
      probeRow.className = "vault-grid timeline-row";
      probeRow.append(blankVaultCell());
      const probeHead = document.createElement("h2");
      probeHead.className = "timeline-month";
      probeHead.textContent = "Probe";
      grid.append(probeHead, probeRow);

      const style = getComputedStyle(probeRow);
      const measured = {
        columns: style.gridTemplateColumns.split(" ").filter(Boolean).length,
        cellHeight: probeRow.offsetHeight,
        gap: parseFloat(style.rowGap) || 0,
        headHeight: probeHead.offsetHeight,
      };
      probeHead.remove();
      probeRow.remove();
      return measured;
    }

    function layout() {
      laidOutAt = grid.offsetWidth;
      metrics = measure();
      columns = Math.max(1, metrics.columns);
      rows = [];
      let top = 0;
      bands.forEach((band) => {
        rows.push({ kind: "head", band, top, height: metrics.headHeight });
        top += metrics.headHeight + metrics.gap;
        for (let first = 0; first < band.count; first += columns) {
          const count = Math.min(columns, band.count - first);
          rows.push({ kind: "cells", band, top, height: metrics.cellHeight, first: band.start + first, count });
          top += metrics.cellHeight + metrics.gap;
        }
      });
      grid.style.height = `${top}px`;
    }

    function relayout() {
      if (!grid.isConnected) return teardown();
      const inGrid = window.scrollY > gridTop();
      const anchor = inGrid ? indexAtTop() : 0;
      mounted.forEach((element) => {
        parkImages(element);
        element.remove();
      });
      mounted.clear();
      layout();
      if (inGrid) scrollToIndex(anchor);
      render();
      scheduleFetch();
    }

    function scheduleRender() {
      if (frame) return;
      frame = requestAnimationFrame(() => {
        frame = 0;
        render();
        scheduleFetch();
      });
    }

    function gridTop() {
      return grid.getBoundingClientRect().top + window.scrollY;
    }

    function render() {
      if (!grid.isConnected) return teardown();

      const viewTop = window.scrollY - gridTop();
      const from = viewTop - window.innerHeight * overscan;
      const to = viewTop + window.innerHeight * (1 + overscan);

      const wanted = new Set();
      for (let index = firstRowBelow(from); index < rows.length && rows[index].top <= to; index++) {
        wanted.add(index);
        if (!mounted.has(index) || arrived(index)) mount(index);
        if (isNear(rows[index], viewTop)) resumeImages(mounted.get(index));
      }
      mounted.forEach((element, index) => {
        if (wanted.has(index)) return;
        parkImages(element);
        element.remove();
        mounted.delete(index);
      });

      const shown = bandAt(viewTop);
      now.textContent = shown ? shown.name : "";
      now.hidden = !shown || viewTop <= 0;
      rail.follow();
    }

    function arrived(index) {
      const element = mounted.get(index);
      const row = rows[index];
      return element.dataset.pending && fetchedCells(row.first, row.count) !== null;
    }

    function firstRowBelow(position) {
      let low = 0;
      let high = rows.length;
      while (low < high) {
        const middle = (low + high) >> 1;
        if (rows[middle].top + rows[middle].height < position) low = middle + 1;
        else high = middle;
      }
      return low;
    }

    function mount(index) {
      const row = rows[index];
      const element = row.kind === "head" ? headFor(row) : rowFor(row);
      element.style.top = `${row.top}px`;
      const previous = mounted.get(index);
      if (previous) previous.replaceWith(element);
      else grid.append(element);
      mounted.set(index, element);
    }

    function headFor(row) {
      const head = document.createElement("h2");
      head.className = "timeline-month";
      head.textContent = row.band.name;
      return head;
    }

    function rowFor(row) {
      const element = document.createElement("div");
      element.className = "vault-grid timeline-row";
      const cells = fetchedCells(row.first, row.count);
      if (cells) {
        cells.forEach(parkImages);
        element.append(...cells);
      } else {
        for (let i = 0; i < row.count; i++) element.append(blankVaultCell());
        element.dataset.pending = "true";
      }
      return element;
    }

    function isNear(row, viewTop) {
      return row.top + row.height >= viewTop - window.innerHeight * nearby &&
        row.top <= viewTop + window.innerHeight * (1 + nearby);
    }

    function parkImages(element) {
      element.querySelectorAll("img.vault-thumb[src]").forEach((image) => {
        if (image.complete && image.naturalWidth > 0) return;
        image.dataset.src = image.getAttribute("src");
        image.removeAttribute("src");
      });
    }

    function resumeImages(element) {
      element.querySelectorAll("img.vault-thumb[data-src]").forEach((image) => {
        image.setAttribute("src", image.dataset.src);
        delete image.dataset.src;
      });
    }

    function blankVaultCell() {
      const figure = document.createElement("figure");
      figure.className = "vault-cell vault-cell-blank";
      figure.innerHTML =
        '<span class="vault-open"><span class="vault-thumb loading"></span></span>' +
        '<figcaption class="vault-caption">' +
        '<span class="vault-filename">&nbsp;</span>' +
        '<span class="vault-meta small muted">&nbsp;</span>' +
        '<span class="vault-tags"></span>' +
        '<span class="vault-cell-actions">&nbsp;</span>' +
        '</figcaption>';
      return figure;
    }

    function scheduleFetch() {
      clearTimeout(settleTimer);
      settleTimer = setTimeout(fetchPending, settleDelay);
    }

    function fetchPending() {
      if (dragging || !grid.isConnected) return;
      const needed = new Set();
      mounted.forEach((element, index) => {
        if (!element.dataset.pending) return;
        const row = rows[index];
        for (let i = row.first; i < row.first + row.count; i += windowSize) needed.add(Math.floor(i / windowSize));
        needed.add(Math.floor((row.first + row.count - 1) / windowSize));
      });
      needed.forEach((number) => fetchWindow(number).then(render, render));
      forget(needed);
    }

    function fetchWindow(number) {
      if (windows.has(number)) return windows.get(number).promise;
      const offset = number * windowSize;
      const promise = fetch(windowURL(offset))
        .then((response) => {
          if (response.status === 401) {
            if (window.gpb && window.gpb.signInAgain) window.gpb.signInAgain();
            else window.location.replace("/login");
            return [];
          }
          if (response.status === 403) {
            window.location.replace("/vault");
            return [];
          }
          if (!response.ok) throw new Error(`HTTP ${response.status}`);
          const rem = response.headers.get("X-Vault-Remaining");
          if (rem !== null && rem !== "") updateVaultCountdown(Number(rem));
          return response.text();
        })
        .then((html) => {
          const cells = html ? parseCells(html) : [];
          keep(number, cells);
          return cells;
        })
        .catch((error) => {
          windows.delete(number);
          throw error;
        });
      windows.set(number, { promise, cells: null, number });
      return promise;
    }

    function windowURL(offset) {
      const url = new URL(cellsURL, location.href);
      url.searchParams.set("offset", offset);
      url.searchParams.set("limit", windowSize);
      return url.pathname + url.search;
    }

    function parseCells(html) {
      const holder = document.createElement("template");
      holder.innerHTML = html;
      return Array.from(holder.content.querySelectorAll(".vault-cell"));
    }

    function keep(number, cells) {
      cells.forEach((cell, i) => (cell.dataset.index = number * windowSize + i));
      windows.set(number, { promise: Promise.resolve(cells), cells, number });
    }

    function fetchedCells(first, count) {
      const cells = [];
      for (let i = first; i < first + count; i++) {
        const held = windows.get(Math.floor(i / windowSize));
        if (!held || !held.cells) return null;
        const cell = held.cells[i % windowSize];
        if (!cell) return null;
        cells.push(cell);
      }
      return cells;
    }

    function forget(keeping) {
      if (windows.size <= keptWindows) return;
      const here = indexAtTop() / windowSize;
      Array.from(windows.values())
        .filter((held) => !keeping.has(held.number))
        .sort((a, b) => Math.abs(b.number - here) - Math.abs(a.number - here))
        .slice(0, windows.size - keptWindows)
        .forEach((held) => windows.delete(held.number));
    }

    function cellAt(index) {
      const number = Math.floor(index / windowSize);
      return fetchWindow(number).then((cells) => cells[index % windowSize]);
    }

    function* cachedCells() {
      for (const held of windows.values()) if (held.cells) yield* held.cells;
    }

    function bandAt(position) {
      const index = firstRowBelow(position);
      return index < rows.length ? rows[index].band : bands[bands.length - 1];
    }

    function indexAtTop() {
      const index = firstRowBelow(window.scrollY - gridTop());
      for (let i = index; i < rows.length; i++) if (rows[i].kind === "cells") return rows[i].first;
      return 0;
    }

    function rowOfIndex(itemIndex) {
      let low = 0;
      let high = rows.length;
      while (low < high) {
        const middle = (low + high) >> 1;
        const row = rows[middle];
        const last = row.kind === "cells" ? row.first + row.count - 1 : row.band.start - 1;
        if (last < itemIndex) low = middle + 1;
        else high = middle;
      }
      return Math.min(low, rows.length - 1);
    }

    function scrollToIndex(itemIndex) {
      const rowIndex = rowOfIndex(itemIndex);
      const row = rows[rowIndex];
      const target = row.kind === "cells" && row.first === row.band.start && rowIndex > 0 ? rows[rowIndex - 1] : row;
      window.scrollTo({ top: gridTop() + target.top, behavior: "instant" });
    }

    function buildRail() {
      const element = document.createElement("div");
      element.className = "rail";
      element.hidden = true;
      element.setAttribute("role", "slider");
      element.setAttribute("tabindex", "0");
      element.setAttribute("aria-label", "Vault timeline scrubber");
      element.setAttribute("aria-orientation", "vertical");
      element.setAttribute("aria-valuemin", "0");
      element.setAttribute("aria-valuemax", String(Math.max(0, total - 1)));
      element.setAttribute("aria-valuenow", "0");
      element.innerHTML =
        '<div class="rail-track"><div class="rail-mark"></div>' +
        '<div class="rail-label" hidden></div></div>';
      const track = element.querySelector(".rail-track");
      const mark = element.querySelector(".rail-mark");
      const label = element.querySelector(".rail-label");

      function fractionOf(itemIndex) {
        return total > 1 ? itemIndex / (total - 1) : 0;
      }

      function place() {
        track.querySelectorAll(".rail-year").forEach((year) => year.remove());
        const height = track.clientHeight;
        let lastYear = null;
        let lastAt = -Infinity;
        bands.forEach((band) => {
          const year = band.month ? band.month.slice(0, 4) : "";
          if (year === lastYear || !year) return;
          const at = fractionOf(band.start) * height;
          if (at - lastAt < labelClearance) return;
          const tick = document.createElement("span");
          tick.className = "rail-year";
          tick.textContent = year;
          tick.style.top = `${at}px`;
          track.append(tick);
          lastYear = year;
          lastAt = at;
        });
      }

      let placedFor = 0;

      function follow() {
        const box = grid.getBoundingClientRect();
        const onScreen = box.bottom > 0 && box.top < window.innerHeight;
        const worthIt = box.height > window.innerHeight * 1.5;
        element.hidden = !(onScreen && worthIt);
        if (element.hidden) return;
        if (track.clientHeight !== placedFor) {
          placedFor = track.clientHeight;
          place();
        }
        const current = indexAtTop();
        mark.style.top = `${fractionOf(current) * track.clientHeight}px`;
        element.setAttribute("aria-valuenow", String(current));
        element.setAttribute("aria-valuetext", bandOfIndex(current).name);
      }

      function indexUnder(clientY) {
        const box = track.getBoundingClientRect();
        const fraction = Math.min(1, Math.max(0, (clientY - box.top) / box.height));
        return Math.round(fraction * (total - 1));
      }

      function say(itemIndex, clientY) {
        const box = track.getBoundingClientRect();
        label.textContent = bandOfIndex(itemIndex).name;
        label.style.top = `${Math.min(box.height, Math.max(0, clientY - box.top))}px`;
        label.hidden = false;
      }

      element.addEventListener("pointerdown", (event) => {
        event.preventDefault();
        element.setPointerCapture(event.pointerId);
        dragging = true;
        element.classList.add("rail-dragging");
        const itemIndex = indexUnder(event.clientY);
        scrollToIndex(itemIndex);
        say(itemIndex, event.clientY);
      });

      element.addEventListener("pointermove", (event) => {
        const itemIndex = indexUnder(event.clientY);
        say(itemIndex, event.clientY);
        if (dragging) scrollToIndex(itemIndex);
      });

      const letGo = (event) => {
        if (!dragging) return;
        dragging = false;
        element.classList.remove("rail-dragging");
        if (event && (event.pointerType === "touch" || event.type === "pointercancel")) {
          label.hidden = true;
        }
        scheduleFetch();
      };
      element.addEventListener("pointerup", letGo);
      element.addEventListener("pointercancel", letGo);
      element.addEventListener("pointerleave", () => {
        if (!dragging) label.hidden = true;
      });
      element.addEventListener("blur", () => {
        if (!dragging) label.hidden = true;
      });
      element.addEventListener("keydown", (event) => {
        const current = indexAtTop();
        const stepSmall = Math.max(1, Math.round(total / 40));
        const stepLarge = Math.max(1, Math.round(total / 10));
        let next = null;
        if (event.key === "ArrowDown") next = Math.min(total - 1, current + stepSmall);
        else if (event.key === "ArrowUp") next = Math.max(0, current - stepSmall);
        else if (event.key === "PageDown") next = Math.min(total - 1, current + stepLarge);
        else if (event.key === "PageUp") next = Math.max(0, current - stepLarge);
        else if (event.key === "Home") next = 0;
        else if (event.key === "End") next = total - 1;
        if (next === null) return;
        event.preventDefault();
        scrollToIndex(next);
        const box = track.getBoundingClientRect();
        say(next, box.top + fractionOf(next) * box.height);
        element.setAttribute("aria-valuenow", String(next));
        element.setAttribute("aria-valuetext", bandOfIndex(next).name);
        scheduleFetch();
      });

      return { element, place, follow };
    }

    function bandOfIndex(itemIndex) {
      let low = 0;
      let high = bands.length - 1;
      while (low < high) {
        const middle = (low + high + 1) >> 1;
        if (bands[middle].start <= itemIndex) low = middle;
        else high = middle - 1;
      }
      return bands[low];
    }

    function nameOf(month) {
      if (!month) return "No date";
      return `${monthNames[Number(month.slice(5, 7)) - 1]} ${month.slice(0, 4)}`;
    }

    function teardown() {
      window.removeEventListener("scroll", scheduleRender);
      watcher.disconnect();
      rail.element.remove();
    }
  }

  function wireLightbox(openEditDialogFor) {
    const grid = document.getElementById("vault-grid");
    if (!grid) return;

    const source = grid.gpbVaultTimeline ? grid.gpbVaultTimeline : (() => {
      const cells = Array.from(grid.querySelectorAll(".vault-cell"));
      return {
        length: cells.length,
        at: (index) => Promise.resolve(cells[index]),
        indexOf: (cell) => cells.indexOf(cell),
      };
    })();
    let showing = -1;
    let asked = 0;
    let currentCell = null;
    let framed = null;
    let scale = 1;
    let panX = 0;
    let panY = 0;
    const furthestIn = 8;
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
      '<div class="vault-viewer-actions">' +
      '<a class="btn" data-download href="#">Download</a>' +
      (openEditDialogFor ? '<button type="button" class="btn" data-viewer-edit>Edit</button>' : '') +
      '</div>' +
      '</figure>';
    document.body.append(dialog);

    const stage = dialog.querySelector(".vault-viewer-stage");
    const caption = dialog.querySelector(".vault-viewer-caption");
    const counter = dialog.querySelector(".vault-viewer-counter");
    const download = dialog.querySelector("[data-download]");
    const editBtn = dialog.querySelector("[data-viewer-edit]");
    const stepButtons = dialog.querySelectorAll("[data-step]");

    function zoomable() {
      return framed instanceof HTMLImageElement;
    }

    function within(value, limit) {
      return Math.min(limit, Math.max(-limit, value));
    }

    function hold() {
      stage.classList.toggle("vault-viewer-near", scale > 1);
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

    function zoomAboutTheMiddle(by) {
      const box = stage.getBoundingClientRect();
      zoomAbout(by, box.left + box.width / 2, box.top + box.height / 2);
    }

    function pixelForPixel() {
      return Math.min(furthestIn, Math.max(2, framed.naturalWidth / framed.offsetWidth || 2));
    }

    function closerOrBack(clientX, clientY) {
      if (scale > 1) return fit();
      zoomAbout(pixelForPixel(), clientX, clientY);
    }

    function show(index) {
      if (source.length === 0 || index < 0) return;
      const target = (index + source.length) % source.length;
      const request = ++asked;
      Promise.resolve(source.at(target))
        .then((cell) => {
          if (request === asked && cell) {
            showing = target;
            present(cell, target);
          }
        })
        .catch(() => {});
    }

    function present(cell, index) {
      currentCell = cell;
      const id = encodeURIComponent(cell.dataset.id);
      const filename = cell.dataset.filename || "Item";
      const fileURL = `/vault/file/${id}`;
      download.href = `${fileURL}?download=1`;

      const details = [filename, cell.dataset.date, cell.dataset.size].filter(Boolean).join(" · ");
      const extra = [];
      if (cell.dataset.notes) extra.push(cell.dataset.notes);
      if (cell.dataset.tags) extra.push(`#${cell.dataset.tags.split(",").map((s) => s.trim()).filter(Boolean).join(" #")}`);
      caption.textContent = extra.length ? `${details} — ${extra.join(" · ")}` : details;
      counter.textContent = source.length > 1 ? `${index + 1} of ${source.length}` : "";
      stepButtons.forEach((btn) => { btn.hidden = source.length <= 1; });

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
      dragFrom = null;
      dragged = false;
      fit();
      if (!dialog.open) dialog.showModal();
    }

    function step(by) {
      if (source.length <= 1) return;
      show((showing + by + source.length) % source.length);
    }

    const touches = new Map();
    let pinch = null;
    let dragFrom = null;
    let dragged = false;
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
      if (event.pointerType === "touch") {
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
        return;
      }

      dragged = false;
      if (event.button !== 0 || !zoomable() || scale === 1 || !event.target.closest(".vault-viewer-stage")) return;
      dragFrom = { x: event.clientX, y: event.clientY, panX, panY };
    });

    dialog.addEventListener("pointermove", (event) => {
      if (event.pointerType === "touch" && touches.has(event.pointerId)) {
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
        return;
      }

      if (!dragFrom) return;
      panX = dragFrom.panX + event.clientX - dragFrom.x;
      panY = dragFrom.panY + event.clientY - dragFrom.y;
      dragged = dragged || Math.hypot(event.clientX - dragFrom.x, event.clientY - dragFrom.y) > dragSlop;
      hold();
    });

    const letGo = (event) => {
      if (event.pointerType === "touch" && touches.has(event.pointerId)) {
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
            if (source.length > 1 && Math.abs(dx) >= 50 && Math.abs(dy) < 80) {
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
        return;
      }

      dragFrom = null;
    };
    dialog.addEventListener("pointerup", letGo);
    dialog.addEventListener("pointercancel", letGo);

    dialog.addEventListener("wheel", (event) => {
      if (!zoomable() || !event.target.closest(".vault-viewer-stage")) return;
      event.preventDefault();
      const pixels = event.deltaY * ({ 1: 16, 2: 400 }[event.deltaMode] || 1);
      zoomAbout(Math.exp(-pixels / 400), event.clientX, event.clientY);
    }, { passive: false });

    dialog.addEventListener("click", (event) => {
      if (performance.now() < suppressClickUntil) {
        suppressClickUntil = 0;
        return;
      }
      if (dragged) {
        dragged = false;
        return;
      }
      const stepper = event.target.closest("[data-step]");
      if (stepper) return step(Number(stepper.dataset.step));
      if (event.target === framed && zoomable()) return closerOrBack(event.clientX, event.clientY);
      if (!event.target.closest("figure") || event.target === stage || event.target.closest("[data-close]")) {
        dialog.close();
      }
    });

    dialog.addEventListener("keydown", (event) => {
      if (event.key === "ArrowRight") step(1);
      if (event.key === "ArrowLeft") step(-1);
      if (event.key === "+" || event.key === "=") zoomAboutTheMiddle(1.25);
      if (event.key === "-") zoomAboutTheMiddle(1 / 1.25);
      if (event.key === "0") fit();
    });

    window.addEventListener("resize", () => {
      if (dialog.open) hold();
    });

    if (editBtn) {
      editBtn.addEventListener("click", () => {
        if (!currentCell) return;
        const data = itemDataFromElement(currentCell);
        dialog.close();
        openEditDialogFor(data);
      });
    }

    dialog.addEventListener("close", () => {
      asked += 1;
      suppressClickUntil = 0;
      dragFrom = null;
      dragged = false;
      currentCell = null;
      stage.replaceChildren();
      framed = null;
      fit();
    });

    grid.addEventListener("click", (event) => {
      const trigger = event.target.closest("[data-vault-open]");
      if (!trigger) return;
      const cell = trigger.closest(".vault-cell");
      if (!cell) return;
      const index = source.indexOf(cell);
      if (index < 0 || Number.isNaN(index)) return;
      show(index);
    });
  }
})();
