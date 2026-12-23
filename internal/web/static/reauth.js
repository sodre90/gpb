// Full-screen toggle for the noVNC login iframe. Uses a fixed CSS overlay so it works on iOS
// Safari (where requestFullscreen on iframes is unsupported), and also requests native fullscreen
// when the browser offers it.
(function () {
  function syncButton(frame, expanded) {
    const button = frame && frame.querySelector("[data-vnc-fullscreen]");
    if (!button) return;
    button.setAttribute("aria-pressed", String(expanded));
    button.textContent = expanded ? "Exit full screen" : "Full screen";
  }

  function exitExpanded(frame) {
    if (!frame) return;
    frame.classList.remove("vnc-expanded");
    document.body.style.overflow = "";
    syncButton(frame, false);
    if (document.fullscreenElement === frame && document.exitFullscreen) {
      document.exitFullscreen().catch(() => {});
    }
  }

  document.addEventListener("click", (event) => {
    const button = event.target.closest("[data-vnc-fullscreen]");
    if (!button) return;
    const frame = button.closest(".vnc-frame");
    if (!frame) return;

    const expanding = !frame.classList.contains("vnc-expanded");
    if (!expanding) {
      exitExpanded(frame);
      return;
    }

    frame.classList.add("vnc-expanded");
    document.body.style.overflow = "hidden";
    syncButton(frame, true);
    if (frame.requestFullscreen) {
      frame.requestFullscreen().catch(() => {});
    }
  });

  document.addEventListener("fullscreenchange", () => {
    document.querySelectorAll(".vnc-frame.vnc-expanded").forEach((frame) => {
      if (!document.fullscreenElement) {
        frame.classList.remove("vnc-expanded");
        document.body.style.overflow = "";
        syncButton(frame, false);
      }
    });
  });

  document.addEventListener("keydown", (event) => {
    if (event.key !== "Escape") return;
    const expanded = document.querySelector(".vnc-frame.vnc-expanded");
    if (expanded) exitExpanded(expanded);
  });
})();
