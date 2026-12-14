import { describe, expect, it } from "vitest";
import { channelBody, channelDraft, checkChannel, parseHeaders, secretText, toggledBody, type NotifyChannel } from "./channels";

const telegram: NotifyChannel = {
  id: 4, name: "Ops", kind: "telegram", enabled: true, read_only: false, locale: "ko", detail: "codes", min_severity: "critical",
  kinds: ["host_offline"], chat_id: "-100123", message_thread_id: 9, quiet_hours: { days: "mon-fri", from: "22:00", to: "08:00", timezone: "Asia/Seoul" },
  secrets: { bot_token: { set: true, last4: "a1f3" } }, needs_secret: false,
};

describe("channel form", () => {
  it("asks for the secret a new channel needs", () => {
    const slack = { ...channelDraft(undefined, "slack"), name: "Ops" };
    expect(checkChannel(slack)).toBe("Enter the webhook URL.");
    expect(checkChannel({ ...slack, secret: "http://hooks.example/x" })).toBe("Use an https:// webhook URL.");
    expect(checkChannel({ ...slack, secret: "https://hooks.slack.com/services/T/B/x" })).toBe("");
    expect(checkChannel({ ...slack, name: " " })).toBe("Enter a channel name of at most 64 characters.");
  });

  it("keeps a stored secret on an edit, unless it must be entered again", () => {
    const draft = channelDraft(telegram);
    expect(checkChannel(draft, telegram)).toBe("");
    expect(checkChannel(draft, { ...telegram, needs_secret: true })).toBe("Enter the bot token BotFather gave you.");
    expect(checkChannel({ ...draft, chatId: "my chat" }, telegram)).toMatch(/^Enter a chat ID/);
    expect(checkChannel({ ...draft, chatId: "@runquill_ops" }, telegram)).toBe("");
    expect(checkChannel({ ...draft, quietFrom: "25:00" }, telegram)).toBe("Quiet hours need a start and an end as HH:MM.");
  });

  it("checks a signed webhook's URL, secret and headers", () => {
    const hook = { ...channelDraft(undefined, "webhook"), name: "Hook" };
    expect(checkChannel(hook)).toBe("Use an https:// URL, or http:// to a loopback host.");
    expect(checkChannel({ ...hook, url: "http://127.0.0.1:9000/hook" })).toBe("");
    expect(checkChannel({ ...hook, url: "https://h.example/a", secret: "short" })).toBe("A signing secret has 16 to 256 characters.");
    expect(checkChannel({ ...hook, url: "https://h.example/a", headers: "no colon" })).toBe("Write each extra header as Name: value on its own line.");
    expect(parseHeaders("Authorization: Bearer x\n\nX-Team: ops")).toEqual({ Authorization: "Bearer x", "X-Team": "ops" });
  });

  it("sends secrets only when typed, and the settings the API reads", () => {
    const body = channelBody(channelDraft(telegram));
    expect(body).toEqual({
      name: "Ops", kind: "telegram", enabled: true, locale: "ko", detail: "codes", min_severity: "critical", kinds: ["host_offline"],
      chat_id: "-100123", message_thread_id: 9, quiet_hours: { days: "mon-fri", from: "22:00", to: "08:00", timezone: "Asia/Seoul" },
    });
    expect(channelBody({ ...channelDraft(telegram), secret: " 123:abc ", quiet: false, digest: true, digestAt: "09:30", digestZone: "UTC" }))
      .toMatchObject({ bot_token: "123:abc", digest: { at: "09:30", timezone: "UTC" } });
    expect(channelBody({ ...channelDraft(telegram), quiet: false })).not.toHaveProperty("quiet_hours");
    const hook = channelBody({ ...channelDraft(undefined, "webhook"), name: "Hook", url: "https://h.example/a", rotate: true, headers: "X-A: 1" });
    expect(hook).toMatchObject({ url: "https://h.example/a", rotate_signing_secret: true, headers: { "X-A": "1" } });
    expect(hook).not.toHaveProperty("signing_secret");
  });

  it("turns a channel off with its settings and without secrets", () => {
    expect(toggledBody(telegram)).toMatchObject({ enabled: false, chat_id: "-100123", kinds: ["host_offline"] });
    expect(toggledBody(telegram)).not.toHaveProperty("bot_token");
  });

  it("shows only the end of a stored secret", () => {
    expect(secretText({ set: true, last4: "a1f3" })).toBe("…a1f3");
    expect(secretText({ set: true })).toBe("Set");
    expect(secretText(undefined)).toBe("Not set");
  });
});
