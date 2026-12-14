// Alert channels (panel-v3.md §5.6), administrators only: a card per channel with its kind, filters and the end of its
// stored secret, a test message whose answer (code, time) shows on the card, turning off and removing behind a
// confirmation, and the add/edit dialog. RUNQUILL_NOTIFY_URL is channel 0, read-only: it can only be tested.
import {
  Badge, Button, Card, Dialog, EmptyState, Field, Input, PasswordInput, Select, Switch, Textarea, toast,
} from "@yakihyuk0728/stratum-ui";
import { useEffect, useState, type ReactNode } from "react";
import { errorText, request, type ApiError } from "../../api";
import { KeyValue, LoadError, Notice, StatusLine } from "../../components";
import { CopyField } from "../../components/CopyField";
import { confirm } from "../../dialogs";
import { millis } from "../../format";
import { fill, t } from "../../i18n";
import { severityLabel } from "../../incidents";
import { useRequest } from "../../request";
import { can } from "../../session";
import {
  channelBody, channelDraft, channelKinds, checkChannel, kindLabel, secretName, secretText, toggledBody,
  type ChannelDraft, type EditableKind, type NotifyChannel, type NotifyTestResult, type TelegramChat,
} from "./channels";
import { severities } from "./rules";

const guides = {
  slack: "https://api.slack.com/messaging/webhooks",
  discord: "https://support.discord.com/hc/en-us/articles/228383668-Intro-to-Webhooks",
  telegram: "https://core.telegram.org/bots/features#botfather",
};

const external = (href: string, label: string) => <a href={href} target="_blank" rel="noopener noreferrer">{t(label)}</a>;

export function testText(result: NotifyTestResult) {
  const code = result.response_code ? `HTTP ${result.response_code}` : t("no response");
  const values = { code, time: millis(result.duration_ms) };
  return result.delivered ? t("Test delivered: {code} in {time}.", values)
    : t("Test not delivered: {code} in {time}.", values) + (result.error ? " " + result.error : "");
}

function quietText(channel: NotifyChannel) {
  const quiet = channel.quiet_hours;
  if (!quiet) return t("None");
  return t("{from} to {to}", { from: quiet.from, to: quiet.to }) + (quiet.days ? ", " + quiet.days : "") + " (" + (quiet.timezone || "UTC") + ")";
}

