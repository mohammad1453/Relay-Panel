package web

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"relay/activity"
	"relay/core"
	"relay/store"
	"relay/xui"
)

// CustomerRow is a customer as the pages show it: Relay's record joined with
// what 3X-UI reported at the last refresh.
type CustomerRow struct {
	ID         int64
	Email      string
	Owner      string
	OwnerID    int64
	AdminOwned bool
	Known      bool // 3X-UI reported this customer
	Comment    string
	Limit      int64
	Used       int64
	Left       int64
	Percent    int
	Enabled    bool
	State      string
	Tone       string
	Expiry     int64
	Online     bool
	Inbounds   []string
	InboundIDs []int
	SubID      string
	SubLink    string
	Group      string
	Created    int64
	Paid       int64
	ForcedOff  bool
	RefundGB   int64 // what deleting it now would give back to the plan
	LastSeen   int64 // last connected, unix seconds (0: not known)
}

// rowOf builds the view of one customer (call inside Store.Read).
func rowOf(d *store.Data, live *core.Live, c *store.Customer, now int64) CustomerRow {
	r := CustomerRow{ID: c.ID, Email: c.Email, OwnerID: c.OwnerID, Created: c.Created, Paid: c.Paid, ForcedOff: c.ForcedOff}
	if owner := d.User(c.OwnerID); owner != nil {
		r.Owner, r.AdminOwned = owner.Username, owner.IsAdmin()
	}
	rec := live.Client(c.Email)
	if rec != nil {
		r.Known = true
		r.Comment = store.Str(rec.Raw, "comment")
		r.Limit = xui.Num(rec.Raw["totalGB"])
		r.Used = rec.Up + rec.Down
		r.Enabled = store.Bool(rec.Raw, "enable", true)
		r.Expiry = rec.Expiry
		r.SubID = rec.SubID
		r.Group = store.Str(rec.Raw, "group")
		r.InboundIDs = sortedInts(rec.InboundIDs)
		r.Online = live.Online(c.Email)
		r.LastSeen = live.LastSeen(c.Email) / 1000
		for _, id := range r.InboundIDs {
			r.Inbounds = append(r.Inbounds, live.InboundName(id))
		}
	}
	if r.Limit > 0 {
		r.Left = max(0, r.Limit-r.Used)
		r.Percent = int(min(100, r.Used*100/r.Limit))
	}
	r.SubLink = core.SubscriptionLink(d.Settings.SubURL, r.SubID)
	r.State, r.Tone = customerState(r, now)
	if !r.AdminOwned && r.Known && !(r.Expiry > 0 && r.Expiry <= now*1000) {
		r.RefundGB = core.Refund(r.Limit, 0, r.Used, r.Paid)
	}
	return r
}

func sortedInts(ids []int) []int {
	out := append([]int(nil), ids...)
	sort.Ints(out)
	return out
}

// customerState is one status word and its colour.
func customerState(r CustomerRow, now int64) (string, string) {
	nowMS := now * 1000
	switch {
	case !r.Known:
		return "unknown", "muted"
	case r.ForcedOff:
		return "suspended", "muted"
	case !r.Enabled:
		return "disabled", "muted"
	case r.Expiry > 0 && r.Expiry <= nowMS:
		return "expired", "danger"
	case r.Limit > 0 && r.Used >= r.Limit:
		return "out_of_data", "danger"
	case r.Expiry > 0 && r.Expiry <= nowMS+3*86400000:
		return "expiring", "warning"
	}
	return "active", "success"
}

// matchesView applies the list filter tabs.
func matchesView(r CustomerRow, view string) bool {
	switch view {
	case "active":
		return r.State == "active" || r.State == "expiring"
	case "expiring", "expired", "out_of_data":
		return r.State == view
	case "disabled":
		return r.State == "disabled" || r.State == "suspended"
	case "online":
		return r.Online
	}
	return true
}

