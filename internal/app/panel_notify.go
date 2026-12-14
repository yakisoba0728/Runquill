package app

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Panel routes that manage notification channels. Secrets are write-only:
// responses say whether each is set and show its last four characters, and
// neither the audit log nor the manager log records them.

const (
	notifyMaxChannels = 20
	notifyNameLimit   = 64
)

var (
	errNotifyName           = errors.New("Enter a channel name of at most 64 characters.")
	errNotifySecretKind     = errors.New("This secret does not apply to this channel kind.")
	errNotifySecretRequired = errors.New("Enter the channel's webhook URL or bot token.")
	errNotifyKindChange     = errors.New("A channel's kind cannot change. Create a new channel instead.")
)

// notifyChannelView is one channel in the panel API.
type notifyChannelView struct {
	ID              int64                        `json:"id"`
	Name            string                       `json:"name"`
	Kind            string                       `json:"kind"`
	Enabled         bool                         `json:"enabled"`
	ReadOnly        bool                         `json:"read_only"`
	Locale          string                       `json:"locale"`
	Detail          string                       `json:"detail"`
	MinSeverity     string                       `json:"min_severity"`
	Kinds           []string                     `json:"kinds"`
	Format          string                       `json:"format,omitempty"`
	ThreadID        string                       `json:"thread_id,omitempty"`
	MentionRole     string                       `json:"mention_role,omitempty"`
	ChatID          string                       `json:"chat_id,omitempty"`
	MessageThreadID int64                        `json:"message_thread_id,omitempty"`
	URL             string                       `json:"url,omitempty"`
	HeaderNames     []string                     `json:"header_names,omitempty"`
	QuietHours      *notifyQuietHours            `json:"quiet_hours,omitempty"`
	Digest          *notifyDigestSettings        `json:"digest,omitempty"`
	Secrets         map[string]notifySecretState `json:"secrets"`
	// NeedsSecret is set when a required secret is missing, as after
	// restoring an unsealed backup, which leaves secrets out.
	NeedsSecret bool       `json:"needs_secret"`
	CreatedAt   *time.Time `json:"created_at,omitempty"`
	UpdatedAt   *time.Time `json:"updated_at,omitempty"`
	// GeneratedSigningSecret is the signing secret Runquill generated, returned
	// only in the response that created or rotated it.
	GeneratedSigningSecret string `json:"generated_signing_secret,omitempty"`
}

func notifyChannelViewOf(t *notifyTarget) notifyChannelView {
	s := t.settings
	view := notifyChannelView{ID: t.id, Name: t.name, Kind: t.kind, Enabled: t.enabled, ReadOnly: t.kind == notifyKindEnv,
		Locale: s.Locale, Detail: s.Detail, MinSeverity: s.MinSeverity, Kinds: slices.Clone(s.Kinds), Format: s.Format,
		ThreadID: s.ThreadID, MentionRole: s.MentionRole, ChatID: s.ChatID, MessageThreadID: s.MessageThreadID, URL: s.URL,
		QuietHours: s.QuietHours, Digest: s.Digest,
		HeaderNames: slices.Clone(t.headerNames), Secrets: maps.Clone(t.secretState), NeedsSecret: len(t.missing) > 0}
	if view.Kinds == nil {
		view.Kinds = []string{}
	}
	if view.Secrets == nil {
		view.Secrets = map[string]notifySecretState{}
	}
	if !t.created.IsZero() {
		created, updated := t.created, t.updated
		view.CreatedAt, view.UpdatedAt = &created, &updated
	}
	return view
}

