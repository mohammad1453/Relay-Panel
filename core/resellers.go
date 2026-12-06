package core

import (
	"fmt"
	"strconv"
	"strings"

	"relay/store"
	"relay/xui"
)

// ----- Accounts ------------------------------------------------------------------------

// Bootstrap creates the admin account when there is none.
func (s *Service) Bootstrap(username, password string) error {
	name, err := Identifier(username)
	if err != nil {
		return err
	}
	hash, err := HashAdminPassword(password)
	if err != nil {
		return err
	}
	return s.Store.Update(func(d *store.Data) error {
		if d.Admin() != nil {
			return Err("admin_exists")
		}
		d.Users = append(d.Users, &store.User{ID: d.NewID(), Username: name, PasswordHash: hash, Role: "admin", Created: s.now()})
		return nil
	})
}

// Login checks a username and password and logs the attempt. It returns the user ID, or 0.
func (s *Service) Login(username, password, ip string) int64 {
	username = strings.ToLower(strings.TrimSpace(username))
	var hash string
	var id int64
	s.Store.Read(func(d *store.Data) {
		if u := d.UserByName(username); u != nil && !u.Suspended {
			hash, id = u.PasswordHash, u.ID
		}
	})
	ok := hash != "" && CheckPassword(hash, password)
	if hash == "" {
		CheckPassword(dummyHash, password) // same time as a real check
	}
	if !ok {
		s.Store.Read(func(d *store.Data) {
			e := logged{Kind: "login_failed", IP: ip, Actor: limitText(username, 64), Result: "failed",
				Text: fmt.Sprintf("failed sign-in as **%s**", limitText(username, 64))}
			if u := d.UserByName(username); u != nil {
				e.OwnerID = ownerOf(u)
				if u.Suspended {
					e.Reason = "account suspended"
				} else {
					e.Reason = "wrong password"
				}
			} else {
				e.Reason = "no such user"
			}
			s.record(d, nil, e)
		})
		return 0
	}
	who := Who{ID: id, IP: ip}
	s.Store.Update(func(d *store.Data) error {
		if u := d.User(id); u != nil {
			u.LastLogin = s.now()
			s.record(d, &who, logged{Kind: "login", OwnerID: ownerOf(u), Text: "signed in"})
		}
		return nil
	})
	return id
}

// Logout logs a sign-out.
func (s *Service) Logout(who Who) {
	s.Store.Read(func(d *store.Data) {
		if u := d.User(who.ID); u != nil {
			s.record(d, &who, logged{Kind: "logout", OwnerID: ownerOf(u), Text: "signed out"})
		}
	})
}

// ChangePassword sets a user's own new password.
func (s *Service) ChangePassword(who Who, current, next string) error {
	var hash string
	admin := false
	s.Store.Read(func(d *store.Data) {
		if u := d.User(who.ID); u != nil {
			hash, admin = u.PasswordHash, u.IsAdmin()
		}
	})
	if !CheckPassword(hash, current) {
		return Err("wrong_password")
	}
	check := HashPassword
	if admin {
		check = HashAdminPassword
	}
	newHash, err := check(next)
	if err != nil {
		return err
	}
	return s.Store.Update(func(d *store.Data) error {
		u := d.User(who.ID)
		if u == nil {
			return ErrStatus("not_found", 404)
		}
		u.PasswordHash, u.MustChange = newHash, false
		s.record(d, &who, logged{Kind: "password_change", OwnerID: ownerOf(u), Text: "changed their password"})
		return nil
	})
}

// ResetPassword sets a new password from the server console (forgotten password).
func (s *Service) ResetPassword(username, password string) error {
	return s.Store.Update(func(d *store.Data) error {
		u := d.UserByName(strings.ToLower(username))
		if u == nil {
			return Err("not_found")
		}
		check := HashPassword
		if u.IsAdmin() {
			check = HashAdminPassword
		}
		hash, err := check(password)
		if err != nil {
			return err
		}
		u.PasswordHash, u.MustChange, u.Suspended = hash, u.IsAdmin(), false
		s.record(d, nil, logged{Kind: "password_reset", OwnerID: ownerOf(u), Text: fmt.Sprintf("the password of **%s** was reset from the server console", u.Username)})
		return nil
	})
}

