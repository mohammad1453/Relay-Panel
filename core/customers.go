package core

import (
	"crypto/rand"
	"fmt"
	"strings"

	"relay/store"
	"relay/xui"
)

// CustomerForm is what a person typed on the customer form.
type CustomerForm struct {
	Email   string
	Comment string
	Volume  string // GB
	Enable  bool
	// Time: how long the service lasts. Time is "new" (Seconds from now, or
	// from the first connection with FirstUse), "add" (Seconds added to what
	// is left) or "keep" (unchanged). A new customer always gets "new".
	Time       string
	Seconds    int64
	FirstUse   bool
	UUID       string
	SubID      string
	Credential string
	Inbounds   []int
}

// ----- Create ----------------------------------------------------------------------

// CreateCustomer makes a new customer owned by the person creating it.
func (s *Service) CreateCustomer(who Who, f CustomerForm) (int64, error) {
	email, err := Identifier(f.Email)
	if err != nil {
		return 0, err
	}
	unlock := s.lock(email)
	defer unlock()

	var client map[string]any
	var ids []int
	var charge int64
	err = s.Store.Update(func(d *store.Data) error {
		owner, err := actorOK(d, who.ID)
		if err != nil {
			return err
		}
		if !owner.IsAdmin() && !owner.Plan.Active(s.now()) {
			return ErrStatus("plan_expired", 403)
		}
		if d.CustomerByEmail(email) != nil || s.Live.Client(email) != nil {
			return Err("identity_conflict")
		}
		if ids, err = s.checkInbounds(owner, f.Inbounds, nil); err != nil {
			return err
		}
		f.Time = "new"
		limit, expiry, err := s.limitAndExpiry(f, 0, 0, 0)
		if err != nil {
			return err
		}
		if client, err = s.newClient(owner, email, ids, limit, expiry, f); err != nil {
			return err
		}
		if !owner.IsAdmin() {
			charge = limit
			if charge > owner.Plan.Left() {
				return Err("insufficient_quota")
			}
			owner.Plan.Held += charge // nobody else can sell this data meanwhile
		}
		return nil
	})
	if err != nil {
		return 0, err
	}

	remote := s.Remote()
	sendErr := remote.Create(client, ids)
	rec, readErr := remote.Client(email)
	if readErr != nil && sendErr == nil {
		// Created, but the readback failed: use what was sent.
		rec = &xui.Record{Email: email, InboundIDs: ids, Raw: client, SubID: store.Str(client, "subId"), UUID: store.Str(client, "id"), Expiry: store.Int(client, "expiryTime")}
	}
	if rec == nil {
		reason := firstErr(sendErr, readErr, ErrStatus("remote_rejected", 502))
		s.Store.Update(func(d *store.Data) error {
			owner := d.User(who.ID)
			release(owner, charge)
			s.record(d, &who, logged{Kind: "customer_create", OwnerID: ownerOf(owner), Customer: email, Result: failResult(reason), Reason: reasonText(reason),
				Text: fmt.Sprintf("tried to create customer **%s** (%s GB)", email, GBText(store.Int(client, "totalGB")))})
			return nil
		})
		return 0, reason
	}

	var id int64
	s.Store.Update(func(d *store.Data) error {
		owner := d.User(who.ID)
		release(owner, charge)
		c := &store.Customer{ID: d.NewID(), OwnerID: who.ID, Email: email, Created: s.now()}
		if owner != nil && !owner.IsAdmin() {
			owner.Plan.Sold += charge
			c.Paid = charge
		}
		d.Customers = append(d.Customers, c)
		id = c.ID
		s.record(d, &who, logged{Kind: "customer_create", OwnerID: ownerOf(owner), Customer: email, Charge: charge, Left: left(owner),
			Changes: s.describe(nil, rec), Text: fmt.Sprintf("created customer **%s** (%s GB)", email, GBText(xui.Num(rec.Raw["totalGB"])))})
		return nil
	})
	s.Live.put(email, rec)
	s.noteSeen(email, rec)
	return id, nil
}

