// Alert channels (panel-v3.md §5.6, docs/notifications.md#channels): the API's channel, the dialog's draft, its checks
// and the request body. Secrets are write-only: the draft holds only what was typed, and an empty secret on an edit
// keeps the stored one (the server's rule).
import { t } from "../../i18n";
import type { Severity } from "../../types";

export type ChannelKind = "env" | "slack" | "discord" | "telegram" | "webhook";
/** The kinds an administrator can add; env is RUNQUILL_NOTIFY_URL, read-only channel 0. */
export const channelKinds = ["slack", "discord", "telegram", "webhook"] as const;
export type EditableKind = (typeof channelKinds)[number];

/** English i18n keys. */
export const kindLabel: Record<ChannelKind, string> = {
  env: "Environment variable", slack: "Slack", discord: "Discord", telegram: "Telegram", webhook: "Signed webhook",
};

export interface QuietHours { days?: string; from: string; to: string; timezone?: string }
export interface Digest { at: string; timezone?: string }
export interface SecretState { set: boolean; last4?: string }

/** GET /api/notify/channels rows (NotifyChannel). */
export interface NotifyChannel {
  id: number;
  name: string;
  kind: ChannelKind;
  enabled: boolean;
  read_only: boolean;
  locale: "en" | "ko";
  detail: "full" | "codes";
  min_severity: Severity;
  kinds: string[];
  format?: string;
  thread_id?: string;
  mention_role?: string;
  chat_id?: string;
  message_thread_id?: number;
  url?: string;
  header_names?: string[];
  quiet_hours?: QuietHours;
  digest?: Digest;
  /** Keyed webhook_url, bot_token, signing_secret or url (env). */
  secrets: Record<string, SecretState>;
  needs_secret: boolean;
  /** Only in the answer that generated it. */
  generated_signing_secret?: string;
}

export interface NotifyTestResult {
  delivered: boolean;
  delivery: string;
  response_code?: number;
  duration_ms: number;
  error?: string;
}

export interface TelegramChat { id: number; type: string; title: string; thread_ids?: number[] }

/** The secret the dialog asks for, by kind. A signed webhook's is optional: Runquill generates one. */
export const secretName: Record<EditableKind, "webhook_url" | "bot_token" | "signing_secret"> = {
  slack: "webhook_url", discord: "webhook_url", telegram: "bot_token", webhook: "signing_secret",
};

/** The form: every field as text, as typed. */
export interface ChannelDraft {
  kind: EditableKind;
  name: string;
  enabled: boolean;
  locale: "en" | "ko";
  detail: "full" | "codes";
  minSeverity: Severity;
  /** Kept as saved: the dialog does not edit the kind filter. */
  kinds: string[];
  format: "blocks" | "text";
  threadId: string;
  mentionRole: string;
  chatId: string;
  messageThreadId: string;
  url: string;
  /** The kind's secret, empty to keep the stored one. */
  secret: string;
  rotate: boolean;
  /** Signed webhook extra headers, "Name: value" per line; empty keeps the stored ones. */
  headers: string;
  quiet: boolean;
  quietDays: string;
  quietFrom: string;
  quietTo: string;
  quietZone: string;
  digest: boolean;
  digestAt: string;
  digestZone: string;
}

/** The browser's time zone, the default for quiet hours and digests. */
export const localZone = () => {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
  } catch {
    return "UTC";
  }
};

export function channelDraft(channel?: NotifyChannel, kind: EditableKind = "slack"): ChannelDraft {
  const zone = localZone();
  const c = channel;
  return {
    kind: c && c.kind !== "env" ? c.kind : kind,
    name: c?.name ?? "",
    enabled: c?.enabled ?? true,
    locale: c?.locale ?? "en",
    detail: c?.detail ?? "full",
    minSeverity: c?.min_severity ?? "info",
    kinds: c?.kinds ?? [],
    format: c?.format === "text" ? "text" : "blocks",
    threadId: c?.thread_id ?? "",
    mentionRole: c?.mention_role ?? "",
    chatId: c?.chat_id ?? "",
    messageThreadId: c?.message_thread_id ? String(c.message_thread_id) : "",
    url: c?.url ?? "",
    secret: "",
    rotate: false,
    headers: "",
    quiet: !!c?.quiet_hours,
    quietDays: c?.quiet_hours?.days ?? "",
    quietFrom: c?.quiet_hours?.from ?? "22:00",
    quietTo: c?.quiet_hours?.to ?? "08:00",
    quietZone: c?.quiet_hours?.timezone ?? zone,
    digest: !!c?.digest,
    digestAt: c?.digest?.at ?? "09:00",
    digestZone: c?.digest?.timezone ?? zone,
  };
}

const clock = /^([01]\d|2[0-3]):[0-5]\d$/;
const digits = /^\d{1,20}$/;
/** HTTPS, or HTTP to a loopback host (the server's rule). */
const sendable = (value: string) => /^https:\/\/[^\s/]+/i.test(value) || /^http:\/\/(localhost|127\.\d+\.\d+\.\d+|\[::1\])(:\d+)?(\/|$)/i.test(value);

