// Phone-width tables (issue #53): at 520px and below a wide table keeps its first column and its state, so the state
// shows without scrolling sideways; the row's pane still has everything. 520px is where Stratum's Menu turns into a
// bottom sheet (panel.css).
import type { Column } from "@yakihyuk0728/stratum-ui";
import { useSyncExternalStore } from "react";

const query = "(max-width: 520px)";
const media = () => (typeof matchMedia === "function" ? matchMedia(query) : null);

function subscribe(listener: () => void) {
  const list = media();
  list?.addEventListener("change", listener);
  return () => list?.removeEventListener("change", listener);
}

/** True at phone width; follows the window as it resizes or rotates. */
export const useNarrow = () => useSyncExternalStore(subscribe, () => media()?.matches ?? false);

/**
 * When narrow, only the columns keep names, at the widths it gives, in the columns' own order; otherwise all of them.
 * Every row is its own grid, so widths stay fixed (no auto); the first column takes what is left.
 */
export function phoneColumns<T>(columns: Column<T>[], keep: Record<string, number>, narrow: boolean): Column<T>[] {
  if (!narrow) return columns;
  return columns.filter((column) => column.key in keep)
    .map((column, index) => ({ ...column, width: index === 0 ? "minmax(112px, 1fr)" : keep[column.key] }));
}
