package web

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"relay/core"
	"relay/store"
	"relay/xui"
)

const pageSize = 25

// ----- List -----------------------------------------------------------------------------

func (s *Server) customerList(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	f := filterFrom(r.URL.Query().Get)
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	now := time.Now().Unix()
	data := map[string]any{"Filter": f}
	s.st.Read(func(d *store.Data) {
		rows := customers(d, u, f, now)
		data["Total"] = len(rows)
		from := (page - 1) * pageSize
		if from > len(rows) {
			from = len(rows)
		}
		to := min(from+pageSize, len(rows))
		data["Rows"] = rows[from:to]
		data["HasNext"] = to < len(rows)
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
		data["Inbounds"] = visibleInbounds(d, u)
		if me := d.User(u.ID); me != nil && !me.IsAdmin() {
			data["CanSell"] = me.Plan.Active(now)
		} else {
			data["CanSell"] = true
		}
	})
	data["Page"] = page
	data["Query"] = func(changes ...string) string { return listQuery(f, page, changes...) }
	data["Views"] = [][2]string{{"", "All"}, {"active", "Active"}, {"expiring", "Expiring"}, {"expired", "Expired"},
		{"out_of_data", "Out of data"}, {"disabled", "Off"}, {"online", "Online"}, {"attention", "Needs attention"}}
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

func visibleInbounds(d *store.Data, u *store.User) []store.Inbound {
	var out []store.Inbound
	for _, ib := range d.Inbounds {
		if u.IsAdmin() || containsInt(u.Inbounds, ib.ID) {
			out = append(out, *ib)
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
	found := false
	s.st.Read(func(d *store.Data) {
		c := d.Customer(id)
		if c == nil || (!u.IsAdmin() && c.OwnerID != u.ID) {
			return
		}
		found = true
		row := rowOf(d, c, now)
		data["C"] = row
		var places []store.Inbound
		for _, iid := range c.Inbound {
			if ib := d.Inbound(iid); ib != nil {
				places = append(places, *ib)
			}
		}
		data["Places"] = places
		if c.Pending != nil {
			p := *c.Pending
			data["Pending"] = &p
		}
		if c.Issue != "" {
			data["Diff"] = core.RemoteDiff(d, c)
		}
		if u.IsAdmin() && core.UndoAvailable(c, now) {
			undo := *c.Undo
			data["Undo"] = &undo
		}
		owner := d.User(c.OwnerID)
		data["Writable"] = owner != nil && (owner.IsAdmin() || owner.Plan.Active(now)) && !owner.Suspended
		var feed []EventRow
		all, _ := events(d, u, "", 0, 0, 400)
		for _, e := range all {
			if e.Link == "/customers/"+strconv.FormatInt(id, 10) && len(feed) < 8 {
				feed = append(feed, e)
			}
		}
		data["Feed"] = feed
		if !row.AdminOwned && owner != nil && owner.Plan != nil {
			expired := row.Expiry > 0 && row.Expiry <= now*1000
			if !expired && c.Seen > 0 {
				data["Refund"] = core.Refund(c.Limit, 0, c.Used, c.Paid)
			}
			data["Expired"] = expired
		}
	})
	if !found {
		s.errorPage(w, r, http.StatusNotFound, "not_found")
		return
	}
	s.render(w, r, http.StatusOK, "customer_detail.html", data["C"].(CustomerRow).Email, data)
}

func (s *Server) customerLinks(w http.ResponseWriter, r *http.Request) {
	c, links, err := s.svc.CustomerLinks(userOf(r).ID, pathID(r))
	if c == nil {
		s.fail(w, r, err)
		return
	}
	data := map[string]any{"Links": links}
	if err != nil {
		data["PageError"] = core.Code(err)
	}
	s.st.Read(func(d *store.Data) {
		data["C"] = rowOf(d, c, time.Now().Unix())
	})
	s.render(w, r, http.StatusOK, "links.html", c.Email+" links", data)
}

// ----- Create and edit -----------------------------------------------------------------------

// formValues are the customer form fields as typed (kept when the form is shown again).
type formValues struct {
	Email, Comment, Volume, Expiry, Days, UUID, SubID, Credential string
	Enable, FirstUse                                              bool
	Inbounds                                                      []int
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
		var c *store.Customer
		if cid != 0 {
			c = d.Customer(cid)
			if c == nil || (!u.IsAdmin() && c.OwnerID != u.ID) {
				ok = false
				return
			}
			owner = d.User(c.OwnerID)
			row := rowOf(d, c, now)
			data["C"] = row
		}
		if owner == nil {
			ok = false
			return
		}
		adminOwned := owner.IsAdmin()
		data["AdminOwned"] = adminOwned
		if !adminOwned && owner.Plan != nil {
			data["Left"] = owner.Plan.Left()
			data["PlanEnds"] = owner.Plan.Expires
		}
		if v == nil {
			v = &formValues{Enable: true, Volume: "", Days: "30", Expiry: localInput(now + 30*86400)}
			if c != nil {
				exp := c.Expiry
				if exp == 0 {
					exp = store.Int(c.Client, "expiryTime")
				}
				v.Volume = core.GBText(c.Limit)
				v.Comment = store.Str(c.Client, "comment")
				v.Enable = store.Bool(c.Client, "enable", true)
				v.Inbounds = c.Inbound
				if exp < 0 {
					v.FirstUse, v.Days = true, strconv.FormatInt(-exp/86400000, 10)
				} else if exp > 0 {
					v.Expiry = localInput(exp / 1000)
				}
			}
		}
		var choices []store.Inbound
		supported := map[string]bool{}
		for _, p := range s.svc.Remote().Protocols() {
			supported[p] = true
		}
		for _, ib := range d.Inbounds {
			mine := adminOwned || containsInt(owner.Inbounds, ib.ID) || containsInt(v.Inbounds, ib.ID)
			if mine && supported[ib.Protocol] && (ib.Enabled || containsInt(v.Inbounds, ib.ID)) {
				choices = append(choices, *ib)
			}
		}
		data["Choices"] = choices
	})
	if !ok {
		s.errorPage(w, r, http.StatusNotFound, "not_found")
		return
	}
	data["V"] = v
	data["Single"] = s.svc.Remote().SingleInbound()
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
	case "invalid_expiry", "use_fixed_expiry":
		return "expiry"
	case "invalid_identifier":
		return "email"
	case "identity_conflict":
		return "email"
	case "inbound_denied", "inbound_unavailable", "mixed_protocols", "no_inbound", "single_inbound":
		return "inbounds"
	case "password_policy", "wrong_password":
		return "password"
	case "invalid_tag", "tag_conflict":
		return "tag"
	}
	return ""
}

