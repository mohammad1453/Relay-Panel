package core

import (
	"crypto/rand"
	"fmt"
	"strconv"
	"strings"

	"relay/store"
	"relay/xui"
)

// CustomerForm is what a person typed on the customer form.
type CustomerForm struct {
	Email      string
	Comment    string
	Volume     string // GB
	Enable     bool
	FirstUse   bool  // count days from the first connection
	Days       int   // with FirstUse
	Expiry     int64 // fixed end, in milliseconds (without FirstUse)
	UUID       string
	SubID      string
	Credential string
	Inbounds   []int
}

// Results of a change that reached 3X-UI.
const (
	Done    = "done"    // 3X-UI confirmed it
	Waiting = "waiting" // sent; Relay confirms it on the next syncs
)

// change is a customer change being prepared: the client as it should be in 3X-UI.
type change struct {
	kind     string
	client   map[string]any
	inbounds []int
	charge   int64
}

// ----- Create and edit -------------------------------------------------------------

// CreateCustomer makes a new customer owned by the actor.
func (s *Service) CreateCustomer(actorID int64, f CustomerForm) (int64, string, error) {
	var cid int64
	err := s.Store.Update(func(d *store.Data) error {
		actor, err := actorOK(d, actorID)
		if err != nil {
			return err
		}
		ch, err := s.planCreate(d, actor, f)
		if err != nil {
			return err
		}
		c := &store.Customer{ID: d.NewID(), OwnerID: actor.ID, Email: store.Str(ch.client, "email"), Client: ch.client,
			Inbound: ch.inbounds, Limit: store.Int(ch.client, "totalGB"), Created: s.now()}
		c.Pending = &store.Pending{Kind: "create", Actor: actor.ID, Charge: ch.charge, Client: ch.client, Inbound: ch.inbounds, Since: s.now(), Used: -1}
		if actor.Plan != nil && !actor.IsAdmin() {
			actor.Plan.Held += ch.charge
		}
		d.Customers = append(d.Customers, c)
		cid = c.ID
		return nil
	})
	if err != nil {
		return 0, "", err
	}
	result, err := s.send(cid)
	return cid, result, err
}

// UpdateCustomer changes a customer from the edit form.
func (s *Service) UpdateCustomer(actorID, cid int64, f CustomerForm) (string, error) {
	return s.change(actorID, cid, func(d *store.Data, actor, owner *store.User, c *store.Customer) (*change, error) {
		return s.planUpdate(d, owner, c, f)
	})
}

// SetEnabled turns a customer on or off (Telegram buttons, bulk changes).
func (s *Service) SetEnabled(actorID, cid int64, enabled bool) (string, error) {
	return s.change(actorID, cid, func(d *store.Data, actor, owner *store.User, c *store.Customer) (*change, error) {
		client := store.Clone(c.Client)
		client["enable"] = enabled
		return &change{kind: "update", client: client, inbounds: c.Inbound}, nil
	})
}

// SetInbounds moves a customer to other inbounds (bulk changes).
func (s *Service) SetInbounds(actorID, cid int64, inbounds []int) (string, error) {
	return s.change(actorID, cid, func(d *store.Data, actor, owner *store.User, c *store.Customer) (*change, error) {
		ids, err := s.checkInbounds(d, owner, inbounds, c.Inbound)
		if err != nil {
			return nil, err
		}
		return &change{kind: "update", client: store.Clone(c.Client), inbounds: ids}, nil
	})
}

// change runs an edit of an existing customer.
func (s *Service) change(actorID, cid int64, plan func(d *store.Data, actor, owner *store.User, c *store.Customer) (*change, error)) (string, error) {
	err := s.Store.Update(func(d *store.Data) error {
		actor, err := actorOK(d, actorID)
		if err != nil {
			return err
		}
		c, err := owned(d, actor, cid)
		if err != nil {
			return err
		}
		owner := d.User(c.OwnerID)
		if owner == nil {
			return ErrStatus("not_found", 404)
		}
		switch {
		case c.Pending != nil:
			return ErrStatus("reconcile_required", 409)
		case c.Issue != "":
			return ErrStatus("remote_changed", 409)
		case c.ForcedOff || owner.Suspended:
			return ErrStatus("suspension_pending", 409)
		}
		if !owner.IsAdmin() && !owner.Plan.Active(s.now()) {
			return ErrStatus("plan_expired", 403)
		}
		ch, err := plan(d, actor, owner, c)
		if err != nil {
			return err
		}
		if !owner.IsAdmin() {
			if ch.charge > owner.Plan.Left() {
				return Err("insufficient_quota")
			}
			owner.Plan.Held += ch.charge
		}
		c.Pending = &store.Pending{Kind: "update", Actor: actor.ID, Charge: ch.charge, Client: ch.client, Inbound: ch.inbounds, Since: s.now(), Used: -1}
		return nil
	})
	if err != nil {
		return "", err
	}
	return s.send(cid)
}

