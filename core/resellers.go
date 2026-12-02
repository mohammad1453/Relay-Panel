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
	hash, err := HashPassword(password)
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

// Login checks a username and password. It returns the user ID, or 0.
func (s *Service) Login(username, password string) int64 {
	var hash string
	var id int64
	s.Store.Read(func(d *store.Data) {
		if u := d.UserByName(strings.ToLower(strings.TrimSpace(username))); u != nil && !u.Suspended {
			hash, id = u.PasswordHash, u.ID
		}
	})
	if hash == "" {
		CheckPassword(dummyHash, password) // same time as a real check
		return 0
	}
	if !CheckPassword(hash, password) {
		return 0
	}
	s.Store.Update(func(d *store.Data) error {
		if u := d.User(id); u != nil {
			u.LastLogin = s.now()
			s.logEvent(d, u, "login", "signed in", "", ownerOf(u), 0)
		}
		return nil
	})
	return id
}

func ownerOf(u *store.User) int64 {
	if u.IsAdmin() {
		return 0
	}
	return u.ID
}

// ChangePassword sets a user's own new password.
func (s *Service) ChangePassword(userID int64, current, next string) error {
	var hash string
	s.Store.Read(func(d *store.Data) {
		if u := d.User(userID); u != nil {
			hash = u.PasswordHash
		}
	})
	if !CheckPassword(hash, current) {
		return Err("wrong_password")
	}
	newHash, err := HashPassword(next)
	if err != nil {
		return err
	}
	return s.Store.Update(func(d *store.Data) error {
		u := d.User(userID)
		if u == nil {
			return ErrStatus("not_found", 404)
		}
		u.PasswordHash, u.MustChange = newHash, false
		s.logEvent(d, u, "password_change", "changed their password", "", ownerOf(u), 0)
		return nil
	})
}

// ResetPassword sets a new password from the server console (forgotten password).
func (s *Service) ResetPassword(username, password string) error {
	hash, err := HashPassword(password)
	if err != nil {
		return err
	}
	return s.Store.Update(func(d *store.Data) error {
		u := d.UserByName(strings.ToLower(username))
		if u == nil {
			return Err("not_found")
		}
		u.PasswordHash, u.MustChange, u.Suspended = hash, true, false
		s.logEvent(d, nil, "password_reset", fmt.Sprintf("reset the password of **%s** from the server", u.Username), "", ownerOf(u), 0)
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
func (s *Service) CreateReseller(actorID int64, f ResellerForm) (int64, error) {
	name, err := Identifier(f.Username)
	if err != nil {
		return 0, err
	}
	tag, err := Identifier(f.Tag)
	if err != nil {
		return 0, Err("invalid_tag")
	}
	if strings.EqualFold(tag, AdminGroup) {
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
		actor, err := adminOK(d, actorID)
		if err != nil {
			return err
		}
		for _, u := range d.Users {
			if u.Username == name {
				return Err("identity_conflict")
			}
			if u.Tag == tag && tag != "" {
				return Err("tag_conflict")
			}
		}
		ids, err := existingInbounds(d, f.Inbounds)
		if err != nil {
			return err
		}
		u := &store.User{ID: d.NewID(), Username: name, PasswordHash: hash, Role: "reseller", Tag: tag, MustChange: true,
			Notes: limitText(f.Notes, 2000), Created: s.now(), Inbounds: ids,
			Plan: &store.Plan{Size: size, Started: s.now(), Expires: f.Expires}}
		d.Users = append(d.Users, u)
		id = u.ID
		s.logEvent(d, actor, "reseller_create", fmt.Sprintf("added reseller **%s** with %s GB until %s", name, GBText(size), dateText(f.Expires)), resellerLink(id), id, 0)
		s.addMove(d, id, "plan", size, "", actor)
		return nil
	})
	return id, err
}

// UpdateReseller saves the reseller form. Suspending turns the reseller's
// customers off in 3X-UI on the next sync; lifting it turns them back on.
func (s *Service) UpdateReseller(actorID, uid int64, f ResellerForm) error {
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
		actor, err := adminOK(d, actorID)
		if err != nil {
			return err
		}
		u := d.User(uid)
		if u == nil || u.Role != "reseller" {
			return ErrStatus("not_found", 404)
		}
		if other := d.UserByName(name); other != nil && other.ID != uid {
			return Err("identity_conflict")
		}
		ids, err := existingInbounds(d, f.Inbounds)
		if err != nil {
			return err
		}
		u.Username, u.Notes, u.Suspended, u.Inbounds = name, limitText(f.Notes, 2000), f.Suspended, ids
		if hash != "" {
			u.PasswordHash, u.MustChange = hash, true
		}
		s.logEvent(d, actor, "reseller_update", fmt.Sprintf("updated reseller **%s**", name), resellerLink(uid), uid, 0)
		return nil
	})
}

