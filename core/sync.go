package core

import (
	"fmt"
	"time"

	"relay/store"
	"relay/xui"
)

// A sent change that 3X-UI does not show on this many syncs (at least
// missGap seconds apart) is treated as not applied.
const (
	maxMisses = 3
	missGap   = 20
)

// Sync reads everything from 3X-UI and brings Relay up to date:
// inbounds, usage and online status, customers changed or deleted in
// 3X-UI, unfinished changes, and suspended resellers.
func (s *Service) Sync() error {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	err := s.sync()
	s.Store.UpdateIf(func(d *store.Data) (bool, error) {
		was := d.State.SyncError
		if err != nil {
			d.State.SyncError, d.State.SyncErrorAt = Code(err), s.now()
		} else {
			d.State.SyncOK, d.State.SyncError = s.now(), ""
		}
		return d.State.SyncError != was, nil // the time of a good sync can wait for the next write
	})
	return err
}

// RemoveMissing is the admin confirming that the customers missing in 3X-UI
// were really deleted there; the next sync removes them from Relay.
func (s *Service) RemoveMissing(actorID int64) error {
	err := s.Store.Update(func(d *store.Data) error {
		actor, err := adminOK(d, actorID)
		if err != nil {
			return err
		}
		d.State.AllowMissing = true
		s.logEvent(d, actor, "settings", fmt.Sprintf("confirmed that %d customers missing in 3X-UI were deleted there", d.State.MissingHold), "", 0, 0)
		return nil
	})
	if err != nil {
		return err
	}
	return s.Sync()
}

// TrySync is "Sync now": when a sync is already running, it waits for that
// one instead of starting another, since it brings the same fresh data.
func (s *Service) TrySync() error {
	if !s.syncMu.TryLock() {
		s.syncMu.Lock()
		s.syncMu.Unlock()
		var failing string
		s.Store.Read(func(d *store.Data) {
			if d.State.SyncError != "" && d.State.SyncErrorAt >= d.State.SyncOK {
				failing = d.State.SyncError
			}
		})
		if failing != "" {
			return ErrStatus(failing, 503)
		}
		return nil
	}
	s.syncMu.Unlock()
	return s.Sync()
}

func (s *Service) sync() error {
	remote := s.Remote()
	inbounds, err := remote.Inbounds()
	if err != nil {
		return err
	}
	records, err := remote.ClientsWith(inbounds)
	if err != nil {
		return err
	}
	online, onlineErr := remote.Online()
	isOnline := map[string]bool{}
	for _, email := range online {
		isOnline[email] = true
	}
	mode, version := remote.Info()
	byEmail := map[string]*xui.Record{}
	for _, r := range records {
		byEmail[r.Email] = r
	}

	var enforce []enforcement
	err = s.Store.UpdateIf(func(d *store.Data) (bool, error) {
		before := essentials(d)
		d.State.XUIMode, d.State.XUIVersion = mode, version
		s.syncInbounds(d, inbounds)
		// An empty client list may be a glitch in 3X-UI: only trust it twice in a row.
		trustMissing := len(records) > 0 || d.State.ClientsEmpty
		d.State.ClientsEmpty = len(records) == 0 && len(d.Customers) > 0
		// Many customers missing at once usually means Relay talks to the wrong
		// 3X-UI (e.g. right after moving servers), not that they were deleted.
		// Keep them until the admin confirms.
		missing, settled := 0, 0
		for _, c := range d.Customers {
			if c.Pending == nil {
				settled++
				if byEmail[c.Email] == nil {
					missing++
				}
			}
		}
		if missing > 3 && missing*2 > settled && !d.State.AllowMissing {
			trustMissing = false
			d.State.MissingHold = missing
		} else {
			d.State.MissingHold, d.State.AllowMissing = 0, false
		}
		autoAccept := d.Settings.RemoteChanges != "ask"
		now := s.now()
		for _, c := range append([]*store.Customer(nil), d.Customers...) {
			rec := byEmail[c.Email]
			owner := d.User(c.OwnerID)
			if rec != nil {
				if rec.HasTraffic {
					c.Used = rec.Up + rec.Down
				}
				c.Seen = now
				c.Online = onlineErr == nil && isOnline[c.Email]
				c.Expiry = rec.Expiry
			}
			if c.Pending != nil {
				s.syncPending(d, c, rec, trustMissing)
				continue
			}
			if rec == nil {
				if trustMissing {
					s.logEvent(d, nil, "customer_missing", fmt.Sprintf("customer **%s** was deleted in 3X-UI, so Relay removed it too", c.Email), "", c.OwnerID, c.ID)
					d.RemoveCustomer(c.ID)
				}
				continue
			}
			// Suspended resellers' customers are kept off in 3X-UI.
			suspended := owner != nil && owner.Suspended
			wantEnable := store.Bool(c.Client, "enable", true) && !suspended
			if remoteEnable := store.Bool(rec.Raw, "enable", true); remoteEnable != wantEnable && (suspended || c.ForcedOff) {
				enforce = append(enforce, enforcement{cid: c.ID, email: c.Email, client: c.Client, enable: wantEnable})
				continue
			}
			if c.ForcedOff && !suspended {
				c.ForcedOff = false
			}
			expected := c.Client
			if suspended {
				expected = store.Clone(c.Client)
				expected["enable"] = false
			}
			if matches(rec, expected, c.Inbound) {
				if c.Issue != "" {
					c.Issue, c.Remote = "", nil
				}
				continue
			}
			if autoAccept {
				s.accept(d, nil, c, rec, true)
			} else if snap := snapshot(rec); c.Issue == "" || fmt.Sprint(c.Remote) != fmt.Sprint(snap) {
				first := c.Issue == ""
				c.Issue, c.Remote = "changed", snap
				if first {
					s.logEvent(d, nil, "customer_waiting", fmt.Sprintf("customer **%s** was changed in 3X-UI and waits for the admin", c.Email), customerLink(c.ID), c.OwnerID, c.ID)
				}
			}
		}
		// Usage and online status alone are written within a minute (Flush);
		// anything else that changed is written now.
		return essentials(d) != before, nil
	})
	if err != nil {
		return err
	}
	s.enforce(enforce)
	return nil
}

