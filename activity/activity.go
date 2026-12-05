// Package activity is Relay's detailed activity log: who did what, when,
// from which IP address, to which customer, what changed (before → after),
// what it cost the plan, and whether 3X-UI accepted it.
//
// The log is its own file with one JSON line per entry. Lines are only ever
// appended, so writing an entry is cheap and never blocks the panel. The
// newest entries are also kept in memory, so pages can show and filter them
// without reading the file. Entries older than the chosen number of days are
// removed once a day.
package activity

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

// Entry is one line of the log.
type Entry struct {
	ID       int64       `json:"id"`
	At       int64       `json:"at"`
	IP       string      `json:"ip,omitempty"`
	ActorID  int64       `json:"actor_id,omitempty"` // 0: Relay itself or 3X-UI
	Actor    string      `json:"actor,omitempty"`
	Role     string      `json:"role,omitempty"`     // admin, reseller; "" for Relay
	OwnerID  int64       `json:"owner_id,omitempty"` // the reseller this is about
	Owner    string      `json:"owner,omitempty"`
	Customer string      `json:"customer,omitempty"`
	Kind     string      `json:"kind"`
	Text     string      `json:"text"`              // a sentence without the actor; **bold** marks names
	Changes  [][3]string `json:"changes,omitempty"` // field, before, after
	Charge   int64       `json:"charge,omitempty"`  // bytes taken from the plan
	Refund   int64       `json:"refund,omitempty"`  // bytes given back to the plan
	Left     *int64      `json:"left,omitempty"`    // what the plan has left afterwards
	Result   string      `json:"result,omitempty"`  // "" done, "refused", "failed"
	Reason   string      `json:"reason,omitempty"`  // why it was refused or failed
	Flag     string      `json:"flag,omitempty"`    // e.g. "quick_delete"
}

// Category groups kinds for the filter on the Activity page.
func Category(kind string) string {
	switch {
	case strings.HasPrefix(kind, "customer_") || strings.HasPrefix(kind, "bulk"):
		return "customers"
	case strings.HasPrefix(kind, "xui_"):
		return "xui"
	case strings.HasPrefix(kind, "reseller_") || strings.HasPrefix(kind, "plan_") || strings.HasPrefix(kind, "request_"):
		return "plans"
	case strings.HasPrefix(kind, "login") || kind == "logout" || strings.HasPrefix(kind, "password"):
		return "signin"
	}
	return "system"
}

// Filter picks entries. Zero values match everything.
type Filter struct {
	UserID   int64  // done by, or about, this reseller
	Customer string // exact customer name
	Category string
	Kind     string
	From, To int64 // unix seconds; To is exclusive
	Text     string
	Role     string // only entries done by this role
}

func (f Filter) match(e *Entry) bool {
	if f.UserID != 0 && e.ActorID != f.UserID && e.OwnerID != f.UserID {
		return false
	}
	if f.Customer != "" && e.Customer != f.Customer {
		return false
	}
	if f.Category != "" && Category(e.Kind) != f.Category {
		return false
	}
	if f.Kind != "" && e.Kind != f.Kind {
		return false
	}
	if f.From != 0 && e.At < f.From || f.To != 0 && e.At >= f.To {
		return false
	}
	if f.Role != "" && e.Role != f.Role {
		return false
	}
	if f.Text != "" {
		q := strings.ToLower(f.Text)
		hay := strings.ToLower(e.Text + " " + e.Actor + " " + e.Customer + " " + e.Owner + " " + e.IP + " " + e.Reason)
		if !strings.Contains(hay, q) {
			return false
		}
	}
	return true
}

const memory = 20000 // newest entries kept in memory

// Log is the activity log.
type Log struct {
	mu      sync.RWMutex
	path    string
	file    *os.File
	recent  []Entry // oldest first, at most memory entries
	nextID  int64
	onAdd   []func(Entry)
	keepDay int
	Now     func() time.Time // tests replace it
}

// Open opens (or creates) the log file and loads the newest entries.
func Open(path string, keepDays int) (*Log, error) {
	l := &Log{path: path, nextID: 1, keepDay: keepDays, Now: time.Now}
	if err := l.load(); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	l.file = f
	return l, nil
}

