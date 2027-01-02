// The viewer. A grid of 256-pixel thumbnails is for finding a photo; this is for looking at one.
// What it shows is the file this backup holds — /image/<key> reads from disk, so a photo already
// backed up is served at full size, costs Google nothing, and still appears when the session is
// dead. Items not yet fetched have no file, so those fall back to the thumbnail and say so.
//
// Grids can arrive after the page did, when an album being walked for the first time finishes,
// so this binds on load and again on whatever the socket swapped in.
(function () {
  let viewer = null;
  // A group at a time: the review page stacks one grid per album, and arrowing out of the album
  // you are deciding about into the next one would lose your place in both. A group answers
  // for its length and for the cell at an index, which a grid holding only the cells near the
  // viewport answers by fetching — so a step is a promise, and the counter can say "of 52,245".
  let group = null;
  let showing = -1;
  let asked = 0;
  let currentCell = null;

  // What the stage is holding and how closely it is being looked at. Scale 1 is the whole
  // photograph in the window; above it the photograph is larger than the window and the pan says
  // which part of it is on screen — which is why moving to another photograph puts back both.
  let framed = null;
  let scale = 1;
  let panX = 0;
  let panY = 0;
  let vaultBusy = false;
  let infoOpen = false;
  let infoAsked = 0;

  const furthestIn = 8;
  const dragSlop = 3;
  // The words of personLabel in recognition.go: the API sends an unnamed person's name empty.
  const unnamedPerson = "Someone without a name";

  wireGrids();
  document.addEventListener("gpb:swapped", wireGrids);

  function wireGrids() {
    // The rows a timeline grid places inside itself are grids too; the timeline answers for
    // all of them, so only the outer one is wired.
    const grids = Array.from(document.querySelectorAll(".grid:not(.timeline .grid)")).filter(
      (grid) => !grid.dataset.viewerWired && (grid.gpbTimeline || grid.querySelector(".grid-cell[data-key]")));
    if (grids.length === 0) return;

    viewer = viewer || build();
    grids.forEach(wire);
  }

  function wire(grid) {
    grid.dataset.viewerWired = "true";
    const source = grid.gpbTimeline ? timelineGroup(grid) : staticGroup(grid);

    // A cell in a picking grid belongs to the checkbox: a click there means "back this one up",
    // and stealing it for the viewer would make picking impossible. Elsewhere a click on the
    // photo means the obvious thing.
    const picking = grid.classList.contains("grid-picking");

    grid.addEventListener("click", (event) => {
      const cell = event.target.closest(".grid-cell[data-key]");
      if (!cell) return;
      if (event.target.closest("[data-star]")) return;
      if (picking && !event.target.closest("[data-open]")) return;

      event.preventDefault();
      group = source;
      show(source.indexOf(cell));
    });
  }

  // The button is hidden in the markup so a scriptless browser is never shown a control that
  // does nothing, and revealed here because it is also the only way to open a photo from the
  // keyboard.
  function reveal(cells) {
    cells.forEach((cell) => (cell.querySelector("[data-open]").hidden = false));
  }

  function staticGroup(grid) {
    const cells = Array.from(grid.querySelectorAll(".grid-cell[data-key]"));
    reveal(cells);
    return {
      length: cells.length,
      vaultReady: grid.dataset.vaultReady === "1",
      at: (index) => Promise.resolve(cells[index]),
      indexOf: (cell) => cells.indexOf(cell),
    };
  }

  // A timeline grid's cells arrive as the reader scrolls, and blank cells stand in for the
  // ones that have not, which have no key and cannot be opened.
  function timelineGroup(grid) {
    const timeline = grid.gpbTimeline;
    timeline.vaultReady = grid.dataset.vaultReady === "1";
    reveal(Array.from(timeline.cells()));
    grid.addEventListener("gpb:cells", (event) => reveal(event.detail.cells));
    return timeline;
  }

  function step(by) {
    show((showing + by + group.length) % group.length);
  }

  // Two quick steps can ask for two cells, and the one that arrives second must be the one that
  // stays, whichever fetch answered first.
  function show(index) {
    if (index < 0) return;
    showing = index;
    const request = ++asked;
    clearInfo();
    group.at(index).then((cell) => {
      if (request === asked && cell) present(cell, index);
    });
  }

  function present(cell, index) {
    currentCell = cell;
    const held = cell.hasAttribute("data-held");
    const key = encodeURIComponent(cell.dataset.key);

    framed = mediaFor(cell, held, key);
    stage().replaceChildren(framed);
    fit();

    viewer.querySelector("figcaption").textContent =
      cell.dataset.caption + (held ? "" : " — not backed up yet, so this is Google’s thumbnail");
    viewer.querySelector(".viewer-counter").textContent =
      `${(index + 1).toLocaleString("en-US")} of ${group.length.toLocaleString("en-US")}`;
    updateVaultBar(held);

    if (!viewer.open) viewer.showModal();
    showInfo();
  }

  function updateVaultBar(held) {
    const bar = viewer.querySelector(".viewer-vault");
    if (!bar) return;
    const available = Boolean(held && group && group.vaultReady);
    bar.hidden = !available;
    const panel = bar.querySelector(".viewer-vault-panel");
    const confirmBox = bar.querySelector(".viewer-vault-confirm");
    const status = bar.querySelector(".viewer-vault-status");
    if (panel) panel.hidden = true;
    if (confirmBox) confirmBox.hidden = true;
    if (status) {
      status.textContent = "";
      status.hidden = true;
    }
  }

  async function sendToVault(mode) {
    if (!currentCell || vaultBusy) return;
    vaultBusy = true;
    const bar = viewer.querySelector(".viewer-vault");
    const status = bar.querySelector(".viewer-vault-status");
    const panel = bar.querySelector(".viewer-vault-panel");
    const confirmBox = bar.querySelector(".viewer-vault-confirm");
    const vaultButtons = bar.querySelectorAll("button");
    vaultButtons.forEach((btn) => { btn.disabled = true; });
    status.hidden = false;
    status.textContent = mode === "move" ? "Moving to vault…" : "Copying to vault…";

    try {
      const response = await fetch("/vault/from-library", {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "Accept": "application/json",
        },
        body: JSON.stringify({
          media_key: currentCell.dataset.key,
          mode,
        }),
      });
      const result = await response.json().catch(() => ({}));
      if (!response.ok || !result.ok) {
        status.textContent = result.error || "Could not add this item to the vault.";
        return;
      }
      status.textContent = result.notice || "Done.";
      if (panel) panel.hidden = true;
      if (confirmBox) confirmBox.hidden = true;
      if (mode === "move" && currentCell) {
        currentCell.removeAttribute("data-held");
        const mark = currentCell.querySelector(".grid-mark.done");
        if (mark) mark.remove();
        showInfo();
      }
    } catch {
      status.textContent = "Network error while talking to the vault.";
    } finally {
      vaultBusy = false;
      vaultButtons.forEach((btn) => { btn.disabled = false; });
    }
  }

  // Also disowns any answer still on its way, so that it cannot land under another photograph.
  function clearInfo() {
    infoAsked++;
    const panel = viewer.querySelector(".viewer-info");
    // A focused link taken out of the page would take the focus out of the dialog with it, and the
    // arrow keys would stop stepping.
    if (panel.contains(document.activeElement)) viewer.querySelector("[data-info-toggle]").focus();
    panel.replaceChildren();
  }

  function showInfo() {
    clearInfo();
    const panel = viewer.querySelector(".viewer-info");
    panel.hidden = !infoOpen;
    viewer.querySelector("[data-info-toggle]").setAttribute("aria-expanded", String(infoOpen));
    hold();
    if (!infoOpen || !currentCell) return;

    const request = infoAsked;
    infoAbout(currentCell.dataset.key).then((lines) => {
      if (request !== infoAsked) return;
      panel.replaceChildren(...lines);
      hold();
    });
  }

  async function infoAbout(key) {
    try {
      const response = await fetch(`/api/v1/photos/${encodeURIComponent(key)}/info`, {
        headers: { Accept: "application/json" },
      });
      if (response.status === 401) {
        location.assign(`/login?next=${encodeURIComponent(location.pathname)}`);
        return [];
      }
      if (response.status === 404) return infoLines({ people: [] });
      if (!response.ok) throw new Error(`HTTP ${response.status}`);
      return infoLines(await response.json());
    } catch {
      return [textElement("p", "small", "The information about this photo could not be loaded.")];
    }
  }

  // A description can repeat words that are written in the picture, and a name is whatever somebody
  // typed, so both only ever go in as text.
  function infoLines(info) {
    const lines = [];
    if (typeof info.description === "string" && info.description !== "") {
      lines.push(textElement("p", "viewer-info-description", info.description));
    } else if (info.description_state === "waiting") {
      lines.push(textElement("p", "small", "gpb has not described this photo yet."));
    }
    if (info.people.length > 0) lines.push(peopleList(info.people));
    if (info.people_state === "waiting") {
      lines.push(textElement("p", "small", "gpb has not looked for people in this photo yet."));
    }
    if (lines.length === 0) {
      lines.push(textElement("p", "small", "gpb knows nothing more about this photo."));
    }
    return lines;
  }

  function peopleList(people) {
    const list = document.createElement("ul");
    list.className = "viewer-info-people";
    list.append(...people.map(personEntry));
    return list;
  }

  function personEntry(person) {
    const link = document.createElement("a");
    link.className = "viewer-info-person";
    link.href = `/photos?person=${encodeURIComponent(person.id)}`;
    link.append(coverOf(person), textElement("span", "viewer-info-name", person.name || unnamedPerson));
    const entry = document.createElement("li");
    entry.append(link);
    return entry;
  }

  function coverOf(person) {
    if (!person.cover_url) {
      const placeholder = textElement("span", "viewer-info-cover", "");
      placeholder.setAttribute("aria-hidden", "true");
      return placeholder;
    }
    const cover = document.createElement("img");
    cover.className = "viewer-info-cover";
    cover.src = person.cover_url;
    cover.alt = "";
    return cover;
  }

  function textElement(tag, className, text) {
    const element = document.createElement(tag);
    element.className = className;
    element.textContent = text;
    return element;
  }

  function mediaFor(cell, held, key) {
    if (cell.hasAttribute("data-video") && held) {
      const video = document.createElement("video");
      video.src = `/image/${key}`;
      video.controls = true;
      video.playsInline = true;
      video.setAttribute("playsinline", "");
      video.autoplay = true;
      return video;
    }

    const image = document.createElement("img");
    image.src = held ? `/image/${key}` : `/thumb/${key}`;
    image.alt = cell.dataset.caption;
    // Dragging a photo is how you pan it once it is bigger than the window, and the browser's own
    // idea of dragging a picture — carrying it off to another window — would take the gesture.
    image.draggable = false;
    // A file the store believes in but the disk has lost answers 404, and a broken-image icon
    // would say nothing useful. The thumbnail is still there, so show that rather than nothing.
    image.addEventListener("error", () => {
      if (image.src.includes("/image/")) image.src = `/thumb/${key}`;
    });
    return image;
  }

  function stage() {
    return viewer.querySelector(".viewer-stage");
  }

  // Only photographs zoom. A video is already covered in controls that want the same clicks and
  // the same drags, and scrubbing matters more than magnifying.
  function zoomable() {
    return framed instanceof HTMLImageElement;
  }

  function fit() {
    scale = 1;
    panX = 0;
    panY = 0;
    hold();
  }

  // Whatever the scale and pan now say, on the photograph, having first refused to pan further
  // than there is photograph to see.
  function hold() {
    stage().classList.toggle("viewer-near", scale > 1);
    if (!framed) return;

    const spare = (extent, frame) => Math.max(0, (extent * scale - frame) / 2);
    panX = within(panX, spare(framed.offsetWidth, stage().clientWidth));
    panY = within(panY, spare(framed.offsetHeight, stage().clientHeight));
    framed.style.transform = `translate(${panX}px, ${panY}px) scale(${scale})`;
  }

  const within = (value, limit) => Math.min(limit, Math.max(-limit, value));

  // Zoom about a point: whatever was under that point stays under it, so the photograph grows out
  // of where you are looking rather than out of its own middle.
  function zoomAbout(by, clientX, clientY) {
    if (!zoomable()) return;

    const closer = Math.min(furthestIn, Math.max(1, scale * by));
    const growth = closer / scale;
    const shown = framed.getBoundingClientRect();
    panX += (1 - growth) * (clientX - (shown.left + shown.width / 2));
    panY += (1 - growth) * (clientY - (shown.top + shown.height / 2));
    scale = closer;
    hold();
  }

  function zoomAboutTheMiddle(by) {
    const box = stage().getBoundingClientRect();
    zoomAbout(by, box.left + box.width / 2, box.top + box.height / 2);
  }

  function closerOrBack(clientX, clientY) {
    if (scale > 1) return fit();
    zoomAbout(pixelForPixel(), clientX, clientY);
  }

  // A click is worth one image pixel per screen pixel. A picture already shown that big — the
  // thumbnail standing in for a file we have not fetched — still has to answer the click, so it
  // doubles instead of doing nothing.
  function pixelForPixel() {
    return Math.min(furthestIn, Math.max(2, framed.naturalWidth / framed.offsetWidth || 2));
  }

  function build() {
    const dialog = document.createElement("dialog");
    dialog.className = "viewer";
    dialog.innerHTML =
      '<button type="button" class="viewer-close" data-close aria-label="Close">×</button>' +
      '<button type="button" class="viewer-step viewer-back" data-step="-1" aria-label="Previous">‹</button>' +
      '<button type="button" class="viewer-step viewer-on" data-step="1" aria-label="Next">›</button>' +
      '<figure><div class="viewer-stage"></div><figcaption></figcaption>' +
      '<p class="viewer-counter small"></p>' +
      '<div class="viewer-tools">' +
      '<button type="button" class="viewer-info-toggle" data-info-toggle aria-expanded="false" ' +
      'aria-controls="viewer-info">Info</button>' +
      '<div class="viewer-vault" hidden>' +
      '<button type="button" class="viewer-vault-toggle" data-vault-toggle>Vault</button>' +
      '<div class="viewer-vault-panel" hidden>' +
      '<button type="button" data-vault-copy>Copy to vault</button>' +
      '<button type="button" data-vault-move-ask>Move to vault (remove plaintext)</button>' +
      '</div>' +
      '<div class="viewer-vault-confirm" hidden>' +
      '<p class="small">Moving removes the local plaintext copy and prevents gpb from downloading it again, ' +
      'but the unencrypted original remains in Google Photos until you delete it there (and empty Google’s bin).</p>' +
      '<button type="button" data-vault-move-confirm>Confirm move</button>' +
      '<button type="button" data-vault-cancel>Cancel</button>' +
      '</div>' +
      '<p class="viewer-vault-status small" role="status" hidden></p>' +
      '</div></div>' +
      '<div class="viewer-info" id="viewer-info" aria-live="polite" hidden></div></figure>';

    let dragFrom = null;
    let dragged = false;
    const touches = new Map();
    let pinch = null;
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

    function clearSwipePreview() {
      if (framed && scale === 1) {
        framed.style.transition = "";
        framed.style.transform = `translate(${panX}px, ${panY}px) scale(${scale})`;
      }
      dialog.style.background = "";
    }

    dialog.addEventListener("pointerdown", (event) => {
      if (event.pointerType === "touch") {
        if (!event.target.closest(".viewer-stage") || event.target.closest("video")) return;
        touches.set(event.pointerId, { x: event.clientX, y: event.clientY });
        if (touches.size === 2 && zoomable()) {
          const geo = twoTouchGeometry();
          pinch = { dist: geo.dist, midX: geo.midX, midY: geo.midY, scale, panX, panY };
          touchStart = null;
          dragFrom = null;
          touchMoved = true;
        } else if (touches.size === 1) {
          touchStart = { x: event.clientX, y: event.clientY, time: Date.now() };
          touchMoved = false;
          if (scale > 1) {
            dragFrom = { x: event.clientX, y: event.clientY, panX, panY };
          }
        }
        return;
      }

      dragged = false;
      if (scale === 1 || !event.target.closest(".viewer-stage")) return;
      dragFrom = { x: event.clientX, y: event.clientY, panX, panY };
    });

    dialog.addEventListener("pointermove", (event) => {
      if (event.pointerType === "touch" && touches.has(event.pointerId)) {
        touches.set(event.pointerId, { x: event.clientX, y: event.clientY });
        if (pinch && touches.size >= 2 && zoomable()) {
          const geo = twoTouchGeometry();
          const nextScale = Math.min(furthestIn, Math.max(1, pinch.scale * (geo.dist / pinch.dist)));
          const growth = nextScale / pinch.scale;
          const stageBox = stage().getBoundingClientRect();
          const centerX = stageBox.left + stageBox.width / 2;
          const centerY = stageBox.top + stageBox.height / 2;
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
            if (Math.abs(dx) >= 50 && Math.abs(dy) < 80) {
              suppressSyntheticClick();
              clearSwipePreview();
              step(dx < 0 ? 1 : -1);
              return;
            }
            if (dy >= 90 && Math.abs(dx) < 80) {
              suppressSyntheticClick();
              clearSwipePreview();
              dialog.close();
              return;
            }
            clearSwipePreview();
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
      if (!zoomable() || !event.target.closest(".viewer-stage")) return;
      event.preventDefault();
      // A wheel reports its turn in pixels, lines or pages depending on the browser and the
      // device; the two that are not pixels are worth about this much of one.
      const pixels = event.deltaY * ({ 1: 16, 2: 400 }[event.deltaMode] || 1);
      zoomAbout(Math.exp(-pixels / 400), event.clientX, event.clientY);
    }, { passive: false });

    dialog.addEventListener("click", (event) => {
      if (performance.now() < suppressClickUntil) {
        suppressClickUntil = 0;
        return;
      }
      // The end of a pan is a click as far as the browser is concerned, and closing the viewer
      // because somebody dragged the photograph would be a poor answer to the gesture.
      if (dragged) {
        dragged = false;
        return;
      }
      const stepper = event.target.closest("[data-step]");
      if (stepper) return step(Number(stepper.dataset.step));
      if (event.target.closest("[data-info-toggle]")) {
        infoOpen = !infoOpen;
        showInfo();
        return;
      }
      if (event.target.closest("[data-vault-toggle]")) {
        const panel = dialog.querySelector(".viewer-vault-panel");
        const confirmBox = dialog.querySelector(".viewer-vault-confirm");
        if (confirmBox) confirmBox.hidden = true;
        if (panel) panel.hidden = !panel.hidden;
        return;
      }
      if (event.target.closest("[data-vault-copy]")) {
        sendToVault("copy");
        return;
      }
      if (event.target.closest("[data-vault-move-ask]")) {
        dialog.querySelector(".viewer-vault-panel").hidden = true;
        dialog.querySelector(".viewer-vault-confirm").hidden = false;
        return;
      }
      if (event.target.closest("[data-vault-move-confirm]")) {
        sendToVault("move");
        return;
      }
      if (event.target.closest("[data-vault-cancel]")) {
        dialog.querySelector(".viewer-vault-confirm").hidden = true;
        return;
      }
      if (event.target.closest(".viewer-vault, .viewer-info")) return;
      if (event.target === framed) return closerOrBack(event.clientX, event.clientY);
      // Anywhere that is not the photo itself closes: the backdrop and letterbox are the biggest,
      // most obvious targets on the screen and every viewer ever made has closed on them.
      if (!event.target.closest("figure") || event.target === stage() || event.target.closest("[data-close]")) dialog.close();
    });

    // Escape closes the dialog without asking anyone, and a video left in the stage would go on
    // playing behind the page it is no longer part of.
    dialog.addEventListener("close", () => {
      suppressClickUntil = 0;
      dialog.querySelector(".viewer-stage").replaceChildren();
      framed = null;
      currentCell = null;
      infoOpen = false;
      showInfo();
      fit();
    });

    dialog.addEventListener("keydown", (event) => {
      if (event.key === "ArrowRight") step(1);
      if (event.key === "ArrowLeft") step(-1);
      if (event.key === "+" || event.key === "=") zoomAboutTheMiddle(1.25);
      if (event.key === "-") zoomAboutTheMiddle(1 / 1.25);
      if (event.key === "0") fit();
    });

    document.body.append(dialog);
    return dialog;
  }
})();
