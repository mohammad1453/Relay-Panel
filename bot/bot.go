package bot

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"errors"
	"fmt"
	"html"
	"log"
	"strings"
	"sync"
	"time"

	"relay/core"
	"relay/store"
)

// Prefs are the kinds of messages each role can switch on or off: key, label, on by default.
var Prefs = map[string][][3]string{
	"admin": {
		{"reseller_actions", "Everything resellers do (create, edit, delete, sign in…), as it happens", "1"},
		{"quick_delete", "Warning when a reseller deletes a customer within 24 hours of creating it", "1"},
		{"refused", "Changes 3X-UI refused or Relay could not confirm", "1"},
		{"requests", "Requests from resellers for more data", "1"},
		{"sync", "3X-UI unreachable and back again", "1"},
		{"plans", "Reseller plans almost used up or about to end", "1"},
		{"removals", "Customers or inbounds deleted in 3X-UI", "1"},
		{"changes", "Customers changed directly in 3X-UI", ""},
		{"logins", "Admin sign-ins and failed sign-in attempts", "1"},
		{"daily", "Daily report", "1"},
		{"backup", "Daily backup file", "1"},
	},
	"reseller": {
		{"plans", "My plan: almost used up, about to end, renewed", "1"},
		{"requests", "Answers to my requests for more data", "1"},
		{"removals", "My customers deleted in 3X-UI", "1"},
		{"changes", "My customers changed by the admin in 3X-UI", "1"},
		{"jobs", "My bulk changes finished", "1"},
		{"daily", "Daily summary: customers ending or out of data", "1"},
	},
}

// Wants reports whether a linked user wants a kind of message.
func Wants(u *store.User, key string) bool {
	if u == nil || u.Telegram == nil {
		return false
	}
	if v, ok := u.Telegram.Prefs[key]; ok {
		return v
	}
	for _, p := range Prefs[u.Role] {
		if p[0] == key {
			return p[2] == "1"
		}
	}
	return false
}

type message struct {
	chat     int64
	text     string
	buttons  [][]Button
	attempts int
}

// Bot is the Telegram bot.
type Bot struct {
	svc      *core.Service
	st       *store.Store
	panelURL func() string

	mu     sync.Mutex
	api    *api
	token  string
	codes  map[string]code
	outbox []*message

	lastScan      time.Time
	lastBackupTry time.Time

	// APIBase replaces https://api.telegram.org (tests).
	APIBase string
}

type code struct {
	userID  int64
	expires time.Time
}

// New makes the bot. panelURL returns the panel's public address (for "Open" buttons).
func New(svc *core.Service, panelURL func() string) *Bot {
	b := &Bot{svc: svc, st: svc.Store, panelURL: panelURL, codes: map[string]code{}}
	if svc.Log != nil {
		svc.Log.OnAdd(b.event) // every new activity line, as it happens
	}
	return b
}

func (b *Bot) settings() (token string, on bool) {
	b.st.Read(func(d *store.Data) { token, on = d.Settings.TelegramToken, d.Settings.TelegramOn })
	return
}

// client returns the API client for the saved token, or nil.
func (b *Bot) client() *api {
	token, _ := b.settings()
	b.mu.Lock()
	defer b.mu.Unlock()
	if token == "" {
		return nil
	}
	if b.api == nil || b.token != token {
		b.api, b.token = newAPI(token), token
		if b.APIBase != "" {
			b.api.base = b.APIBase
		}
	}
	return b.api
}

func (b *Bot) enabled() bool {
	token, on := b.settings()
	return on && token != ""
}

// ----- What the panel uses ------------------------------------------------------------

// BotName is the bot's @username, once known.
func (b *Bot) BotName() string {
	var name string
	b.st.Read(func(d *store.Data) { name = d.State.TelegramBot })
	return name
}

// Check asks Telegram who the bot is and remembers its username.
func (b *Bot) Check() error {
	a := b.client()
	if a == nil {
		return errors.New("no bot token saved")
	}
	var me struct {
		Username string `json:"username"`
	}
	if err := a.call("getMe", nil, &me); err != nil {
		return err
	}
	return b.st.Update(func(d *store.Data) error {
		d.State.TelegramBot, d.State.TelegramError = me.Username, ""
		return nil
	})
}

