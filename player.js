"use strict";
const video = document.querySelector("video");
const buttons = [...document.querySelectorAll("button[data-start]")];
function highlightChapter() {
  const current = buttons.filter(button => Number(button.dataset.start) <= video.currentTime).pop();
  for (const button of buttons) {
    if (button === current) button.setAttribute("aria-current", "true");
    else button.removeAttribute("aria-current");
  }
}
for (const button of buttons) {
  button.addEventListener("click", () => {
    video.currentTime = Number(button.dataset.start);
    video.play().catch(() => video.focus());
  });
}
video.addEventListener("timeupdate", highlightChapter);
highlightChapter();
document.querySelector(".chapters").hidden = false;

for (const button of document.querySelectorAll(".copy")) {
  if (!navigator.clipboard?.writeText) break;
  button.hidden = false;
  button.setAttribute("aria-live", "polite");
  button.addEventListener("click", async () => {
    const code = button.closest(".terminal").querySelector("code");
    try {
      await navigator.clipboard.writeText(code.textContent);
      button.textContent = "Copied";
    } catch {
      window.getSelection().selectAllChildren(code);
      button.textContent = "Press Ctrl+C";
    }
    setTimeout(() => { button.textContent = "Copy"; }, 2400);
  });
}

const anchors = [...document.querySelectorAll(".guide a")];
function setSection() {
  const atBottom = window.scrollY + window.innerHeight >= document.documentElement.scrollHeight - 3;
  const index = atBottom ? anchors.length - 1 : anchors.findLastIndex(
    link => document.querySelector(link.hash).getBoundingClientRect().top <= 168
  );
  anchors.forEach((link, i) => {
    if (i === Math.max(0, index)) link.setAttribute("aria-current", "location");
    else link.removeAttribute("aria-current");
  });
}
window.addEventListener("scroll", setSection, { passive: true });
window.addEventListener("resize", setSection);
setSection();