// newClient builds a 3X-UI client for a new customer.
func (s *Service) newClient(owner *store.User, email string, ids []int, limit, expiry int64, f CustomerForm) (map[string]any, error) {
	protocols := s.protocolsOf(ids)
	client := map[string]any{"email": email, "security": "auto"}
	if protocols["vmess"] || protocols["vless"] || protocols["tuic"] {
		client["id"] = firstNonEmpty(strings.TrimSpace(f.UUID), newUUID())
	}
	if protocols["trojan"] || protocols["tuic"] || protocols["shadowsocks"] {
		if len(protocols) == 1 && protocols["shadowsocks"] {
			client["password"] = "" // 3X-UI picks one that fits the cipher
		} else {
			client["password"] = firstNonEmpty(strings.TrimSpace(f.Credential), xui.RandomToken(24))
		}
	}
	if protocols["hysteria"] {
		client["auth"] = firstNonEmpty(strings.TrimSpace(f.Credential), xui.RandomToken(24))
	}
	client["subId"] = firstNonEmpty(strings.TrimSpace(f.SubID), xui.RandomToken(16))
	if s.subIDTaken(store.Str(client, "subId"), "") {
		return nil, Err("identity_conflict")
	}
	group := owner.Tag
	if owner.IsAdmin() {
		group = AdminGroup
	}
	if len(f.Comment) > 1000 {
		return nil, Err("invalid_input")
	}
	client["totalGB"], client["expiryTime"], client["comment"], client["enable"], client["group"] = limit, expiry, f.Comment, f.Enable, group
	return client, nil
}

// subIDTaken reports whether another client already uses a subscription ID.
func (s *Service) subIDTaken(sub, self string) bool {
	s.Live.mu.RLock()
	defer s.Live.mu.RUnlock()
	for email, r := range s.Live.clients {
		if email != self && r.SubID == sub {
			return true
		}
	}
	return false
}

// ----- Edit --------------------------------------------------------------------------

// edit is one change of an existing customer: it gets the client as 3X-UI
// has it now and changes the client in place; it returns the new inbounds.
type edit func(owner *store.User, client map[string]any, inbounds []int, cur *xui.Record) ([]int, error)

// UpdateCustomer saves the edit form.
func (s *Service) UpdateCustomer(who Who, cid int64, f CustomerForm) error {
	return s.change(who, cid, "customer_edit", func(owner *store.User, client map[string]any, inbounds []int, cur *xui.Record) ([]int, error) {
		ids, err := s.checkInbounds(owner, f.Inbounds, inbounds)
		if err != nil {
			return nil, err
		}
		limit, expiry, err := s.limitAndExpiry(f, xui.Num(cur.Raw["totalGB"]), cur.Expiry, cur.Up+cur.Down)
		if err != nil {
			return nil, err
		}
		protocols := s.protocolsOf(ids)
		if v := strings.TrimSpace(f.UUID); v != "" && (protocols["vmess"] || protocols["vless"] || protocols["tuic"]) {
			client["id"] = v
		}
		if v := strings.TrimSpace(f.SubID); v != "" {
			if s.subIDTaken(v, cur.Email) {
				return nil, Err("identity_conflict")
			}
			client["subId"] = v
		}
		if v := strings.TrimSpace(f.Credential); v != "" {
			if protocols["trojan"] || protocols["tuic"] {
				client["password"] = v
			} else if protocols["hysteria"] {
				client["auth"] = v
			}
		}
		if len(f.Comment) > 1000 {
			return nil, Err("invalid_input")
		}
		client["totalGB"], client["expiryTime"], client["comment"], client["enable"] = limit, expiry, f.Comment, f.Enable
		return ids, nil
	})
}

// SetEnabled turns a customer on or off.
func (s *Service) SetEnabled(who Who, cid int64, on bool) error {
	return s.change(who, cid, "customer_toggle", func(owner *store.User, client map[string]any, inbounds []int, cur *xui.Record) ([]int, error) {
		client["enable"] = on
		return inbounds, nil
	})
}