// NewCode makes a one-time code that links a Telegram chat to a user.
func (b *Bot) NewCode(userID int64) (string, error) {
	if !b.enabled() {
		return "", core.ErrStatus("telegram_off", 409)
	}
	if b.BotName() == "" {
		if err := b.Check(); err != nil {
			return "", core.ErrStatus("telegram_unreachable", 503)
		}
	}
	raw := make([]byte, 5)
	rand.Read(raw)
	c := strings.ToUpper(fmt.Sprintf("%x", raw))
	b.mu.Lock()
	for k, v := range b.codes {
		if v.userID == userID || time.Now().After(v.expires) {
			delete(b.codes, k)
		}
	}
	b.codes[c] = code{userID: userID, expires: time.Now().Add(15 * time.Minute)}
	b.mu.Unlock()
	return c, nil
}

// Test sends a test message to a user's linked chat.
func (b *Bot) Test(userID int64) error {
	chat := b.chatOf(userID)
	if chat == 0 {
		return core.ErrStatus("telegram_not_linked", 409)
	}
	a := b.client()
	if a == nil {
		return core.ErrStatus("telegram_off", 409)
	}
	return a.call("sendMessage", map[string]any{"chat_id": chat, "text": "✅ Test message from Relay. Alerts will arrive here."}, nil)
}

// SendBackup sends the data file to the admin's Telegram now.
func (b *Bot) SendBackup() error {
	var chat int64
	b.st.Read(func(d *store.Data) {
		if a := d.Admin(); a != nil && a.Telegram != nil {
			chat = a.Telegram.ChatID
		}
	})
	if chat == 0 {
		return core.ErrStatus("telegram_not_linked", 409)
	}
	a := b.client()
	if a == nil {
		return core.ErrStatus("telegram_off", 409)
	}
	raw := b.st.Snapshot()
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	w.Write(raw)
	w.Close()
	now := time.Now()
	name := fmt.Sprintf("relay-backup-%s.json.gz", now.Format("2006-01-02-1504"))
	caption := fmt.Sprintf("🗄 <b>Relay backup</b> · %s\nTo move Relay or restore it, give this file to the installer:\n<code>relay install --restore %s</code>", now.Format("2006-01-02 15:04"), name)
	err := a.sendDocument(chat, name, gz.Bytes(), caption)
	b.st.Update(func(d *store.Data) error {
		if err != nil {
			d.State.LastBackupError = err.Error()
		} else {
			d.State.LastBackupDay, d.State.LastBackupError = now.Format("2006-01-02 15:04"), ""
		}
		return nil
	})
	return err
}

func (b *Bot) chatOf(userID int64) int64 {
	var chat int64
	b.st.Read(func(d *store.Data) {
		if u := d.User(userID); u != nil && u.Telegram != nil {
			chat = u.Telegram.ChatID
		}
	})
	return chat
}

// ----- Main loop ----------------------------------------------------------------------

// Run polls Telegram for commands and button presses, watches for news and
// sends queued messages, until stop is closed.
func (b *Bot) Run(stop <-chan struct{}) {
	backoff := 5 * time.Second
	for {
		select {
		case <-stop:
			return
		default:
		}
		if !b.enabled() {
			wait(stop, 10*time.Second)
			continue
		}
		if err := b.step(25); err != nil {
			b.st.Update(func(d *store.Data) error { d.State.TelegramError = err.Error(); return nil })
			wait(stop, backoff)
			backoff = min(5*time.Minute, backoff*2)
			continue
		}
		backoff = 5 * time.Second
	}
}

func wait(stop <-chan struct{}, d time.Duration) {
	select {
	case <-stop:
	case <-time.After(d):
	}
}

func (b *Bot) step(pollSeconds int) error {
	a := b.client()
	if a == nil {
		return nil
	}
	if b.BotName() == "" {
		if err := b.Check(); err != nil {
			return err
		}
		a.call("deleteWebhook", nil, nil)
	}
	var offset int64
	b.st.Read(func(d *store.Data) { offset = d.State.TelegramOffset })
	var updates []update
	params := map[string]any{"timeout": pollSeconds, "allowed_updates": []string{"message", "callback_query"}}
	if offset > 0 {
		params["offset"] = offset
	}
	if err := a.call("getUpdates", params, &updates); err != nil {
		return err
	}
	for _, u := range updates {
		b.st.Update(func(d *store.Data) error { d.State.TelegramOffset = u.UpdateID + 1; return nil })
		b.handle(u)
	}
	if time.Since(b.lastScan) >= time.Minute {
		b.lastScan = time.Now()
		b.scan()
	}
	b.flush()
	return nil
}

