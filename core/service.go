// Package core holds Relay's rules: resellers and their plans, customers,
// refunds, and keeping Relay and 3X-UI in step.
//
// All data lives in the store. Rules that only touch Relay's data run inside
// one Store.Update, so they are all-or-nothing. Rules that also change 3X-UI
// work in three steps: check and hold the data under the lock, talk to 3X-UI
// without the lock, then record the result under the lock again.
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

	"relay/store"
	"relay/xui"
)

// AdminGroup is the 3X-UI client group of customers the admin creates directly.
const AdminGroup = "RelayPanel"

// UndoDays is how long a change accepted from 3X-UI can be undone.
const UndoDays = 7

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

// Service is Relay's rules, working on one store and one 3X-UI panel.
type Service struct {
	Store  *store.Store
	syncMu sync.Mutex // one full sync at a time
	xuiMu  sync.Mutex
	remote *xui.Client
	// Clock returns the time; tests replace it.
	Clock func() time.Time
	// Transport is used for new 3X-UI connections when set (tests).
	Transport http.RoundTripper
}

// New makes a service.
func New(st *store.Store) *Service {
	s := &Service{Store: st, Clock: time.Now}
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
	v := float64(b) / float64(store.GB)
	s := fmt.Sprintf("%.2f", v)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	if s == "-0" {
		s = "0"
	}
	return s
}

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

// ----- Activity log ---------------------------------------------------------------

// logEvent adds a line to the activity log. text has no actor; **bold** marks names.
func (s *Service) logEvent(d *store.Data, actor *store.User, kind, text, link string, ownerID, customerID int64) {
	cat, icon, tone := eventStyle(kind)
	e := &store.Event{ID: d.NewID(), At: s.now(), Kind: kind, Category: cat, Icon: icon, Tone: tone, Text: text,
		Link: link, OwnerID: ownerID, CustomerID: customerID}
	if actor != nil {
		e.ActorID, e.ActorName = actor.ID, actor.Username
	}
	d.Events = append(d.Events, e)
}

// eventStyle picks the category, icon and colour of an activity line.
func eventStyle(kind string) (cat, icon, tone string) {
	switch kind {
	case "customer_create":
		return "customers", "plus", "success"
	case "customer_update", "bulk":
		return "customers", "edit", "info"
	case "customer_delete", "customer_missing", "customer_lost":
		return "customers", "trash", "danger"
	case "customer_changed", "customer_accept", "customer_undo", "customer_waiting":
		return "customers", "sync", "info"
	case "reseller_create", "reseller_update", "reseller_delete":
		return "plan", "user", "info"
	case "plan_new", "plan_change", "request_new", "request_approved", "request_declined":
		return "plan", "plan", "success"
	case "login", "logout", "password_change", "password_reset", "telegram_linked":
		return "signin", "login", "info"
	case "inbound_removed", "sync_error":
		return "system", "server", "warning"
	}
	return "system", "dot", "info"
}

func (s *Service) addMove(d *store.Data, userID int64, kind string, amount int64, customer string, by *store.User) {
	m := &store.Move{At: s.now(), UserID: userID, Kind: kind, Amount: amount, Customer: customer, By: "Relay"}
	if by != nil {
		m.By = by.Username
	}
	d.Moves = append(d.Moves, m)
}

// actorOK finds the user doing something and checks they may act.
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