// essentials sums up what a sync can change apart from usage and online
// status, to decide whether the data file must be written right away.
func essentials(d *store.Data) string {
	issues, forced, pending := 0, 0, 0
	for _, c := range d.Customers {
		if c.Issue != "" {
			issues++
		}
		if c.ForcedOff {
			forced++
		}
		if c.Pending != nil {
			pending++
		}
	}
	ib := ""
	for _, i := range d.Inbounds {
		ib += fmt.Sprintf("%d|%s|%s|%d|%t|%s|%s;", i.ID, i.Name, i.Protocol, i.Port, i.Enabled, i.Network, i.Path)
	}
	st := d.State
	return fmt.Sprintf("%d/%d/%d/%d/%d/%s/%s/%t/%t/%d/%t/%s", len(d.Events), len(d.Customers), issues, forced, pending,
		st.XUIMode, st.XUIVersion, st.ClientsEmpty, st.InboundsEmpty, st.MissingHold, st.AllowMissing, ib)
}

// snapshot is the 3X-UI copy of a customer waiting for the admin: only the
// values Relay compares, so live counters (traffic, update times) don't make
// it look changed on every sync.
func snapshot(rec *xui.Record) map[string]any {
	m := map[string]any{"email": rec.Email}
	for _, f := range acceptFields {
		if v, ok := rec.Raw[f]; ok {
			m[f] = v
		}
	}
	ids := make([]any, 0, len(rec.InboundIDs))
	for _, id := range rec.InboundIDs {
		ids = append(ids, float64(id))
	}
	m["inboundIds"] = ids
	m["uuid"] = rec.UUID
	m["expiryTime"] = rec.Expiry
	return store.Clone(m)
}

// syncPending finishes or drops an unfinished change (call inside Update).
func (s *Service) syncPending(d *store.Data, c *store.Customer, rec *xui.Record, trustMissing bool) {
	if s.commitIfApplied(d, c, rec, false) {
		return
	}
	p := c.Pending
	if p.Kind == "update" && rec == nil && trustMissing {
		s.release(d, c)
		s.logEvent(d, nil, "customer_missing", fmt.Sprintf("customer **%s** was deleted in 3X-UI, so Relay removed it too", c.Email), "", c.OwnerID, c.ID)
		d.RemoveCustomer(c.ID)
		return
	}
	// Still not visible in 3X-UI. After a few syncs, stop waiting.
	stillOld := p.Kind == "create" && rec == nil ||
		p.Kind == "update" && rec != nil && matches(rec, c.Client, c.Inbound) ||
		p.Kind == "delete" && rec != nil
	if !stillOld || (p.Kind == "create" && !trustMissing) {
		return // 3X-UI shows something else: the admin decides (Needs attention)
	}
	now := s.now()
	if now-p.LastMiss >= missGap {
		p.Misses++
		p.LastMiss = now
	}
	if p.Misses < maxMisses {
		return
	}
	why := map[string]string{
		"create": "customer **%s** did not appear in 3X-UI, so Relay cancelled it and returned the data to the plan",
		"update": "a change to **%s** did not reach 3X-UI, so Relay kept the old values",
		"delete": "deleting **%s** did not reach 3X-UI, so the customer was kept",
	}[p.Kind]
	s.logEvent(d, nil, "customer_lost", fmt.Sprintf(why, c.Email), customerLink(c.ID), c.OwnerID, c.ID)
	s.release(d, c)
}