// owned finds a customer the actor may manage.
func owned(d *store.Data, actor *store.User, cid int64) (*store.Customer, error) {
	c := d.Customer(cid)
	if c == nil || (!actor.IsAdmin() && c.OwnerID != actor.ID) {
		return nil, ErrStatus("not_found", 404)
	}
	return c, nil
}

func (s *Service) planCreate(d *store.Data, owner *store.User, f CustomerForm) (*change, error) {
	adminOwned := owner.IsAdmin()
	if !adminOwned && !owner.Plan.Active(s.now()) {
		return nil, ErrStatus("plan_expired", 403)
	}
	email, err := Identifier(f.Email)
	if err != nil {
		return nil, err
	}
	ids, err := s.checkInbounds(d, owner, f.Inbounds, nil)
	if err != nil {
		return nil, err
	}
	limit, expiry, err := s.limitAndExpiry(f, nil)
	if err != nil {
		return nil, err
	}
	protocols := protocolsOf(d, ids)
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
	group := owner.Tag
	if adminOwned {
		group = AdminGroup
	}
	if err := fillClient(client, limit, expiry, f.Comment, f.Enable, group); err != nil {
		return nil, err
	}
	if err := checkIdentity(d, 0, client); err != nil {
		return nil, err
	}
	charge := int64(0)
	if !adminOwned {
		charge = limit
		if charge > owner.Plan.Left() {
			return nil, Err("insufficient_quota")
		}
	}
	return &change{kind: "create", client: client, inbounds: ids, charge: charge}, nil
}

func (s *Service) planUpdate(d *store.Data, owner *store.User, c *store.Customer, f CustomerForm) (*change, error) {
	ids, err := s.checkInbounds(d, owner, f.Inbounds, c.Inbound)
	if err != nil {
		return nil, err
	}
	limit, expiry, err := s.limitAndExpiry(f, c)
	if err != nil {
		return nil, err
	}
	client := store.Clone(c.Client)
	protocols := protocolsOf(d, ids)
	if v := strings.TrimSpace(f.UUID); v != "" && (protocols["vmess"] || protocols["vless"] || protocols["tuic"]) {
		client["id"] = v
	}
	if v := strings.TrimSpace(f.SubID); v != "" {
		client["subId"] = v
	}
	if v := strings.TrimSpace(f.Credential); v != "" {
		if protocols["trojan"] || protocols["tuic"] {
			client["password"] = v
		} else if protocols["hysteria"] {
			client["auth"] = v
		}
	}
	if err := fillClient(client, limit, expiry, f.Comment, f.Enable, store.Str(client, "group")); err != nil {
		return nil, err
	}
	if err := checkIdentity(d, c.ID, client); err != nil {
		return nil, err
	}
	charge := int64(0)
	if !owner.IsAdmin() {
		charge = max64(0, limit-c.Limit)
	}
	return &change{kind: "update", client: client, inbounds: ids, charge: charge}, nil
}

func fillClient(client map[string]any, limit, expiry int64, comment string, enable bool, group string) error {
	if len(comment) > 1000 {
		return Err("invalid_input")
	}
	client["totalGB"] = limit
	client["expiryTime"] = expiry
	client["comment"] = comment
	client["enable"] = enable
	client["group"] = group
	for k, v := range map[string]any{"reset": 0, "resetDay": 0, "resetMax": 0, "trafficReset": "never", "trafficResetDay": 1} {
		client[k] = v
	}
	return nil
}

