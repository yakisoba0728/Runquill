package app

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// notifyChannel turns a notifyMessage into one HTTP request for a service and
// reads its answer. The dispatcher sends the request with its own context,
// timeout and redirect policy, and scrubs the channel's secrets from errors.
type notifyChannel interface {
	Kind() string // env, slack, discord, telegram, webhook
	Validate() error
	Render(msg notifyMessage, locale string) (*http.Request, error)
	// Classify reads a response: err is nil when the message was accepted;
	// otherwise retry says whether another attempt may succeed, and after is
	// how long the service asked to wait (0 when it did not say).
	Classify(resp *http.Response) (retry bool, after time.Duration, err error)
}

const (
	notifyKindEnv      = "env"
	notifyKindSlack    = "slack"
	notifyKindDiscord  = "discord"
	notifyKindTelegram = "telegram"
	notifyKindWebhook  = "webhook"

	notifySlackBlocks = "blocks"

	notifyWebhookSchema = "runquill.event.v1"
	// notifyWebhookBatchSchema carries the events of one batch.
	notifyWebhookBatchSchema = "runquill.batch.v1"

	notifyTelegramAPI = "https://api.telegram.org"

	// notifyMaxRetryAfter bounds how long a service may ask the outbox to wait.
	notifyMaxRetryAfter = time.Hour
)

var notifyChannelKinds = []string{notifyKindSlack, notifyKindDiscord, notifyKindTelegram, notifyKindWebhook}

// Secret names in notify_secrets.
const (
	notifySecretWebhookURL    = "webhook_url"
	notifySecretBotToken      = "bot_token"
	notifySecretSigningSecret = "signing_secret"
	notifySecretHeaders       = "headers"
	notifySecretEnvURL        = "url"
)

// notifyRequiredSecrets are the secrets a channel cannot send without.
var notifyRequiredSecrets = map[string][]string{
	notifyKindSlack:    {notifySecretWebhookURL},
	notifyKindDiscord:  {notifySecretWebhookURL},
	notifyKindTelegram: {notifySecretBotToken},
	notifyKindWebhook:  {notifySecretSigningSecret},
}

// The channel settings errors are shown in the panel; each is a sentence.
var (
	errNotifyChannelKind   = errors.New("Choose slack, discord, telegram or webhook as the channel kind.")
	errNotifyLocale        = errors.New("Choose ko or en as the channel language.")
	errNotifyDetail        = errors.New("Choose full or codes as the channel detail level.")
	errNotifySeverity      = errors.New("Choose info, warning or critical as the minimum severity.")
	errNotifyEventKind     = errors.New("Choose event kinds from the incident kinds Runquill reports, such as queue_stalled or host_offline.")
	errNotifyDigest        = errors.New("Set the daily digest time as HH:MM with an IANA time zone such as Asia/Seoul.")
	errNotifyQuietHours    = errors.New("Set quiet hours with days such as mon-fri, from and to as HH:MM, and an IANA time zone such as Asia/Seoul.")
	errNotifySlackFormat   = errors.New("Choose blocks or text as the Slack format.")
	errNotifyDiscordID     = errors.New("Enter Discord thread and role IDs as numbers.")
	errNotifyTelegramChat  = errors.New("Enter a Telegram chat ID such as -1001234567890 or @channelname, and a positive topic ID.")
	errNotifyTelegramToken = errors.New("Enter the bot token BotFather gave you.")
	errNotifyChannelURL    = errors.New("Use an HTTPS URL, or HTTP to a loopback host.")
	errNotifySigningSecret = errors.New("Use a signing secret of 16 to 256 characters.")
	errNotifyHeaders       = errors.New("Use at most 10 extra headers with plain names other than Content-Type, User-Agent and X-Runquill-*, and single-line values.")
)

// notifySecretState is how a response shows one secret.
type notifySecretState struct {
	Set   bool   `json:"set"`
	Last4 string `json:"last4,omitempty"`
}

// secretState shows the last four characters of a secret long enough that
// they do not give much of it away.
func secretState(value string) notifySecretState {
	state := notifySecretState{Set: value != ""}
	if r := []rune(value); len(r) >= 12 {
		state.Last4 = string(r[len(r)-4:])
	}
	return state
}