func (l *Log) load() error {
	f, err := os.Open(l.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	return scan(f, func(e Entry) {
		l.recent = append(l.recent, e)
		if len(l.recent) > memory*2 {
			l.recent = append([]Entry(nil), l.recent[len(l.recent)-memory:]...)
		}
		if e.ID >= l.nextID {
			l.nextID = e.ID + 1
		}
	})
}

// scan reads every entry of a log file, oldest first. Broken lines are skipped.
func scan(r io.Reader, fn func(Entry)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		var e Entry
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.ID > 0 {
			fn(e)
		}
	}
	return sc.Err()
}

// OnAdd calls fn (in its own goroutine) for every new entry; the Telegram bot uses it.
func (l *Log) OnAdd(fn func(Entry)) {
	l.mu.Lock()
	l.onAdd = append(l.onAdd, fn)
	l.mu.Unlock()
}

// Add writes an entry and returns it with its ID and time.
func (l *Log) Add(e Entry) Entry {
	l.mu.Lock()
	e.ID = l.nextID
	l.nextID++
	if e.At == 0 {
		e.At = l.Now().Unix()
	}
	raw, _ := json.Marshal(e)
	if l.file != nil {
		l.file.Write(append(raw, '\n'))
	}
	l.recent = append(l.recent, e)
	if len(l.recent) > memory*2 {
		l.recent = append([]Entry(nil), l.recent[len(l.recent)-memory:]...)
	}
	subs := append([]func(Entry){}, l.onAdd...)
	l.mu.Unlock()
	for _, fn := range subs {
		go fn(e)
	}
	return e
}

// Query returns matching entries, newest first, skipping offset of them.
// more is true when there are more after these.
func (l *Log) Query(f Filter, offset, limit int) (list []Entry, more bool) {
	l.mu.RLock()
	oldest := int64(0)
	if len(l.recent) > 0 {
		oldest = l.recent[0].At
	}
	skipped := 0
	for i := len(l.recent) - 1; i >= 0; i-- {
		e := &l.recent[i]
		if !f.match(e) {
			continue
		}
		if skipped < offset {
			skipped++
			continue
		}
		if len(list) == limit {
			l.mu.RUnlock()
			return list, true
		}
		list = append(list, *e)
	}
	full := len(l.recent) < memory || (f.From != 0 && f.From >= oldest)
	l.mu.RUnlock()
	if full {
		return list, false
	}
	// Older than what is in memory: read the file.
	var all []Entry
	l.Each(f, func(e Entry) { all = append(all, e) })
	list = nil
	for i := len(all) - 1 - offset; i >= 0; i-- {
		if len(list) == limit {
			return list, true
		}
		list = append(list, all[i])
	}
	return list, false
}

// Each calls fn for every matching entry in the file, oldest first (for exports).
func (l *Log) Each(f Filter, fn func(Entry)) error {
	file, err := os.Open(l.path)
	if err != nil {
		return err
	}
	defer file.Close()
	return scan(file, func(e Entry) {
		if f.match(&e) {
			fn(e)
		}
	})
}

// Prune removes entries older than the chosen number of days. It rewrites
// the file only when there is something to remove.
func (l *Log) Prune() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.keepDay <= 0 || len(l.recent) == 0 {
		return nil
	}
	cutoff := l.Now().Add(-time.Duration(l.keepDay) * 24 * time.Hour).Unix()
	f, err := os.Open(l.path)
	if err != nil {
		return err
	}
	var kept bytes.Buffer
	removed := 0
	err = scan(f, func(e Entry) {
		if e.At < cutoff {
			removed++
			return
		}
		raw, _ := json.Marshal(e)
		kept.Write(append(raw, '\n'))
	})
	f.Close()
	if err != nil || removed == 0 {
		return err
	}
	tmp := l.path + ".tmp"
	if err := os.WriteFile(tmp, kept.Bytes(), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, l.path); err != nil {
		return err
	}
	l.file.Close()
	if l.file, err = os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err != nil {
		return err
	}
	keep := l.recent[:0]
	for _, e := range l.recent {
		if e.At >= cutoff {
			keep = append(keep, e)
		}
	}
	l.recent = keep
	return nil
}

// SetKeepDays changes how long entries are kept.
func (l *Log) SetKeepDays(days int) {
	l.mu.Lock()
	l.keepDay = days
	l.mu.Unlock()
}

// Close flushes and closes the file.
func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	l.file.Sync()
	err := l.file.Close()
	l.file = nil
	return err
}