func existingInbounds(d *store.Data, ids []int) ([]int, error) {
	ids = sortedUnique(ids)
	for _, id := range ids {
		if d.Inbound(id) == nil {
			return nil, Err("inbound_denied")
		}
	}
	return ids, nil
}

// RenewPlan starts a new plan for a reseller: new size and end date, nothing sold yet.
func (s *Service) RenewPlan(actorID, uid int64, volume string, expires int64) error {
	size, err := Volume(volume)
	if err != nil {
		return err
	}
	if expires <= s.now() {
		return Err("invalid_expiry")
	}
	return s.Store.Update(func(d *store.Data) error {
		actor, err := adminOK(d, actorID)
		if err != nil {
			return err
		}
		u := d.User(uid)
		if u == nil || u.Role != "reseller" {
			return ErrStatus("not_found", 404)
		}
		held := int64(0)
		if u.Plan != nil {
			held = u.Plan.Held // changes still waiting for 3X-UI keep their hold
		}
		u.Plan = &store.Plan{Size: size, Held: held, Started: s.now(), Expires: expires}
		s.logEvent(d, actor, "plan_new", fmt.Sprintf("started a new plan for **%s**: %s GB until %s", u.Username, GBText(size), dateText(expires)), resellerLink(uid), uid, 0)
		s.addMove(d, uid, "plan", size, "", actor)
		return nil
	})
}

// AdjustPlan changes the size or end date of the current plan.
func (s *Service) AdjustPlan(actorID, uid int64, volume string, expires int64) error {
	size, err := Volume(volume)
	if err != nil {
		return err
	}
	if expires <= s.now() {
		return Err("invalid_expiry")
	}
	return s.Store.Update(func(d *store.Data) error {
		actor, err := adminOK(d, actorID)
		if err != nil {
			return err
		}
		u := d.User(uid)
		if u == nil || u.Role != "reseller" || u.Plan == nil {
			return ErrStatus("not_found", 404)
		}
		if size < u.Plan.Sold+u.Plan.Held {
			return Err("plan_below_sold")
		}
		before := u.Plan.Size
		u.Plan.Size, u.Plan.Expires = size, expires
		s.logEvent(d, actor, "plan_change", fmt.Sprintf("changed the plan of **%s**: %s GB until %s", u.Username, GBText(size), dateText(expires)), resellerLink(uid), uid, 0)
		s.addMove(d, uid, "adjust", size-before, "", actor)
		return nil
	})
}