// notifySecretNames lists the secrets of each kind, required ones first.
var notifySecretNames = map[string][]string{
	notifyKindSlack:    {notifySecretWebhookURL},
	notifyKindDiscord:  {notifySecretWebhookURL},
	notifyKindTelegram: {notifySecretBotToken},
	notifyKindWebhook:  {notifySecretSigningSecret, notifySecretHeaders},
}

// notifyChannelSettings are a channel's settings other than its secrets, as
// notify_channels.settings stores them.
type notifyChannelSettings struct {
	Locale          string   `json:"locale"`
	Detail          string   `json:"detail"`
	MinSeverity     string   `json:"min_severity"`
	Kinds           []string `json:"kinds,omitempty"`
	Format          string   `json:"format,omitempty"`
	ThreadID        string   `json:"thread_id,omitempty"`
	MentionRole     string   `json:"mention_role,omitempty"`
	ChatID          string   `json:"chat_id,omitempty"`
	MessageThreadID int64    `json:"message_thread_id,omitempty"`
	URL             string   `json:"url,omitempty"`
	// QuietHours hold back all but critical messages for the next digest.
	QuietHours *notifyQuietHours `json:"quiet_hours,omitempty"`
	// Digest sends a daily summary at a local time.
	Digest *notifyDigestSettings `json:"digest,omitempty"`
}

// validate checks the settings shared by every kind and fills in defaults.
func (s *notifyChannelSettings) validate(kind string) error {
	if s.Locale == "" {
		s.Locale = notifyLocaleEnglish
	}
	if s.Detail == "" {
		s.Detail = notifyDetailFull
	}
	if s.MinSeverity == "" {
		s.MinSeverity = severityInfo
	}
	switch {
	case s.Locale != notifyLocaleEnglish && s.Locale != notifyLocaleKorean:
		return errNotifyLocale
	case s.Detail != notifyDetailFull && s.Detail != notifyDetailCodes:
		return errNotifyDetail
	case !slices.Contains(notifySeverities, s.MinSeverity):
		return errNotifySeverity
	}
	s.Kinds = slices.Compact(slices.Sorted(slices.Values(s.Kinds)))
	for _, k := range s.Kinds {
		if !slices.Contains(incidentKindNames, k) {
			return errNotifyEventKind
		}
	}
	if s.Kinds == nil {
		s.Kinds = []string{}
	}
	if s.QuietHours != nil {
		if schedule, err := s.QuietHours.compile(); err != nil || schedule == nil {
			return errNotifyQuietHours
		}
	}
	if s.Digest != nil {
		if _, _, err := s.Digest.compile(); err != nil {
			return errNotifyDigest
		}
	}
	// Each kind keeps only its own settings.
	keep := notifyChannelSettings{Locale: s.Locale, Detail: s.Detail, MinSeverity: s.MinSeverity, Kinds: s.Kinds,
		QuietHours: s.QuietHours, Digest: s.Digest}
	switch kind {
	case notifyKindSlack:
		keep.Format = s.Format
		if keep.Format == "" {
			keep.Format = notifySlackBlocks
		}
		if keep.Format != notifySlackBlocks && keep.Format != notifyFormatText {
			return errNotifySlackFormat
		}
	case notifyKindDiscord:
		keep.ThreadID, keep.MentionRole = s.ThreadID, s.MentionRole
		if !notifySnowflake(keep.ThreadID) || !notifySnowflake(keep.MentionRole) {
			return errNotifyDiscordID
		}
	case notifyKindTelegram:
		keep.ChatID, keep.MessageThreadID = strings.TrimSpace(s.ChatID), s.MessageThreadID
		if !notifyTelegramChatID.MatchString(keep.ChatID) || keep.MessageThreadID < 0 {
			return errNotifyTelegramChat
		}
	case notifyKindWebhook:
		keep.URL = strings.TrimSpace(s.URL)
		if notifyValidateURL(keep.URL) != nil {
			return errNotifyChannelURL
		}
	}
	*s = keep
	return nil
}