// syncInbounds stores the inbound list (call inside Update).
func (s *Service) syncInbounds(d *store.Data, rows []*xui.Inbound) {
	seen := map[int]bool{}
	for _, r := range rows {
		seen[r.ID] = true
	}
	// An empty list may be a glitch: only trust it twice in a row.
	trust := len(rows) > 0 || d.State.InboundsEmpty
	d.State.InboundsEmpty = len(rows) == 0 && len(d.Inbounds) > 0
	if trust {
		for _, ib := range append([]*store.Inbound(nil), d.Inbounds...) {
			if !seen[ib.ID] {
				s.removeInbound(d, ib)
			}
		}
	}
	supported := map[string]bool{}
	for _, p := range s.Remote().Protocols() {
		supported[p] = true
	}
	var list []*store.Inbound
	for _, r := range rows {
		network, path := streamInfo(r.Stream)
		list = append(list, &store.Inbound{ID: r.ID, Name: r.Remark, Protocol: r.Protocol, Port: r.Port,
			Enabled: r.Enable && supported[r.Protocol], Network: network, Path: path})
	}
	if trust || len(rows) > 0 {
		d.Inbounds = list
	}
}

func streamInfo(stream map[string]any) (network, path string) {
	network, _ = stream["network"].(string)
	for _, key := range []string{"wsSettings", "httpupgradeSettings", "xhttpSettings", "splithttpSettings"} {
		if m, ok := stream[key].(map[string]any); ok {
			if p, ok := m["path"].(string); ok && p != "" {
				path = p
			}
		}
	}
	if m, ok := stream["grpcSettings"].(map[string]any); ok {
		if p, ok := m["serviceName"].(string); ok && p != "" {
			path = p
		}
	}
	return network, path
}

// removeInbound forgets an inbound deleted in 3X-UI, and every link to it.
func (s *Service) removeInbound(d *store.Data, ib *store.Inbound) {
	lost := 0
	for _, c := range d.Customers {
		if hasInt(c.Inbound, ib.ID) {
			lost++
			c.Inbound = without(c.Inbound, ib.ID)
		}
		if c.Pending != nil {
			c.Pending.Inbound = without(c.Pending.Inbound, ib.ID)
		}
	}
	var resellers []int64
	for _, u := range d.Users {
		if hasInt(u.Inbounds, ib.ID) {
			u.Inbounds = without(u.Inbounds, ib.ID)
			resellers = append(resellers, u.ID)
		}
	}
	name := ib.Name
	if name == "" {
		name = fmt.Sprintf("#%d", ib.ID)
	}
	text := fmt.Sprintf("inbound **%s** was deleted in 3X-UI and removed here", name)
	if lost > 0 {
		text += fmt.Sprintf("; %d customers lost it", lost)
	}
	s.logEvent(d, nil, "inbound_removed", text, "/inbounds", 0, 0)
	for _, uid := range resellers {
		s.logEvent(d, nil, "inbound_removed", text, "", uid, 0)
	}
}

func without(list []int, v int) []int {
	out := []int{}
	for _, x := range list {
		if x != v {
			out = append(out, x)
		}
	}
	return out
}

// ----- Suspended resellers ------------------------------------------------------------

type enforcement struct {
	cid    int64
	email  string
	client map[string]any
	enable bool
}

// enforce turns customers of suspended resellers off in 3X-UI, and back on
// (with their own setting) when the suspension ends. Failures are retried
// on the next sync.
func (s *Service) enforce(list []enforcement) {
	remote := s.Remote()
	for _, e := range list {
		client := store.Clone(e.client)
		client["enable"] = e.enable
		if err := remote.Update(e.email, client); err != nil {
			continue
		}
		s.Store.Update(func(d *store.Data) error {
			if c := d.Customer(e.cid); c != nil {
				c.ForcedOff = !e.enable
			}
			return nil
		})
	}
}

// ----- Changes made directly in 3X-UI ----------------------------------------------------

// acceptFields are copied from 3X-UI when Relay takes its values.
var acceptFields = []string{"totalGB", "expiryTime", "enable", "comment", "subId", "group", "password", "auth", "flow", "security",
	"secret", "privateKey", "publicKey", "preSharedKey", "keepAlive", "adTag", "forwardedPorts", "allowedIPs"}

