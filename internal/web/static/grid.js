// The item grid's picking behaviour. Every cell is a real checkbox inside a real form, which is
// what makes the keyboard and the no-script browser work without any of this. What this adds is
// saving without a page reload — on a grid of two hundred, a reload per photo is unusable — and
// shift-click ranges, which a checkbox cannot do on its own.
//
// A grid can also arrive after the page did, when an album being walked for the first time
// finishes, so this binds on load and again on whatever the socket swapped in.
(function () {
  wireGrid();
  document.addEventListener("gpb:swapped", wireGrid);

  function wireGrid() {
    const grid = document.getElementById("grid");
    if (!grid || grid.dataset.wired) return;
    // Every swapped region fires the same event, so the marker is what keeps a nav or banner
    // update from binding this grid a second time.
    grid.dataset.wired = "true";

    const tools = document.getElementById("picktools");
    const report = window.gpb.bannerIn("pickerror", () => tools || grid);
    wireStars(grid, report);
    // Enter on a focused checkbox submits the form through its first submit button, which after
    // the Save button is taken away is a photo's star — not the pick the keyboard meant to make.
    grid.addEventListener("keypress", (event) => {
      if (event.key === "Enter" && event.target instanceof HTMLInputElement && event.target.type === "checkbox") {
        event.preventDefault();
      }
    });
    if (!tools) return;

    const albumID = tools.dataset.album;
    const counter = document.getElementById("pickcount");
    // A timeline grid holds only the cells near the viewport, and answers for the rest.
    const timeline = grid.gpbTimeline;

    // The Save button is the no-script path's whole point, and this is the script: from here on
    // every tick saves itself, so a button offering to do it again is a button that does nothing.
    document.getElementById("savepicks")?.remove();

    // anchor is where the last plain click landed, which is what a shift-click measures from.
    let anchor = null;
    // rangeMode lets touch users pick a range without a Shift key: tap Range select, tap the
    // start photo, tap the end photo.
    let rangeMode = false;
    let rangeStart = null;
    let rangeSelected = true;

    const rangeWrap = tools.querySelector(".grid-ticktools");
    const rangeButton = tools.querySelector("[data-range-toggle]");
    if (rangeWrap && rangeButton && !rangeButton.dataset.rangeBound) {
      rangeButton.dataset.rangeBound = "true";
      rangeWrap.hidden = false;
      rangeButton.addEventListener("click", () => {
        rangeMode = !rangeMode;
        rangeButton.setAttribute("aria-pressed", String(rangeMode));
        if (!rangeMode) clearRangeStart();
      });
    }

    function clearRangeStart() {
      if (rangeStart) rangeStart.classList.remove("grid-range-start");
      rangeStart = null;
    }

    function setRangeMode(on) {
      rangeMode = on;
      if (rangeButton) rangeButton.setAttribute("aria-pressed", String(on));
      if (!on) clearRangeStart();
    }

    grid.addEventListener("click", (event) => {
      const cell = event.target.closest(".grid-cell");
      if (!cell) return;
      // The viewer's button sits on the cell and means "show me this", not "back this up".
      if (event.target.closest("[data-open]")) return;
      // The star is its own form submission, not a tick on the cell beneath it.
      if (event.target.closest("[data-star]")) return;

      // Taking the toggle over from the browser is what lets one gesture pick a whole range rather
      // than the one box under the pointer. Space on a focused checkbox arrives here as a click
      // too, so the keyboard goes down exactly the same path and saves exactly the same way.
      event.preventDefault();

      if (rangeMode) {
        if (!rangeStart) {
          rangeStart = cell;
          rangeSelected = !ticked(cell);
          cell.classList.add("grid-range-start");
          anchor = cell;
          return;
        }
        const from = rangeStart;
        const selected = rangeSelected;
        const affected = range(from, cell);
        affected.forEach((each) => setTicked(each, selected));
        setRangeMode(false);
        anchor = cell;

        const change = timeline
          ? { range: { from: keyOf(from), to: keyOf(cell) }, selected: selected }
          : { mediaKeys: affected.map(keyOf), selected: selected };
        send(change, affected, !selected);
        return;
      }

      const selected = !ticked(cell);
      const ranged = event.shiftKey && anchor;
      const affected = ranged ? range(anchor, cell) : [cell];

      // Painted before the request answers: a grid that waits for the network to show a tick feels
      // broken. A failure repaints from what the server still believes.
      affected.forEach((each) => setTicked(each, selected));
      const from = anchor;
      anchor = cell;

      // A range on a timeline grid names its two ends and the store fills it in: the cells
      // between them may not have been fetched at all, and the ones that have are painted here.
      const change = ranged && timeline
        ? { range: { from: keyOf(from), to: keyOf(cell) }, selected: selected }
        : { mediaKeys: affected.map(keyOf), selected: selected };
      send(change, affected, !selected);
    });

    tools.addEventListener("click", (event) => {
      const button = event.target.closest("button[data-scope]");
      if (!button) return;

      const selected = button.dataset.selected === "true";
      const cells = everyCell();
      cells.forEach((cell) => setTicked(cell, selected));
      send({ scope: "album", selected: selected }, cells, !selected);
    });

    // Every cell this page knows about: the ones on it, and on a timeline grid the ones it has
    // fetched and set aside, which come back into view still ticked the way they were left.
    function everyCell() {
      if (timeline) return Array.from(timeline.cells());
      return Array.from(grid.querySelectorAll(".grid-cell"));
    }

    function boxIn(cell) {
      return cell.querySelector("input[type=checkbox]");
    }

    function ticked(cell) {
      return boxIn(cell).checked;
    }

    function setTicked(cell, selected) {
      boxIn(cell).checked = selected;
    }

    function keyOf(cell) {
      return boxIn(cell).value;
    }

    function range(from, to) {
      const cells = everyCell();
      const place = timeline ? timeline.indexOf : (cell) => cells.indexOf(cell);
      const first = Math.min(place(from), place(to));
      const last = Math.max(place(from), place(to));
      if (Number.isNaN(first) || first < 0) return [to];
      return cells.filter((cell) => place(cell) >= first && place(cell) <= last);
    }

    function send(body, affected, revertTo) {
      const filter = favouriteFilterActive() ? "?favourites=only" : "";
      fetch(`/album/${encodeURIComponent(albumID)}/picks${filter}`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body),
      })
        .then((response) => {
          if (response.status === 401) return window.gpb.signInAgain();
          if (!response.ok) throw new Error(`HTTP ${response.status}`);
          return response.json();
        })
        .then((totals) => {
          if (totals && counter) counter.textContent = totals.picked.toLocaleString("en-US");
        })
        .catch((error) => {
          // Put the cells back the way the server still believes they are, and say so — a silently
          // lost pick would be discovered as a missing photo months later.
          affected.forEach((cell) => setTicked(cell, revertTo));
          report(`That change was not saved (${error.message}).`);
        });
    }
  }

  // The star saves in place on every album grid, picking tools or not. A filter showing only
  // favourites cannot keep a cell whose star was just taken away, so that case reloads.
  function wireStars(grid, report) {
    grid.addEventListener("click", (event) => {
      const button = event.target.closest("[data-star]");
      if (!button) return;
      event.preventDefault();

      const wasFavourite = button.getAttribute("aria-pressed") === "true";
      const url = button.formAction || button.getAttribute("formaction");
      button.disabled = true;

      fetch(url, {
        method: "POST",
        headers: { Accept: "application/json" },
        body: new URLSearchParams({ favourite: button.value }),
      })
        .then((response) => {
          if (response.status === 401) return window.gpb.signInAgain();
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
          button.value = now ? "no" : "yes";
          button.setAttribute("aria-pressed", String(now));
          button.textContent = now ? "★" : "☆";
          button.setAttribute(
            "aria-label",
            `${now ? "Unfavourite" : "Favourite"} ${captionFor(button)}`
          );
          button.disabled = false;
        })
        .catch((error) => {
          button.disabled = false;
          report(`That change was not saved (${error.message}).`);
        });
    });
  }

  function favouriteFilterActive() {
    return new URLSearchParams(window.location.search).get("favourites") === "only";
  }

  function captionFor(button) {
    const cell = button.closest(".grid-cell");
    return (cell && cell.dataset.caption) || "the photo";
  }
})();