// accepts applies the channel's own filters: minimum severity and kinds.
func (s notifyChannelSettings) accepts(msg notifyMessage) bool {
	if msg.Kind == notifyTestKind {
		return true
	}
	return severityRank(msg.Severity) >= severityRank(s.MinSeverity) &&
		(len(s.Kinds) == 0 || slices.Contains(s.Kinds, msg.Kind))
}

var (
	notifyTelegramChatID = regexp.MustCompile(`^(-?[0-9]{1,20}|@[A-Za-z][A-Za-z0-9_]{4,31})$`)
	notifyTelegramToken  = regexp.MustCompile(`^[0-9]{1,20}:[A-Za-z0-9_-]{20,100}$`)
	notifyHeaderName     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,63}$`)
	notifySlackError     = regexp.MustCompile(`^[a-z_]{1,64}$`)
)

// notifySnowflake accepts an empty value or a Discord ID.
func notifySnowflake(id string) bool {
	if id == "" {
		return true
	}
	_, err := strconv.ParseUint(id, 10, 64)
	return err == nil && len(id) <= 20
}

// notifyReservedHeaders cannot be set as extra webhook headers.
var notifyReservedHeaders = []string{"Content-Type", "Content-Length", "Host", "User-Agent", "Transfer-Encoding", "Connection"}

func validateNotifyHeaders(headers map[string]string) error {
	if len(headers) > 10 {
		return errNotifyHeaders
	}
	for name, value := range headers {
		canonical := http.CanonicalHeaderKey(name)
		if !notifyHeaderName.MatchString(name) || slices.Contains(notifyReservedHeaders, canonical) ||
			strings.HasPrefix(canonical, "X-Runquill-") || len(value) > 1024 || strings.ContainsAny(value, "\r\n\x00") {
			return errNotifyHeaders
		}
	}
	return nil
}

// buildNotifyChannel makes the channel for stored settings and secrets. It
// returns a nil channel and the names of the missing secrets when a required
// one is absent, as after restoring an unsealed backup.
func buildNotifyChannel(kind string, settings notifyChannelSettings, secrets map[string]string, cfg notifyConfig) (notifyChannel, []string, error) {
	var missing []string
	for _, name := range notifyRequiredSecrets[kind] {
		if secrets[name] == "" {
			missing = append(missing, name)
		}
	}
	if missing != nil {
		return nil, missing, nil
	}
	var channel notifyChannel
	switch kind {
	case notifyKindSlack:
		channel = &slackChannel{url: secrets[notifySecretWebhookURL], format: settings.Format, detail: settings.Detail}
	case notifyKindDiscord:
		channel = &discordChannel{url: secrets[notifySecretWebhookURL], threadID: settings.ThreadID,
			mentionRole: settings.MentionRole, detail: settings.Detail}
	case notifyKindTelegram:
		api := cfg.TelegramAPI
		if api == "" {
			api = notifyTelegramAPI
		}
		channel = &telegramChannel{api: api, token: secrets[notifySecretBotToken], chatID: settings.ChatID,
			threadID: settings.MessageThreadID, detail: settings.Detail}
	case notifyKindWebhook:
		headers := map[string]string{}
		if raw := secrets[notifySecretHeaders]; raw != "" {
			if err := json.Unmarshal([]byte(raw), &headers); err != nil {
				return nil, nil, errNotifyHeaders
			}
		}
		channel = &webhookChannel{url: settings.URL, secret: secrets[notifySecretSigningSecret], headers: headers,
			detail: settings.Detail, now: time.Now}
	default:
		return nil, nil, errNotifyChannelKind
	}
	return channel, nil, channel.Validate()
}

// notifySecretValues lists the secret strings to scrub from errors. Extra
// header values are included; their names are not secret.
func notifySecretValues(secrets map[string]string) []string {
	var values []string
	for name, value := range secrets {
		if name != notifySecretHeaders {
			values = append(values, value)
			continue
		}
		headers := map[string]string{}
		if json.Unmarshal([]byte(value), &headers) == nil {
			for _, v := range headers {
				values = append(values, v)
			}
		}
	}
	return values
}

// notifyJSONRequest builds a POST of body as JSON. The dispatcher sets the context.
func notifyJSONRequest(target string, body any) (*http.Request, []byte, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequest(http.MethodPost, target, bytes.NewReader(data))
	if err != nil {
		return nil, nil, errors.New("cannot build request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", notifyUserAgent)
	return req, data, nil
}

// notifyClassifyStatus accepts 2xx and retries 429 and 5xx, honoring Retry-After.
func notifyClassifyStatus(resp *http.Response) (bool, time.Duration, error) {
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return false, 0, nil
	}
	return resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500,
		notifyRetryAfter(resp.Header, time.Now()), fmt.Errorf("HTTP %d", resp.StatusCode)
}

// notifyRetryAfter reads a Retry-After header in seconds or as an HTTP date.
func notifyRetryAfter(header http.Header, now time.Time) time.Duration {
	raw := strings.TrimSpace(header.Get("Retry-After"))
	if raw == "" {
		return 0
	}
	if seconds, err := strconv.ParseFloat(raw, 64); err == nil {
		return notifySeconds(seconds)
	}
	if at, err := http.ParseTime(raw); err == nil && at.After(now) {
		return min(at.Sub(now), notifyMaxRetryAfter)
	}
	return 0
}

func notifySeconds(seconds float64) time.Duration {
	if seconds <= 0 || seconds != seconds {
		return 0
	}
	if seconds > notifyMaxRetryAfter.Seconds() {
		return notifyMaxRetryAfter
	}
	return time.Duration(seconds * float64(time.Second))
}

// notifyReadBody reads a short response body for an error description.
func notifyReadBody(resp *http.Response) []byte {
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	return data
}

func notifyTruncate(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	r := []rune(s)
	return string(r[:limit-1]) + "…"
}

// envChannel is RUNQUILL_NOTIFY_URL. It posts the payload of earlier releases unchanged.
type envChannel struct {
	url, format string
}

func (c *envChannel) Kind() string { return notifyKindEnv }

func (c *envChannel) Validate() error {
	if err := notifyValidateURL(c.url); err != nil {
		return err
	}
	if c.format != notifyFormatSlack && c.format != notifyFormatText {
		return fmt.Errorf("notify format must be %q or %q", notifyFormatSlack, notifyFormatText)
	}
	return nil
}

func (c *envChannel) Render(msg notifyMessage, _ string) (*http.Request, error) {
	ev := msg.event()
	if msg.Kind == notifyTestKind {
		ev.Kind = notifyKind(notifyTestKind)
	}
	req, _, err := notifyJSONRequest(c.url, ev.payload(c.format))
	return req, err
}

func (c *envChannel) Classify(resp *http.Response) (bool, time.Duration, error) {
	return notifyClassifyStatus(resp)
}

// slackChannel posts to a Slack incoming webhook: Block Kit with a text
// fallback, or text alone like RUNQUILL_NOTIFY_FORMAT=text.
type slackChannel struct {
	url, format, detail string
}

func (c *slackChannel) Kind() string { return notifyKindSlack }

func (c *slackChannel) Validate() error {
	if notifyValidateURL(c.url) != nil {
		return errNotifyChannelURL
	}
	return nil
}

// slackEscape escapes Slack mrkdwn control characters.
func slackEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

func (c *slackChannel) Render(msg notifyMessage, locale string) (*http.Request, error) {
	text := msg.text(locale, c.detail)
	lines := []string{slackEscape(msg.Badge() + " " + text.Title), slackEscape(text.Summary)}
	if text.Link != "" {
		lines = append(lines, "<"+text.Link+"|"+slackEscape(text.LinkLabel)+">")
	}
	fallback := strings.Join(lines, "\n")
	if c.format == notifyFormatText {
		req, _, err := notifyJSONRequest(c.url, map[string]string{"text": fallback})
		return req, err
	}
	type object = map[string]any
	fields := make([]object, 0, len(text.Fields))
	for _, f := range text.Fields {
		fields = append(fields, object{"type": "mrkdwn",
			"text": notifyTruncate("*"+slackEscape(f.Name)+"*\n"+slackEscape(f.Value), 2000)})
	}
	blocks := []object{
		{"type": "header", "text": object{"type": "plain_text", "emoji": true,
			"text": notifyTruncate(msg.Emoji()+" "+text.Title, 150)}},
		{"type": "section", "text": object{"type": "mrkdwn", "text": notifyTruncate(slackEscape(text.Summary), 3000)}},
	}
	if len(fields) > 0 {
		blocks = append(blocks, object{"type": "section", "fields": fields})
	}
	if text.Link != "" {
		blocks = append(blocks, object{"type": "actions", "elements": []object{{"type": "button",
			"text": object{"type": "plain_text", "text": text.LinkLabel}, "url": text.Link}}})
	}
	req, _, err := notifyJSONRequest(c.url, object{"text": fallback, "blocks": blocks})
	return req, err
}

func (c *slackChannel) Classify(resp *http.Response) (bool, time.Duration, error) {
	retry, after, err := notifyClassifyStatus(resp)
	if err != nil && resp.StatusCode < 500 {
		// Slack answers with a short code such as invalid_payload or no_service.
		if code := strings.TrimSpace(string(notifyReadBody(resp))); notifySlackError.MatchString(code) {
			err = fmt.Errorf("%w (%s)", err, code)
		}
	}
	return retry, after, err
}

// discordChannel posts an embed to a Discord webhook. Mentions are allowed
// only for the role chosen for critical problems.
type discordChannel struct {
	url, threadID, mentionRole, detail string
}

func (c *discordChannel) Kind() string { return notifyKindDiscord }

func (c *discordChannel) Validate() error {
	if notifyValidateURL(c.url) != nil {
		return errNotifyChannelURL
	}
	if !notifySnowflake(c.threadID) || !notifySnowflake(c.mentionRole) {
		return errNotifyDiscordID
	}
	return nil
}

var discordColors = map[string]int{severityCritical: 0xD92D20, severityWarning: 0xF79009, severityInfo: 0x2E90FA}

// discordEscape keeps names and errors from being read as Markdown.
func discordEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune("\\*_~`|>[]()#", r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (c *discordChannel) Render(msg notifyMessage, locale string) (*http.Request, error) {
	text := msg.text(locale, c.detail)
	color := discordColors[msg.Severity]
	if msg.Resolved {
		color = 0x12B76A
	}
	type object = map[string]any
	fields := make([]object, 0, len(text.Fields))
	for _, f := range text.Fields {
		fields = append(fields, object{"name": notifyTruncate(f.Name, 256),
			"value": notifyTruncate(discordEscape(f.Value), 1024), "inline": true})
	}
	description := discordEscape(text.Summary)
	if text.Link != "" {
		description += "\n\n[" + discordEscape(text.LinkLabel) + "](" + text.Link + ")"
	}
	embed := object{"title": notifyTruncate(msg.Emoji()+" "+text.Title, 256), "description": notifyTruncate(description, 4096),
		"color": color, "fields": fields, "timestamp": msg.Time.UTC().Format(time.RFC3339)}
	if text.Link != "" {
		embed["url"] = text.Link
	}
	body := object{"embeds": []object{embed}, "allowed_mentions": object{"parse": []string{}}}
	if c.mentionRole != "" && msg.Severity == severityCritical && !msg.Resolved && msg.Kind != notifyTestKind {
		body["content"] = "<@&" + c.mentionRole + ">"
		body["allowed_mentions"] = object{"parse": []string{}, "roles": []string{c.mentionRole}}
	}
	target, err := url.Parse(c.url)
	if err != nil {
		return nil, errors.New("cannot build request")
	}
	query := target.Query()
	query.Set("wait", "true")
	if c.threadID != "" {
		query.Set("thread_id", c.threadID)
	}
	target.RawQuery = query.Encode()
	req, _, err := notifyJSONRequest(target.String(), body)
	return req, err
}