// notifyChannelRequest creates or replaces a channel. Secrets are write-only:
// an empty value keeps the stored one. headers replaces the extra webhook
// headers when present, and {} removes them.
type notifyChannelRequest struct {
	Name                string                `json:"name"`
	Kind                string                `json:"kind"`
	Enabled             *bool                 `json:"enabled"`
	Locale              string                `json:"locale"`
	Detail              string                `json:"detail"`
	MinSeverity         string                `json:"min_severity"`
	Kinds               []string              `json:"kinds"`
	Format              string                `json:"format"`
	ThreadID            string                `json:"thread_id"`
	MentionRole         string                `json:"mention_role"`
	ChatID              string                `json:"chat_id"`
	MessageThreadID     int64                 `json:"message_thread_id"`
	URL                 string                `json:"url"`
	WebhookURL          string                `json:"webhook_url"`
	BotToken            string                `json:"bot_token"`
	SigningSecret       string                `json:"signing_secret"`
	RotateSigningSecret bool                  `json:"rotate_signing_secret"`
	Headers             map[string]string     `json:"headers"`
	QuietHours          *notifyQuietHours     `json:"quiet_hours"`
	Digest              *notifyDigestSettings `json:"digest"`
}

// resolve validates the request for a channel of kind with the stored
// secrets, and returns the settings and secrets to store and any signing
// secret it generated.
func (in notifyChannelRequest) resolve(kind string, stored map[string]string) (string, notifyChannelSettings, map[string]string, string, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" || utf8.RuneCountInString(name) > notifyNameLimit || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return "", notifyChannelSettings{}, nil, "", errNotifyName
	}
	settings := notifyChannelSettings{Locale: in.Locale, Detail: in.Detail, MinSeverity: in.MinSeverity, Kinds: in.Kinds,
		Format: in.Format, ThreadID: strings.TrimSpace(in.ThreadID), MentionRole: strings.TrimSpace(in.MentionRole),
		ChatID: in.ChatID, MessageThreadID: in.MessageThreadID, URL: in.URL, QuietHours: in.QuietHours,
		Digest: in.Digest}
	if !slices.Contains(notifyChannelKinds, kind) {
		return "", settings, nil, "", errNotifyChannelKind
	}
	if err := settings.validate(kind); err != nil {
		return "", settings, nil, "", err
	}
	secrets := maps.Clone(stored)
	if secrets == nil {
		secrets = map[string]string{}
	}
	given := map[string]string{notifySecretWebhookURL: strings.TrimSpace(in.WebhookURL), notifySecretBotToken: strings.TrimSpace(in.BotToken),
		notifySecretSigningSecret: in.SigningSecret}
	for secret, value := range given {
		if value == "" {
			continue
		}
		if !slices.Contains(notifySecretNames[kind], secret) {
			return "", settings, nil, "", errNotifySecretKind
		}
		switch secret {
		case notifySecretWebhookURL:
			if notifyValidateURL(value) != nil {
				return "", settings, nil, "", errNotifyChannelURL
			}
		case notifySecretBotToken:
			if !notifyTelegramToken.MatchString(value) {
				return "", settings, nil, "", errNotifyTelegramToken
			}
		case notifySecretSigningSecret:
			if len(value) < 16 || len(value) > 256 || strings.ContainsAny(value, "\r\n") {
				return "", settings, nil, "", errNotifySigningSecret
			}
		}
		secrets[secret] = value
	}
	if (in.Headers != nil || in.RotateSigningSecret) && kind != notifyKindWebhook {
		return "", settings, nil, "", errNotifySecretKind
	}
	var generated string
	if kind == notifyKindWebhook && given[notifySecretSigningSecret] == "" && (secrets[notifySecretSigningSecret] == "" || in.RotateSigningSecret) {
		var b [32]byte
		rand.Read(b[:])
		generated = base64.RawURLEncoding.EncodeToString(b[:])
		secrets[notifySecretSigningSecret] = generated
	}
	if in.Headers != nil {
		if err := validateNotifyHeaders(in.Headers); err != nil {
			return "", settings, nil, "", err
		}
		delete(secrets, notifySecretHeaders)
		if len(in.Headers) > 0 {
			data, _ := json.Marshal(in.Headers)
			secrets[notifySecretHeaders] = string(data)
		}
	}
	return name, settings, secrets, generated, nil
}

