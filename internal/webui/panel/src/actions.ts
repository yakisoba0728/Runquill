// Operator and admin writes (design §2.1): the server decides, so a refusal (403 included) shows as a danger toast with
// its message. A 401 ends the session in api.ts and shows nothing here. Buttons show a pending state with Stratum's
// loading (they stay focusable), and a write already running refuses a second start (a click, a menu or the palette)
// with a toast that says so.
import { toast } from "@yakihyuk0728/stratum-ui";
import { useRef, useState } from "react";
import { errorText, request, type ApiError } from "./api";
import { t } from "./i18n";

/** Sends a write and resolves to the answer (null for 204), or undefined after a failure it reported. */
export async function send<T = null>(method: string, path: string, data?: unknown, timeout?: number): Promise<T | null | undefined> {
  try {
    return await request<T>(path, { method, data, timeout });
  } catch (error) {
    if ((error as ApiError).status !== 401) toast(errorText(error), { tone: "danger" });
    return undefined;
  }
}

export const post = <T = null>(path: string, data?: unknown, timeout?: number) => send<T>("POST", path, data, timeout);

/** Saves a blob the browser made or received as a file (v1 saveFile). */
export function saveFile(blob: Blob, filename: string) {
  const url = URL.createObjectURL(blob);
  const link = document.createElement("a");
  link.href = url;
  link.download = filename;
  link.hidden = true;
  document.body.append(link);
  link.click();
  link.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

const stillRunning = () => toast(t("Another action is still running. Try again when it finishes."), { tone: "warning" });

/**
 * Which write (by key) is running; run(key, task), which refuses while another runs and resolves to whether the task
 * ran; and idle(), for a question asked before run: false, with the same toast, while a write is running, so a
 * confirmed dialog is not silently dropped.
 */
export function useBusy<K extends string>() {
  const [busy, setBusy] = useState<K | null>(null);
  const running = useRef(false);
  const idle = () => {
    if (running.current) stillRunning();
    return !running.current;
  };
  const run = async (key: K, task: () => Promise<unknown>) => {
    if (!idle()) return false;
    running.current = true;
    setBusy(key);
    try {
      await task();
    } finally {
      running.current = false;
      setBusy(null);
    }
    return true;
  };
  return [busy, run, idle] as const;
}