func (c *discordChannel) Classify(resp *http.Response) (bool, time.Duration, error) {
	retry, after, err := notifyClassifyStatus(resp)
	if err == nil {
		return false, 0, nil
	}
	var answer struct {
		Message    string  `json:"message"`
		RetryAfter float64 `json:"retry_after"`
	}
	json.Unmarshal(notifyReadBody(resp), &answer)
	after = max(after, notifySeconds(answer.RetryAfter))
	if answer.Message != "" && resp.StatusCode != http.StatusTooManyRequests {
		err = fmt.Errorf("%w (%s)", err, notifyTruncate(answer.Message, 200))
	}
	return retry, after, err
}

// telegramChannel sends with the Bot API's sendMessage. Text is HTML-escaped
// and link previews are off.
type telegramChannel struct {
	api, token, chatID, detail string
	threadID                   int64
}

func (c *telegramChannel) Kind() string { return notifyKindTelegram }

func (c *telegramChannel) Validate() error {
	if !notifyTelegramToken.MatchString(c.token) {
		return errNotifyTelegramToken
	}
	if !notifyTelegramChatID.MatchString(c.chatID) || c.threadID < 0 {
		return errNotifyTelegramChat
	}
	if notifyValidateURL(c.api) != nil {
		return errNotifyChannelURL
	}
	return nil
}

