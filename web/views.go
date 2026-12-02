package web

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"relay/core"
	"relay/store"
)

// CustomerRow is a customer as the pages show it.
type CustomerRow struct {
	ID         int64
	Email      string
	Owner      string
	OwnerID    int64
	AdminOwned bool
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
	Fresh      bool // usage and online status are recent
	Seen       int64
	Inbounds   []string
	InboundIDs []int
	Pending    string
	Issue      string
	SubID      string
	SubLink    string
	Group      string
	Created    int64
	Paid       int64
}

// rowOf builds the view of one customer (call inside Store.Read).
func rowOf(d *store.Data, c *store.Customer, now int64) CustomerRow {
	r := CustomerRow{ID: c.ID, Email: c.Email, OwnerID: c.OwnerID, Comment: store.Str(c.Client, "comment"), Limit: c.Limit, Used: c.Used,
		Enabled: store.Bool(c.Client, "enable", true), Seen: c.Seen, Online: c.Online, InboundIDs: c.Inbound, Issue: c.Issue,
		SubID: store.Str(c.Client, "subId"), Group: store.Str(c.Client, "group"), Created: c.Created, Paid: c.Paid}
	if owner := d.User(c.OwnerID); owner != nil {
		r.Owner, r.AdminOwned = owner.Username, owner.IsAdmin()
	}
	r.Left = max(0, c.Limit-c.Used)
	if c.Limit > 0 {
		r.Percent = int(min(100, c.Used*100/c.Limit))
	}
	r.Expiry = c.Expiry
	if r.Expiry == 0 {
		r.Expiry = store.Int(c.Client, "expiryTime")
	}
	r.Fresh = c.Seen > now-120
	for _, id := range c.Inbound {
		name := "#" + strconv.Itoa(id)
		if ib := d.Inbound(id); ib != nil && ib.Name != "" {
			name = ib.Name
		}
		r.Inbounds = append(r.Inbounds, name)
	}
	if c.Pending != nil {
		r.Pending = c.Pending.Kind
	}
	r.SubLink = core.SubscriptionLink(d.Settings.SubURL, r.SubID)
	r.State, r.Tone = customerState(c, r, now)
	return r
}

// customerState is one status word and its colour.
func customerState(c *store.Customer, r CustomerRow, now int64) (string, string) {
	nowMS := now * 1000
	switch {
	case c.Pending != nil && c.Pending.Kind == "create":
		return "setting_up", "warning"
	case c.Pending != nil && c.Pending.Kind == "delete":
		return "deleting", "warning"
	case c.Pending != nil:
		return "updating", "warning"
	case c.Issue != "":
		return "needs_attention", "danger"
	case c.ForcedOff:
		return "suspended", "muted"
	case !r.Enabled:
		return "disabled", "muted"
	case r.Expiry > 0 && r.Expiry <= nowMS:
		return "expired", "danger"
	case c.Limit > 0 && c.Used >= c.Limit:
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
	case "expiring":
		return r.State == "expiring"
	case "expired":
		return r.State == "expired"
	case "out_of_data":
		return r.State == "out_of_data"
	case "disabled":
		return r.State == "disabled" || r.State == "suspended"
	case "online":
		return r.Online && r.Fresh
	case "attention":
		return r.Issue != "" || r.Pending != ""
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

func (f customerFilter) Any() bool {
	return f.Q != "" || f.View != "" || f.Owner != 0 || f.Inbound != 0
}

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
func customers(d *store.Data, viewer *store.User, f customerFilter, now int64) []CustomerRow {
	q := strings.ToLower(f.Q)
	var rows []CustomerRow
	for _, c := range d.Customers {
		if !viewer.IsAdmin() && c.OwnerID != viewer.ID {
			continue
		}
		if viewer.IsAdmin() && f.Owner != 0 && c.OwnerID != f.Owner {
			continue
		}
		if f.Inbound != 0 && !containsInt(c.Inbound, f.Inbound) {
			continue
		}
		if q != "" && !strings.Contains(c.Email, q) && !strings.Contains(strings.ToLower(store.Str(c.Client, "comment")), q) {
			continue
		}
		r := rowOf(d, c, now)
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

func resellerRow(d *store.Data, u *store.User, now int64) ResellerRow {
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
			if c.Online && c.Seen > now-120 {
				r.Online++
			}
		}
	}
	return r
}

// ----- Needs attention -------------------------------------------------------------------

// AttentionItem is one thing the admin should look at.
type AttentionItem struct {
	Kind     string // pending, changed, request
	Customer CustomerRow
	Since    int64
	Diff     [][3]string
	Request  store.Request
	Reseller string
	Plan     *store.Plan
}

// attentionItems lists customers that need the admin and waiting requests (call inside Read).
func attentionItems(d *store.Data) []AttentionItem {
	now := time.Now().Unix()
	var items []AttentionItem
	for _, c := range d.Customers {
		switch {
		case c.Pending != nil && c.Pending.Since < now-60:
			items = append(items, AttentionItem{Kind: "pending", Customer: rowOf(d, c, now), Since: c.Pending.Since})
		case c.Issue != "":
			items = append(items, AttentionItem{Kind: "changed", Customer: rowOf(d, c, now), Since: c.Seen, Diff: core.RemoteDiff(d, c)})
		}
	}
	for _, r := range d.Requests {
		if r.Status != "pending" {
			continue
		}
		it := AttentionItem{Kind: "request", Request: *r, Since: r.Created}
		if u := d.User(r.UserID); u != nil {
			it.Reseller = u.Username
			if u.Plan != nil {
				p := *u.Plan
				it.Plan = &p
			}
		}
		items = append(items, it)
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].Since < items[j].Since })
	return items
}

// ----- Activity -----------------------------------------------------------------------------

// EventRow is one activity line.
type EventRow struct {
	Kind string
	Who  string
	Text string
	Icon string
	Tone string
	Link string
	At   int64
}

// events returns activity lines the viewer may see, newest first.
func events(d *store.Data, viewer *store.User, category string, reseller int64, offset, limit int) ([]EventRow, bool) {
	var out []EventRow
	skipped := 0
	for i := len(d.Events) - 1; i >= 0; i-- {
		e := d.Events[i]
		if !viewer.IsAdmin() && e.OwnerID != viewer.ID && e.ActorID != viewer.ID {
			continue
		}
		if !viewer.IsAdmin() && e.Kind == "login" && e.ActorID != viewer.ID {
			continue
		}
		if viewer.IsAdmin() && reseller != 0 && e.OwnerID != reseller && e.ActorID != reseller {
			continue
		}
		if category != "" && e.Category != category {
			continue
		}
		if skipped < offset {
			skipped++
			continue
		}
		if len(out) == limit {
			return out, true
		}
		// Events without a person are whole sentences ("Customer x was deleted in 3X-UI").
		who, text := "", e.Text
		switch {
		case e.ActorID == 0:
			text = strings.ToUpper(text[:1]) + text[1:]
		case e.ActorID == viewer.ID:
			who = "You"
		default:
			who = e.ActorName
			if u := d.User(e.ActorID); u != nil {
				who = u.Username
			}
		}
		link := e.Link
		if !viewer.IsAdmin() && !strings.HasPrefix(link, "/customers") && !strings.HasPrefix(link, "/jobs") {
			link = "" // admin-only pages
		}
		out = append(out, EventRow{Kind: e.Kind, Who: who, Text: text, Icon: e.Icon, Tone: e.Tone, Link: link, At: e.At})
	}
	return out, false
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