func registerNotifyRoutes(mux *http.ServeMux, a *panelAccess, panel *panelState) {
	mux.HandleFunc("GET /api/notify/channels", a.require("admin", func(w http.ResponseWriter, r *http.Request, _ panelIdentity) {
		a.notifyChannels(w, r, panel.notify)
	}))
	mux.HandleFunc("POST /api/notify/channels", a.require("admin", func(w http.ResponseWriter, r *http.Request, user panelIdentity) {
		a.createNotifyChannel(w, r, user, panel.notify)
	}))
	mux.HandleFunc("PUT /api/notify/channels/{id}", a.require("admin", func(w http.ResponseWriter, r *http.Request, user panelIdentity) {
		a.updateNotifyChannel(w, r, user, panel.notify)
	}))
	mux.HandleFunc("DELETE /api/notify/channels/{id}", a.require("admin", func(w http.ResponseWriter, r *http.Request, user panelIdentity) {
		a.deleteNotifyChannel(w, r, user, panel.notify)
	}))
	mux.HandleFunc("POST /api/notify/channels/{id}/test", a.require("admin", func(w http.ResponseWriter, r *http.Request, user panelIdentity) {
		a.testNotifyChannel(w, r, user, panel.notify)
	}))
	mux.HandleFunc("POST /api/notify/telegram/chats", a.require("admin", func(w http.ResponseWriter, r *http.Request, _ panelIdentity) {
		a.telegramChats(w, r, panel.notify)
	}))
	mux.HandleFunc("GET /api/notify/deliveries", a.require("admin", func(w http.ResponseWriter, r *http.Request, _ panelIdentity) {
		a.notifyDeliveries(w, r)
	}))
}

// config returns the notifier's settings, or the defaults without a notifier.
func (n *notifier) config() notifyConfig {
	if n == nil {
		var cfg notifyConfig
		cfg.normalize()
		return cfg
	}
	return n.cfg
}

// notifyChannelID reads the path ID: 0 is RUNQUILL_NOTIFY_URL.
func notifyChannelID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 0 {
		http.NotFound(w, r)
		return 0, false
	}
	return id, true
}

func notifyAuditTarget(id int64, name string) string {
	return "#" + strconv.FormatInt(id, 10) + " " + name
}

func (a *panelAccess) notifyChannels(w http.ResponseWriter, r *http.Request, n *notifier) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	targets, err := loadNotifyTargets(ctx, a.db, n.config(), nil)
	if err != nil {
		http.Error(w, "Could not read notification channels.", http.StatusServiceUnavailable)
		return
	}
	views := make([]notifyChannelView, 0, len(targets)+1)
	if env := n.target(0); env != nil {
		views = append(views, notifyChannelViewOf(env))
	}
	for _, id := range slices.Sorted(maps.Keys(targets)) {
		views = append(views, notifyChannelViewOf(targets[id]))
	}
	panelJSON(w, http.StatusOK, views)
}

// storedNotifyChannel reads a panel channel inside tx.
func storedNotifyChannel(ctx context.Context, tx *sql.Tx, id int64) (name, kind string, secrets map[string]string, err error) {
	err = tx.QueryRowContext(ctx, "SELECT name, kind FROM notify_channels WHERE id = ?", id).Scan(&name, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil, errNotifyChannelMissing
	}
	if err != nil {
		return "", "", nil, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT name, value FROM notify_secrets WHERE channel = ?", id)
	if err != nil {
		return "", "", nil, err
	}
	defer rows.Close()
	secrets = map[string]string{}
	for rows.Next() {
		var secret, value string
		if err := rows.Scan(&secret, &value); err != nil {
			return "", "", nil, err
		}
		secrets[secret] = value
	}
	return name, kind, secrets, rows.Err()
}

var (
	errNotifyChannelMissing = errors.New("This notification channel does not exist.")
	errNotifyChannelLimit   = errors.New("Remove a notification channel before adding another. Runquill keeps up to 20.")
)

func writeNotifyChannel(ctx context.Context, tx *sql.Tx, id int64, settings notifyChannelSettings, secrets map[string]string) error {
	data, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE notify_channels SET settings = ? WHERE id = ?", string(data), id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM notify_secrets WHERE channel = ?", id); err != nil {
		return err
	}
	for name, value := range secrets {
		if _, err := tx.ExecContext(ctx, "INSERT INTO notify_secrets (channel, name, value) VALUES (?, ?, ?)", id, name, value); err != nil {
			return err
		}
	}
	return nil
}