// accept makes Relay match a customer edited in 3X-UI (call inside Update).
// This is free for the reseller: extra data is a gift, and data taken away
// is not returned. auto keeps the old values so the admin can undo it.
func (s *Service) accept(d *store.Data, actor *store.User, c *store.Customer, rec *xui.Record, auto bool) {
	old := c.Client
	client := store.Clone(c.Client)
	for _, f := range acceptFields {
		if v, ok := rec.Raw[f]; ok {
			client[f] = v
		}
	}
	if rec.UUID != "" {
		client["id"] = rec.UUID
	}
	client["expiryTime"] = rec.Expiry
	var ids []int
	for _, id := range rec.InboundIDs {
		if d.Inbound(id) != nil {
			ids = append(ids, id)
		}
	}
	limit := store.Int(client, "totalGB")
	if limit <= 0 {
		limit = c.Limit // "unlimited" cannot be sold; keep the sold size
	}
	changes := diff(d, c, old, c.Inbound, client, ids)
	if auto {
		c.Undo = &store.Undo{Client: old, Inbound: c.Inbound, Limit: c.Limit, Paid: c.Paid, At: s.now(), Changes: changes}
	} else {
		c.Undo = nil
	}
	c.Client, c.Inbound, c.Limit = xui.CleanClient(client), sortedUnique(ids), limit
	c.Paid = min64(c.Paid, limit) // data taken away in 3X-UI is not returned later either
	c.Expiry = rec.Expiry
	c.Issue, c.Remote = "", nil
	s.addMove(d, c.OwnerID, "accept", 0, c.Email, actor)
	text := fmt.Sprintf("customer **%s** was changed in 3X-UI; Relay now uses the new values (free for the reseller)", c.Email)
	if !auto {
		text = fmt.Sprintf("accepted the 3X-UI values for **%s**", c.Email)
	}
	if len(changes) > 0 {
		text += ": " + changeText(changes)
	}
	s.logEvent(d, actor, "customer_changed", text, customerLink(c.ID), c.OwnerID, c.ID)
}

// AcceptRemote is the admin's "Accept 3X-UI values" button.
func (s *Service) AcceptRemote(actorID, cid int64) error {
	records, err := s.Remote().Clients()
	if err != nil {
		return err
	}
	return s.Store.Update(func(d *store.Data) error {
		actor, err := adminOK(d, actorID)
		if err != nil {
			return err
		}
		c := d.Customer(cid)
		if c == nil {
			return ErrStatus("not_found", 404)
		}
		if c.Pending != nil {
			return ErrStatus("reconcile_required", 409)
		}
		rec := find(records, c.Email)
		if rec == nil {
			return ErrStatus("remote_missing", 409)
		}
		if err := checkIdentity(d, c.ID, map[string]any{"email": c.Email, "id": rec.UUID, "subId": rec.SubID,
			"password": store.Str(rec.Raw, "password"), "auth": store.Str(rec.Raw, "auth")}); err != nil {
			return err
		}
		s.accept(d, actor, c, rec, false)
		return nil
	})
}

// UndoRemote puts back the values Relay had before a change made in 3X-UI
// was accepted automatically. Free for the reseller, like the change itself.
func (s *Service) UndoRemote(actorID, cid int64) error {
	s.syncMu.Lock() // a sync must not accept the half-written state again
	defer s.syncMu.Unlock()
	var c store.Customer
	err := s.Store.Update(func(d *store.Data) error {
		if _, err := adminOK(d, actorID); err != nil {
			return err
		}
		x := d.Customer(cid)
		if x == nil {
			return ErrStatus("not_found", 404)
		}
		if x.Pending != nil {
			return ErrStatus("reconcile_required", 409)
		}
		if x.Undo == nil || x.Undo.At < s.now()-UndoDays*86400 {
			return ErrStatus("undo_unavailable", 409)
		}
		c = *x
		return nil
	})
	if err != nil {
		return err
	}
	remote := s.Remote()
	records, err := remote.Clients()
	if err != nil {
		return err
	}
	rec := find(records, c.Email)
	if rec == nil {
		return ErrStatus("remote_missing", 409)
	}
	var want []int
	s.Store.Read(func(d *store.Data) {
		for _, id := range c.Undo.Inbound {
			if d.Inbound(id) != nil {
				want = append(want, id)
			}
		}
	})
	if len(want) == 0 {
		return ErrStatus("inbound_denied", 409)
	}
	if err := remote.Update(c.Email, c.Undo.Client); err != nil {
		return err
	}
	if err := remote.Move(c.Email, rec.InboundIDs, want); err != nil {
		return err
	}
	records, err = remote.Clients()
	if err != nil {
		return err
	}
	check := find(records, c.Email)
	if check == nil || !matches(check, c.Undo.Client, want) {
		return ErrStatus("remote_rejected", 502)
	}
	return s.Store.Update(func(d *store.Data) error {
		actor := d.User(actorID)
		x := d.Customer(cid)
		if x == nil || x.Undo == nil {
			return nil
		}
		u := x.Undo
		x.Client, x.Inbound, x.Limit, x.Paid = u.Client, sortedUnique(want), u.Limit, u.Paid
		x.Expiry = check.Expiry
		x.Undo, x.Issue, x.Remote = nil, "", nil
		s.logEvent(d, actor, "customer_undo", fmt.Sprintf("undid the 3X-UI change of **%s**", x.Email), customerLink(x.ID), x.OwnerID, x.ID)
		return nil
	})
}