/** The extra headers typed as "Name: value" lines, or an error message. */
export function parseHeaders(text: string): Record<string, string> | string {
  const headers: Record<string, string> = {};
  for (const line of text.split("\n").map((entry) => entry.trim()).filter(Boolean)) {
    const at = line.indexOf(":");
    const name = at > 0 ? line.slice(0, at).trim() : "";
    if (!/^[A-Za-z0-9-]+$/.test(name)) return t("Write each extra header as Name: value on its own line.");
    headers[name] = line.slice(at + 1).trim();
  }
  if (Object.keys(headers).length > 10) return t("Keep up to 10 extra headers.");
  return headers;
}

/**
 * The first problem with the draft, in the page language, or "" when it can be sent. existing is the channel being
 * edited: its stored secret may stay, unless it needs to be entered again.
 */
export function checkChannel(draft: ChannelDraft, existing?: NotifyChannel): string {
  const name = draft.name.trim();
  if (!name || name.length > 64) return t("Enter a channel name of at most 64 characters.");
  const secret = draft.secret.trim();
  const stored = !!existing && !existing.needs_secret && !!existing.secrets[secretName[draft.kind]]?.set;
  switch (draft.kind) {
    case "slack":
    case "discord":
      if (!secret && !stored) return t("Enter the webhook URL.");
      if (secret && !sendable(secret)) return t("Use an https:// webhook URL.");
      if (draft.kind === "discord" && ((draft.threadId.trim() && !digits.test(draft.threadId.trim())) || (draft.mentionRole.trim() && !digits.test(draft.mentionRole.trim())))) {
        return t("Discord thread and role IDs are numbers.");
      }
      break;
    case "telegram":
      if (!secret && !stored) return t("Enter the bot token BotFather gave you.");
      if (!/^(-?\d{1,20}|@[A-Za-z][A-Za-z0-9_]{3,31})$/.test(draft.chatId.trim())) {
        return t("Enter a chat ID such as -1001234567890 or @channelname. Find chats lists the ones the bot has seen.");
      }
      if (draft.messageThreadId.trim() && !/^[1-9]\d{0,19}$/.test(draft.messageThreadId.trim())) return t("A topic ID is a positive number.");
      break;
    case "webhook": {
      if (!sendable(draft.url.trim())) return t("Use an https:// URL, or http:// to a loopback host.");
      if (secret && (secret.length < 16 || secret.length > 256)) return t("A signing secret has 16 to 256 characters.");
      const headers = parseHeaders(draft.headers);
      if (typeof headers === "string") return headers;
      break;
    }
  }
  if (draft.quiet && (!clock.test(draft.quietFrom) || !clock.test(draft.quietTo))) return t("Quiet hours need a start and an end as HH:MM.");
  if (draft.digest && !clock.test(draft.digestAt)) return t("The digest needs a time as HH:MM.");
  return "";
}

/** The POST or PUT body (NotifyChannelRequest). Call checkChannel first. */
export function channelBody(draft: ChannelDraft): Record<string, unknown> {
  const body: Record<string, unknown> = {
    name: draft.name.trim(),
    kind: draft.kind,
    enabled: draft.enabled,
    locale: draft.locale,
    detail: draft.detail,
    min_severity: draft.minSeverity,
    kinds: draft.kinds,
  };
  const secret = draft.secret.trim();
  if (secret) body[secretName[draft.kind]] = secret;
  if (draft.kind === "slack") body.format = draft.format;
  if (draft.kind === "discord") {
    if (draft.threadId.trim()) body.thread_id = draft.threadId.trim();
    if (draft.mentionRole.trim()) body.mention_role = draft.mentionRole.trim();
  }
  if (draft.kind === "telegram") {
    body.chat_id = draft.chatId.trim();
    if (draft.messageThreadId.trim()) body.message_thread_id = Number(draft.messageThreadId.trim());
  }
  if (draft.kind === "webhook") {
    body.url = draft.url.trim();
    if (draft.rotate && !secret) body.rotate_signing_secret = true;
    const headers = parseHeaders(draft.headers);
    if (typeof headers !== "string" && Object.keys(headers).length) body.headers = headers;
  }
  if (draft.quiet) {
    body.quiet_hours = { days: draft.quietDays.trim(), from: draft.quietFrom, to: draft.quietTo, timezone: draft.quietZone.trim() };
  }
  if (draft.digest) body.digest = { at: draft.digestAt, timezone: draft.digestZone.trim() };
  return body;
}

/** A saved channel with enabled changed, its secrets kept: the card's turn on and off. */
export const toggledBody = (channel: NotifyChannel) => channelBody({ ...channelDraft(channel), enabled: !channel.enabled });

/** "…a1f3" for a stored secret long enough to show its end, "Set" otherwise, "Not set" when missing. */
export function secretText(state?: SecretState) {
  if (!state?.set) return t("Not set");
  return state.last4 ? "…" + state.last4 : t("Set");
}