func (c *telegramChannel) method(name string) string {
	return strings.TrimRight(c.api, "/") + "/bot" + c.token + "/" + name
}

func (c *telegramChannel) Render(msg notifyMessage, locale string) (*http.Request, error) {
	text := msg.text(locale, c.detail)
	var b strings.Builder
	b.WriteString("<b>" + html.EscapeString(msg.Badge()+" "+text.Title) + "</b>\n")
	b.WriteString(html.EscapeString(text.Summary) + "\n")
	for i, f := range text.Fields {
		if i == 0 {
			b.WriteString("\n")
		}
		b.WriteString("<b>" + html.EscapeString(f.Name) + ":</b> " + html.EscapeString(f.Value) + "\n")
	}
	if text.Link != "" {
		b.WriteString("\n<a href=\"" + html.EscapeString(text.Link) + "\">" + html.EscapeString(text.LinkLabel) + "</a>")
	}
	body := map[string]any{"chat_id": c.chatID, "text": notifyTruncate(strings.TrimRight(b.String(), "\n"), 4096),
		"parse_mode": "HTML", "link_preview_options": map[string]bool{"is_disabled": true}}
	if c.threadID > 0 {
		body["message_thread_id"] = c.threadID
	}
	req, _, err := notifyJSONRequest(c.method("sendMessage"), body)
	return req, err
}

