package store

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Limits that keep the file small. Old entries are dropped first.
const (
	maxEvents = 5000
	maxMoves  = 5000
	maxJobs   = 30
)

// Store is the data file plus the copy in memory.
type Store struct {
	mu    sync.RWMutex
	path  string
	data  *Data
	saved []byte // the last file contents written, used to undo a failed change
}

// Open loads the data file, or starts empty data when the file does not exist.
func Open(path string) (*Store, error) {
	s := &Store{path: path}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		s.data = New()
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	d, err := Decode(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	s.data, s.saved = d, raw
	return s, nil
}

// New returns empty data with default settings.
func New() *Data {
	return &Data{
		Format:   FormatVersion,
		Settings: Settings{RemoteChanges: "auto", ReportHour: 9, BackupTime: "04:00"},
		Notified: map[string]int64{},
		NextID:   1,
	}
}

// Decode reads a data file or a backup (plain or gzip-compressed JSON).
func Decode(raw []byte) (*Data, error) {
	if len(raw) > 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		raw, err = io.ReadAll(io.LimitReader(zr, 1<<30))
		if err != nil {
			return nil, err
		}
	}
	var probe struct {
		Format int `json:"format"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil || probe.Format == 0 {
		return nil, errors.New("not a Relay data file")
	}
	d := New()
	if err := json.Unmarshal(raw, d); err != nil {
		return nil, fmt.Errorf("not a Relay data file: %w", err)
	}
	if d.Format > FormatVersion {
		return nil, fmt.Errorf("this data file was written by a newer Relay (format %d); update Relay first", d.Format)
	}
	d.Format = FormatVersion
	if d.Notified == nil {
		d.Notified = map[string]int64{}
	}
	if d.NextID < 1 {
		d.NextID = 1
	}
	return d, nil
}

// Path is where the data file lives.
func (s *Store) Path() string { return s.path }

// Read runs fn with the data locked for reading. fn must not keep pointers
// to the data after it returns, and must not change anything.
func (s *Store) Read(fn func(d *Data)) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	fn(s.data)
}

// Update runs fn with the data locked for writing, then saves the file.
// If fn returns an error, every change fn made is thrown away.
func (s *Store) Update(fn func(d *Data) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := fn(s.data); err != nil {
		s.rollback()
		return err
	}
	return s.save()
}

func (s *Store) rollback() {
	if s.saved == nil {
		s.data = New()
		return
	}
	if d, err := Decode(s.saved); err == nil {
		s.data = d
	}
}

func (s *Store) save() error {
	d := s.data
	trim(d)
	raw, err := json.MarshalIndent(d, "", " ")
	if err != nil {
		s.rollback()
		return err
	}
	if err := WriteFile(s.path, raw, 0o600); err != nil {
		s.rollback()
		return err
	}
	s.saved = raw
	return nil
}

// Snapshot returns the file contents as they are now (for backups).
func (s *Store) Snapshot() []byte {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.saved != nil {
		return append([]byte(nil), s.saved...)
	}
	raw, _ := json.MarshalIndent(s.data, "", " ")
	return raw
}

// Replace swaps in other data (used by tests and restore) and saves it.
func (s *Store) Replace(d *Data) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data = d
	return s.save()
}

func trim(d *Data) {
	if n := len(d.Events); n > maxEvents {
		d.Events = append([]*Event(nil), d.Events[n-maxEvents:]...)
	}
	if n := len(d.Moves); n > maxMoves {
		d.Moves = append([]*Move(nil), d.Moves[n-maxMoves:]...)
	}
	if n := len(d.Jobs); n > maxJobs {
		d.Jobs = append([]*Job(nil), d.Jobs[n-maxJobs:]...)
	}
	cutoff := time.Now().Add(-40 * 24 * time.Hour).Unix()
	for k, at := range d.Notified {
		if at < cutoff {
			delete(d.Notified, k)
		}
	}
	// Answered requests older than 90 days are only history.
	keep := d.Requests[:0]
	for _, r := range d.Requests {
		if r.Status == "pending" || r.Created > time.Now().Add(-90*24*time.Hour).Unix() {
			keep = append(keep, r)
		}
	}
	d.Requests = keep
}

// WriteFile writes a file atomically: a crash leaves either the old or the new file.
func WriteFile(path string, raw []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	if f, err := os.Open(dir); err == nil {
		f.Sync()
		f.Close()
	}
	return nil
}

// ----- Lookups ---------------------------------------------------------------

// NewID hands out the next number for users, customers and requests.
func (d *Data) NewID() int64 {
	id := d.NextID
	d.NextID++
	return id
}

// User finds a user by ID.
func (d *Data) User(id int64) *User {
	for _, u := range d.Users {
		if u.ID == id {
			return u
		}
	}
	return nil
}

// UserByName finds a user by username.
func (d *Data) UserByName(name string) *User {
	for _, u := range d.Users {
		if u.Username == name {
			return u
		}
	}
	return nil
}

// Admin returns the admin account.
func (d *Data) Admin() *User {
	for _, u := range d.Users {
		if u.Role == "admin" {
			return u
		}
	}
	return nil
}

// Resellers returns all resellers.
func (d *Data) Resellers() []*User {
	var out []*User
	for _, u := range d.Users {
		if u.Role == "reseller" {
			out = append(out, u)
		}
	}
	return out
}

// Customer finds a customer by ID.
func (d *Data) Customer(id int64) *Customer {
	for _, c := range d.Customers {
		if c.ID == id {
			return c
		}
	}
	return nil
}

// CustomerByEmail finds a customer by its 3X-UI email.
func (d *Data) CustomerByEmail(email string) *Customer {
	for _, c := range d.Customers {
		if c.Email == email {
			return c
		}
	}
	return nil
}

// RemoveCustomer deletes a customer from the data.
func (d *Data) RemoveCustomer(id int64) {
	out := d.Customers[:0]
	for _, c := range d.Customers {
		if c.ID != id {
			out = append(out, c)
		}
	}
	for i := len(out); i < len(d.Customers); i++ {
		d.Customers[i] = nil
	}
	d.Customers = out
}

// Inbound finds an inbound by ID.
func (d *Data) Inbound(id int) *Inbound {
	for _, ib := range d.Inbounds {
		if ib.ID == id {
			return ib
		}
	}
	return nil
}

// Request finds a request by ID.
func (d *Data) Request(id int64) *Request {
	for _, r := range d.Requests {
		if r.ID == id {
			return r
		}
	}
	return nil
}

// Job finds a bulk job by ID.
func (d *Data) Job(id string) *Job {
	for _, j := range d.Jobs {
		if j.ID == id {
			return j
		}
	}
	return nil
}

// ----- Client payload helpers -------------------------------------------------

// Clone copies a client payload. Stored payloads are never changed in place:
// a change always stores a new copy, so pages can read old copies safely.
func Clone(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	raw, _ := json.Marshal(m)
	out := map[string]any{}
	json.Unmarshal(raw, &out)
	return out
}

// Int reads a number from a client payload.
func Int(m map[string]any, key string) int64 {
	switch v := m[key].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	case json.Number:
		n, _ := v.Int64()
		return n
	}
	return 0
}

// Str reads a string from a client payload.
func Str(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

// Bool reads a true/false value from a client payload; missing means def.
func Bool(m map[string]any, key string, def bool) bool {
	if v, ok := m[key].(bool); ok {
		return v
	}
	return def
}
