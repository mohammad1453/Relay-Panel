package web

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"relay/activity"
	"relay/core"
	"relay/store"
	"relay/xui"
)

const pageSize = 50

// ----- List -----------------------------------------------------------------------------

func (s *Server) customerList(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	f := filterFrom(r.URL.Query().Get)
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	page = max(page, 1)
	now := time.Now().Unix()
	data := map[string]any{"Filter": f, "Page": page}
	s.st.Read(func(d *store.Data) {
		rows := customers(d, s.svc.Live, u, f, now)
		data["Total"] = len(rows)
		from := min((page-1)*pageSize, len(rows))
		to := min(from+pageSize, len(rows))
		data["Rows"], data["HasNext"] = rows[from:to], to < len(rows)
		any := false
		for _, c := range d.Customers {
			if u.IsAdmin() || c.OwnerID == u.ID {
				any = true
				break
			}
		}
		data["AnyCustomers"] = any
		if u.IsAdmin() {
			var owners []store.User
			for _, x := range d.Resellers() {
				owners = append(owners, *x)
			}
			data["Owners"] = owners
		}
		me := d.User(u.ID)
		data["Inbounds"] = s.visibleInbounds(me)
		data["CanSell"] = me.IsAdmin() || me.Plan.Active(now)
	})
	data["Query"] = func(changes ...string) string { return listQuery(f, page, changes...) }
	data["Views"] = [][2]string{{"", "All"}, {"active", "Active"}, {"expiring", "Expiring"}, {"expired", "Expired"},
		{"out_of_data", "Out of data"}, {"disabled", "Off"}, {"online", "Online"}}
	s.render(w, r, http.StatusOK, "customers.html", "Customers", data)
}

// listQuery builds "?view=...&page=..." with some values changed ("key", "value" pairs).
func listQuery(f customerFilter, page int, changes ...string) string {
	q := url.Values{}
	for k, v := range f.Params() {
		q.Set(k, v)
	}
	if page > 1 {
		q.Set("page", strconv.Itoa(page))
	}
	for i := 0; i+1 < len(changes); i += 2 {
		if changes[i] != "page" {
			q.Del("page")
		}
		if changes[i+1] == "" {
			q.Del(changes[i])
		} else {
			q.Set(changes[i], changes[i+1])
		}
	}
	if len(q) == 0 {
		return "?"
	}
	return "?" + q.Encode()
}

func (s *Server) visibleInbounds(u *store.User) []store.Inbound {
	var out []store.Inbound
	for _, ib := range s.svc.Live.Inbounds() {
		if u.IsAdmin() || containsInt(u.Inbounds, ib.ID) {
			out = append(out, ib)
		}
	}
	return out
}

// ----- Detail ----------------------------------------------------------------------------

func (s *Server) customerDetail(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	id := pathID(r)
	now := time.Now().Unix()
	data := map[string]any{}
	var row CustomerRow
	found := false
	s.st.Read(func(d *store.Data) {
		c := d.Customer(id)
		if c == nil || (!u.IsAdmin() && c.OwnerID != u.ID) {
			return
		}
		found = true
		row = rowOf(d, s.svc.Live, c, now)
		var places []store.Inbound
		for _, iid := range row.InboundIDs {
			if ib := s.svc.Live.Inbound(iid); ib != nil {
				places = append(places, *ib)
			}
		}
		data["Places"] = places
		owner := d.User(c.OwnerID)
		data["Writable"] = owner != nil && (owner.IsAdmin() || owner.Plan.Active(now)) && !owner.Suspended && !c.ForcedOff
		if !row.AdminOwned && row.Known {
			expired := row.Expiry > 0 && row.Expiry <= now*1000
			data["Expired"] = expired
			if !expired {
				data["Refund"] = core.Refund(row.Limit, 0, row.Used, c.Paid)
			}
		}
	})
	if !found {
		s.errorPage(w, r, http.StatusNotFound, "not_found")
		return
	}
	history, more := s.svc.Log.Query(visibleFilter(u, activity.Filter{Customer: row.Email}), 0, 30)
	s.st.Read(func(d *store.Data) { data["Feed"] = eventRows(d, u, history) })
	data["C"], data["MoreHistory"] = row, more
	s.render(w, r, http.StatusOK, "customer_detail.html", row.Email, data)
}