// UndoAvailable reports whether a customer's last automatic change can be undone.
func UndoAvailable(c *store.Customer, now int64) bool {
	return c.Undo != nil && c.Undo.At >= now-UndoDays*86400
}

// diff lists the fields that differ between two versions of a customer.
func diff(d *store.Data, c *store.Customer, before map[string]any, beforeIDs []int, after map[string]any, afterIDs []int) [][3]string {
	var rows [][3]string
	add := func(field, a, b string) {
		if a != b {
			rows = append(rows, [3]string{field, a, b})
		}
	}
	limit := func(m map[string]any) string {
		if v := store.Int(m, "totalGB"); v > 0 {
			return GBText(v) + " GB"
		}
		return "Unlimited"
	}
	add("Data limit", limit(before), limit(after))
	eb, ea := store.Int(before, "expiryTime"), store.Int(after, "expiryTime")
	if !(eb < 0 && ea > 0) { // a first-use package that started is not a change
		add("Expires", ExpiryText(eb), ExpiryText(ea))
	}
	yes := func(m map[string]any) string {
		if store.Bool(m, "enable", true) {
			return "On"
		}
		return "Off"
	}
	add("Enabled", yes(before), yes(after))
	add("Note", dash(store.Str(before, "comment")), dash(store.Str(after, "comment")))
	add("Subscription ID", dash(store.Str(before, "subId")), dash(store.Str(after, "subId")))
	if store.Str(before, "id") != "" {
		add("UUID", dash(store.Str(before, "id")), dash(store.Str(after, "id")))
	}
	add("Group", dash(store.Str(before, "group")), dash(store.Str(after, "group")))
	if !sameSet(beforeIDs, afterIDs) {
		add("Inbounds", inboundNames(d, beforeIDs), inboundNames(d, afterIDs))
	}
	return rows
}

// RemoteDiff lists what differs between Relay and the 3X-UI copy of a customer
// waiting for the admin ("Ask me first" mode).
func RemoteDiff(d *store.Data, c *store.Customer) [][3]string {
	if c.Remote == nil {
		return nil
	}
	remote := store.Clone(c.Remote)
	if u := store.Str(remote, "uuid"); u != "" {
		remote["id"] = u
	}
	var ids []int
	if list, ok := c.Remote["inboundIds"].([]any); ok {
		for _, v := range list {
			if f, ok := v.(float64); ok {
				ids = append(ids, int(f))
			}
		}
	}
	return diff(d, c, c.Client, c.Inbound, remote, ids)
}

func inboundNames(d *store.Data, ids []int) string {
	if len(ids) == 0 {
		return "None"
	}
	out := ""
	for i, id := range sortedUnique(ids) {
		if i > 0 {
			out += ", "
		}
		if ib := d.Inbound(id); ib != nil && ib.Name != "" {
			out += ib.Name
		} else {
			out += fmt.Sprintf("#%d", id)
		}
	}
	return out
}

func dash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

func changeText(rows [][3]string) string {
	out := ""
	for i, r := range rows {
		if i > 0 {
			out += "; "
		}
		out += fmt.Sprintf("%s %s → %s", r[0], r[1], r[2])
	}
	return out
}

// ExpiryText describes a 3X-UI expiry value (ms; negative = days after first use).
func ExpiryText(ms int64) string {
	switch {
	case ms == 0:
		return "Never"
	case ms < 0:
		return fmt.Sprintf("%d days from first use", -ms/86400000)
	}
	return time.UnixMilli(ms).Format("2006-01-02 15:04")
}