function ChannelCard({ channel, onEdit, onChanged }: { channel: NotifyChannel; onEdit: () => void; onChanged: () => void }) {
  const [test, setTest] = useState<{ text: string; tone?: "ok" | "failed" }>({ text: "" });
  const [busy, setBusy] = useState("");
  const path = "./api/notify/channels/" + channel.id;

  const sendTest = async () => {
    setBusy("test");
    setTest({ text: t("Sending a test message…") });
    try {
      const result = await request<NotifyTestResult>(path + "/test", { method: "POST", timeout: 20000 });
      setTest({ text: testText(result), tone: result.delivered ? "ok" : "failed" });
    } catch (error) {
      if ((error as ApiError).status !== 401) setTest({ text: errorText(error), tone: "failed" });
    } finally {
      setBusy("");
    }
  };

  const toggle = async (button: HTMLElement) => {
    if (channel.enabled && !await confirm({
      title: t("Turn off {name}?", { name: channel.name }),
      description: t("It keeps its settings and sends nothing until you turn it on again."),
      confirmLabel: t("Turn off"), danger: true, returnFocus: button,
    })) return;
    setBusy("toggle");
    try {
      await request(path, { method: "PUT", data: toggledBody(channel), timeout: 10000 });
      toast(t(channel.enabled ? "Channel turned off." : "Channel turned on."), { tone: "success" });
      onChanged();
    } catch (error) {
      if ((error as ApiError).status !== 401) toast(errorText(error), { tone: "danger" });
    } finally {
      setBusy("");
    }
  };

  const remove = async (button: HTMLElement) => {
    if (!await confirm({
      title: t("Remove {name}?", { name: channel.name }),
      description: t("Its secrets and the messages still waiting for it are deleted. Its delivery log stays for 30 days."),
      confirmLabel: t("Remove channel"), danger: true, returnFocus: button,
    })) return;
    setBusy("remove");
    try {
      await request(path, { method: "DELETE", timeout: 10000 });
      toast(t("Channel removed."), { tone: "success" });
      onChanged();
    } catch (error) {
      if ((error as ApiError).status !== 401) toast(errorText(error), { tone: "danger" });
      setBusy("");
    }
  };

  const secret = channel.kind === "env" ? channel.secrets.url : channel.secrets[secretName[channel.kind]];
  const rows: [ReactNode, ReactNode][] = [
    [t("State"), channel.enabled ? t("On") : t("Off")],
    [t("Minimum severity"), t(severityLabel[channel.min_severity] ?? channel.min_severity)],
  ];
  if (channel.kind !== "env") {
    rows.push(
      [t("Message language"), channel.locale === "ko" ? "한국어" : "English"],
      [t("Detail"), channel.detail === "codes" ? t("Error codes only") : t("Full error text")],
    );
  }
  rows.push([channel.kind === "telegram" ? t("Bot token") : channel.kind === "webhook" ? t("Signing secret") : t("Webhook URL"),
    <span className="font-mono">{secretText(secret)}</span>]);
  if (channel.kind === "telegram") rows.push([t("Chat ID"), <span className="font-mono">{channel.chat_id ?? "—"}</span>]);
  if (channel.kind === "webhook") rows.push([t("URL"), <span className="font-mono">{channel.url ?? "—"}</span>]);
  if (channel.kind !== "env") {
    rows.push([t("Quiet hours"), quietText(channel)],
      [t("Daily digest"), channel.digest ? channel.digest.at + " (" + (channel.digest.timezone || "UTC") + ")" : t("None")]);
  }

  return (
    <Card className="channel-card" data-channel={channel.id}>
      <Card.Header>
        <Card.Title level={3}>{channel.name}</Card.Title>
        <Badge tone={channel.enabled ? "accent" : "neutral"}>{t(kindLabel[channel.kind])}</Badge>
      </Card.Header>
      <Card.Body>
        {channel.needs_secret && (
          <Notice tone="warning"><p>{t("This channel sends nothing until its secret is entered again.")}</p></Notice>
        )}
        {channel.read_only && <p className="text-sm text-text-hint">{t("Set by RUNQUILL_NOTIFY_URL. Change it in the manager's environment.")}</p>}
        <KeyValue rows={rows} label={channel.name} />
        <StatusLine text={test.text} tone={test.tone} />
      </Card.Body>
      <Card.Footer>
        <Button size="sm" variant="secondary" loading={busy === "test"} disabled={!!busy || channel.needs_secret} onClick={() => void sendTest()}>
          {t("Send test")}
        </Button>
        {!channel.read_only && (
          <>
            <Button size="sm" variant="secondary" disabled={!!busy} onClick={onEdit}>{t("Edit")}</Button>
            <Button size="sm" variant="secondary" loading={busy === "toggle"} disabled={!!busy} onClick={(event) => void toggle(event.currentTarget)}>
              {channel.enabled ? t("Turn off") : t("Turn on")}
            </Button>
            <Button size="sm" variant="secondary" loading={busy === "remove"} disabled={!!busy} onClick={(event) => void remove(event.currentTarget)}>
              {t("Remove")}
            </Button>
          </>
        )}
      </Card.Footer>
    </Card>
  );
}