// notifyChannelFailed answers a failed channel change.
func notifyChannelFailed(w http.ResponseWriter, err error) {
	switch {
	case panelPermissionsChanged(w, err):
	case errors.Is(err, errNotifyChannelMissing):
		http.Error(w, "This notification channel does not exist.", http.StatusNotFound)
	case errors.Is(err, errNotifyChannelLimit):
		http.Error(w, "Remove a notification channel before adding another. Runquill keeps up to 20.", http.StatusConflict)
	default:
		http.Error(w, "Could not save the notification channel.", http.StatusServiceUnavailable)
	}
}

// respondNotifyChannel reloads the notifier's channels and answers with channel id.
func (a *panelAccess) respondNotifyChannel(w http.ResponseWriter, ctx context.Context, n *notifier, id int64, status int, generated string) {
	if err := n.reloadChannels(ctx); err != nil {
		http.Error(w, "Could not read notification channels.", http.StatusServiceUnavailable)
		return
	}
	targets, err := loadNotifyTargets(ctx, a.db, n.config(), nil)
	if err != nil || targets[id] == nil {
		http.Error(w, "Could not read notification channels.", http.StatusServiceUnavailable)
		return
	}
	view := notifyChannelViewOf(targets[id])
	view.GeneratedSigningSecret = generated
	panelJSON(w, status, view)
}

func (a *panelAccess) createNotifyChannel(w http.ResponseWriter, r *http.Request, user panelIdentity, n *notifier) {
	var input notifyChannelRequest
	if !decodePanelJSONLimit(w, r, &input, 16<<10) {
		return
	}
	name, settings, secrets, generated, err := input.resolve(input.Kind, nil)
	if err == nil {
		_, _, err = buildNotifyChannel(input.Kind, settings, secrets, n.config())
	}
	if err == nil && len(notifyMissingSecrets(input.Kind, secrets)) > 0 {
		err = errNotifySecretRequired
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	enabled := input.Enabled == nil || *input.Enabled
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		http.Error(w, "Could not save the notification channel.", http.StatusServiceUnavailable)
		return
	}
	defer tx.Rollback()
	id, err := func() (int64, error) {
		if err := verifyPanelActor(ctx, tx, user); err != nil {
			return 0, err
		}
		var count int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM notify_channels").Scan(&count); err != nil {
			return 0, err
		}
		if count >= notifyMaxChannels {
			return 0, errNotifyChannelLimit
		}
		now := time.Now().Unix()
		result, err := tx.ExecContext(ctx, `INSERT INTO notify_channels (name, kind, enabled, settings, created_at, updated_at)
            VALUES (?, ?, ?, '{}', ?, ?)`, name, input.Kind, enabled, now, now)
		if err != nil {
			return 0, err
		}
		id, err := result.LastInsertId()
		if err != nil {
			return 0, err
		}
		if err := writeNotifyChannel(ctx, tx, id, settings, secrets); err != nil {
			return 0, err
		}
		if err := auditPanel(ctx, tx, user.GitHubID, "notify.channel.create", notifyAuditTarget(id, name)); err != nil {
			return 0, err
		}
		return id, tx.Commit()
	}()
	if err != nil {
		notifyChannelFailed(w, err)
		return
	}
	a.notify.audited(user.Login, "notify.channel.create", notifyAuditTarget(id, name))
	a.respondNotifyChannel(w, ctx, n, id, http.StatusCreated, generated)
}

func notifyMissingSecrets(kind string, secrets map[string]string) []string {
	var missing []string
	for _, name := range notifyRequiredSecrets[kind] {
		if secrets[name] == "" {
			missing = append(missing, name)
		}
	}
	return missing
}