func (s *Server) customerLinks(w http.ResponseWriter, r *http.Request) {
	c, subID, links, err := s.svc.CustomerLinks(who(r), pathID(r), "panel")
	if c == nil {
		s.fail(w, r, err)
		return
	}
	data := map[string]any{"Links": links, "Email": c.Email, "ID": c.ID}
	if err != nil {
		data["PageError"], data["Why"] = core.Code(err), xui.Message(err)
	}
	s.st.Read(func(d *store.Data) { data["SubLink"] = core.SubscriptionLink(d.Settings.SubURL, subID) })
	s.render(w, r, http.StatusOK, "links.html", c.Email+" links", data)
}

// ----- Create and edit -----------------------------------------------------------------------

// formValues are the customer form fields as typed (kept when the form is shown again).
type formValues struct {
	Email, Comment, Volume, UUID, SubID, Credential string
	Time, Days, Hours                               string
	Enable, FirstUse                                bool
	Inbounds                                        []int
}

// timeNow describes a customer's current end of service for the edit form.
func timeNow(expiry, now int64) string {
	switch {
	case expiry == 0:
		return "Never ends"
	case expiry < 0:
		return core.DurationText(-expiry/1000) + ", starting at the first connection (not connected yet)"
	case expiry/1000 <= now:
		return "Ended " + time.UnixMilli(expiry).Format("2006-01-02 15:04")
	}
	return "Ends " + time.UnixMilli(expiry).Format("2006-01-02 15:04") + " · " + core.DurationText(expiry/1000-now) + " left"
}

func (s *Server) customerFormPage(w http.ResponseWriter, r *http.Request, status int, cid int64, v *formValues, err error) {
	u := userOf(r)
	now := time.Now().Unix()
	errKey := ""
	if err != nil {
		errKey = core.Code(err)
	}
	data := map[string]any{"PageError": errKey, "Field": fieldOf(errKey), "Why": xui.Message(err)}
	ok := true
	s.st.Read(func(d *store.Data) {
		owner := d.User(u.ID)
		if cid != 0 {
			c := d.Customer(cid)
			if c == nil || (!u.IsAdmin() && c.OwnerID != u.ID) {
				ok = false
				return
			}
			owner = d.User(c.OwnerID)
			row := rowOf(d, s.svc.Live, c, now)
			data["C"] = row
			if v == nil {
				v = &formValues{Volume: core.GBText(row.Limit), Comment: row.Comment, Enable: row.Enabled, Inbounds: row.InboundIDs,
					Time: "keep", Days: "30", Hours: "0", FirstUse: row.Expiry < 0}
			}
			data["Current"] = timeNow(row.Expiry, now)
			data["CurrentEnd"] = row.Expiry
			data["CanWait"] = row.Used == 0 && row.Expiry <= 0 // never connected: "start at first connection" still possible
		}
		if owner == nil {
			ok = false
			return
		}
		data["AdminOwned"] = owner.IsAdmin()
		if !owner.IsAdmin() && owner.Plan != nil {
			data["Left"], data["PlanEnds"] = owner.Plan.Left(), owner.Plan.Expires
		}
		if cid == 0 {
			data["CanWait"] = true
		}
		if v == nil {
			v = &formValues{Enable: true, Time: "new", Days: "30", Hours: "0"}
		}
		supported := map[string]bool{}
		for _, p := range s.svc.Remote().Protocols() {
			supported[p] = true
		}
		var choices []store.Inbound
		for _, ib := range s.svc.Live.Inbounds() {
			mine := owner.IsAdmin() || containsInt(owner.Inbounds, ib.ID) || containsInt(v.Inbounds, ib.ID)
			if mine && supported[ib.Protocol] && (ib.Enabled || containsInt(v.Inbounds, ib.ID)) {
				choices = append(choices, ib)
			}
		}
		data["Choices"] = choices
	})
	if !ok {
		s.errorPage(w, r, http.StatusNotFound, "not_found")
		return
	}
	data["V"], data["Single"] = v, s.svc.Remote().SingleInbound()
	title := "New customer"
	if cid != 0 {
		title = "Edit customer"
	}
	s.render(w, r, status, "customer_form.html", title, data)
}

// fieldOf says which form field an error belongs to.
func fieldOf(code string) string {
	switch code {
	case "invalid_volume", "insufficient_quota":
		return "volume"
	case "invalid_expiry":
		return "expiry"
	case "invalid_identifier", "identity_conflict":
		return "email"
	case "inbound_denied", "inbound_unavailable", "mixed_protocols", "no_inbound", "single_inbound":
		return "inbounds"
	case "password_policy", "admin_password_policy", "wrong_password":
		return "password"
	case "invalid_tag", "tag_conflict":
		return "tag"
	}
	return ""
}