// AddTime adds seconds to what a customer has left (bulk changes).
func (s *Service) AddTime(who Who, cid int64, seconds int64) error {
	return s.change(who, cid, "customer_edit", func(owner *store.User, client map[string]any, inbounds []int, cur *xui.Record) ([]int, error) {
		expiry, err := s.expiryFrom(CustomerForm{Time: "add", Seconds: seconds}, cur.Expiry, cur.Up+cur.Down)
		if err != nil {
			return nil, err
		}
		client["expiryTime"] = expiry
		return inbounds, nil
	})
}

// AddData raises a customer's data limit (bulk changes); the extra data is
// taken from the plan like any edit.
func (s *Service) AddData(who Who, cid int64, bytes int64) error {
	return s.change(who, cid, "customer_edit", func(owner *store.User, client map[string]any, inbounds []int, cur *xui.Record) ([]int, error) {
		limit := xui.Num(cur.Raw["totalGB"])
		if limit <= 0 {
			return nil, Err("bulk_unlimited")
		}
		client["totalGB"] = limit + bytes
		return inbounds, nil
	})
}

// ResetUsage sets a customer's usage back to 0 in 3X-UI, so it can use its
// whole data limit again. For a reseller's customer that is new data sold:
// what was already used (at most the limit) is taken from the plan.
func (s *Service) ResetUsage(who Who, cid int64) error {
	c, owner, err := s.target(who, cid)
	if err != nil {
		return err
	}
	unlock := s.lock(c.Email)
	defer unlock()
	remote := s.Remote()
	cur, err := remote.Client(c.Email)
	if err != nil {
		return err
	}
	if cur == nil {
		return ErrStatus("remote_missing", 409)
	}
	used, limit := cur.Up+cur.Down, xui.Num(cur.Raw["totalGB"])
	if !cur.HasTraffic || used == 0 {
		return Err("nothing_to_reset")
	}
	if cur.Expiry > 0 && cur.Expiry <= s.nowMS() {
		return Err("reset_expired") // the data would be paid for but couldn't be used
	}
	charge := int64(0)
	if !owner.IsAdmin() && limit > 0 {
		charge = min64(used, limit)
	}
	if charge > 0 {
		err := s.Store.Update(func(d *store.Data) error {
			o := d.User(owner.ID)
			if o == nil || !o.Plan.Active(s.now()) {
				return ErrStatus("plan_expired", 403)
			}
			if charge > o.Plan.Left() {
				return Err("insufficient_quota")
			}
			o.Plan.Held += charge
			return nil
		})
		if err != nil {
			return err
		}
	}
	sendErr := remote.ResetTraffic(c.Email, cur.InboundIDs)
	after, readErr := remote.Client(c.Email)
	done := readErr == nil && after != nil && after.HasTraffic && after.Up+after.Down < used
	if sendErr == nil && !done && readErr != nil {
		done = true // accepted, but the readback failed: trust the answer
	}
	s.Store.Update(func(d *store.Data) error {
		o := d.User(owner.ID)
		release(o, charge)
		e := logged{Kind: "customer_reset", OwnerID: ownerOf(&owner), Customer: c.Email,
			Changes: [][3]string{{"Used", GBText(used) + " GB", "0 GB"}}}
		if !done {
			e.Result, e.Reason = "failed", reasonText(firstErr(sendErr, readErr, Err("remote_rejected")))
			if sendErr != nil {
				e.Result = "refused"
			}
			e.Text = fmt.Sprintf("tried to reset the usage of customer **%s**; it didn't happen", c.Email)
			s.record(d, &who, e)
			return nil
		}
		if x := d.Customer(c.ID); x != nil && o != nil && charge > 0 {
			o.Plan.Sold += charge
			x.Paid += charge
		}
		e.Charge, e.Left = charge, left(o)
		e.Text = fmt.Sprintf("reset the usage of customer **%s** (%s GB used → 0)", c.Email, GBText(used))
		s.record(d, &who, e)
		return nil
	})
	if !done {
		return firstErr(sendErr, readErr, Err("remote_rejected"))
	}
	rec := after
	if rec == nil || !rec.HasTraffic {
		copy := *cur
		copy.Up, copy.Down, copy.HasTraffic = 0, 0, true
		rec = &copy
	}
	s.Live.put(c.Email, rec)
	s.noteSeen(c.Email, rec)
	return nil
}