// customerFilter picks customers for the list and for bulk changes.
type customerFilter struct {
	Q       string
	View    string
	Owner   int64
	Inbound int
	Sort    string
}

func filterFrom(get func(string) string) customerFilter {
	f := customerFilter{Q: strings.TrimSpace(get("q")), View: get("view"), Sort: get("sort")}
	if len(f.Q) > 100 {
		f.Q = f.Q[:100]
	}
	f.Owner, _ = strconv.ParseInt(get("owner"), 10, 64)
	f.Inbound, _ = strconv.Atoi(get("inbound"))
	return f
}

// Any reports whether a filter is set.
func (f customerFilter) Any() bool {
	return f.Q != "" || f.View != "" || f.Owner != 0 || f.Inbound != 0
}

// Params are the filter as URL values.
func (f customerFilter) Params() map[string]string {
	m := map[string]string{}
	if f.Q != "" {
		m["q"] = f.Q
	}
	if f.View != "" {
		m["view"] = f.View
	}
	if f.Owner != 0 {
		m["owner"] = strconv.FormatInt(f.Owner, 10)
	}
	if f.Inbound != 0 {
		m["inbound"] = strconv.Itoa(f.Inbound)
	}
	if f.Sort != "" {
		m["sort"] = f.Sort
	}
	return m
}

// customers returns the customers the viewer may see that match the filter.
func customers(d *store.Data, live *core.Live, viewer *store.User, f customerFilter, now int64) []CustomerRow {
	q := strings.ToLower(f.Q)
	rows := make([]CustomerRow, 0, len(d.Customers))
	for _, c := range d.Customers {
		if !viewer.IsAdmin() && c.OwnerID != viewer.ID || viewer.IsAdmin() && f.Owner != 0 && c.OwnerID != f.Owner {
			continue
		}
		r := rowOf(d, live, c, now)
		if f.Inbound != 0 && !containsInt(r.InboundIDs, f.Inbound) {
			continue
		}
		if q != "" && !strings.Contains(c.Email, q) && !strings.Contains(strings.ToLower(r.Comment), q) {
			continue
		}
		if matchesView(r, f.View) {
			rows = append(rows, r)
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		switch f.Sort {
		case "name":
			return a.Email < b.Email
		case "usage":
			return a.Used > b.Used
		case "limit":
			return a.Limit > b.Limit
		case "expiry":
			return expirySortKey(a.Expiry) < expirySortKey(b.Expiry)
		}
		return a.ID > b.ID
	})
	return rows
}

func expirySortKey(ms int64) int64 {
	if ms <= 0 {
		return 1 << 62
	}
	return ms
}

func containsInt(list []int, v int) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// ----- Resellers ----------------------------------------------------------------------

// ResellerRow is a reseller as the pages show it.
type ResellerRow struct {
	ID        int64
	Username  string
	Tag       string
	Suspended bool
	Plan      store.Plan
	HasPlan   bool
	Active    bool
	Customers int
	Online    int
	Left      int64
	Used      int64
	Percent   int
	Created   int64
	LastLogin int64
	Notes     string
	Inbounds  []int
	Telegram  bool
}

func resellerRow(d *store.Data, live *core.Live, u *store.User, now int64) ResellerRow {
	r := ResellerRow{ID: u.ID, Username: u.Username, Tag: u.Tag, Suspended: u.Suspended, Created: u.Created, LastLogin: u.LastLogin,
		Notes: u.Notes, Inbounds: u.Inbounds, Telegram: u.Telegram != nil}
	if u.Plan != nil {
		r.Plan, r.HasPlan, r.Active = *u.Plan, true, u.Plan.Active(now)
		r.Left = u.Plan.Left()
		r.Used = u.Plan.Sold + u.Plan.Held
		if u.Plan.Size > 0 {
			r.Percent = int(min(100, r.Used*100/u.Plan.Size))
		}
	}
	for _, c := range d.Customers {
		if c.OwnerID == u.ID {
			r.Customers++
			if live.Online(c.Email) {
				r.Online++
			}
		}
	}
	return r
}