func readCustomerForm(r *http.Request) (*formValues, core.CustomerForm, error) {
	v := &formValues{
		Email: r.PostFormValue("email"), Comment: r.PostFormValue("comment"), Volume: r.PostFormValue("volume"),
		Expiry: r.PostFormValue("expiry"), Days: r.PostFormValue("days"), UUID: r.PostFormValue("uuid"),
		SubID: r.PostFormValue("sub_id"), Credential: r.PostFormValue("credential"),
		Enable: r.PostFormValue("enable") == "on", FirstUse: r.PostFormValue("first_use") == "on", Inbounds: formInts(r, "inbounds"),
	}
	f := core.CustomerForm{Email: v.Email, Comment: strings.TrimSpace(v.Comment), Volume: v.Volume, Enable: v.Enable, FirstUse: v.FirstUse,
		UUID: v.UUID, SubID: v.SubID, Credential: v.Credential, Inbounds: v.Inbounds}
	if v.FirstUse {
		days, err := strconv.Atoi(strings.TrimSpace(v.Days))
		if err != nil {
			return v, f, core.Err("invalid_expiry")
		}
		f.Days = days
	} else {
		at, ok := parseLocal(v.Expiry)
		if !ok {
			return v, f, core.Err("invalid_expiry")
		}
		f.Expiry = at * 1000
	}
	return v, f, nil
}