func readCustomerForm(r *http.Request) (*formValues, core.CustomerForm, error) {
	v := &formValues{
		Email: r.PostFormValue("email"), Comment: r.PostFormValue("comment"), Volume: r.PostFormValue("volume"),
		Time: r.PostFormValue("time"), Days: r.PostFormValue("days"), Hours: r.PostFormValue("hours"), UUID: r.PostFormValue("uuid"),
		SubID: r.PostFormValue("sub_id"), Credential: r.PostFormValue("credential"),
		Enable: r.PostFormValue("enable") == "on", FirstUse: r.PostFormValue("first_use") == "on", Inbounds: formInts(r, "inbounds"),
	}
	if v.Time != "keep" && v.Time != "add" {
		v.Time = "new"
	}
	f := core.CustomerForm{Email: v.Email, Comment: strings.TrimSpace(v.Comment), Volume: v.Volume, Enable: v.Enable, FirstUse: v.FirstUse,
		UUID: v.UUID, SubID: v.SubID, Credential: v.Credential, Inbounds: v.Inbounds, Time: v.Time}
	if v.Time != "keep" {
		sec, ok := durationOf(v.Days, v.Hours)
		if !ok {
			return v, f, core.Err("invalid_expiry")
		}
		f.Seconds = sec
	}
	return v, f, nil
}

// durationOf reads the "days" and "hours" fields; an empty field is 0.
func durationOf(days, hours string) (int64, bool) {
	num := func(v string, max int64) (int64, bool) {
		v = strings.TrimSpace(v)
		if v == "" {
			return 0, true
		}
		n, err := strconv.ParseInt(v, 10, 64)
		return n, err == nil && n >= 0 && n <= max
	}
	d, ok1 := num(days, 3650)
	h, ok2 := num(hours, 23)
	return d*86400 + h*3600, ok1 && ok2
}

func (s *Server) customerNew(w http.ResponseWriter, r *http.Request) {
	s.customerFormPage(w, r, http.StatusOK, 0, nil, nil)
}

func (s *Server) customerCreate(w http.ResponseWriter, r *http.Request) {
	v, f, err := readCustomerForm(r)
	if err == nil {
		var id int64
		if id, err = s.svc.CreateCustomer(who(r), f); err == nil {
			s.redirect(w, r, "/customers/"+strconv.FormatInt(id, 10), "customer_created", "")
			return
		}
	}
	s.customerFormPage(w, r, http.StatusBadRequest, 0, v, err)
}

func (s *Server) customerEdit(w http.ResponseWriter, r *http.Request) {
	s.customerFormPage(w, r, http.StatusOK, pathID(r), nil, nil)
}

func (s *Server) customerUpdate(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	v, f, err := readCustomerForm(r)
	if err == nil {
		if err = s.svc.UpdateCustomer(who(r), id, f); err == nil {
			s.redirect(w, r, "/customers/"+strconv.FormatInt(id, 10), "customer_updated", "")
			return
		}
	}
	switch code := core.Code(err); code {
	case "not_found", "plan_expired", "suspension_pending", "remote_missing":
		s.redirect(w, r, "/customers/"+strconv.FormatInt(id, 10), "", code)
		return
	}
	s.customerFormPage(w, r, http.StatusBadRequest, id, v, err)
}

// ----- Actions ----------------------------------------------------------------------------------

func (s *Server) customerDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.DeleteCustomer(who(r), pathID(r)); err != nil {
		s.fail(w, r, err)
		return
	}
	back := s.backPath(r, "/customers")
	if !strings.HasPrefix(back, "/customers") || strings.HasPrefix(back, "/customers/") {
		back = "/customers"
	}
	s.redirect(w, r, back, "customer_deleted", "")
}

func (s *Server) customerReset(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.ResetUsage(who(r), pathID(r)); err != nil {
		s.fail(w, r, err)
		return
	}
	s.redirectBack(w, r, "usage_reset", "")
}

func (s *Server) customerToggle(w http.ResponseWriter, r *http.Request) {
	on := r.PostFormValue("on") == "1"
	if err := s.svc.SetEnabled(who(r), pathID(r), on); err != nil {
		s.fail(w, r, err)
		return
	}
	s.redirectBack(w, r, "customer_updated", "")
}

