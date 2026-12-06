// Package store keeps Relay's own data in one small JSON file.
//
// 3X-UI is the only source of truth for clients: their settings, usage and
// online status are never stored here. This file only holds what 3X-UI does
// not know: accounts, plans, which customer belongs to which reseller, what
// each customer was charged, requests and settings. It changes only when a
// person does something, so it is small and rarely written.
package store

import "encoding/json"

// FormatVersion is written into the data file. A Relay that finds a newer
// number refuses to start instead of damaging the file.
const FormatVersion = 3

// GB is one gibibyte, the unit 3X-UI uses for "GB".
const GB = int64(1) << 30

// Data is everything Relay stores.
type Data struct {
	Format    int              `json:"format"`
	Settings  Settings         `json:"settings"`
	State     State            `json:"state"`
	Users     []*User          `json:"users"`
	Customers []*Customer      `json:"customers"`
	Requests  []*Request       `json:"requests"`
	Jobs      []*Job           `json:"jobs"`
	Notified  map[string]int64 `json:"notified"` // Telegram messages already sent (key -> time)
	NextID    int64            `json:"next_id"`

	// Activity lines from version 2; moved to the activity log at start.
	OldEvents []json.RawMessage `json:"events,omitempty"`
}

// Settings are chosen by the admin (installer or Settings page).
type Settings struct {
	Port       int    `json:"port"`
	Path       string `json:"path"`        // secret web path, e.g. /relay-k3j9
	PublicHost string `json:"public_host"` // IP or domain people open the panel at
	TLSCert    string `json:"tls_cert"`
	TLSKey     string `json:"tls_key"`

	XUIURL      string `json:"xui_url"` // 3X-UI address including its web path
	XUIToken    string `json:"xui_token"`
	XUIUser     string `json:"xui_user"`
	XUIPassword string `json:"xui_password"`
	LinkHost    string `json:"link_host"` // public host shown in config links
	SubURL      string `json:"sub_url"`   // subscription address; the subId is appended

	TelegramToken string `json:"telegram_token"`
	TelegramOn    bool   `json:"telegram_on"`
	ReportHour    int    `json:"report_hour"` // daily report, server time
	BackupTime    string `json:"backup_time"` // daily backup to the admin's Telegram, "HH:MM" server time

	LogDays int `json:"log_days"` // how long the activity log is kept (default 365)
}

// State is bookkeeping Relay writes itself.
type State struct {
	TelegramOffset  int64  `json:"telegram_offset"`
	TelegramBot     string `json:"telegram_bot"`
	TelegramError   string `json:"telegram_error"`
	OutageSince     int64  `json:"outage_since"`
	LastBackupDay   string `json:"last_backup_day"` // when the last backup reached Telegram (text)
	BackupDoneDay   string `json:"backup_done_day"` // day the scheduled backup was sent
	LastBackupError string `json:"last_backup_error"`
	MissingHold     int    `json:"missing_hold"`  // customers missing in 3X-UI that Relay did not remove (too many at once)
	AllowMissing    bool   `json:"allow_missing"` // the admin confirmed: remove them on the next refresh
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
	Held    int64 `json:"held"`    // bytes held while a change is being sent to 3X-UI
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

// Customer says which reseller a 3X-UI client belongs to and what it cost.
// Everything else about the client is read from 3X-UI.
type Customer struct {
	ID        int64  `json:"id"`
	OwnerID   int64  `json:"owner_id"`
	Email     string `json:"email"` // the 3X-UI client email; Relay shows it as the name
	Paid      int64  `json:"paid"`  // bytes charged to the owner's plan for this customer (refunds subtracted)
	Created   int64  `json:"created"`
	ForcedOff bool   `json:"forced_off,omitempty"` // turned off because the reseller is suspended
}

// Inbound is a 3X-UI inbound (read from 3X-UI, kept in memory only).
type Inbound struct {
	ID       int
	Name     string
	Protocol string
	Port     int
	Enabled  bool
	Network  string // transport, used to name config links
	Path     string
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
	AddSeconds int64  `json:"add,omitempty"`      // bulk "add time"
	AddBytes   int64  `json:"add_data,omitempty"` // bulk "add data"
	State      string `json:"state"`              // waiting, done, skipped, failed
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
