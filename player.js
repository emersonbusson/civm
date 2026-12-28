"use strict";
const video = document.querySelector("video");
const buttons = [...document.querySelectorAll("button")];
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
document.querySelector("nav").hidden = false;