// SetInbounds moves a customer to other inbounds (bulk changes).
func (s *Service) SetInbounds(who Who, cid int64, ids []int) error {
	return s.change(who, cid, "customer_edit", func(owner *store.User, client map[string]any, inbounds []int, cur *xui.Record) ([]int, error) {
		return s.checkInbounds(owner, ids, inbounds)
	})
}

// change runs one edit: read 3X-UI, change, hold the cost, send, then record
// what 3X-UI really has afterwards.
func (s *Service) change(who Who, cid int64, kind string, fn edit) error {
	c, owner, err := s.target(who, cid)
	if err != nil {
		return err
	}
	return s.changeLocked(who, c, owner, kind, fn)
}

// target checks that who may change customer cid now and returns copies of
// the customer and its owner.
func (s *Service) target(who Who, cid int64) (store.Customer, store.User, error) {
	var c store.Customer
	var owner store.User
	var err error
	s.Store.Read(func(d *store.Data) {
		actor, e := actorOK(d, who.ID)
		if e != nil {
			err = e
			return
		}
		x, e := owned(d, actor, cid)
		if e != nil {
			err = e
			return
		}
		o := d.User(x.OwnerID)
		switch {
		case o == nil:
			err = ErrStatus("not_found", 404)
		case o.Suspended || x.ForcedOff:
			err = ErrStatus("suspension_pending", 409)
		case !o.IsAdmin() && !o.Plan.Active(s.now()):
			err = ErrStatus("plan_expired", 403)
		default:
			c, owner = *x, *o
		}
	})
	return c, owner, err
}

func (s *Service) changeLocked(who Who, c store.Customer, owner store.User, kind string, fn edit) error {
	unlock := s.lock(c.Email)
	defer unlock()

	remote := s.Remote()
	cur, err := remote.Client(c.Email)
	if err != nil {
		return err
	}
	if cur == nil {
		return ErrStatus("remote_missing", 409)
	}
	client := xui.CleanClient(cur.Raw)
	if cur.UUID != "" {
		client["id"] = cur.UUID
	}
	ids, err := fn(&owner, client, sortedUnique(cur.InboundIDs), cur)
	if err != nil {
		return err
	}
	curLimit, newLimit := xui.Num(cur.Raw["totalGB"]), store.Int(client, "totalGB")
	charge := int64(0)
	if !owner.IsAdmin() && curLimit > 0 && newLimit > curLimit {
		charge = newLimit - curLimit
	}
	if charge > 0 {
		err := s.Store.Update(func(d *store.Data) error {
			o := d.User(owner.ID)
			if o == nil || !o.Plan.Active(s.now()) {
				return ErrStatus("plan_expired", 403)
			}
			if charge > o.Plan.Left() {
				return Err("insufficient_quota")
			}
			o.Plan.Held += charge
			return nil
		})
		if err != nil {
			return err
		}
	}

	// Send. Then read 3X-UI again: the cost follows what it really has.
	sendErr := remote.Update(c.Email, client)
	if sendErr == nil && !sameSet(ids, cur.InboundIDs) {
		sendErr = remote.Move(c.Email, cur.InboundIDs, ids)
	}
	after, readErr := remote.Client(c.Email)
	if readErr != nil || after == nil {
		if sendErr == nil && readErr != nil {
			// Accepted, but the readback failed: trust what was sent.
			after = wanted(cur, client, ids)
		} else {
			reason := firstErr(sendErr, readErr, ErrStatus("remote_missing", 409))
			s.Store.Update(func(d *store.Data) error {
				release(d.User(owner.ID), charge)
				s.record(d, &who, logged{Kind: kind, OwnerID: ownerOf(&owner), Customer: c.Email, Result: "failed", Reason: reasonText(reason),
					Changes: s.describe(cur, wanted(cur, client, ids)),
					Text:    fmt.Sprintf("tried to change customer **%s**; Relay could not confirm it with 3X-UI", c.Email)})
				return nil
			})
			return reason
		}
	}
	changes := s.describe(cur, after)
	gotLimit := xui.Num(after.Raw["totalGB"])
	used := int64(-1)
	if cur.HasTraffic {
		used = cur.Up + cur.Down
	}
	s.Store.Update(func(d *store.Data) error {
		o := d.User(owner.ID)
		x := d.Customer(c.ID)
		release(o, charge)
		var paid, refund int64
		if o != nil && !o.IsAdmin() && o.Plan != nil && x != nil && curLimit > 0 {
			if gotLimit > curLimit {
				paid = min64(charge, gotLimit-curLimit)
			} else if gotLimit > 0 && gotLimit < curLimit && used >= 0 {
				refund = min64(Refund(curLimit, gotLimit, used, x.Paid), o.Plan.Sold)
			}
			o.Plan.Sold += paid - refund
			x.Paid = max64(0, x.Paid+paid-refund)
		}
		e := logged{Kind: kind, OwnerID: ownerOf(&owner), Customer: c.Email, Changes: changes, Charge: paid, Refund: refund, Left: left(o)}
		switch {
		case sendErr != nil && len(changes) == 0:
			e.Result, e.Reason = "refused", reasonText(sendErr)
			e.Changes = s.describe(cur, wanted(cur, client, ids))
			e.Text = fmt.Sprintf("tried to change customer **%s**; 3X-UI refused it", c.Email)
		case sendErr != nil:
			e.Result, e.Reason = "partly", reasonText(sendErr)
			e.Text = fmt.Sprintf("changed customer **%s**, but 3X-UI did only part of it", c.Email)
		case kind == "customer_toggle":
			e.Text = fmt.Sprintf("turned customer **%s** %s", c.Email, strings.ToLower(onOff(store.Bool(client, "enable", true))))
		default:
			e.Text = fmt.Sprintf("edited customer **%s**", c.Email)
		}
		s.record(d, &who, e)
		return nil
	})
	s.Live.put(c.Email, after)
	s.noteSeen(c.Email, after)
	return sendErr
}