// ----- Resellers ---------------------------------------------------------------------------

// ResellerForm is the reseller form on the admin's pages.
type ResellerForm struct {
	Username  string
	Password  string
	Tag       string
	Notes     string
	Suspended bool
	Volume    string // GB, new resellers only
	Expires   int64  // unix seconds, new resellers only
	Inbounds  []int
}

// CreateReseller adds a reseller with a first plan.
func (s *Service) CreateReseller(who Who, f ResellerForm) (int64, error) {
	name, err := Identifier(f.Username)
	if err != nil {
		return 0, err
	}
	tag, err := Identifier(f.Tag)
	if err != nil || strings.EqualFold(tag, AdminGroup) {
		return 0, Err("invalid_tag")
	}
	size, err := Volume(f.Volume)
	if err != nil {
		return 0, err
	}
	if f.Expires <= s.now() {
		return 0, Err("invalid_expiry")
	}
	if len(f.Inbounds) == 0 {
		return 0, Err("no_inbound")
	}
	hash, err := HashPassword(f.Password)
	if err != nil {
		return 0, err
	}
	var id int64
	err = s.Store.Update(func(d *store.Data) error {
		if _, err := adminOK(d, who.ID); err != nil {
			return err
		}
		for _, u := range d.Users {
			if u.Username == name {
				return Err("identity_conflict")
			}
			if u.Tag == tag {
				return Err("tag_conflict")
			}
		}
		ids := sortedUnique(f.Inbounds)
		u := &store.User{ID: d.NewID(), Username: name, PasswordHash: hash, Role: "reseller", Tag: tag,
			Notes: limitText(f.Notes, 2000), Created: s.now(), Inbounds: ids,
			Plan: &store.Plan{Size: size, Started: s.now(), Expires: f.Expires}}
		d.Users = append(d.Users, u)
		id = u.ID
		s.record(d, &who, logged{Kind: "reseller_create", OwnerID: id, Left: left(u),
			Changes: [][3]string{{"Plan", "", GBText(size) + " GB until " + dateText(f.Expires)}, {"Inbounds", "", s.inboundNames(ids)}, {"Group tag", "", tag}},
			Text:    fmt.Sprintf("added reseller **%s** with %s GB until %s", name, GBText(size), dateText(f.Expires))})
		return nil
	})
	return id, err
}

// SetSuspended suspends a reseller or lifts the suspension (the switch in
// the resellers list); everything else stays as it is.
func (s *Service) SetSuspended(who Who, uid int64, suspended bool) error {
	var f ResellerForm
	found := false
	s.Store.Read(func(d *store.Data) {
		if u := d.User(uid); u != nil && u.Role == "reseller" {
			f = ResellerForm{Username: u.Username, Notes: u.Notes, Inbounds: u.Inbounds, Suspended: suspended}
			found = true
		}
	})
	if !found {
		return ErrStatus("not_found", 404)
	}
	return s.UpdateReseller(who, uid, f)
}