// DeleteReseller deletes a reseller and all of their customers (in 3X-UI too).
// No data is returned anywhere: the plan goes away with the reseller.
// It returns how many customers could not be deleted; then the reseller is kept.
func (s *Service) DeleteReseller(actorID, uid int64) (int, error) {
	var emails []string
	var name string
	err := s.Store.Update(func(d *store.Data) error {
		if _, err := adminOK(d, actorID); err != nil {
			return err
		}
		u := d.User(uid)
		if u == nil || u.Role != "reseller" {
			return ErrStatus("not_found", 404)
		}
		name = u.Username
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
	records, err := remote.Clients()
	if err != nil {
		return 0, err
	}
	failed := 0
	for _, email := range emails {
		if find(records, email) == nil {
			continue
		}
		if err := remote.Delete(email); err != nil {
			failed++
		}
	}
	if failed == 0 {
		if records, err = remote.Clients(); err != nil {
			return len(emails), err
		}
		for _, email := range emails {
			if find(records, email) != nil {
				failed++
			}
		}
	}
	if failed > 0 {
		return failed, nil
	}
	return 0, s.Store.Update(func(d *store.Data) error {
		actor := d.User(actorID)
		for _, c := range append([]*store.Customer(nil), d.Customers...) {
			if c.OwnerID == uid {
				d.RemoveCustomer(c.ID)
			}
		}
		users := d.Users[:0]
		for _, u := range d.Users {
			if u.ID != uid {
				users = append(users, u)
			}
		}
		d.Users = users
		for _, r := range d.Requests {
			if r.UserID == uid && r.Status == "pending" {
				r.Status = "declined"
			}
		}
		s.logEvent(d, actor, "reseller_delete", fmt.Sprintf("deleted reseller **%s** and their %d customers", name, len(emails)), "", 0, 0)
		return nil
	})
}

func resellerLink(id int64) string { return "/resellers/" + strconv.FormatInt(id, 10) }

func limitText(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n]
	}
	return s
}

func dateText(unix int64) string { return ExpiryText(unix * 1000) }

// ----- Requests for more data -------------------------------------------------------------

// CreateRequest is a reseller asking for more data (and maybe more days).
func (s *Service) CreateRequest(actorID int64, volume string, days int, note string) error {
	amount, err := Volume(volume)
	if err != nil {
		return err
	}
	if days < 0 || days > 3650 {
		return Err("invalid_days")
	}
	return s.Store.Update(func(d *store.Data) error {
		actor, err := actorOK(d, actorID)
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
		s.logEvent(d, actor, "request_new", text, "/attention", actor.ID, 0)
		return nil
	})
}

// DecideRequest approves (tops up the plan, or starts one) or declines a request.
// volume and days, when not empty, replace what the reseller asked for.
func (s *Service) DecideRequest(actorID, rid int64, approve bool, volume, days, answer string) error {
	return s.Store.Update(func(d *store.Data) error {
		actor, err := adminOK(d, actorID)
		if err != nil {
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
		if approve {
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
				s.addMove(d, u.ID, "adjust", r.Volume, "", actor)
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
				s.addMove(d, u.ID, "plan", r.Volume, "", actor)
			}
		}
		r.Status, r.DecidedBy, r.Decided, r.Answer = "declined", actor.ID, s.now(), limitText(answer, 500)
		kind, verb := "request_declined", "declined"
		if approve {
			r.Status, kind, verb = "approved", "request_approved", "approved"
		}
		s.logEvent(d, actor, kind, fmt.Sprintf("%s the request of **%s** for %s GB", verb, u.Username, GBText(r.Volume)), resellerLink(u.ID), u.ID, 0)
		return nil
	})
}

// ----- Settings ---------------------------------------------------------------------------

// ConnectionForm is the 3X-UI connection on the Settings page.
type ConnectionForm struct {
	URL, Token, Username, Password string
}

// SaveConnection tests a new 3X-UI connection and saves it when it works.
func (s *Service) SaveConnection(actorID int64, f ConnectionForm) error {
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
		actor, err := adminOK(d, actorID)
		if err != nil {
			return err
		}
		st := &d.Settings
		st.XUIURL, st.XUIToken, st.XUIUser, st.XUIPassword, st.LinkHost = cfg.URL, cfg.Token, cfg.Username, cfg.Password, cfg.LinkHost
		s.logEvent(d, actor, "settings", "changed the 3X-UI connection", "/settings", 0, 0)
		return nil
	})
	if err == nil {
		s.Connect()
	}
	return err
}

// SaveSettings stores simple settings changed on the Settings page.
func (s *Service) SaveSettings(actorID int64, what string, fn func(st *store.Settings) error) error {
	return s.Store.Update(func(d *store.Data) error {
		actor, err := adminOK(d, actorID)
		if err != nil {
			return err
		}
		if err := fn(&d.Settings); err != nil {
			return err
		}
		s.logEvent(d, actor, "settings", "changed the **"+what+"** setting", "/settings", 0, 0)
		return nil
	})
}
