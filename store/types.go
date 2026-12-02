// Package store keeps all of Relay's data in one JSON file.
//
// The whole file is loaded into memory at start. Every change goes through
// Store.Update, which saves the file atomically (write a temporary file, then
// rename it over the old one), so the file on disk is always complete.
package store

// FormatVersion is written into the data file. Older Relay versions that
// find a newer number refuse to start instead of damaging the file.
const FormatVersion = 2

// GB is one gibibyte, the unit 3X-UI uses for "GB".
const GB = int64(1) << 30

// Data is everything Relay knows, in one file.
type Data struct {
	Format    int              `json:"format"`
	Settings  Settings         `json:"settings"`
	State     State            `json:"state"`
	Users     []*User          `json:"users"`
	Customers []*Customer      `json:"customers"`
	Inbounds  []*Inbound       `json:"inbounds"`
	Requests  []*Request       `json:"requests"`
	Jobs      []*Job           `json:"jobs"`
	Events    []*Event         `json:"events"`
	Moves     []*Move          `json:"moves"`
	Notified  map[string]int64 `json:"notified"` // Telegram messages already sent (key -> time)
	NextID    int64            `json:"next_id"`
}

// Settings are chosen by the admin (installer or Settings page).
type Settings struct {
	Port       int    `json:"port"`        // panel port, e.g. 2096
	Path       string `json:"path"`        // secret web path, e.g. /relay-k3j9
	PublicHost string `json:"public_host"` // IP or domain people open the panel at
	TLSCert    string `json:"tls_cert"`    // optional HTTPS certificate file
	TLSKey     string `json:"tls_key"`     // optional HTTPS key file

	XUIURL      string `json:"xui_url"` // 3X-UI address including its web path
	XUIToken    string `json:"xui_token"`
	XUIUser     string `json:"xui_user"`
	XUIPassword string `json:"xui_password"`
	LinkHost    string `json:"link_host"` // public host shown in config links
	SubURL      string `json:"sub_url"`   // subscription address, subId is appended

	RemoteChanges string `json:"remote_changes"` // "auto" (3X-UI wins) or "ask"

	TelegramToken string `json:"telegram_token"`
	TelegramOn    bool   `json:"telegram_on"`
	ReportHour    int    `json:"report_hour"` // daily report, server time
	BackupTime    string `json:"backup_time"` // daily backup to the admin's Telegram, "HH:MM" server time
}

// State is bookkeeping Relay writes itself.
type State struct {
	SyncOK          int64  `json:"sync_ok"`
	SyncError       string `json:"sync_error"`
	SyncErrorAt     int64  `json:"sync_error_at"`
	XUIMode         string `json:"xui_mode"`
	XUIVersion      string `json:"xui_version"`
	InboundsEmpty   bool   `json:"inbounds_empty"` // the last sync saw no inbounds at all
	ClientsEmpty    bool   `json:"clients_empty"`  // the last sync saw no clients at all
	EventCursor     int64  `json:"event_cursor"`   // last activity event the Telegram bot looked at
	MissingHold     int    `json:"missing_hold"`   // customers missing in 3X-UI that Relay did not remove (too many at once)
	AllowMissing    bool   `json:"allow_missing"`  // the admin confirmed: remove them on the next sync
	TelegramOffset  int64  `json:"telegram_offset"`
	TelegramBot     string `json:"telegram_bot"`
	TelegramError   string `json:"telegram_error"`
	OutageSince     int64  `json:"outage_since"`
	LastReportDay   string `json:"last_report_day"`
	LastBackupDay   string `json:"last_backup_day"` // when the last backup reached Telegram (text)
	BackupDoneDay   string `json:"backup_done_day"` // day the scheduled backup was sent
	LastBackupError string `json:"last_backup_error"`
	ImportedFrom    string `json:"imported_from,omitempty"`
}

// User is the admin or a reseller.
type User struct {
	ID           int64   `json:"id"`
	Username     string  `json:"username"`
	PasswordHash string  `json:"password_hash"`
	Role         string  `json:"role"` // "admin" or "reseller"
	Tag          string  `json:"tag"`  // client group in 3X-UI (resellers)
	Suspended    bool    `json:"suspended"`
	MustChange   bool    `json:"must_change"`
	Notes        string  `json:"notes"`
	Created      int64   `json:"created"`
	LastLogin    int64   `json:"last_login"`
	Plan         *Plan   `json:"plan,omitempty"`     // resellers only
	Inbounds     []int   `json:"inbounds,omitempty"` // inbounds a reseller may sell
	Telegram     *TGLink `json:"telegram,omitempty"`
}

// IsAdmin reports whether the user is the admin.
func (u *User) IsAdmin() bool { return u != nil && u.Role == "admin" }

// Plan is a reseller's data allowance. A reseller has exactly one plan.
type Plan struct {
	Size    int64 `json:"size"`    // bytes the reseller may sell
	Sold    int64 `json:"sold"`    // bytes sold (refunds are subtracted)
	Held    int64 `json:"held"`    // bytes held for changes 3X-UI has not confirmed yet
	Started int64 `json:"started"` // unix seconds
	Expires int64 `json:"expires"` // unix seconds
}

// Left is what the reseller can still sell.
func (p *Plan) Left() int64 {
	if p == nil {
		return 0
	}
	if left := p.Size - p.Sold - p.Held; left > 0 {
		return left
	}
	return 0
}

// Active reports whether the plan can be used at time now.
func (p *Plan) Active(now int64) bool { return p != nil && p.Expires > now && p.Started <= now }