// ----- Sending ----------------------------------------------------------------------------

func (b *Bot) queue(chat int64, text string, buttons [][]Button) {
	if len(text) > 4000 {
		text = text[:4000]
	}
	b.mu.Lock()
	if len(b.outbox) < 1000 {
		b.outbox = append(b.outbox, &message{chat: chat, text: text, buttons: buttons})
	}
	b.mu.Unlock()
}

func (b *Bot) flush() {
	a := b.client()
	if a == nil {
		return
	}
	b.mu.Lock()
	pending := b.outbox
	b.outbox = nil
	b.mu.Unlock()
	var retry []*message
	for i, m := range pending {
		err := a.call("sendMessage", map[string]any{"chat_id": m.chat, "text": m.text, "parse_mode": "HTML",
			"disable_web_page_preview": true, "reply_markup": markup(m.buttons)}, nil)
		if err == nil {
			continue
		}
		var ae *apiError
		if errors.As(err, &ae) && (ae.Code == 400 || ae.Code == 403) {
			log.Printf("telegram: message dropped: %v", err) // blocked bot or bad message; retrying won't help
			continue
		}
		m.attempts++
		if m.attempts < 5 {
			retry = append(retry, m)
		}
		retry = append(retry, pending[i+1:]...) // keep the rest for next time
		break
	}
	if len(retry) > 0 {
		b.mu.Lock()
		b.outbox = append(retry, b.outbox...)
		b.mu.Unlock()
	}
}

func (b *Bot) reply(chat int64, text string, buttons [][]Button) {
	a := b.client()
	if a == nil {
		return
	}
	if len(text) > 4000 {
		text = text[:4000]
	}
	if err := a.call("sendMessage", map[string]any{"chat_id": chat, "text": text, "parse_mode": "HTML",
		"disable_web_page_preview": true, "reply_markup": markup(buttons)}, nil); err != nil {
		b.queue(chat, text, buttons)
	}
}

// notify sends a message once (per key) to everyone who wants this kind of news.
// to is "admin", "reseller:<id>" style: role admin, or one user ID.
func (b *Bot) notify(key, pref string, admin bool, userID int64, text string, buttons [][]Button) {
	// Look first without the write lock: most calls find the message already sent.
	pending := false
	b.st.Read(func(d *store.Data) {
		for _, u := range d.Users {
			if u.Suspended || u.Telegram == nil || !Wants(u, pref) || !(admin && u.IsAdmin() || userID != 0 && u.ID == userID) {
				continue
			}
			if _, sent := d.Notified[fmt.Sprintf("%s:%d", key, u.Telegram.ChatID)]; !sent {
				pending = true
			}
		}
	})
	if !pending {
		return
	}
	var chats []int64
	b.st.Update(func(d *store.Data) error {
		for _, u := range d.Users {
			if u.Suspended || u.Telegram == nil || !Wants(u, pref) {
				continue
			}
			if (admin && u.IsAdmin()) || (userID != 0 && u.ID == userID) {
				k := fmt.Sprintf("%s:%d", key, u.Telegram.ChatID)
				if _, sent := d.Notified[k]; sent {
					continue
				}
				d.Notified[k] = time.Now().Unix()
				chats = append(chats, u.Telegram.ChatID)
			}
		}
		return nil
	})
	for _, c := range chats {
		b.queue(c, text, buttons)
	}
}

func (b *Bot) open(label, path string) []Button {
	base := b.panelURL()
	if base == "" {
		return nil
	}
	return []Button{{Text: label, URL: strings.TrimRight(base, "/") + path}}
}

func esc(s string) string { return html.EscapeString(s) }

// boldHTML turns an activity text with **names** into Telegram HTML.
func boldHTML(text string) string {
	parts := strings.Split(text, "**")
	var sb strings.Builder
	for i, p := range parts {
		if i%2 == 1 && i < len(parts)-1 {
			sb.WriteString("<b>" + esc(p) + "</b>")
		} else {
			sb.WriteString(esc(p))
		}
	}
	return sb.String()
}

func gb(v int64) string { return core.GBText(v) + " GB" }

func dateText(unix int64) string { return time.Unix(unix, 0).Format("2006-01-02 15:04") }

func daysLeft(unix int64) string {
	d := (unix - time.Now().Unix()) / 86400
	switch {
	case d < 1:
		return "today"
	case d == 1:
		return "1 day"
	}
	return fmt.Sprintf("%d days", d)
}