// UpdateReseller saves the reseller form. Suspending turns the reseller's
// customers off in 3X-UI at the next refresh; lifting it turns them back on.
func (s *Service) UpdateReseller(who Who, uid int64, f ResellerForm) error {
	name, err := Identifier(f.Username)
	if err != nil {
		return err
	}
	var hash string
	if f.Password != "" {
		if hash, err = HashPassword(f.Password); err != nil {
			return err
		}
	}
	return s.Store.Update(func(d *store.Data) error {
		if _, err := adminOK(d, who.ID); err != nil {
			return err
		}
		u := d.User(uid)
		if u == nil || u.Role != "reseller" {
			return ErrStatus("not_found", 404)
		}
		if other := d.UserByName(name); other != nil && other.ID != uid {
			return Err("identity_conflict")
		}
		ids := sortedUnique(f.Inbounds)
		var changes [][3]string
		add := func(field, a, b string) {
			if a != b {
				changes = append(changes, [3]string{field, a, b})
			}
		}
		add("Username", u.Username, name)
		add("Inbounds", s.inboundNames(u.Inbounds), s.inboundNames(ids))
		add("Suspended", yesNo(u.Suspended), yesNo(f.Suspended))
		add("Notes", u.Notes, limitText(f.Notes, 2000))
		if hash != "" {
			changes = append(changes, [3]string{"Password", "", "changed"})
		}
		kind := "reseller_update"
		switch {
		case f.Suspended && !u.Suspended:
			kind = "reseller_suspend"
		case !f.Suspended && u.Suspended:
			kind = "reseller_unsuspend"
		}
		u.Username, u.Notes, u.Suspended, u.Inbounds = name, limitText(f.Notes, 2000), f.Suspended, ids
		if hash != "" {
			u.PasswordHash = hash
		}
		text := fmt.Sprintf("updated reseller **%s**", name)
		if kind == "reseller_suspend" {
			text = fmt.Sprintf("suspended reseller **%s** (their customers are turned off)", name)
		} else if kind == "reseller_unsuspend" {
			text = fmt.Sprintf("lifted the suspension of reseller **%s**", name)
		}
		if len(changes) > 0 {
			s.record(d, &who, logged{Kind: kind, OwnerID: uid, Changes: changes, Text: text})
		}
		return nil
	})
}

func yesNo(b bool) string {
	if b {
		return "Yes"
	}
	return "No"
}

// RenewPlan starts a new plan for a reseller: new size and end date, nothing sold yet.
func (s *Service) RenewPlan(who Who, uid int64, volume string, expires int64) error {
	size, err := Volume(volume)
	if err != nil {
		return err
	}
	if expires <= s.now() {
		return Err("invalid_expiry")
	}
	return s.Store.Update(func(d *store.Data) error {
		if _, err := adminOK(d, who.ID); err != nil {
			return err
		}
		u := d.User(uid)
		if u == nil || u.Role != "reseller" {
			return ErrStatus("not_found", 404)
		}
		before := planText(u.Plan)
		held := int64(0)
		if u.Plan != nil {
			held = u.Plan.Held // a change being sent right now keeps its hold
		}
		u.Plan = &store.Plan{Size: size, Held: held, Started: s.now(), Expires: expires}
		s.record(d, &who, logged{Kind: "plan_new", OwnerID: uid, Left: left(u), Changes: [][3]string{{"Plan", before, planText(u.Plan)}},
			Text: fmt.Sprintf("started a new plan for **%s**: %s GB until %s", u.Username, GBText(size), dateText(expires))})
		return nil
	})
}

// AdjustPlan changes the size or end date of the current plan.
func (s *Service) AdjustPlan(who Who, uid int64, volume string, expires int64) error {
	size, err := Volume(volume)
	if err != nil {
		return err
	}
	if expires <= s.now() {
		return Err("invalid_expiry")
	}
	return s.Store.Update(func(d *store.Data) error {
		if _, err := adminOK(d, who.ID); err != nil {
			return err
		}
		u := d.User(uid)
		if u == nil || u.Role != "reseller" || u.Plan == nil {
			return ErrStatus("not_found", 404)
		}
		if size < u.Plan.Sold+u.Plan.Held {
			return Err("plan_below_sold")
		}
		before := planText(u.Plan)
		u.Plan.Size, u.Plan.Expires = size, expires
		s.record(d, &who, logged{Kind: "plan_change", OwnerID: uid, Left: left(u), Changes: [][3]string{{"Plan", before, planText(u.Plan)}},
			Text: fmt.Sprintf("changed the plan of **%s**: %s GB until %s", u.Username, GBText(size), dateText(expires))})
		return nil
	})
}

func planText(p *store.Plan) string {
	if p == nil {
		return "none"
	}
	return fmt.Sprintf("%s GB until %s (%s sold)", GBText(p.Size), dateText(p.Expires), GBText(p.Sold))
}