// limitAndExpiry reads the data limit and the end of the service from the form.
func (s *Service) limitAndExpiry(f CustomerForm, c *store.Customer) (int64, int64, error) {
	limit, err := Volume(f.Volume)
	if err != nil {
		return 0, 0, err
	}
	if c != nil && strings.TrimSpace(f.Volume) == GBText(c.Limit) {
		limit = c.Limit // shown rounded on the form; unchanged means exactly the same
	}
	if f.FirstUse {
		if c != nil && c.Expiry > 0 {
			return 0, 0, Err("use_fixed_expiry") // the first connection already happened
		}
		if f.Days < 1 || f.Days > 3650 {
			return 0, 0, Err("invalid_expiry")
		}
		return limit, -int64(f.Days) * 86400000, nil
	}
	if c != nil && (f.Expiry == store.Int(c.Client, "expiryTime") || f.Expiry == c.Expiry) && f.Expiry != 0 {
		return limit, f.Expiry, nil // unchanged; may already be in the past
	}
	if f.Expiry <= s.nowMS() || f.Expiry > (s.now()+3650*86400)*1000 {
		return 0, 0, Err("invalid_expiry")
	}
	return limit, f.Expiry, nil
}

// checkInbounds checks the inbounds picked for a customer.
func (s *Service) checkInbounds(d *store.Data, owner *store.User, ids, previous []int) ([]int, error) {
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
		ib := d.Inbound(id)
		if ib == nil || !supported[ib.Protocol] || (!ib.Enabled && !hasInt(previous, id)) {
			return nil, Err("inbound_unavailable")
		}
		if !owner.IsAdmin() && !hasInt(owner.Inbounds, id) && !hasInt(previous, id) {
			return nil, ErrStatus("inbound_denied", 403)
		}
	}
	protocols := protocolsOf(d, ids)
	if len(protocols) != 1 {
		return nil, Err("mixed_protocols")
	}
	if len(previous) > 0 {
		for p := range protocolsOf(d, previous) {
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

func protocolsOf(d *store.Data, ids []int) map[string]bool {
	out := map[string]bool{}
	for _, id := range ids {
		if ib := d.Inbound(id); ib != nil {
			out[ib.Protocol] = true
		}
	}
	return out
}

// checkIdentity makes sure no other customer uses the same name, ID or password.
func checkIdentity(d *store.Data, self int64, client map[string]any) error {
	for _, other := range d.Customers {
		if other.ID == self {
			continue
		}
		if other.Email == store.Str(client, "email") {
			return Err("identity_conflict")
		}
		for _, field := range []string{"id", "subId", "password", "auth"} {
			if v := store.Str(client, field); v != "" && v == store.Str(other.Client, field) {
				return Err("identity_conflict")
			}
		}
	}
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func newUUID() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// ----- Talking to 3X-UI ----------------------------------------------------------------

// send applies the pending change of a customer in 3X-UI.
func (s *Service) send(cid int64) (string, error) {
	remote := s.Remote()
	var c store.Customer
	var p store.Pending
	s.Store.Read(func(d *store.Data) {
		if x := d.Customer(cid); x != nil && x.Pending != nil {
			c, p = *x, *x.Pending
		}
	})
	if c.ID == 0 {
		return "", ErrStatus("not_found", 404)
	}
	// 1. Read 3X-UI first. If anything is wrong here, nothing was sent.
	records, err := remote.Clients()
	if err != nil {
		s.cancel(cid, "")
		return "", err
	}
	rec := find(records, c.Email)
	if err := s.preflight(&c, &p, rec, records); err != nil {
		s.cancel(cid, "")
		if err == errChangedInXUI {
			// Changed in 3X-UI since the last sync. With "3X-UI wins", take
			// those values now so the person can look and save again.
			taken := false
			s.Store.Update(func(d *store.Data) error {
				if x := d.Customer(cid); x != nil && x.Pending == nil && d.Settings.RemoteChanges != "ask" {
					s.accept(d, nil, x, rec, true)
					taken = true
				}
				return nil
			})
			if taken {
				return "", ErrStatus("remote_changed_taken", 409)
			}
		}
		return "", err
	}
	used := int64(-1)
	if rec != nil && rec.HasTraffic {
		used = rec.Up + rec.Down
	}
	// Written together with the result below (one disk write less per change).
	s.Store.UpdateLater(func(d *store.Data) {
		if x := d.Customer(cid); x != nil && x.Pending != nil {
			x.Pending.Used = used
			x.Pending.Client = p.Client
		}
	})

	// 2. Send. An error here does not always mean nothing happened: a timeout
	// may hide a change 3X-UI applied, so 3X-UI is read again to find out.
	var sendErr error
	switch p.Kind {
	case "create":
		sendErr = remote.Create(p.Client, p.Inbound)
	case "update":
		if sendErr = remote.Update(c.Email, p.Client); sendErr == nil {
			sendErr = remote.Move(c.Email, rec.InboundIDs, p.Inbound)
		}
	case "delete":
		if rec != nil {
			sendErr = remote.Delete(c.Email)
		}
	}

	// 3. Read back and record the result.
	records, err = remote.Clients()
	if err != nil {
		return Waiting, nil // the sync confirms it as soon as 3X-UI answers again
	}
	after := find(records, c.Email)
	if s.resolve(cid, after, false) {
		return Done, nil
	}
	if sendErr != nil && xui.Code(sendErr) == "remote_rejected" && unchanged(p.Kind, after, &c) {
		// 3X-UI said no and nothing changed there: say so now, with its reason.
		s.cancel(cid, "")
		return "", sendErr
	}
	return Waiting, nil
}

// unchanged reports whether 3X-UI still has what it had before the change.
func unchanged(kind string, rec *xui.Record, c *store.Customer) bool {
	switch kind {
	case "create":
		return rec == nil
	case "delete":
		return rec != nil
	}
	return rec != nil && matches(rec, c.Client, c.Inbound)
}

// errChangedInXUI: 3X-UI has other values than Relay (changed there since the last sync).
var errChangedInXUI = ErrStatus("remote_changed", 409)

// preflight checks the 3X-UI copy before a change is sent.
func (s *Service) preflight(c *store.Customer, p *store.Pending, rec *xui.Record, records []*xui.Record) error {
	switch p.Kind {
	case "create":
		if rec != nil {
			return Err("identity_conflict")
		}
	case "update":
		if rec == nil {
			return ErrStatus("remote_missing", 409)
		}
		if !matches(rec, c.Client, c.Inbound) {
			return errChangedInXUI
		}
		// A "days from first connection" customer may have connected since the form was opened.
		want, before := store.Int(p.Client, "expiryTime"), store.Int(c.Client, "expiryTime")
		if want < 0 && rec.Expiry > 0 {
			if want != before {
				return Err("use_fixed_expiry")
			}
			p.Client = store.Clone(p.Client)
			p.Client["expiryTime"] = rec.Expiry
		}
	case "delete":
		if rec != nil && rec.SubID != "" && rec.SubID != store.Str(c.Client, "subId") {
			return ErrStatus("remote_identity", 409)
		}
		if rec != nil {
			// Remember the 3X-UI copy: its expiry decides whether data is returned.
			p.Client = store.Clone(rec.Raw)
			p.Client["expiryTime"] = rec.Expiry
		}
		return nil
	}
	for _, r := range records {
		if r.Email == c.Email {
			continue
		}
		for _, pair := range [][2]string{{"id", "uuid"}, {"subId", "subId"}, {"password", "password"}, {"auth", "auth"}} {
			v := store.Str(p.Client, pair[0])
			if v == "" {
				continue
			}
			other := store.Str(r.Raw, pair[1])
			if pair[0] == "id" {
				other = r.UUID
			}
			if v == other {
				return Err("identity_conflict")
			}
		}
	}
	return nil
}

func find(records []*xui.Record, email string) *xui.Record {
	for _, r := range records {
		if r.Email == email {
			return r
		}
	}
	return nil
}

// cancel drops a pending change and gives back the data it held. why is
// written to the activity log when it is not empty.
func (s *Service) cancel(cid int64, why string) {
	s.Store.Update(func(d *store.Data) error {
		c := d.Customer(cid)
		if c == nil || c.Pending == nil {
			return nil
		}
		s.release(d, c)
		if why != "" {
			s.logEvent(d, nil, "customer_lost", why, "", c.OwnerID, c.ID)
		}
		return nil
	})
}

// release gives back the data held for a pending change (call inside Update).
func (s *Service) release(d *store.Data, c *store.Customer) {
	p := c.Pending
	if owner := d.User(c.OwnerID); owner != nil && owner.Plan != nil {
		owner.Plan.Held = max64(0, owner.Plan.Held-p.Charge)
	}
	c.Pending = nil
	if p.Kind == "create" {
		d.RemoveCustomer(c.ID)
	}
}

// resolve records a pending change as done when 3X-UI shows it. force is the
// admin's "Mark as done". It returns true when the change is finished.
func (s *Service) resolve(cid int64, rec *xui.Record, force bool) bool {
	done := false
	s.Store.Update(func(d *store.Data) error {
		c := d.Customer(cid)
		if c == nil || c.Pending == nil {
			return nil
		}
		done = s.commitIfApplied(d, c, rec, force)
		return nil
	})
	return done
}

// commitIfApplied finishes a pending change if 3X-UI shows it (call inside Update).
//
// 3X-UI may store a change slightly differently than it was sent (it fills
// in or normalizes fields). A create counts as applied when the client
// exists; an edit when 3X-UI's copy matches the change, or no longer matches
// what Relay had before. Relay then takes 3X-UI's values as they are.
func (s *Service) commitIfApplied(d *store.Data, c *store.Customer, rec *xui.Record, force bool) bool {
	p := c.Pending
	switch p.Kind {
	case "delete":
		if rec != nil {
			return false
		}
		s.commitDelete(d, c)
		return true
	case "create":
		if rec == nil {
			return false
		}
	default:
		if rec == nil || !force && !matches(rec, p.Client, p.Inbound) && matches(rec, c.Client, c.Inbound) {
			return false
		}
	}
	s.commitChange(d, c, rec)
	return true
}

// commitChange records a create or edit that 3X-UI applied, using 3X-UI's values.
func (s *Service) commitChange(d *store.Data, c *store.Customer, rec *xui.Record) {
	p := c.Pending
	owner := d.User(c.OwnerID)
	actor := d.User(p.Actor)
	client := store.Clone(p.Client)
	for _, f := range acceptFields {
		if v, ok := rec.Raw[f]; ok {
			client[f] = v
		}
	}
	if rec.UUID != "" {
		client["id"] = rec.UUID
	}
	client["expiryTime"] = rec.Expiry
	client = xui.CleanClient(client)
	newLimit := store.Int(client, "totalGB")
	if newLimit <= 0 {
		newLimit = store.Int(p.Client, "totalGB") // "unlimited" in 3X-UI: keep the sold size
	}
	oldLimit := c.Limit
	if p.Kind == "create" {
		oldLimit = 0
	}
	// Charge what 3X-UI really got, never more than was held for it.
	charge := min64(p.Charge, max64(0, newLimit-oldLimit))
	refund := int64(0)
	if owner != nil && owner.Plan != nil && !owner.IsAdmin() {
		pl := owner.Plan
		pl.Held = max64(0, pl.Held-p.Charge)
		if p.Kind == "update" && p.Used >= 0 {
			refund = min64(Refund(c.Limit, newLimit, p.Used, c.Paid), pl.Sold+charge)
		}
		pl.Sold += charge - refund
		c.Paid = max64(0, c.Paid+charge-refund)
		if charge > 0 {
			s.addMove(d, owner.ID, "sale", charge, c.Email, actor)
		}
		if refund > 0 {
			s.addMove(d, owner.ID, "refund", refund, c.Email, actor)
		}
	}
	c.Client = client
	c.Inbound = knownInbounds(d, rec.InboundIDs)
	c.Limit = newLimit
	c.Expiry = rec.Expiry
	c.Pending = nil
	c.Issue, c.Remote = "", nil
	if p.Kind == "create" {
		s.logEvent(d, actor, "customer_create", fmt.Sprintf("created customer **%s** (%s GB)", c.Email, GBText(c.Limit)), customerLink(c.ID), c.OwnerID, c.ID)
	} else {
		text := fmt.Sprintf("edited customer **%s**", c.Email)
		if refund > 0 {
			text += fmt.Sprintf(" and %s GB went back to the plan", GBText(refund))
		}
		s.logEvent(d, actor, "customer_update", text, customerLink(c.ID), c.OwnerID, c.ID)
	}
}

// knownInbounds keeps the inbound IDs Relay knows, sorted.
func knownInbounds(d *store.Data, ids []int) []int {
	var out []int
	for _, id := range ids {
		if d.Inbound(id) != nil {
			out = append(out, id)
		}
	}
	return sortedUnique(out)
}

// commitDelete removes a customer that is gone from 3X-UI and returns the
// unused data to the plan, unless the service had already ended.
func (s *Service) commitDelete(d *store.Data, c *store.Customer) {
	p := c.Pending
	owner := d.User(c.OwnerID)
	actor := d.User(p.Actor)
	refund := int64(0)
	if owner != nil && owner.Plan != nil && !owner.IsAdmin() {
		owner.Plan.Held = max64(0, owner.Plan.Held-p.Charge)
		expiry := store.Int(p.Client, "expiryTime")
		expired := expiry > 0 && expiry <= s.nowMS()
		if !expired && p.Used >= 0 {
			refund = min64(Refund(c.Limit, 0, p.Used, c.Paid), owner.Plan.Sold)
			owner.Plan.Sold -= refund
			if refund > 0 {
				s.addMove(d, owner.ID, "refund", refund, c.Email, actor)
			}
		}
	}
	text := fmt.Sprintf("deleted customer **%s**", c.Email)
	if refund > 0 {
		text += fmt.Sprintf("; %s GB went back to the plan", GBText(refund))
	}
	s.logEvent(d, actor, "customer_delete", text, "", c.OwnerID, c.ID)
	d.RemoveCustomer(c.ID)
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

// ----- Delete ------------------------------------------------------------------------

// DeleteCustomer removes a customer from 3X-UI and Relay. The unused data
// goes back to the reseller's plan unless the customer's service had ended.
func (s *Service) DeleteCustomer(actorID, cid int64) (string, error) {
	err := s.Store.Update(func(d *store.Data) error {
		actor, err := actorOK(d, actorID)
		if err != nil {
			return err
		}
		c, err := owned(d, actor, cid)
		if err != nil {
			return err
		}
		if c.Pending != nil {
			if !actor.IsAdmin() {
				return ErrStatus("reconcile_required", 409)
			}
			// The admin's delete works in every state: drop the unfinished change
			// first (the client may exist in 3X-UI anyway, so it is still deleted there).
			if owner := d.User(c.OwnerID); owner != nil && owner.Plan != nil {
				owner.Plan.Held = max64(0, owner.Plan.Held-c.Pending.Charge)
			}
			c.Pending = nil
		}
		if !actor.IsAdmin() {
			owner := d.User(c.OwnerID)
			if owner == nil || !owner.Plan.Active(s.now()) {
				return ErrStatus("plan_expired", 403)
			}
		}
		c.Pending = &store.Pending{Kind: "delete", Actor: actor.ID, Since: s.now(), Used: -1, Client: map[string]any{}}
		return nil
	})
	if err != nil {
		return "", err
	}
	return s.send(cid)
}

// ----- Admin tools for unfinished changes ---------------------------------------------

// CheckPending reads 3X-UI again for one customer's unfinished change.
// force is "Mark as done": accept what 3X-UI has now as the result.
func (s *Service) CheckPending(actorID, cid int64, force bool) (bool, error) {
	if err := s.Store.Update(func(d *store.Data) error { _, err := adminOK(d, actorID); return err }); err != nil {
		return false, err
	}
	records, err := s.Remote().Clients()
	if err != nil {
		return false, err
	}
	var email string
	s.Store.Read(func(d *store.Data) {
		if c := d.Customer(cid); c != nil {
			email = c.Email
		}
	})
	return s.resolve(cid, find(records, email), force), nil
}

// CancelPending drops an unfinished change; Relay keeps what it had before.
func (s *Service) CancelPending(actorID, cid int64) error {
	return s.Store.Update(func(d *store.Data) error {
		actor, err := adminOK(d, actorID)
		if err != nil {
			return err
		}
		c := d.Customer(cid)
		if c == nil || c.Pending == nil {
			return ErrStatus("not_found", 404)
		}
		s.release(d, c)
		s.logEvent(d, actor, "customer_update", fmt.Sprintf("cancelled an unfinished change of **%s**", c.Email), customerLink(cid), c.OwnerID, cid)
		return nil
	})
}

func customerLink(id int64) string { return "/customers/" + strconv.FormatInt(id, 10) }

// ----- Matching Relay's copy with 3X-UI's ------------------------------------------------

// matches reports whether 3X-UI's record has the values Relay wants.
func matches(rec *xui.Record, client map[string]any, inbounds []int) bool {
	if rec.Email != store.Str(client, "email") {
		return false
	}
	for _, k := range []string{"totalGB", "enable", "comment", "subId", "group"} {
		v, ok := rec.Raw[k]
		if !ok {
			continue // a panel that does not report a field is not a difference
		}
		if norm(v) != norm(client[k]) {
			return false
		}
	}
	for _, field := range []string{"id", "password", "auth"} {
		want := store.Str(client, field)
		if want == "" {
			continue
		}
		got := store.Str(rec.Raw, field)
		if field == "id" {
			got = rec.UUID
		}
		if want != got {
			return false
		}
	}
	want := store.Int(client, "expiryTime")
	if !(rec.Expiry == want || want < 0 && rec.Expiry > 0) {
		return false
	}
	return inbounds == nil || sameSet(rec.InboundIDs, inbounds)
}

// norm turns a JSON value into text so numbers of different types compare equal.
func norm(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case int64:
		return strconv.FormatInt(x, 10)
	case int:
		return strconv.Itoa(x)
	case string:
		return x
	}
	return fmt.Sprint(v)
}