// wanted is the client as a change asked for it.
func wanted(cur *xui.Record, client map[string]any, ids []int) *xui.Record {
	return &xui.Record{Email: cur.Email, InboundIDs: ids, Raw: client, SubID: store.Str(client, "subId"), UUID: store.Str(client, "id"),
		Expiry: store.Int(client, "expiryTime"), Up: cur.Up, Down: cur.Down, HasTraffic: cur.HasTraffic}
}

// ----- Delete ------------------------------------------------------------------------

// DeleteCustomer removes a customer from 3X-UI and Relay. The unused data
// goes back to the reseller's plan unless the customer's time had ended.
func (s *Service) DeleteCustomer(who Who, cid int64) error {
	var c store.Customer
	var err error
	s.Store.Read(func(d *store.Data) {
		actor, e := actorOK(d, who.ID)
		if e != nil {
			err = e
			return
		}
		x, e := owned(d, actor, cid)
		if e != nil {
			err = e
			return
		}
		c = *x
	})
	if err != nil {
		return err
	}
	unlock := s.lock(c.Email)
	defer unlock()

	remote := s.Remote()
	cur, err := remote.Client(c.Email)
	if err != nil {
		return err
	}
	var sendErr error
	if cur != nil {
		if sendErr = remote.Delete(c.Email); sendErr != nil {
			if after, rerr := remote.Client(c.Email); rerr == nil && after == nil {
				sendErr = nil // it is gone: only the answer was lost
			}
		}
	}
	if sendErr != nil {
		s.Store.Read(func(d *store.Data) {
			s.record(d, &who, logged{Kind: "customer_delete", OwnerID: c.OwnerID, Customer: c.Email, Result: failResult(sendErr), Reason: reasonText(sendErr),
				Text: fmt.Sprintf("tried to delete customer **%s**", c.Email)})
		})
		return sendErr
	}
	s.Store.Update(func(d *store.Data) error {
		x := d.Customer(c.ID)
		if x == nil {
			return nil
		}
		owner := d.User(x.OwnerID)
		var refund int64
		why := ""
		switch {
		case cur == nil:
			why = "it was already gone from 3X-UI, so no data went back"
		case owner == nil || owner.IsAdmin() || owner.Plan == nil:
		case cur.Expiry > 0 && cur.Expiry <= s.nowMS():
			why = "its time had ended, so no data went back"
		case !cur.HasTraffic:
			why = "its usage was unknown, so no data went back"
		default:
			refund = min64(Refund(xui.Num(cur.Raw["totalGB"]), 0, cur.Up+cur.Down, x.Paid), owner.Plan.Sold)
			owner.Plan.Sold -= refund
		}
		e := logged{Kind: "customer_delete", OwnerID: ownerOf(owner), Customer: c.Email, Refund: refund, Left: left(owner),
			Text: fmt.Sprintf("deleted customer **%s**", c.Email)}
		switch {
		case refund > 0:
			e.Text += fmt.Sprintf("; %s GB went back to the plan", GBText(refund))
		case why != "":
			e.Text += "; " + why
		}
		if cur != nil {
			e.Changes = [][3]string{{"Used", "", GBText(cur.Up+cur.Down) + " GB of " + limitText2(xui.Num(cur.Raw["totalGB"]))}}
		}
		if who.ID == x.OwnerID && owner != nil && !owner.IsAdmin() && s.now()-x.Created < 86400 {
			e.Flag = "quick_delete"
			e.Text += fmt.Sprintf(" (%s after creating it)", age(s.now()-x.Created))
		}
		d.RemoveCustomer(c.ID)
		s.record(d, &who, e)
		return nil
	})
	s.Live.put(c.Email, nil)
	s.noteSeen(c.Email, nil)
	return nil
}