// telegramAnswer is the Bot API's reply envelope.
type telegramAnswer struct {
	OK          bool   `json:"ok"`
	Description string `json:"description"`
	Parameters  struct {
		RetryAfter float64 `json:"retry_after"`
	} `json:"parameters"`
	Result json.RawMessage `json:"result"`
}

func (c *telegramChannel) Classify(resp *http.Response) (bool, time.Duration, error) {
	var answer telegramAnswer
	json.Unmarshal(notifyReadBody(resp), &answer)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && answer.OK {
		return false, 0, nil
	}
	retry := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
	after := max(notifyRetryAfter(resp.Header, time.Now()), notifySeconds(answer.Parameters.RetryAfter))
	err := fmt.Errorf("HTTP %d", resp.StatusCode)
	if answer.Description != "" {
		err = fmt.Errorf("%w (%s)", err, notifyTruncate(answer.Description, 200))
	}
	return retry, after, err
}

// webhookChannel posts a signed runquill.event.v1 document.
type webhookChannel struct {
	url, secret, detail string
	headers             map[string]string
	now                 func() time.Time
}

func (c *webhookChannel) Kind() string { return notifyKindWebhook }

func (c *webhookChannel) Validate() error {
	if notifyValidateURL(c.url) != nil {
		return errNotifyChannelURL
	}
	if len(c.secret) < 16 {
		return errNotifySigningSecret
	}
	return validateNotifyHeaders(c.headers)
}

// notifyWebhookEvent is the runquill.event.v1 document.
type notifyWebhookEvent struct {
	Schema     string                 `json:"schema"`
	Delivery   string                 `json:"delivery"`
	Event      string                 `json:"event"`
	Kind       string                 `json:"kind"`
	Severity   string                 `json:"severity"`
	Resolved   bool                   `json:"resolved"`
	Scope      string                 `json:"scope"`
	Title      string                 `json:"title"`
	Summary    string                 `json:"summary"`
	OccurredAt string                 `json:"occurred_at"`
	URL        string                 `json:"url,omitempty"`
	Incident   *notifyWebhookIncident `json:"incident,omitempty"`
	Data       notifyWebhookData      `json:"data"`
	// Digest and Held are set on a daily digest: its figures and the messages quiet hours held back.
	Digest *notifyDigest        `json:"digest,omitempty"`
	Held   []notifyWebhookEvent `json:"held,omitempty"`
}

