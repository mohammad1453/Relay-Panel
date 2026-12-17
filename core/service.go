// Package core holds Relay's rules: resellers and their plans, customers,
// refunds, and the link to 3X-UI.
//
// 3X-UI is the only source of truth for clients. Relay never keeps a copy of
// a client's settings: to change a customer it reads that client from 3X-UI,
// changes only what the person changed, sends it, and records the cost. What
// 3X-UI reports (usage, online status, end dates) is kept in memory (Live)
// and refreshed every minute; it is never written to disk.
package core

import (
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"relay/activity"
	"relay/store"
	"relay/xui"
)

// AdminGroup is the 3X-UI client group of customers the admin creates directly.
const AdminGroup = "RelayPanel"

// RuleError is a rule that stopped an action. Code is a message key.
type RuleError struct {
	Code   string
	Status int
}

func (e *RuleError) Error() string { return e.Code }

// Err makes a RuleError with status 400.
func Err(code string) error { return &RuleError{Code: code, Status: 400} }

// ErrStatus makes a RuleError with another HTTP status.
func ErrStatus(code string, status int) error { return &RuleError{Code: code, Status: status} }

// Code is the message key of any error.
func Code(err error) string {
	var r *RuleError
	if errors.As(err, &r) {
		return r.Code
	}
	if c := xui.Code(err); c != "" {
		return c
	}
	return "error"
}

// Who is the person doing something, and from where.
type Who struct {
	ID int64
	IP string
}

// Service is Relay's rules, working on one store, one activity log and one 3X-UI.
type Service struct {
	Store *store.Store
	Log   *activity.Log
	Live  *Live
	// Clock returns the time; tests replace it.
	Clock func() time.Time
	// Transport is used for 3X-UI connections when set (tests).
	Transport http.RoundTripper

	xuiMu  sync.Mutex
	remote *xui.Client

	locks sync.Map // customer email -> *sync.Mutex: one change per customer at a time
	rf    refreshState
	sy    syncState
}

// New makes a service. Call Connect after setting Transport (tests).
func New(st *store.Store, log *activity.Log) *Service {
	s := &Service{Store: st, Log: log, Live: newLive(), Clock: time.Now}
	// Nothing is being sent to 3X-UI at start: forget holds of an earlier run.
	st.Update(func(d *store.Data) error {
		for _, u := range d.Users {
			if u.Plan != nil {
				u.Plan.Held = 0
			}
		}
		return nil
	})
	s.Connect()
	return s
}

func (s *Service) now() int64 { return s.Clock().Unix() }

func (s *Service) nowMS() int64 { return s.Clock().UnixMilli() }

// Connect makes the 3X-UI connection from the saved settings. Call it at
// start and after the 3X-UI settings change. Never call it inside Store.Update.
func (s *Service) Connect() {
	var cfg xui.Config
	s.Store.Read(func(d *store.Data) {
		st := d.Settings
		cfg = xui.Config{URL: st.XUIURL, Token: st.XUIToken, Username: st.XUIUser, Password: st.XUIPassword, LinkHost: st.LinkHost}
	})
	remote := xui.New(cfg)
	if s.Transport != nil {
		remote.SetTransport(s.Transport)
	}
	s.xuiMu.Lock()
	s.remote = remote
	s.xuiMu.Unlock()
}

// Remote returns the 3X-UI connection.
func (s *Service) Remote() *xui.Client {
	s.xuiMu.Lock()
	defer s.xuiMu.Unlock()
	return s.remote
}