/** Telegram's "find chats": the chats the bot has seen, by the token typed or the saved channel's. */
function FindChats({ token, channel, onPick }: { token: string; channel?: number; onPick: (chat: TelegramChat) => void }) {
  const [chats, setChats] = useState<TelegramChat[] | null>(null);
  const [status, setStatus] = useState<{ text: string; tone?: "failed" }>({ text: "" });
  const [busy, setBusy] = useState(false);
  const find = async () => {
    setBusy(true);
    setStatus({ text: "" });
    try {
      const data = token.trim() ? { bot_token: token.trim() } : { channel };
      const answer = await request<{ chats: TelegramChat[] }>("./api/notify/telegram/chats", { method: "POST", data, timeout: 20000 });
      setChats(answer.chats);
      if (!answer.chats.length) setStatus({ text: t("The bot has not seen a chat yet. Send it a message or add it to the group, then try again.") });
    } catch (error) {
      if ((error as ApiError).status !== 401) setStatus({ text: errorText(error), tone: "failed" });
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="find-chats">
      <Button type="button" size="sm" variant="secondary" loading={busy} disabled={!token.trim() && channel === undefined} onClick={() => void find()}>
        {t("Find chats")}
      </Button>
      <StatusLine text={status.text} tone={status.tone} />
      {chats && chats.length > 0 && (
        <ul className="chat-list" aria-label={t("Chats the bot has seen")}>
          {chats.map((chat) => (
            <li key={chat.id}>
              <span>{chat.title || String(chat.id)} <span className="block-sub font-mono">{chat.id} · {chat.type}</span></span>
              <Button type="button" size="sm" variant="secondary" onClick={() => onPick(chat)}>{t("Use this chat")}</Button>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

function ChannelDialog({ open, channel, onOpenChange, onSaved }: {
  open: boolean; channel?: NotifyChannel; onOpenChange: (open: boolean) => void; onSaved: () => void;
}) {
  const [draft, setDraft] = useState<ChannelDraft>(() => channelDraft(channel));
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [generated, setGenerated] = useState("");
  const [copied, setCopied] = useState("");
  useEffect(() => {
    if (!open) return;
    setDraft(channelDraft(channel));
    setError("");
    setGenerated("");
    setCopied("");
  }, [open, channel]);
  const set = (patch: Partial<ChannelDraft>) => setDraft((current) => ({ ...current, ...patch }));
  const stored = channel && channel.kind !== "env" ? channel.secrets[secretName[channel.kind]] : undefined;
  const keepHint = stored?.set && !channel?.needs_secret
    ? t("Stored ({secret}). Leave empty to keep it.", { secret: secretText(stored) }) : undefined;

  const submit = async () => {
    const problem = checkChannel(draft, channel);
    if (problem) return setError(problem);
    setBusy(true);
    setError("");
    try {
      const saved = await request<NotifyChannel>(channel ? "./api/notify/channels/" + channel.id : "./api/notify/channels",
        { method: channel ? "PUT" : "POST", data: channelBody(draft), timeout: 10000 });
      onSaved();
      if (saved.generated_signing_secret) setGenerated(saved.generated_signing_secret);
      else {
        toast(t(channel ? "Channel saved." : "Channel added."), { tone: "success" });
        onOpenChange(false);
      }
    } catch (failure) {
      if ((failure as ApiError).status !== 401) setError(errorText(failure));
    } finally {
      setBusy(false);
    }
  };

  const kindOptions = channelKinds.map((kind) => ({ value: kind, label: t(kindLabel[kind]) }));
  const severityOptions = severities.map((value) => ({ value, label: t(severityLabel[value]) }));

  return (
    <Dialog open={open} onOpenChange={onOpenChange} size="lg" dismissible={!busy}>
      {generated ? (
        <>
          <Dialog.Body>
            <Dialog.Title>{t("Copy the signing secret")}</Dialog.Title>
            <Dialog.Description>{t("Runquill generated this secret for the webhook. It is shown only now; your receiver checks each request's signature with it.")}</Dialog.Description>
            <CopyField label={t("Signing secret")} value={generated} copyLabel={t("Copy")} copied="Secret copied." report={setCopied} autoFocus />
            <StatusLine text={copied} />
          </Dialog.Body>
          <Dialog.Actions>
            <Button onClick={() => onOpenChange(false)}>{t("Done")}</Button>
          </Dialog.Actions>
        </>
      ) : (
        <form className="channel-form" onSubmit={(event) => {
          event.preventDefault();
          void submit();
        }}>
          <Dialog.Body>
            <Dialog.Title>{channel ? t("Edit {name}", { name: channel.name }) : t("Add an alert channel")}</Dialog.Title>
            <Dialog.Description>{t("Secrets are write-only: after saving, only their last four characters show.")}</Dialog.Description>
            <div className="form-grid">
              <Field label={t("Kind")} description={channel ? t("A channel's kind cannot change.") : undefined}>
                <Select options={kindOptions} value={draft.kind} disabled={!!channel}
                  onValueChange={(kind) => setDraft((current) => ({ ...channelDraft(undefined, kind as EditableKind), name: current.name }))} />
              </Field>
              <Field label={t("Name")} required>
                <Input data-autofocus value={draft.name} maxLength={64} required autoComplete="off" onChange={(event) => set({ name: event.currentTarget.value })} />
              </Field>

              {(draft.kind === "slack" || draft.kind === "discord") && (
                <Field className="span-all" label={t("Webhook URL")} required={!keepHint}
                  description={<span>{keepHint ? keepHint + " " : ""}{draft.kind === "slack"
                    ? external(guides.slack, "How to create a Slack incoming webhook")
                    : external(guides.discord, "How to create a Discord webhook")}</span>}>
                  <PasswordInput className="font-mono" value={draft.secret} autoComplete="off" spellCheck={false}
                    placeholder={draft.kind === "slack" ? "https://hooks.slack.com/services/…" : "https://discord.com/api/webhooks/…"}
                    onChange={(event) => set({ secret: event.currentTarget.value })} />
                </Field>
              )}
              {draft.kind === "slack" && (
                <Field label={t("Message format")}>
                  <Select value={draft.format} onValueChange={(format) => set({ format: format as ChannelDraft["format"] })}
                    options={[{ value: "blocks", label: t("Blocks with a link button") }, { value: "text", label: t("Plain text") }]} />
                </Field>
              )}
              {draft.kind === "discord" && (
                <>
                  <Field label={t("Thread ID")} description={t("Optional: post into this thread.")}>
                    <Input className="font-mono" inputMode="numeric" value={draft.threadId} onChange={(event) => set({ threadId: event.currentTarget.value })} />
                  </Field>
                  <Field label={t("Role to mention")} description={t("Optional: a role ID, mentioned only when a critical problem starts.")}>
                    <Input className="font-mono" inputMode="numeric" value={draft.mentionRole} onChange={(event) => set({ mentionRole: event.currentTarget.value })} />
                  </Field>
                </>
              )}
              {draft.kind === "telegram" && (
                <>
                  <Field className="span-all" label={t("Bot token")} required={!keepHint}
                    description={<span>{keepHint ? keepHint + " " : ""}{fill("Create a bot and get its token from {link}.", { link: external(guides.telegram, "BotFather") })}</span>}>
                    <PasswordInput className="font-mono" value={draft.secret} autoComplete="off" spellCheck={false}
                      onChange={(event) => set({ secret: event.currentTarget.value })} />
                  </Field>
                  <Field label={t("Chat ID")} required description={t("Such as -1001234567890 or @channelname.")}>
                    <Input className="font-mono" value={draft.chatId} required autoComplete="off" spellCheck={false}
                      onChange={(event) => set({ chatId: event.currentTarget.value })} />
                  </Field>
                  <Field label={t("Topic ID")} description={t("Optional: a forum topic.")}>
                    <Input className="font-mono" inputMode="numeric" value={draft.messageThreadId}
                      onChange={(event) => set({ messageThreadId: event.currentTarget.value })} />
                  </Field>
                  <div className="span-all">
                    <FindChats token={draft.secret} channel={channel?.id} onPick={(chat) =>
                      set({ chatId: String(chat.id), messageThreadId: chat.thread_ids?.length === 1 ? String(chat.thread_ids[0]) : draft.messageThreadId })} />
                  </div>
                </>
              )}
              {draft.kind === "webhook" && (
                <>
                  <Field className="span-all" label={t("URL")} required description={t("HTTPS, or HTTP to a loopback host.")}>
                    <Input className="font-mono" value={draft.url} required autoComplete="off" spellCheck={false} placeholder="https://"
                      onChange={(event) => set({ url: event.currentTarget.value })} />
                  </Field>
                  <Field label={t("Signing secret")} description={keepHint ?? t("Leave empty to have Runquill generate one.")}>
                    <PasswordInput className="font-mono" value={draft.secret} autoComplete="off" spellCheck={false}
                      onChange={(event) => set({ secret: event.currentTarget.value })} />
                  </Field>
                  {channel && (
                    <div className="field-switch">
                      <Switch label={t("Generate a new signing secret")} checked={draft.rotate} disabled={!!draft.secret.trim()}
                        onCheckedChange={(rotate) => set({ rotate })} />
                    </div>
                  )}
                  <Field className="span-all" label={t("Extra headers")} description={channel?.header_names?.length
                    ? t("Stored: {names}. Enter them all again to replace them; leave empty to keep them.", { names: channel.header_names.join(", ") })
                    : t("Optional, one Name: value per line. The values are secret.")}>
                    <Textarea className="font-mono" minRows={2} maxRows={6} value={draft.headers} spellCheck={false}
                      onChange={(event) => set({ headers: event.currentTarget.value })} />
                  </Field>
                </>
              )}

              <Field label={t("Message language")}>
                <Select value={draft.locale} onValueChange={(locale) => set({ locale: locale as ChannelDraft["locale"] })}
                  options={[{ value: "en", label: "English" }, { value: "ko", label: "한국어" }]} />
              </Field>
              <Field label={t("Detail")} description={t("Codes suit channels many people read, such as a public Discord server.")}>
                <Select value={draft.detail} onValueChange={(detail) => set({ detail: detail as ChannelDraft["detail"] })}
                  options={[{ value: "full", label: t("Full error text") }, { value: "codes", label: t("Error codes only") }]} />
              </Field>
              <Field label={t("Minimum severity")}>
                <Select value={draft.minSeverity} options={severityOptions} onValueChange={(value) => set({ minSeverity: value as ChannelDraft["minSeverity"] })} />
              </Field>
              <div className="field-switch">
                <Switch label={t("Send messages")} checked={draft.enabled} onCheckedChange={(enabled) => set({ enabled })} />
              </div>

              <div className="span-all field-switch">
                <Switch label={t("Quiet hours")} checked={draft.quiet} onCheckedChange={(quiet) => set({ quiet })} />
                <p className="text-sm text-text-hint">{t("Only critical messages are sent during them; the rest wait for the daily digest, or for the end of the quiet hours.")}</p>
              </div>
              {draft.quiet && (
                <div className="span-all window-fields">
                  <Field label={t("Days")}>
                    <Input className="font-mono" value={draft.quietDays} placeholder={t("Every day")} spellCheck={false}
                      onChange={(event) => set({ quietDays: event.currentTarget.value })} />
                  </Field>
                  <Field label={t("From")} required>
                    <Input type="time" required value={draft.quietFrom} onChange={(event) => set({ quietFrom: event.currentTarget.value })} />
                  </Field>
                  <Field label={t("To")} required>
                    <Input type="time" required value={draft.quietTo} onChange={(event) => set({ quietTo: event.currentTarget.value })} />
                  </Field>
                  <Field label={t("Time zone")}>
                    <Input className="font-mono" value={draft.quietZone} placeholder="UTC" spellCheck={false}
                      onChange={(event) => set({ quietZone: event.currentTarget.value })} />
                  </Field>
                </div>
              )}
              <div className="span-all field-switch">
                <Switch label={t("Daily digest")} checked={draft.digest} onCheckedChange={(digest) => set({ digest })} />
                <p className="text-sm text-text-hint">{t("Once a day: jobs and success rate, wait p95, incidents, cost and the messages quiet hours held back.")}</p>
              </div>
              {draft.digest && (
                <div className="span-all window-fields">
                  <Field label={t("Send at")} required>
                    <Input type="time" required value={draft.digestAt} onChange={(event) => set({ digestAt: event.currentTarget.value })} />
                  </Field>
                  <Field label={t("Time zone")}>
                    <Input className="font-mono" value={draft.digestZone} placeholder="UTC" spellCheck={false}
                      onChange={(event) => set({ digestZone: event.currentTarget.value })} />
                  </Field>
                </div>
              )}
            </div>
            {error && <LoadError error={error} />}
          </Dialog.Body>
          <Dialog.Actions>
            <Button type="button" variant="secondary" disabled={busy} onClick={() => onOpenChange(false)}>{t("Cancel")}</Button>
            <Button type="submit" loading={busy}>{channel ? t("Save channel") : t("Add channel")}</Button>
          </Dialog.Actions>
        </form>
      )}
    </Dialog>
  );
}

export default function Channels() {
  const admin = can("admin");
  const loaded = useRequest<NotifyChannel[]>(admin ? "./api/notify/channels" : null);
  // The channel stays while the dialog slides out, so its title does not change on the way.
  const [editing, setEditing] = useState<{ open: boolean; channel?: NotifyChannel }>({ open: false });
  if (!admin) {
    return <Notice tone="info"><p>{t("Only administrators can see and change alert channels.")}</p></Notice>;
  }
  const channels = loaded.data ?? [];
  return (
    <section className="block" aria-labelledby="channels-title">
      <div className="block-head">
        <h2 id="channels-title">{t("Channels")}</h2>
        <Button size="sm" onClick={() => setEditing({ open: true })} disabled={channels.filter((c) => !c.read_only).length >= 20}>{t("Add channel")}</Button>
      </div>
      {loaded.error && <LoadError error={loaded.error} retry={loaded.reload} lead={t("Alert channels are unavailable.")} />}
      {loaded.data && !channels.length && (
        <EmptyState title={t("No alert channels")} description={t("Incidents are still recorded. Add a Slack, Discord, Telegram or signed webhook channel to be told about them.")} />
      )}
      <div className="channel-grid">
        {channels.map((channel) => (
          <ChannelCard key={channel.id} channel={channel} onEdit={() => setEditing({ open: true, channel })} onChanged={loaded.reload} />
        ))}
      </div>
      <ChannelDialog open={editing.open} channel={editing.channel} onOpenChange={(open) => !open && setEditing((e) => ({ ...e, open: false }))}
        onSaved={loaded.reload} />
    </section>
  );
}