type notifyWebhookIncident struct {
	ID          int64  `json:"id"`
	Occurrences int    `json:"occurrences"`
	Flapping    bool   `json:"flapping"`
	OpenedAt    string `json:"opened_at,omitempty"`
}

type notifyWebhookData struct {
	Host             string `json:"host,omitempty"`
	Repository       string `json:"repository,omitempty"`
	Job              string `json:"job,omitempty"`
	JobID            int64  `json:"job_id,omitempty"`
	Reason           string `json:"reason,omitempty"`
	WaitingSeconds   int64  `json:"waiting_seconds,omitempty"`
	ThresholdSeconds int64  `json:"threshold_seconds,omitempty"`
	Pool             string `json:"pool,omitempty"`
	Subject          string `json:"subject,omitempty"`
	Detail           string `json:"detail,omitempty"`
	Actor            string `json:"actor,omitempty"`
	Unit             string `json:"unit,omitempty"`
	// Value and Limit are set together, for the kinds that measure a value against a threshold.
	Value *float64 `json:"value,omitempty"`
	Limit *float64 `json:"limit,omitempty"`
	Count int      `json:"count,omitempty"`
	Rule  int64    `json:"rule,omitempty"`
}

// notifyWebhookSignature is the X-Runquill-Signature value for a body sent at timestamp.
func notifyWebhookSignature(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// notifyWebhookBatch is the runquill.batch.v1 document: the events of one batch, each a runquill.event.v1 document.
type notifyWebhookBatch struct {
	Schema     string               `json:"schema"`
	Delivery   string               `json:"delivery"`
	Event      string               `json:"event"`
	Severity   string               `json:"severity"`
	Resolved   bool                 `json:"resolved"`
	Title      string               `json:"title"`
	OccurredAt string               `json:"occurred_at"`
	Events     []notifyWebhookEvent `json:"events"`
}

func (c *webhookChannel) Render(msg notifyMessage, locale string) (*http.Request, error) {
	var document any = c.event(msg, locale)
	if msg.Digest != nil {
		event := c.event(msg, locale)
		event.Digest = msg.Digest
		for _, item := range msg.Batch {
			event.Held = append(event.Held, c.event(item, locale))
		}
		document = event
	} else if len(msg.Batch) > 0 {
		batch := notifyWebhookBatch{Schema: notifyWebhookBatchSchema, Delivery: msg.Delivery, Event: string(notifyBatchKind),
			Severity: msg.Severity, Resolved: msg.Resolved, Title: msg.text(locale, c.detail).Title,
			OccurredAt: msg.Time.UTC().Format(time.RFC3339), Events: make([]notifyWebhookEvent, 0, len(msg.Batch))}
		for _, item := range msg.Batch {
			batch.Events = append(batch.Events, c.event(item, locale))
		}
		document = batch
	}
	req, body, err := notifyJSONRequest(c.url, document)
	if err != nil {
		return nil, err
	}
	for name, value := range c.headers {
		req.Header.Set(name, value)
	}
	timestamp := strconv.FormatInt(c.now().Unix(), 10)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", notifyUserAgent)
	req.Header.Set("X-Runquill-Event", string(msg.Event))
	req.Header.Set("X-Runquill-Delivery", msg.Delivery)
	req.Header.Set("X-Runquill-Timestamp", timestamp)
	req.Header.Set("X-Runquill-Signature", notifyWebhookSignature(c.secret, timestamp, body))
	return req, nil
}

// event is msg as a runquill.event.v1 document.
func (c *webhookChannel) event(msg notifyMessage, locale string) notifyWebhookEvent {
	text := msg.text(locale, c.detail)
	reason := msg.Reason
	if c.detail == notifyDetailCodes {
		reason = notifyReasonCode(msg.Event, reason)
	}
	event := notifyWebhookEvent{Schema: notifyWebhookSchema, Delivery: msg.Delivery, Event: string(msg.Event), Kind: msg.Kind,
		Severity: msg.Severity, Resolved: msg.Resolved, Scope: msg.Scope, Title: text.Title, Summary: text.Summary,
		OccurredAt: msg.Time.UTC().Format(time.RFC3339), URL: msg.PanelURL,
		Data: notifyWebhookData{Host: msg.Host, Repository: msg.Repository, Job: msg.Job, JobID: msg.JobID, Reason: reason,
			WaitingSeconds: int64(msg.Waiting / time.Second), ThresholdSeconds: int64(msg.Threshold / time.Second),
			Pool: msg.Pool, Subject: msg.Subject, Detail: msg.Detail, Actor: msg.Actor, Unit: msg.Unit, Count: msg.Count,
			Rule: msg.Rule}}
	if msg.event().measured() {
		event.Data.Value, event.Data.Limit = &msg.Value, &msg.Limit
	}
	if msg.Incident != 0 {
		event.Incident = &notifyWebhookIncident{ID: msg.Incident, Occurrences: msg.Occurrences, Flapping: msg.flapping()}
		if !msg.OpenedAt.IsZero() {
			event.Incident.OpenedAt = msg.OpenedAt.UTC().Format(time.RFC3339)
		}
	}
	return event
}

func (c *webhookChannel) Classify(resp *http.Response) (bool, time.Duration, error) {
	return notifyClassifyStatus(resp)
}

// loadNotifyTargets reads the panel's channels and their secrets. A channel
// whose required secret is missing, as after restoring an unsealed backup,
// loads without a channel and sends nothing until the secret is entered again.
func loadNotifyTargets(ctx context.Context, db *sql.DB, cfg notifyConfig, log *slog.Logger) (map[int64]*notifyTarget, error) {
	targets := make(map[int64]*notifyTarget)
	rows, err := db.QueryContext(ctx, "SELECT id, name, kind, enabled, settings, created_at, updated_at FROM notify_channels")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		t := &notifyTarget{}
		var settings string
		var created, updated int64
		if err := rows.Scan(&t.id, &t.name, &t.kind, &t.enabled, &settings, &created, &updated); err != nil {
			rows.Close()
			return nil, err
		}
		if err := json.Unmarshal([]byte(settings), &t.settings); err != nil {
			t.settings = notifyChannelSettings{}
		}
		t.created, t.updated = time.Unix(created, 0).UTC(), time.Unix(updated, 0).UTC()
		targets[t.id] = t
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	secrets := make(map[int64]map[string]string)
	rows, err = db.QueryContext(ctx, "SELECT channel, name, value FROM notify_secrets")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var channel int64
		var name, value string
		if err := rows.Scan(&channel, &name, &value); err != nil {
			rows.Close()
			return nil, err
		}
		if secrets[channel] == nil {
			secrets[channel] = make(map[string]string)
		}
		secrets[channel][name] = value
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for id, t := range targets {
		stored := secrets[id]
		t.secrets = notifySecretValues(stored)
		t.secretState = make(map[string]notifySecretState)
		for _, name := range notifySecretNames[t.kind] {
			if name != notifySecretHeaders {
				t.secretState[name] = secretState(stored[name])
			}
		}
		if raw := stored[notifySecretHeaders]; raw != "" {
			var headers map[string]string
			if json.Unmarshal([]byte(raw), &headers) == nil {
				t.headerNames = slices.Sorted(maps.Keys(headers))
			}
		}
		if t.settings.validate(t.kind) != nil {
			if log != nil {
				log.Warn("notification channel has invalid settings", "channel", id)
			}
			continue
		}
		if t.settings.QuietHours != nil {
			t.quiet, _ = t.settings.QuietHours.compile()
		}
		channel, missing, err := buildNotifyChannel(t.kind, t.settings, stored, cfg)
		if err != nil {
			if log != nil {
				log.Warn("notification channel has invalid settings", "channel", id)
			}
			continue
		}
		if webhook, ok := channel.(*webhookChannel); ok && cfg.now != nil {
			webhook.now = cfg.now
		}
		t.channel, t.missing = channel, missing
	}
	return targets, nil
}