// DeleteReseller deletes a reseller and all of their customers (in 3X-UI too).
// No data is returned anywhere: the plan goes away with the reseller.
// It returns how many customers could not be deleted; then the reseller is kept.
func (s *Service) DeleteReseller(who Who, uid int64) (int, error) {
	var emails []string
	err := s.Store.Update(func(d *store.Data) error {
		if _, err := adminOK(d, who.ID); err != nil {
			return err
		}
		u := d.User(uid)
		if u == nil || u.Role != "reseller" {
			return ErrStatus("not_found", 404)
		}
		for _, c := range d.Customers {
			if c.OwnerID == uid {
				emails = append(emails, c.Email)
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	remote := s.Remote()
	failed := 0
	for _, email := range emails {
		rec, err := remote.Client(email)
		if err != nil {
			return len(emails), err
		}
		if rec == nil {
			continue
		}
		if err := remote.Delete(email); err != nil {
			if after, rerr := remote.Client(email); rerr != nil || after != nil {
				failed++
			}
		}
	}
	if failed > 0 {
		return failed, nil
	}
	return 0, s.Store.Update(func(d *store.Data) error {
		u := d.User(uid)
		if u == nil {
			return nil
		}
		for _, c := range append([]*store.Customer(nil), d.Customers...) {
			if c.OwnerID == uid {
				d.RemoveCustomer(c.ID)
				s.Live.put(c.Email, nil)
				s.noteSeen(c.Email, nil)
			}
		}
		users := d.Users[:0]
		for _, x := range d.Users {
			if x.ID != uid {
				users = append(users, x)
			}
		}
		d.Users = users
		for _, r := range d.Requests {
			if r.UserID == uid && r.Status == "pending" {
				r.Status = "declined"
			}
		}
		s.record(d, &who, logged{Kind: "reseller_delete", Owner: u.Username,
			Text: fmt.Sprintf("deleted reseller **%s** and their %d customers (no data went anywhere)", u.Username, len(emails))})
		return nil
	})
}

func resellerLink(id int64) string { return "/resellers/" + strconv.FormatInt(id, 10) }

// ----- Requests for more data -------------------------------------------------------------

// CreateRequest is a reseller asking for more data (and maybe more days).
func (s *Service) CreateRequest(who Who, volume string, days int, note string) error {
	amount, err := Volume(volume)
	if err != nil {
		return err
	}
	if days < 0 || days > 3650 {
		return Err("invalid_days")
	}
	return s.Store.Update(func(d *store.Data) error {
		actor, err := actorOK(d, who.ID)
		if err != nil {
			return err
		}
		if actor.Role != "reseller" {
			return ErrStatus("forbidden", 403)
		}
		for _, r := range d.Requests {
			if r.UserID == actor.ID && r.Status == "pending" {
				return ErrStatus("request_pending", 409)
			}
		}
		r := &store.Request{ID: d.NewID(), UserID: actor.ID, Volume: amount, Days: days, Note: limitText(note, 500), Status: "pending", Created: s.now()}
		d.Requests = append(d.Requests, r)
		text := fmt.Sprintf("asked for %s GB more", GBText(amount))
		if days > 0 {
			text += fmt.Sprintf(" and %d more days", days)
		}
		if r.Note != "" {
			text += ": “" + r.Note + "”"
		}
		s.record(d, &who, logged{Kind: "request_new", OwnerID: actor.ID, Left: left(actor), Text: text})
		return nil
	})
}

// DecideRequest approves (tops up the plan, or starts one) or declines a request.
// volume and days, when not empty, replace what the reseller asked for.
func (s *Service) DecideRequest(who Who, rid int64, approve bool, volume, days, answer string) error {
	return s.Store.Update(func(d *store.Data) error {
		if _, err := adminOK(d, who.ID); err != nil {
			return err
		}
		r := d.Request(rid)
		if r == nil {
			return ErrStatus("not_found", 404)
		}
		if r.Status != "pending" {
			return ErrStatus("request_decided", 409)
		}
		u := d.User(r.UserID)
		if u == nil {
			return ErrStatus("not_found", 404)
		}
		before := planText(u.Plan)
		if approve {
			var err error
			if strings.TrimSpace(volume) != "" {
				if r.Volume, err = Volume(volume); err != nil {
					return err
				}
			}
			if strings.TrimSpace(days) != "" {
				n, err := strconv.Atoi(strings.TrimSpace(days))
				if err != nil || n < 0 || n > 3650 {
					return Err("invalid_days")
				}
				r.Days = n
			}
			if u.Plan.Active(s.now()) {
				u.Plan.Size += r.Volume
				u.Plan.Expires += int64(r.Days) * 86400
			} else {
				n := r.Days
				if n == 0 {
					n = 30
				}
				held := int64(0)
				if u.Plan != nil {
					held = u.Plan.Held
				}
				u.Plan = &store.Plan{Size: r.Volume, Held: held, Started: s.now(), Expires: s.now() + int64(n)*86400}
			}
		}
		r.Status, r.DecidedBy, r.Decided, r.Answer = "declined", who.ID, s.now(), limitText(answer, 500)
		kind, verb := "request_declined", "declined"
		e := logged{OwnerID: u.ID}
		if approve {
			r.Status, kind, verb = "approved", "request_approved", "approved"
			e.Changes, e.Left = [][3]string{{"Plan", before, planText(u.Plan)}}, left(u)
		}
		e.Kind = kind
		e.Text = fmt.Sprintf("%s the request of **%s** for %s GB", verb, u.Username, GBText(r.Volume))
		if r.Answer != "" {
			e.Text += ": “" + r.Answer + "”"
		}
		s.record(d, &who, e)
		return nil
	})
}

// ----- Settings ---------------------------------------------------------------------------

// ConnectionForm is the 3X-UI connection on the Settings page.
type ConnectionForm struct {
	URL, Token, Username, Password string
}

// SaveConnection tests a new 3X-UI connection and saves it when it works.
func (s *Service) SaveConnection(who Who, f ConnectionForm) error {
	var cur store.Settings
	s.Store.Read(func(d *store.Data) { cur = d.Settings })
	url, linkHost, err := NormalizeXUIURL(f.URL)
	if err != nil {
		return err
	}
	cfg := xui.Config{URL: url, Token: f.Token, Username: f.Username, Password: f.Password, LinkHost: firstNonEmpty(linkHost, cur.LinkHost)}
	if cfg.Token == "" && cfg.Password == "" {
		// Keep the saved secret when the field was left empty.
		cfg.Token, cfg.Username, cfg.Password = cur.XUIToken, firstNonEmpty(f.Username, cur.XUIUser), cur.XUIPassword
	}
	test := xui.New(cfg)
	if s.Transport != nil {
		test.SetTransport(s.Transport)
	}
	if err := test.Check(); err != nil {
		return err
	}
	err = s.Store.Update(func(d *store.Data) error {
		if _, err := adminOK(d, who.ID); err != nil {
			return err
		}
		st := &d.Settings
		st.XUIURL, st.XUIToken, st.XUIUser, st.XUIPassword, st.LinkHost = cfg.URL, cfg.Token, cfg.Username, cfg.Password, cfg.LinkHost
		s.record(d, &who, logged{Kind: "settings", Changes: [][3]string{{"3X-UI address", cur.XUIURL, cfg.URL}}, Text: "changed the 3X-UI connection"})
		return nil
	})
	if err == nil {
		s.Connect()
	}
	return err
}

// SaveSettings stores simple settings changed on the Settings page.
func (s *Service) SaveSettings(who Who, what string, fn func(st *store.Settings) error) error {
	return s.Store.Update(func(d *store.Data) error {
		if _, err := adminOK(d, who.ID); err != nil {
			return err
		}
		if err := fn(&d.Settings); err != nil {
			return err
		}
		s.record(d, &who, logged{Kind: "settings", Text: "changed the **" + what + "** setting"})
		return nil
	})
}