// ----- Activity -----------------------------------------------------------------------------

// EventRow is one activity line.
type EventRow struct {
	activity.Entry
	Who        string
	Sentence   string
	Icon       string
	Tone       string
	CustomerID int64
	ShowIP     bool
}

// eventRows turns log entries into lines for the viewer (call inside Store.Read).
func eventRows(d *store.Data, viewer *store.User, list []activity.Entry) []EventRow {
	byEmail := map[string]int64{}
	for _, c := range d.Customers {
		if viewer.IsAdmin() || c.OwnerID == viewer.ID {
			byEmail[c.Email] = c.ID
		}
	}
	out := make([]EventRow, 0, len(list))
	for _, e := range list {
		r := EventRow{Entry: e, CustomerID: byEmail[e.Customer], ShowIP: viewer.IsAdmin() || e.ActorID == viewer.ID}
		text := e.Text
		switch {
		case e.ActorID == 0 && e.Kind != "login_failed":
			if text != "" {
				text = strings.ToUpper(text[:1]) + text[1:] // a whole sentence ("Customer x was deleted in 3X-UI")
			}
		case e.ActorID != 0 && e.ActorID == viewer.ID:
			r.Who = "You"
		case e.ActorID != 0:
			r.Who = e.Actor
			if u := d.User(e.ActorID); u != nil {
				r.Who = u.Username
			}
		default:
			text = strings.ToUpper(text[:1]) + text[1:]
		}
		r.Sentence = text
		r.Icon, r.Tone = eventStyle(e)
		out = append(out, r)
	}
	return out
}

func eventStyle(e activity.Entry) (icon, tone string) {
	if e.Result == "refused" || e.Result == "failed" {
		return "alert", "danger"
	}
	if e.Result == "partly" || e.Flag != "" {
		return "alert", "warning"
	}
	switch e.Kind {
	case "customer_create":
		return "plus", "success"
	case "customer_edit", "customer_toggle", "customer_reset":
		return "edit", "info"
	case "customer_delete", "xui_delete", "reseller_delete":
		return "trash", "danger"
	case "customer_links":
		return "link", "muted"
	case "xui_change":
		return "sync", "warning"
	case "login", "logout":
		return "login", "muted"
	case "login_failed":
		return "lock", "warning"
	case "plan_new", "plan_change", "request_approved", "reseller_create":
		return "plan", "success"
	case "request_new", "request_declined":
		return "send", "info"
	case "bulk_start", "bulk_done":
		return "layers", "info"
	}
	return "dot", "muted"
}

// visibleFilter limits a log filter to what the viewer may see.
func visibleFilter(viewer *store.User, f activity.Filter) activity.Filter {
	if !viewer.IsAdmin() {
		f.UserID = viewer.ID
	}
	return f
}

// ----- Small form helpers ----------------------------------------------------------------------

func formInts(r *http.Request, key string) []int {
	var out []int
	for _, v := range r.Form[key] {
		if n, err := strconv.Atoi(v); err == nil {
			out = append(out, n)
		}
	}
	return out
}

func pathID(r *http.Request) int64 {
	n, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return n
}

// parseLocal reads a "2006-01-02T15:04" date-time field in server time.
func parseLocal(v string) (int64, bool) {
	t, err := time.ParseInLocation("2006-01-02T15:04", strings.TrimSpace(v), time.Local)
	if err != nil {
		return 0, false
	}
	return t.Unix(), true
}

func localInput(unix int64) string {
	if unix <= 0 {
		return ""
	}
	return time.Unix(unix, 0).Format("2006-01-02T15:04")
}

// parseDay reads a "2006-01-02" date field in server time.
func parseDay(v string) int64 {
	t, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(v), time.Local)
	if err != nil {
		return 0
	}
	return t.Unix()
}