func (s *Server) customerNew(w http.ResponseWriter, r *http.Request) {
	s.customerFormPage(w, r, http.StatusOK, 0, nil, nil)
}

func (s *Server) customerCreate(w http.ResponseWriter, r *http.Request) {
	v, f, err := readCustomerForm(r)
	if err == nil {
		var id int64
		var result string
		id, result, err = s.svc.CreateCustomer(userOf(r).ID, f)
		if err == nil {
			msg := "customer_created"
			if result == core.Waiting {
				msg = "customer_waiting"
			}
			s.redirect(w, r, "/customers/"+strconv.FormatInt(id, 10), msg, "")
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
		// An unchanged date is kept exactly, even if it is already in the past.
		s.st.Read(func(d *store.Data) {
			if c := d.Customer(id); c != nil && !f.FirstUse {
				exp := c.Expiry
				if exp == 0 {
					exp = store.Int(c.Client, "expiryTime")
				}
				if exp > 0 && v.Expiry == localInput(exp/1000) {
					f.Expiry = exp
				}
			}
		})
		var result string
		result, err = s.svc.UpdateCustomer(userOf(r).ID, id, f)
		if err == nil {
			msg := "customer_updated"
			if result == core.Waiting {
				msg = "customer_waiting"
			}
			s.redirect(w, r, "/customers/"+strconv.FormatInt(id, 10), msg, "")
			return
		}
	}
	code := core.Code(err)
	if code == "not_found" || code == "reconcile_required" || code == "remote_changed" || code == "plan_expired" {
		s.redirect(w, r, "/customers/"+strconv.FormatInt(id, 10), "", code)
		return
	}
	if code == "remote_changed_taken" {
		v = nil // show the values Relay just took from 3X-UI
	}
	s.customerFormPage(w, r, http.StatusBadRequest, id, v, err)
}

// ----- Actions ----------------------------------------------------------------------------------

func (s *Server) customerDelete(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	result, err := s.svc.DeleteCustomer(userOf(r).ID, id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if result == core.Waiting {
		s.redirect(w, r, "/customers/"+strconv.FormatInt(id, 10), "customer_waiting", "")
		return
	}
	back := s.backPath(r, "/customers")
	if strings.HasPrefix(back, "/customers/") || !strings.HasPrefix(back, "/customers") && back != "/attention" {
		back = "/customers"
	}
	s.redirect(w, r, back, "customer_deleted", "")
}

func (s *Server) customerAccept(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.AcceptRemote(userOf(r).ID, pathID(r)); err != nil {
		s.fail(w, r, err)
		return
	}
	s.redirectBack(w, r, "accepted", "")
}

func (s *Server) customerUndo(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.UndoRemote(userOf(r).ID, pathID(r)); err != nil {
		s.fail(w, r, err)
		return
	}
	s.redirectBack(w, r, "undone", "")
}

func (s *Server) customerCheck(w http.ResponseWriter, r *http.Request) {
	s.checkPending(w, r, false)
}

func (s *Server) customerDone(w http.ResponseWriter, r *http.Request) {
	s.checkPending(w, r, true)
}

func (s *Server) checkPending(w http.ResponseWriter, r *http.Request, force bool) {
	done, err := s.svc.CheckPending(userOf(r).ID, pathID(r), force)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !done {
		s.redirectBack(w, r, "still_waiting", "")
		return
	}
	s.redirectBack(w, r, "marked_done", "")
}

func (s *Server) customerCancel(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.CancelPending(userOf(r).ID, pathID(r)); err != nil {
		s.fail(w, r, err)
		return
	}
	s.redirectBack(w, r, "change_cancelled", "")
}

// ----- Bulk changes -------------------------------------------------------------------------------

var bulkLabels = map[string]string{"add": "Add", "remove": "Remove", "move": "Move to", "enable": "Turn on", "disable": "Turn off"}

func (s *Server) bulkPage(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	s.bulk(w, r, "choose", http.StatusOK, "")
}

func (s *Server) bulkStep(w http.ResponseWriter, r *http.Request) {
	stage := r.PostFormValue("stage")
	if stage == "apply" {
		u := userOf(r)
		ids := s.bulkTargets(r)
		action := r.PostFormValue("action")
		picked := formInts(r, "pick")
		plan, err := s.svc.PlanBulk(u.ID, ids, action, picked)
		if err == nil {
			summary := bulkLabels[action]
			if action == "add" || action == "remove" || action == "move" {
				var names []string
				s.st.Read(func(d *store.Data) {
					for _, id := range picked {
						if ib := d.Inbound(id); ib != nil {
							names = append(names, ib.Name)
						}
					}
				})
				summary += " " + strings.Join(names, ", ")
			}
			var job string
			if job, err = s.svc.StartBulk(u.ID, action, picked, plan, summary); err == nil {
				s.redirect(w, r, "/jobs/"+job, "", "")
				return
			}
		}
		s.bulk(w, r, "choose", http.StatusBadRequest, core.Code(err))
		return
	}
	s.bulk(w, r, stage, http.StatusOK, "")
}

// bulkTargets is the ticked customers, or everyone matching the list filters.
func (s *Server) bulkTargets(r *http.Request) []int64 {
	var ids []int64
	for _, v := range r.Form["ids"] {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			ids = append(ids, n)
		}
	}
	if len(ids) > 0 {
		return ids
	}
	f := filterFrom(r.Form.Get)
	s.st.Read(func(d *store.Data) {
		for _, row := range customers(d, userOf(r), f, time.Now().Unix()) {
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
	data := map[string]any{"Count": len(ids), "Action": action, "Picked": picked, "Filter": f, "Explicit": r.Form["ids"], "PageError": errKey, "Labels": bulkLabels}
	s.st.Read(func(d *store.Data) {
		var choices []store.Inbound
		supported := map[string]bool{}
		for _, p := range s.svc.Remote().Protocols() {
			supported[p] = true
		}
		for _, ib := range visibleInbounds(d, u) {
			if supported[ib.Protocol] {
				choices = append(choices, ib)
			}
		}
		data["Choices"] = choices
		var sample []string
		for _, id := range ids {
			if c := d.Customer(id); c != nil && len(sample) < 8 {
				sample = append(sample, c.Email)
			}
		}
		data["Sample"] = sample
	})
	if stage == "preview" && len(ids) > 0 {
		plan, err := s.svc.PlanBulk(u.ID, ids, action, picked)
		if err != nil {
			data["PageError"] = core.Code(err)
		} else {
			changes := 0
			skips := map[string]int{}
			for _, it := range plan {
				if it.State == "waiting" {
					changes++
				} else {
					skips[it.Reason]++
				}
			}
			data["Plan"], data["Changes"], data["Skips"] = plan, changes, skips
			names := map[int]string{}
			s.st.Read(func(d *store.Data) {
				for _, ib := range d.Inbounds {
					names[ib.ID] = ib.Name
				}
			})
			data["Names"] = names
		}
	}
	s.render(w, r, status, "bulk.html", "Change many customers", data)
}

func (s *Server) jobPage(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	var job *store.Job
	names := map[int]string{}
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
		for _, ib := range d.Inbounds {
			names[ib.ID] = ib.Name
		}
	})
	if job == nil {
		s.errorPage(w, r, http.StatusNotFound, "not_found")
		return
	}
	s.render(w, r, http.StatusOK, "job.html", "Bulk change", map[string]any{"Job": job, "Names": names,
		"Done": job.Count("done"), "Skipped": job.Count("skipped"), "Failed": job.Count("failed"), "Waiting": job.Count("waiting")})
}