func age(sec int64) string {
	switch {
	case sec < 3600:
		return fmt.Sprintf("%d minutes", max64(1, sec/60))
	case sec < 7200:
		return "1 hour"
	}
	return fmt.Sprintf("%d hours", sec/3600)
}

// Refund is how much of a customer's data goes back to the plan when its
// limit drops from oldLimit to newLimit (0 when deleted) after used bytes.
//
// Only data the reseller paid for comes back. Data the admin added for free
// in 3X-UI (oldLimit above paid) is given up first.
func Refund(oldLimit, newLimit, used, paid int64) int64 {
	gift := max64(0, oldLimit-paid)
	r := oldLimit - max64(newLimit, used) - gift
	if r < 0 {
		return 0
	}
	return min64(r, paid)
}

// ----- Checks ------------------------------------------------------------------------

// MaxSeconds is the longest service: 10 years.
const MaxSeconds = 3650 * 86400

// limitAndExpiry reads the data limit and the end of the service from the form.
// curLimit, curExpiry and used are what 3X-UI has now (0 for a new customer).
// 3X-UI keeps the end in milliseconds: 0 is never, a negative number is a
// duration that starts at the first connection.
func (s *Service) limitAndExpiry(f CustomerForm, curLimit, curExpiry, used int64) (int64, int64, error) {
	limit, err := Volume(f.Volume)
	if err != nil {
		return 0, 0, err
	}
	if curLimit > 0 && strings.TrimSpace(f.Volume) == GBText(curLimit) {
		limit = curLimit // shown rounded on the form; unchanged means exactly the same
	}
	expiry, err := s.expiryFrom(f, curExpiry, used)
	return limit, expiry, err
}

// expiryFrom works out the new end of the service.
func (s *Service) expiryFrom(f CustomerForm, curExpiry, used int64) (int64, error) {
	if f.Time == "keep" {
		return curExpiry, nil
	}
	if f.Seconds < 3600 || f.Seconds > MaxSeconds {
		return 0, Err("invalid_expiry")
	}
	ms := f.Seconds * 1000
	now := s.nowMS()
	if f.Time == "add" {
		switch {
		case curExpiry < 0: // still waiting for the first connection: the wait gets longer
			return max64(curExpiry-ms, -MaxSeconds*1000), nil
		case curExpiry == 0:
			return 0, nil // never ends; nothing to add to
		case curExpiry > now:
			return min64(curExpiry+ms, now+MaxSeconds*1000), nil
		}
		return now + ms, nil // already ended: the new time starts now
	}
	// From the first connection only while there was none; otherwise from now.
	if f.FirstUse && curExpiry <= 0 && used == 0 {
		return -ms, nil
	}
	return now + ms, nil
}