// lock serializes changes of one customer.
func (s *Service) lock(email string) func() {
	m, _ := s.locks.LoadOrStore(email, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// ----- Activity log ---------------------------------------------------------------

// logged is an activity entry being written; fill in what applies.
type logged = activity.Entry

// record writes an activity entry. who may be nil (Relay itself).
func (s *Service) record(d *store.Data, who *Who, e logged) {
	if who != nil {
		e.IP = who.IP
		if u := d.User(who.ID); u != nil {
			e.ActorID, e.Actor, e.Role = u.ID, u.Username, u.Role
		}
	}
	if e.OwnerID != 0 {
		switch u := d.User(e.OwnerID); {
		case u == nil:
		case u.IsAdmin():
			e.OwnerID, e.Owner = 0, "" // about the admin's own customer: not a reseller matter
		case e.Owner == "":
			e.Owner = u.Username
		}
	}
	if s.Log != nil {
		s.Log.Add(e)
	}
}

// left is a plan's balance for the log.
func left(u *store.User) *int64 {
	if u == nil || u.IsAdmin() || u.Plan == nil {
		return nil
	}
	v := u.Plan.Left()
	return &v
}

// ownerOf is the reseller an action of u concerns (0 for the admin).
func ownerOf(u *store.User) int64 {
	if u == nil || u.IsAdmin() {
		return 0
	}
	return u.ID
}

// ----- Small helpers -------------------------------------------------------------

var identifierRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_.@-]{1,63}$`)

// Identifier checks a username, tag or customer name and returns it in lower case.
func Identifier(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if !identifierRE.MatchString(value) {
		return "", Err("invalid_identifier")
	}
	return value, nil
}

// Volume turns a GB amount typed by a person ("10", "2.5") into bytes.
func Volume(value string) (int64, error) {
	r, ok := new(big.Rat).SetString(strings.TrimSpace(value))
	if !ok || r.Sign() <= 0 || r.Cmp(big.NewRat(1_000_000, 1)) > 0 {
		return 0, Err("invalid_volume")
	}
	r.Mul(r, big.NewRat(store.GB, 1))
	bytes := new(big.Int).Quo(r.Num(), r.Denom())
	if bytes.Sign() <= 0 {
		return 0, Err("invalid_volume")
	}
	return bytes.Int64(), nil
}

// GBText shows bytes as GB, e.g. "12.5".
func GBText(b int64) string {
	s := fmt.Sprintf("%.2f", float64(b)/float64(store.GB))
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	if s == "-0" {
		s = "0"
	}
	return s
}

// ExpiryText describes a 3X-UI expiry value (ms; negative = days after first use).
func ExpiryText(ms int64) string {
	switch {
	case ms == 0:
		return "Never"
	case ms < 0:
		return DurationText(-ms/1000) + " from first use"
	}
	return time.UnixMilli(ms).Format("2006-01-02 15:04")
}

// DurationText says how long sec is in days and hours: "30 days", "3 hours",
// "1 day 6 hours".
func DurationText(sec int64) string {
	days, hours := sec/86400, (sec%86400+1800)/3600
	if hours == 24 {
		days, hours = days+1, 0
	}
	plural := func(n int64, one string) string {
		if n == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %ss", n, one)
	}
	switch {
	case days == 0 && hours == 0:
		return "less than an hour"
	case days == 0:
		return plural(hours, "hour")
	case hours == 0:
		return plural(days, "day")
	}
	return plural(days, "day") + " " + plural(hours, "hour")
}

func dateText(unix int64) string { return ExpiryText(unix * 1000) }

func sortedUnique(ids []int) []int {
	seen := map[int]bool{}
	out := []int{}
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Ints(out)
	return out
}

func sameSet(a, b []int) bool {
	a, b = sortedUnique(a), sortedUnique(b)
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func hasInt(list []int, v int) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func min64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func limitText(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n]
	}
	return s
}

// actorOK finds the person doing something and checks they may act.
func actorOK(d *store.Data, id int64) (*store.User, error) {
	u := d.User(id)
	if u == nil || u.Suspended {
		return nil, ErrStatus("forbidden", 403)
	}
	return u, nil
}

func adminOK(d *store.Data, id int64) (*store.User, error) {
	u, err := actorOK(d, id)
	if err != nil {
		return nil, err
	}
	if !u.IsAdmin() {
		return nil, ErrStatus("forbidden", 403)
	}
	return u, nil
}

// owned finds a customer the actor may manage.
func owned(d *store.Data, actor *store.User, cid int64) (*store.Customer, error) {
	c := d.Customer(cid)
	if c == nil || (!actor.IsAdmin() && c.OwnerID != actor.ID) {
		return nil, ErrStatus("not_found", 404)
	}
	return c, nil
}