// ----- Bulk changes -------------------------------------------------------------------------------

var bulkLabels = map[string]string{"add": "Add", "remove": "Remove", "move": "Move to", "enable": "Turn on", "disable": "Turn off", "time": "Add time:", "data": "Add data:"}

func (s *Server) bulkPage(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	s.bulk(w, r, "choose", http.StatusOK, "")
}

// bulkSeconds reads the "add time" fields of the bulk page.
func bulkSeconds(r *http.Request) int64 {
	sec, _ := durationOf(r.Form.Get("days"), r.Form.Get("hours"))
	return sec
}

// bulkExtra is the time or data the bulk page adds.
func bulkExtra(r *http.Request) core.BulkExtra {
	b, _ := core.Volume(r.Form.Get("gb"))
	return core.BulkExtra{Seconds: bulkSeconds(r), Bytes: b}
}

func (s *Server) bulkStep(w http.ResponseWriter, r *http.Request) {
	stage := r.PostFormValue("stage")
	if stage == "apply" {
		ids := s.bulkTargets(r)
		action := r.PostFormValue("action")
		picked := formInts(r, "pick")
		var err error
		if len(ids) == 0 {
			err = core.Err("bulk_none")
		} else {
			var plan []*store.JobItem
			plan, err = s.svc.PlanBulk(who(r), ids, action, picked, bulkExtra(r))
			if err == nil {
				summary := bulkLabels[action]
				switch action {
				case "add", "remove", "move":
					var names []string
					for _, id := range picked {
						names = append(names, s.svc.Live.InboundName(id))
					}
					summary += " " + strings.Join(names, ", ")
				case "time":
					summary += " " + core.DurationText(bulkSeconds(r))
				case "data":
					summary += " " + core.GBText(bulkExtra(r).Bytes) + " GB"
				}
				var job string
				if job, err = s.svc.StartBulk(who(r), action, plan, summary); err == nil {
					s.redirect(w, r, "/jobs/"+job, "", "")
					return
				}
			}
		}
		s.bulk(w, r, "choose", http.StatusBadRequest, core.Code(err))
		return
	}
	s.bulk(w, r, stage, http.StatusOK, "")
}

// bulkTargets is the customers to change. On the bulk page that is exactly
// the ticked ones; coming from the customer list it is the ticked ones there,
// or everyone matching the list filters.
func (s *Server) bulkTargets(r *http.Request) []int64 {
	var ids []int64
	for _, v := range r.Form["ids"] {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			ids = append(ids, n)
		}
	}
	if len(ids) > 0 || r.Form.Get("picking") == "1" {
		return ids
	}
	f := filterFrom(r.Form.Get)
	s.st.Read(func(d *store.Data) {
		for _, row := range customers(d, s.svc.Live, userOf(r), f, time.Now().Unix()) {
			ids = append(ids, row.ID)
		}
	})
	return ids
}