// checkInbounds checks the inbounds picked for a customer.
func (s *Service) checkInbounds(owner *store.User, ids, previous []int) ([]int, error) {
	ids = sortedUnique(ids)
	if len(ids) == 0 {
		return nil, Err("no_inbound")
	}
	if len(ids) > 32 {
		return nil, Err("inbound_denied")
	}
	supported := map[string]bool{}
	for _, p := range s.Remote().Protocols() {
		supported[p] = true
	}
	for _, id := range ids {
		ib := s.Live.Inbound(id)
		if ib == nil || !supported[ib.Protocol] || (!ib.Enabled && !hasInt(previous, id)) {
			return nil, Err("inbound_unavailable")
		}
		if !owner.IsAdmin() && !hasInt(owner.Inbounds, id) && !hasInt(previous, id) {
			return nil, ErrStatus("inbound_denied", 403)
		}
	}
	protocols := s.protocolsOf(ids)
	if len(protocols) != 1 {
		return nil, Err("mixed_protocols")
	}
	if len(previous) > 0 {
		for p := range s.protocolsOf(previous) {
			if !protocols[p] {
				return nil, Err("mixed_protocols")
			}
		}
	}
	if len(ids) > 1 && s.Remote().SingleInbound() {
		return nil, Err("single_inbound")
	}
	return ids, nil
}

func (s *Service) protocolsOf(ids []int) map[string]bool {
	out := map[string]bool{}
	for _, id := range ids {
		if ib := s.Live.Inbound(id); ib != nil {
			out[ib.Protocol] = true
		}
	}
	return out
}

// describe lists what differs between two versions of a client (before nil = new).
func (s *Service) describe(before, after *xui.Record) [][3]string {
	val := func(r *xui.Record, f func(*xui.Record) string) string {
		if r == nil {
			return ""
		}
		return f(r)
	}
	fields := []struct {
		name string
		get  func(*xui.Record) string
	}{
		{"Data limit", func(r *xui.Record) string { return limitText2(xui.Num(r.Raw["totalGB"])) }},
		{"Ends", func(r *xui.Record) string { return ExpiryText(r.Expiry) }},
		{"Can connect", func(r *xui.Record) string { return onOff(store.Bool(r.Raw, "enable", true)) }},
		{"Note", func(r *xui.Record) string { return store.Str(r.Raw, "comment") }},
		{"Inbounds", func(r *xui.Record) string { return s.inboundNames(r.InboundIDs) }},
		{"Subscription ID", func(r *xui.Record) string { return r.SubID }},
		{"UUID", func(r *xui.Record) string { return r.UUID }},
	}
	var rows [][3]string
	for _, f := range fields {
		if a, b := val(before, f.get), val(after, f.get); a != b {
			rows = append(rows, [3]string{f.name, a, b})
		}
	}
	if before != nil && after != nil {
		for _, k := range []string{"password", "auth"} {
			if store.Str(before.Raw, k) != store.Str(after.Raw, k) && store.Str(after.Raw, k) != "" {
				rows = append(rows, [3]string{"Password", "", "changed"})
				break
			}
		}
	}
	return rows
}

func (s *Service) inboundNames(ids []int) string {
	var names []string
	for _, id := range sortedUnique(ids) {
		names = append(names, s.Live.InboundName(id))
	}
	return strings.Join(names, ", ")
}

// release gives back data held for a change (call inside Store.Update).
func release(u *store.User, charge int64) {
	if u != nil && u.Plan != nil && charge > 0 {
		u.Plan.Held = max64(0, u.Plan.Held-charge)
	}
}

func failResult(err error) string {
	if xui.Code(err) == "remote_rejected" {
		return "refused"
	}
	return "failed"
}

// reasonText is the reason of a failure for the log: 3X-UI's own words when it gave some.
func reasonText(err error) string {
	if err == nil {
		return ""
	}
	if m := xui.Message(err); m != "" {
		return m
	}
	return Code(err)
}

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

func newUUID() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