// TGLink connects a user to a Telegram chat.
type TGLink struct {
	ChatID int64           `json:"chat_id"`
	Name   string          `json:"name"`
	Prefs  map[string]bool `json:"prefs"`
	Linked int64           `json:"linked"`
}

// Customer is one 3X-UI client sold by a reseller (or created by the admin).
type Customer struct {
	ID      int64          `json:"id"`
	OwnerID int64          `json:"owner_id"`
	Email   string         `json:"email"` // the 3X-UI client email; Relay shows it as the name
	Client  map[string]any `json:"client"`
	Inbound []int          `json:"inbounds"`
	Limit   int64          `json:"limit"` // data limit in bytes (totalGB)
	Paid    int64          `json:"paid"`  // bytes charged to the owner's plan for this customer
	Created int64          `json:"created"`

	// Values read from 3X-UI on each sync.
	Used   int64 `json:"used"`
	Seen   int64 `json:"seen"` // last time usage was read; 0 = never
	Online bool  `json:"online"`
	Expiry int64 `json:"expiry"` // expiry in ms as 3X-UI reports it (first-use packages become a date)

	Issue     string         `json:"issue,omitempty"`  // "changed": edited in 3X-UI and waiting for the admin
	Remote    map[string]any `json:"remote,omitempty"` // 3X-UI copy when Issue is "changed"
	Pending   *Pending       `json:"pending,omitempty"`
	Undo      *Undo          `json:"undo,omitempty"`
	ForcedOff bool           `json:"forced_off,omitempty"` // turned off because the reseller is suspended
}

// Pending is a change sent to 3X-UI that is not confirmed yet. Its charge is
// held on the plan until 3X-UI confirms it or it is cancelled.
type Pending struct {
	Kind     string         `json:"kind"` // create, update, delete
	Actor    int64          `json:"actor"`
	Charge   int64          `json:"charge"`
	Client   map[string]any `json:"client"`
	Inbound  []int          `json:"inbounds"`
	Since    int64          `json:"since"`
	Used     int64          `json:"used"`   // traffic when the change was sent; -1 = unknown (no refund)
	Misses   int            `json:"misses"` // syncs on which 3X-UI did not show the change
	LastMiss int64          `json:"last_miss"`
}

// Undo keeps the values from before a change made in 3X-UI was accepted
// automatically, so the admin can put them back.
type Undo struct {
	Client  map[string]any `json:"client"`
	Inbound []int          `json:"inbounds"`
	Limit   int64          `json:"limit"`
	Paid    int64          `json:"paid"`
	At      int64          `json:"at"`
	Changes [][3]string    `json:"changes"` // field, before, after
}

// Inbound is a 3X-UI inbound.
type Inbound struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	Port     int    `json:"port"`
	Enabled  bool   `json:"enabled"`
	Network  string `json:"network"` // transport, used to name config links
	Path     string `json:"path"`
}

// Request is a reseller asking the admin for more data.
type Request struct {
	ID        int64  `json:"id"`
	UserID    int64  `json:"user_id"`
	Volume    int64  `json:"volume"`
	Days      int    `json:"days"`
	Note      string `json:"note"`
	Status    string `json:"status"` // pending, approved, declined
	Created   int64  `json:"created"`
	DecidedBy int64  `json:"decided_by"`
	Decided   int64  `json:"decided"`
	Answer    string `json:"answer"`
}

// Job is a bulk change of many customers.
type Job struct {
	ID      string     `json:"id"`
	ActorID int64      `json:"actor_id"`
	Kind    string     `json:"kind"`
	Summary string     `json:"summary"`
	Status  string     `json:"status"` // running, finished, interrupted
	Items   []*JobItem `json:"items"`
	Created int64      `json:"created"`
	Updated int64      `json:"updated"`
}

// JobItem is one customer in a bulk change.
type JobItem struct {
	CustomerID int64  `json:"cid"`
	Email      string `json:"email"`
	Owner      string `json:"owner"`
	Before     []int  `json:"before"`
	After      []int  `json:"after"`
	Enable     *bool  `json:"enable,omitempty"`
	State      string `json:"state"` // waiting, done, skipped, failed
	Reason     string `json:"reason"`
}

// Count returns how many items are in each state.
func (j *Job) Count(state string) int {
	n := 0
	for _, it := range j.Items {
		if it.State == state {
			n++
		}
	}
	return n
}

// Event is one line of the activity log.
//
// Text is already written as a sentence without the actor; **bold** marks
// names. The actor is added when shown ("You", a username or "Relay").
type Event struct {
	ID         int64  `json:"id"`
	At         int64  `json:"at"`
	ActorID    int64  `json:"actor"`
	ActorName  string `json:"actor_name"`
	OwnerID    int64  `json:"owner"` // reseller the event is about, so they see it too
	Category   string `json:"cat"`   // customers, plan, signin, system
	Icon       string `json:"icon"`
	Tone       string `json:"tone"`
	Text       string `json:"text"`
	Link       string `json:"link"`
	CustomerID int64  `json:"customer,omitempty"`
	Kind       string `json:"kind"` // machine name, e.g. customer_create; used by the Telegram bot
}

// Move is a change to a reseller's plan, shown as "data movements".
type Move struct {
	At       int64  `json:"at"`
	UserID   int64  `json:"user"`
	Kind     string `json:"kind"` // plan, adjust, sale, refund, accept
	Amount   int64  `json:"amount"`
	Customer string `json:"customer"`
	By       string `json:"by"`
}