func (a *panelAccess) updateNotifyChannel(w http.ResponseWriter, r *http.Request, user panelIdentity, n *notifier) {
	id, ok := notifyChannelID(w, r)
	if !ok {
		return
	}
	if id == 0 {
		http.Error(w, "The RUNQUILL_NOTIFY_URL channel is read-only. Change the environment variable instead.", http.StatusConflict)
		return
	}
	var input notifyChannelRequest
	if !decodePanelJSONLimit(w, r, &input, 16<<10) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var generated string
	var invalid error
	err := a.change(ctx, user, "notify.channel.update", notifyAuditTarget(id, strings.TrimSpace(input.Name)), func(tx *sql.Tx) error {
		_, kind, stored, err := storedNotifyChannel(ctx, tx, id)
		if err != nil {
			return err
		}
		if input.Kind != "" && input.Kind != kind {
			invalid = errNotifyKindChange
			return invalid
		}
		name, settings, secrets, secret, err := input.resolve(kind, stored)
		if err == nil {
			_, _, err = buildNotifyChannel(kind, settings, secrets, n.config())
		}
		if err != nil {
			invalid = err
			return err
		}
		generated = secret
		enabled := input.Enabled == nil || *input.Enabled
		if _, err := tx.ExecContext(ctx, "UPDATE notify_channels SET name = ?, enabled = ?, updated_at = ? WHERE id = ?",
			name, enabled, time.Now().Unix(), id); err != nil {
			return err
		}
		return writeNotifyChannel(ctx, tx, id, settings, secrets)
	})
	if invalid != nil {
		http.Error(w, invalid.Error(), http.StatusBadRequest)
		return
	}
	if err != nil {
		notifyChannelFailed(w, err)
		return
	}
	a.respondNotifyChannel(w, ctx, n, id, http.StatusOK, generated)
}