func (s *Server) bulk(w http.ResponseWriter, r *http.Request, stage string, status int, errKey string) {
	u := userOf(r)
	ids := s.bulkTargets(r)
	action := r.Form.Get("action")
	if bulkLabels[action] == "" {
		action = "add"
	}
	picked := formInts(r, "pick")
	f := filterFrom(r.Form.Get)
	days, hours := r.Form.Get("days"), r.Form.Get("hours")
	if days == "" && hours == "" {
		days = "30"
	}
	gbValue := r.Form.Get("gb")
	if gbValue == "" {
		gbValue = "10"
	}
	data := map[string]any{"Count": len(ids), "Action": action, "Picked": picked, "Filter": f, "PageError": errKey, "Days": days, "Hours": hours, "GB": gbValue}
	supported := map[string]bool{}
	for _, p := range s.svc.Remote().Protocols() {
		supported[p] = true
	}
	now := time.Now().Unix()
	s.st.Read(func(d *store.Data) {
		var choices []store.Inbound
		for _, ib := range s.visibleInbounds(d.User(u.ID)) {
			if supported[ib.Protocol] {
				choices = append(choices, ib)
			}
		}
		data["Choices"] = choices
		// Everyone the person may change (matching the list filters they came
		// with), with the chosen ones ticked.
		rows := customers(d, s.svc.Live, u, f, now)
		listed := map[int64]bool{}
		for _, row := range rows {
			listed[row.ID] = true
		}
		for _, id := range ids {
			if c := d.Customer(id); c != nil && !listed[id] && (u.IsAdmin() || c.OwnerID == u.ID) {
				rows = append(rows, rowOf(d, s.svc.Live, c, now))
				listed[id] = true
			}
		}
		chosen := map[int64]bool{}
		for _, id := range ids {
			chosen[id] = true
		}
		data["Rows"], data["Chosen"] = rows, chosen
	})
	if stage == "preview" && len(ids) == 0 {
		data["PageError"] = "bulk_none"
	} else if stage == "preview" {
		plan, err := s.svc.PlanBulk(who(r), ids, action, picked, bulkExtra(r))
		if err != nil {
			data["PageError"] = core.Code(err)
		} else {
			changes, skips := 0, map[string]int{}
			for _, it := range plan {
				if it.State == "waiting" {
					changes++
				} else {
					skips[it.Reason]++
				}
			}
			names := map[int]string{}
			for _, ib := range s.svc.Live.Inbounds() {
				names[ib.ID] = ib.Name
			}
			ends, was := map[int64]string{}, map[int64]string{}
			limits, newLimits := map[int64]string{}, map[int64]string{}
			if action == "data" {
				for _, it := range plan {
					if rec := s.svc.Live.Client(it.Email); rec != nil {
						l := xui.Num(rec.Raw["totalGB"])
						limits[it.CustomerID] = core.GBText(l) + " GB"
						newLimits[it.CustomerID] = core.GBText(l+it.AddBytes) + " GB"
					}
				}
			}
			data["Limits"], data["NewLimits"] = limits, newLimits
			if action == "time" {
				for _, it := range plan {
					if rec := s.svc.Live.Client(it.Email); rec != nil {
						ends[it.CustomerID] = expiryAfterAdd(rec.Expiry, it.AddSeconds, now)
						was[it.CustomerID] = core.ExpiryText(rec.Expiry)
					}
				}
			}
			data["Was"] = was
			if action == "data" {
				data["Costs"] = s.bulkCosts(plan)
			}
			data["Plan"], data["Changes"], data["Skips"], data["Names"], data["Ends"] = plan, changes, skips, names, ends
		}
	}
	s.render(w, r, status, "bulk.html", "Change many customers", data)
}

// BulkCost is what an "add data" bulk change takes from one reseller's plan.
type BulkCost struct {
	Owner       string
	Need, Left  int64
	Short, Free bool
}

func (s *Server) bulkCosts(plan []*store.JobItem) []BulkCost {
	need := map[string]int64{}
	var order []string
	for _, it := range plan {
		if it.State != "waiting" {
			continue
		}
		if _, ok := need[it.Owner]; !ok {
			order = append(order, it.Owner)
		}
		need[it.Owner] += it.AddBytes
	}
	var out []BulkCost
	s.st.Read(func(d *store.Data) {
		for _, name := range order {
			c := BulkCost{Owner: name, Need: need[name]}
			if u := d.UserByName(name); u != nil && u.IsAdmin() {
				c.Free = true
			} else if u != nil && u.Plan != nil {
				c.Left = u.Plan.Left()
				c.Short = c.Need > c.Left
			}
			out = append(out, c)
		}
	})
	return out
}

// expiryAfterAdd shows the end of service after adding time (for the preview).
func expiryAfterAdd(expiry, sec, now int64) string {
	switch {
	case expiry < 0:
		return core.ExpiryText(expiry - sec*1000)
	case expiry > now*1000:
		return core.ExpiryText(expiry + sec*1000)
	}
	return core.ExpiryText((now + sec) * 1000)
}

func (s *Server) jobPage(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	var job *store.Job
	s.st.Read(func(d *store.Data) {
		if j := d.Job(r.PathValue("id")); j != nil && (u.IsAdmin() || j.ActorID == u.ID) {
			copy := *j
			copy.Items = nil
			for _, it := range j.Items {
				item := *it
				copy.Items = append(copy.Items, &item)
			}
			job = &copy
		}
	})
	if job == nil {
		s.errorPage(w, r, http.StatusNotFound, "not_found")
		return
	}
	names := map[int]string{}
	for _, ib := range s.svc.Live.Inbounds() {
		names[ib.ID] = ib.Name
	}
	s.render(w, r, http.StatusOK, "job.html", "Bulk change", map[string]any{"Job": job, "Names": names,
		"Done": job.Count("done"), "Skipped": job.Count("skipped"), "Failed": job.Count("failed"), "Waiting": job.Count("waiting")})
}
