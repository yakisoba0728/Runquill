// Stratum's Gantt (0.6.1) labels every day cell it draws, also one the range only clips, such as the first day of the
// last 24 hours at 23:00 or of the last 7 days: that label then runs into the next day's. Until the Gantt leaves such a
// label out, useGanttDayLabels hides a day label that would reach the next one (panel.css, data-overlap).
import { useEffect, type RefObject } from "react";

/** Gap kept between two day labels, px. */
const gap = 4;

/** Marks the day labels that would reach the next one, in the header of the Gantt inside root. */
export function markOverlaps(root: HTMLElement) {
  const labels = [...root.querySelectorAll<HTMLElement>(".gantt-cell-label")];
  // A hidden label keeps its box, so the marks do not change what is measured.
  const boxes = labels.map((label) => label.getBoundingClientRect());
  labels.forEach((label, i) => label.toggleAttribute("data-overlap", i + 1 < boxes.length && boxes[i].right + gap > boxes[i + 1].left));
}

/** Keeps the marks up to date while the Gantt inside ref's element resizes or redraws its header. */
export function useGanttDayLabels(ref: RefObject<HTMLElement | null>) {
  useEffect(() => {
    const root = ref.current;
    if (!root || typeof ResizeObserver === "undefined") return;
    const fit = () => markOverlaps(root);
    fit();
    const resized = new ResizeObserver(fit);
    resized.observe(root);
    // A new range moves the cells (their style) and relabels them; the marks are data attributes, so they are not seen.
    const redrawn = new MutationObserver(fit);
    redrawn.observe(root, { childList: true, subtree: true, characterData: true, attributes: true, attributeFilter: ["style"] });
    return () => {
      resized.disconnect();
      redrawn.disconnect();
    };
  }, [ref]);
}