func (a *panelAccess) deleteNotifyChannel(w http.ResponseWriter, r *http.Request, user panelIdentity, n *notifier) {
	id, ok := notifyChannelID(w, r)
	if !ok {
		return
	}
	if id == 0 {
		http.Error(w, "The RUNQUILL_NOTIFY_URL channel is read-only. Change the environment variable instead.", http.StatusConflict)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var name string
	if err := a.db.QueryRowContext(ctx, "SELECT name FROM notify_channels WHERE id = ?", id).Scan(&name); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = errNotifyChannelMissing
		}
		notifyChannelFailed(w, err)
		return
	}
	err := a.change(ctx, user, "notify.channel.delete", notifyAuditTarget(id, name), func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, "DELETE FROM notify_channels WHERE id = ?", id)
		if err != nil {
			return err
		}
		if deleted, _ := result.RowsAffected(); deleted == 0 {
			return errNotifyChannelMissing
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM notify_secrets WHERE channel = ?", id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE notify_deliveries SET status = 'dropped', updated_at = ?,
            error = 'dropped: the channel was deleted' WHERE channel = ? AND status = 'pending'`, time.Now().UnixMilli(), id)
		return err
	})
	if err != nil {
		notifyChannelFailed(w, err)
		return
	}
	if err := n.reloadChannels(ctx); err != nil {
		http.Error(w, "Could not read notification channels.", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// notifyTestResult is the outcome of a test send.
type notifyTestResult struct {
	Delivered      bool   `json:"delivered"`
	Delivery       string `json:"delivery"`
	ResponseCode   int    `json:"response_code,omitempty"`
	DurationMillis int64  `json:"duration_ms"`
	Error          string `json:"error,omitempty"`
}

// testNotifyChannel sends one test message now, outside the outbox and the
// channel's filters, and records it in the delivery history.
func (a *panelAccess) testNotifyChannel(w http.ResponseWriter, r *http.Request, user panelIdentity, n *notifier) {
	id, ok := notifyChannelID(w, r)
	if !ok {
		return
	}
	if n == nil {
		http.Error(w, "Notifications are not available.", http.StatusServiceUnavailable)
		return
	}
	target := n.target(id)
	if target == nil {
		http.Error(w, "This notification channel does not exist.", http.StatusNotFound)
		return
	}
	if target.channel == nil {
		http.Error(w, "Enter this channel's secrets again before testing it.", http.StatusConflict)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), n.cfg.Timeout+5*time.Second)
	defer cancel()
	if err := a.change(ctx, user, "notify.channel.test", notifyAuditTarget(id, target.name), func(*sql.Tx) error { return nil }); err != nil {
		if !panelPermissionsChanged(w, err) {
			http.Error(w, "Could not record the test in the audit log.", http.StatusServiceUnavailable)
		}
		return
	}
	msg := notifyTestMessage(time.Now())
	msg.Delivery = newDeliveryID()
	result := n.send(ctx, target, msg)
	n.recordTest(ctx, id, msg, result)
	response := notifyTestResult{Delivered: result.err == nil, Delivery: msg.Delivery, ResponseCode: result.code,
		DurationMillis: result.duration.Milliseconds()}
	if result.err != nil {
		response.Error = result.err.Error()
	}
	panelJSON(w, http.StatusOK, response)
}

// telegramChat is one chat a bot has seen, for choosing a chat_id.
type telegramChat struct {
	ID        int64   `json:"id"`
	Type      string  `json:"type"`
	Title     string  `json:"title"`
	ThreadIDs []int64 `json:"thread_ids,omitempty"`
}

type telegramChatsResponse struct {
	Chats []telegramChat `json:"chats"`
}

// telegramChats calls getUpdates once, without an offset, so the updates stay
// with Telegram, and lists the chats they came from. It answers no command.
func (a *panelAccess) telegramChats(w http.ResponseWriter, r *http.Request, n *notifier) {
	var input struct {
		Channel  int64  `json:"channel"`
		BotToken string `json:"bot_token"`
	}
	if !decodePanelJSON(w, r, &input) {
		return
	}
	if n == nil {
		http.Error(w, "Notifications are not available.", http.StatusServiceUnavailable)
		return
	}
	token := strings.TrimSpace(input.BotToken)
	if token == "" && input.Channel > 0 {
		if t := n.target(input.Channel); t != nil && t.kind == notifyKindTelegram {
			if channel, ok := t.channel.(*telegramChannel); ok {
				token = channel.token
			}
		}
	}
	if token == "" {
		http.Error(w, "Choose a Telegram channel or enter a bot token.", http.StatusBadRequest)
		return
	}
	if !notifyTelegramToken.MatchString(token) {
		http.Error(w, "Enter the bot token BotFather gave you.", http.StatusBadRequest)
		return
	}
	api := n.cfg.TelegramAPI
	if api == "" {
		api = notifyTelegramAPI
	}
	bot := &telegramChannel{api: api, token: token}
	ctx, cancel := context.WithTimeout(r.Context(), n.cfg.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, bot.method("getUpdates")+"?limit=100&timeout=0", nil)
	if err != nil {
		http.Error(w, "Could not reach Telegram.", http.StatusBadGateway)
		return
	}
	req.Header.Set("User-Agent", notifyUserAgent)
	res, err := n.client.Do(req)
	if err != nil {
		n.log.Warn("find Telegram chats", "error", notifyRedact(err, "notify telegram", []string{token}))
		http.Error(w, "Could not reach Telegram.", http.StatusBadGateway)
		return
	}
	defer res.Body.Close()
	var answer struct {
		telegramAnswer
		Result []telegramUpdate `json:"result"`
	}
	decodeErr := json.NewDecoder(http.MaxBytesReader(nil, res.Body, 4<<20)).Decode(&answer)
	switch {
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusNotFound:
		http.Error(w, "Telegram did not accept the bot token.", http.StatusBadGateway)
		return
	case res.StatusCode == http.StatusConflict:
		http.Error(w, "The bot has a webhook set, so Telegram keeps its updates. Delete the webhook or enter the chat ID yourself.", http.StatusConflict)
		return
	case res.StatusCode != http.StatusOK || decodeErr != nil || !answer.OK:
		http.Error(w, "Could not reach Telegram.", http.StatusBadGateway)
		return
	}
	panelJSON(w, http.StatusOK, telegramChatsResponse{Chats: telegramChatsOf(answer.Result)})
}

// telegramUpdate holds the parts of a Bot API Update that name a chat.
type telegramUpdate struct {
	Message           *telegramMessage `json:"message"`
	EditedMessage     *telegramMessage `json:"edited_message"`
	ChannelPost       *telegramMessage `json:"channel_post"`
	EditedChannelPost *telegramMessage `json:"edited_channel_post"`
	MyChatMember      *telegramMessage `json:"my_chat_member"`
	ChatMember        *telegramMessage `json:"chat_member"`
}

type telegramMessage struct {
	Chat struct {
		ID        int64  `json:"id"`
		Type      string `json:"type"`
		Title     string `json:"title"`
		Username  string `json:"username"`
		FirstName string `json:"first_name"`
		LastName  string `json:"last_name"`
	} `json:"chat"`
	MessageThreadID int64 `json:"message_thread_id"`
	IsTopicMessage  bool  `json:"is_topic_message"`
}

// telegramChatsOf lists each chat once, most recent update first.
func telegramChatsOf(updates []telegramUpdate) []telegramChat {
	chats := []telegramChat{}
	index := map[int64]int{}
	for i := len(updates) - 1; i >= 0; i-- {
		u := updates[i]
		for _, m := range []*telegramMessage{u.Message, u.EditedMessage, u.ChannelPost, u.EditedChannelPost, u.MyChatMember, u.ChatMember} {
			if m == nil || m.Chat.ID == 0 {
				continue
			}
			at, seen := index[m.Chat.ID]
			if !seen {
				title := m.Chat.Title
				if title == "" {
					title = strings.TrimSpace(m.Chat.FirstName + " " + m.Chat.LastName)
				}
				if title == "" && m.Chat.Username != "" {
					title = "@" + m.Chat.Username
				}
				at = len(chats)
				index[m.Chat.ID] = at
				chats = append(chats, telegramChat{ID: m.Chat.ID, Type: m.Chat.Type, Title: notifyTruncate(title, 128)})
			}
			if m.IsTopicMessage && m.MessageThreadID > 0 && !slices.Contains(chats[at].ThreadIDs, m.MessageThreadID) {
				chats[at].ThreadIDs = append(chats[at].ThreadIDs, m.MessageThreadID)
			}
		}
	}
	return chats
}

func (a *panelAccess) notifyDeliveries(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	filter := notifyDeliveryFilter{channel: -1, before: 1<<63 - 1, limit: 50}
	valid := true
	if raw := query.Get("status"); raw != "" {
		// One status, or several separated by commas.
		for status := range strings.SplitSeq(raw, ",") {
			valid = valid && slices.Contains([]string{deliveryPending, deliverySending, deliverySent, deliveryFailed, deliveryDropped}, status)
			if !slices.Contains(filter.statuses, status) {
				filter.statuses = append(filter.statuses, status)
			}
		}
	}
	for _, field := range []struct {
		name    string
		target  *int64
		minimum int64
	}{{"channel", &filter.channel, 0}, {"incident", &filter.incident, 1}, {"before", &filter.before, 1}, {"limit", &filter.limit, 1}} {
		raw := query.Get(field.name)
		if raw == "" {
			continue
		}
		value, err := strconv.ParseInt(raw, 10, 64)
		valid = valid && err == nil && value >= field.minimum
		*field.target = value
	}
	if !valid {
		http.Error(w, "Use a valid channel, incident, status and page.", http.StatusBadRequest)
		return
	}
	filter.limit = min(filter.limit, 200)
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	page, err := readNotifyDeliveries(ctx, a.db, filter)
	if err != nil {
		http.Error(w, "Could not read notification deliveries.", http.StatusServiceUnavailable)
		return
	}
	panelJSON(w, http.StatusOK, page)
}
