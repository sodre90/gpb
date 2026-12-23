// Mobile bottom tab bar "More" slide-up sheet and live badge sync.
(function () {
  const moreBtn = document.getElementById("tabbar-more-btn");
  const sheet = document.getElementById("tabbar-sheet");
  const backdrop = document.getElementById("tabbar-backdrop");
  if (!moreBtn || !sheet || !backdrop) return;

  function setOpen(open) {
    sheet.hidden = !open;
    backdrop.hidden = !open;
    moreBtn.setAttribute("aria-expanded", String(open));
    document.body.classList.toggle("tabbar-sheet-open", open);
    if (open) {
      const first = sheet.querySelector("a, button");
      if (first) first.focus();
    }
  }

  moreBtn.addEventListener("click", () => {
    setOpen(sheet.hidden);
  });

  backdrop.addEventListener("click", () => setOpen(false));

  document.addEventListener("keydown", (event) => {
    if (event.key === "Escape" && !sheet.hidden) {
      setOpen(false);
      moreBtn.focus();
    }
  });

  sheet.addEventListener("click", (event) => {
    if (event.target.closest("a")) setOpen(false);
  });

  function syncReviewBadge() {
    const navCount = document.querySelector("#live-nav .topbar-count");
    const countText = navCount ? navCount.textContent.trim() : "";
    const moreBadge = document.getElementById("tabbar-more-badge");
    const sheetBadge = document.getElementById("tabbar-sheet-review-count");
    for (const el of [moreBadge, sheetBadge]) {
      if (!el) continue;
      if (countText && countText !== "0") {
        el.textContent = countText;
        el.hidden = false;
      } else {
        el.textContent = "";
        el.hidden = true;
      }
    }
  }

  document.addEventListener("gpb:swapped", syncReviewBadge);
})();
