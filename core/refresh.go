package core

import (
	"fmt"
	"sync"
	"time"

	"relay/store"
	"relay/xui"
)

// seen is what Relay noticed about a customer at the last refresh, to log
// changes made directly in 3X-UI. It lives in memory only.
type seen struct {
	limit, expiry int64
	enable        bool
}

// refreshState is the memory of the refresh loop.
type refreshState struct {
	mu          sync.Mutex // one refresh at a time
	seenMu      sync.Mutex
	lastSeen    map[string]seen
	emptyOnce   bool   // the last refresh saw no clients at all
	inboundsOff bool   // the last refresh saw no inbounds at all
	revision    string // 3X-UI's snapshot revision at the last full read
	fullAt      time.Time
}

// syncState makes event syncs share one read: many pages opened at the same
// moment wait for the same read instead of each starting their own.
type syncState struct {
	mu      sync.Mutex
	running chan struct{} // closed when the read in progress ends; nil when none
	lastTry time.Time     // when the last read started (by Relay's clock)
}

// FullReadEvery is how old the last full read may get before an event sync
// does a full read instead of the quick one, so things the quick read can't
// see (a note or a subscription ID changed in 3X-UI) still show up.
const FullReadEvery = 10 * time.Minute

// SyncIfOld reads 3X-UI when the last read started more than maxAge ago
// (maxAge 0: always), and waits up to wait for it. Relay reads 3X-UI only on
// events like this: a page opened, a Telegram command, the daily hour. It
// reports whether the data is fresh when it returns (false: the read is still
// running, or the data is old and wait was 0).
func (s *Service) SyncIfOld(maxAge, wait time.Duration) bool {
	s.sy.mu.Lock()
	ch := s.sy.running
	if ch == nil {
		if maxAge > 0 && !s.sy.lastTry.IsZero() && s.Clock().Sub(s.sy.lastTry) < maxAge {
			s.sy.mu.Unlock()
			return true
		}
		ch = make(chan struct{})
		s.sy.running, s.sy.lastTry = ch, s.Clock()
		go func() {
			s.Pulse()
			s.sy.mu.Lock()
			s.sy.running = nil
			s.sy.mu.Unlock()
			close(ch)
		}()
	}
	s.sy.mu.Unlock()
	if wait <= 0 {
		return false
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-ch:
		return true
	case <-t.C:
		return false
	}
}

// noteSync records that a read started now (the Sync button, a suspension),
// so the next page doesn't read again right away.
func (s *Service) noteSync() {
	s.sy.mu.Lock()
	s.sy.lastTry = s.Clock()
	s.sy.mu.Unlock()
}

// noteSeen remembers a customer's values after Relay itself changed them,
// so the next refresh doesn't log Relay's own change as made in 3X-UI.
func (s *Service) noteSeen(email string, rec *xui.Record) {
	s.rf.seenMu.Lock()
	defer s.rf.seenMu.Unlock()
	if s.rf.lastSeen == nil {
		s.rf.lastSeen = map[string]seen{}
	}
	if rec == nil {
		delete(s.rf.lastSeen, email)
		return
	}
	s.rf.lastSeen[email] = seen{limit: xui.Num(rec.Raw["totalGB"]), expiry: rec.Expiry, enable: store.Bool(rec.Raw, "enable", true)}
}

// swapSeen stores what a refresh saw and returns what was there before.
func (s *Service) swapSeen(email string, now seen) (seen, bool) {
	s.rf.seenMu.Lock()
	defer s.rf.seenMu.Unlock()
	if s.rf.lastSeen == nil {
		s.rf.lastSeen = map[string]seen{}
	}
	before, ok := s.rf.lastSeen[email]
	s.rf.lastSeen[email] = now
	return before, ok
}

// Refresh reads 3X-UI into memory (Live) and does the few things that follow
// from it: logs changes made directly in 3X-UI, forgets customers deleted
// there, and keeps the customers of suspended resellers turned off.
// It writes the data file only when a customer or an inbound went away.
func (s *Service) Refresh() error {
	s.noteSync()
	s.rf.mu.Lock()
	defer s.rf.mu.Unlock()
	return s.refresh()
}

// Pulse is the read an event sync does: usage and online status of every
// client in one small request. When 3X-UI says something other than usage
// changed (a limit, an end date, a client added or deleted), or the last full
// read is older than FullReadEvery, it does a full read instead.
func (s *Service) Pulse() error {
	s.rf.mu.Lock()
	defer s.rf.mu.Unlock()
	if s.rf.fullAt.IsZero() || time.Since(s.rf.fullAt) > FullReadEvery {
		return s.refresh()
	}
	snap, err := s.Remote().Snapshot(s.rf.revision)
	switch {
	case err != nil:
		// The quick read failed: the full read decides whether 3X-UI is
		// really unreachable.
		return s.refresh()
	case snap.Revision != s.rf.revision:
		if err := s.refresh(); err != nil {
			return err
		}
		s.rf.revision = snap.Revision
		return nil
	}
	l := s.Live
	l.mu.RLock()
	blind := len(snap.Traffic) == 0 && len(l.clients) > 0
	l.mu.RUnlock()
	if blind {
		return s.refresh() // a snapshot that sees none of the clients can't be trusted
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	clients := make(map[string]*xui.Record, len(l.clients))
	for email, rec := range l.clients {
		if t, ok := snap.Traffic[email]; ok && (!rec.HasTraffic || rec.Up != t[0] || rec.Down != t[1]) {
			c := *rec // records are shared with readers: replace, never change in place
			c.Up, c.Down, c.HasTraffic = t[0], t[1], true
			rec = &c
		}
		clients[email] = rec
	}
	online := make(map[string]bool, len(snap.Online))
	for _, e := range snap.Online {
		online[e] = true
	}
	l.clients, l.online = clients, online
	l.noteOnline(online, s.nowMS())
	l.at, l.errCode = s.now(), ""
	return nil
}

func (s *Service) failed(err error) {
	s.Live.mu.Lock()
	s.Live.errCode, s.Live.errAt = Code(err), s.now()
	s.Live.mu.Unlock()
}

func (s *Service) refresh() error {
	remote := s.Remote()
	inbounds, err := remote.Inbounds()
	if err == nil {
		var records []*xui.Record
		if records, err = remote.Clients(); err == nil {
			online, onlineErr := remote.Online()
			s.apply(inbounds, records, online, onlineErr == nil)
			if seen, err := remote.LastOnline(); err == nil {
				s.Live.mergeSeen(seen) // older 3X-UI without it: only what Relay saw online itself
			}
			s.rf.fullAt = time.Now()
			return nil
		}
	}
	s.failed(err)
	return err
}

// RefreshNow is "Sync now": when a refresh is already running it waits for that one.
func (s *Service) RefreshNow() error {
	if !s.rf.mu.TryLock() {
		s.rf.mu.Lock()
		s.rf.mu.Unlock()
		if st := s.Live.Status(); st.Failing {
			return ErrStatus(st.Code, 503)
		}
		return nil
	}
	s.rf.mu.Unlock()
	return s.Refresh()
}

func (s *Service) apply(rows []*xui.Inbound, records []*xui.Record, online []string, onlineOK bool) {
	remote := s.Remote()
	supported := map[string]bool{}
	for _, p := range xui.Protocols {
		supported[p] = true
	}
	var inbounds []store.Inbound
	for _, r := range rows {
		network, path := streamInfo(r.Stream)
		inbounds = append(inbounds, store.Inbound{ID: r.ID, Name: r.Remark, Protocol: r.Protocol, Port: r.Port,
			Enabled: r.Enable && supported[r.Protocol], Network: network, Path: path})
	}
	byEmail := make(map[string]*xui.Record, len(records))
	for _, r := range records {
		byEmail[r.Email] = r
	}
	isOnline := map[string]bool{}
	if onlineOK {
		for _, e := range online {
			isOnline[e] = true
		}
	}
	version := remote.Version()
	l := s.Live
	l.mu.Lock()
	oldInbounds := l.inbounds
	if len(rows) > 0 || s.rf.inboundsOff {
		l.inbounds = inbounds
	}
	l.clients, l.online = byEmail, isOnline
	l.noteOnline(isOnline, s.nowMS())
	l.at, l.errCode, l.version, l.ready = s.now(), "", version, true
	l.mu.Unlock()

	// An empty list may be a glitch in 3X-UI: only trust it twice in a row.
	trustInbounds := len(rows) > 0 || s.rf.inboundsOff
	s.rf.inboundsOff = len(rows) == 0 && len(oldInbounds) > 0
	trustClients := len(records) > 0 || s.rf.emptyOnce

	type change struct {
		c       store.Customer
		owner   int64
		changes [][3]string
	}
	var changed []change
	var missing []store.Customer
	var turnOff, turnOn []store.Customer
	removedInbounds := map[int]string{}
	var hold, settled int
	s.Store.Read(func(d *store.Data) {
		s.rf.emptyOnce = len(records) == 0 && len(d.Customers) > 0
		for _, c := range d.Customers {
			rec := byEmail[c.Email]
			settled++
			if rec == nil {
				missing = append(missing, *c)
				continue
			}
			now := seen{limit: xui.Num(rec.Raw["totalGB"]), expiry: rec.Expiry, enable: store.Bool(rec.Raw, "enable", true)}
			before, known := s.swapSeen(c.Email, now)
			owner := d.User(c.OwnerID)
			suspended := owner != nil && owner.Suspended
			switch {
			case suspended && now.enable:
				turnOff = append(turnOff, *c)
			case !suspended && c.ForcedOff && !now.enable:
				turnOn = append(turnOn, *c)
			case !suspended && c.ForcedOff:
				turnOn = append(turnOn, *c) // already on: only the mark goes
			}
			if known && before != now && !suspended && !c.ForcedOff {
				changed = append(changed, change{*c, c.OwnerID, seenDiff(before, now)})
			}
		}
		if trustInbounds {
			for _, old := range oldInbounds {
				found := false
				for _, r := range rows {
					found = found || r.ID == old.ID
				}
				if !found {
					removedInbounds[old.ID] = old.Name
				}
			}
		}
		hold = len(missing)
	})
	// Changes made directly in 3X-UI go into the log (who made them is not known).
	for _, ch := range changed {
		s.Store.Read(func(d *store.Data) {
			s.record(d, nil, logged{Kind: "xui_change", OwnerID: ch.owner, Customer: ch.c.Email, Changes: ch.changes,
				Text: fmt.Sprintf("customer **%s** was changed directly in 3X-UI", ch.c.Email)})
		})
	}
	// Customers deleted in 3X-UI: forget them. Many at once usually means
	// Relay is connected to the wrong 3X-UI (e.g. after a move): ask first.
	tooMany := hold > 3 && hold*2 > settled
	if len(missing) > 0 || len(removedInbounds) > 0 {
		s.Store.UpdateIf(func(d *store.Data) (bool, error) {
			persist := false
			if trustClients && len(missing) > 0 {
				if tooMany && !d.State.AllowMissing {
					persist = d.State.MissingHold != hold
					d.State.MissingHold = hold
				} else {
					for _, c := range missing {
						if d.Customer(c.ID) == nil {
							continue
						}
						d.RemoveCustomer(c.ID)
						s.noteSeen(c.Email, nil)
						s.record(d, nil, logged{Kind: "xui_delete", OwnerID: c.OwnerID, Customer: c.Email,
							Text: fmt.Sprintf("customer **%s** was deleted in 3X-UI, so Relay forgot it (no data went back to the plan)", c.Email)})
					}
					d.State.MissingHold, d.State.AllowMissing = 0, false
					persist = true
				}
			}
			for id, name := range removedInbounds {
				for _, u := range d.Users {
					if hasInt(u.Inbounds, id) {
						var keep []int
						for _, x := range u.Inbounds {
							if x != id {
								keep = append(keep, x)
							}
						}
						u.Inbounds = keep
					}
				}
				if name == "" {
					name = fmt.Sprintf("#%d", id)
				}
				s.record(d, nil, logged{Kind: "inbound_removed", Text: fmt.Sprintf("inbound **%s** was deleted in 3X-UI and removed from the resellers' allowed inbounds", name)})
				persist = true
			}
			return persist, nil
		})
	} else {
		s.Store.UpdateIf(func(d *store.Data) (bool, error) {
			changed := d.State.MissingHold != 0 || d.State.AllowMissing
			d.State.MissingHold, d.State.AllowMissing = 0, false
			return changed, nil
		})
	}
	s.enforce(turnOff, false)
	s.enforce(turnOn, true)
}

func seenDiff(a, b seen) [][3]string {
	var rows [][3]string
	if a.limit != b.limit {
		rows = append(rows, [3]string{"Data limit", limitText2(a.limit), limitText2(b.limit)})
	}
	if a.expiry != b.expiry && !(a.expiry < 0 && b.expiry > 0) {
		rows = append(rows, [3]string{"Ends", ExpiryText(a.expiry), ExpiryText(b.expiry)})
	} else if a.expiry < 0 && b.expiry > 0 {
		rows = append(rows, [3]string{"Ends", ExpiryText(a.expiry) + " (first connection)", ExpiryText(b.expiry)})
	}
	if a.enable != b.enable {
		rows = append(rows, [3]string{"Can connect", onOff(a.enable), onOff(b.enable)})
	}
	return rows
}

func limitText2(b int64) string {
	if b <= 0 {
		return "Unlimited"
	}
	return GBText(b) + " GB"
}

func onOff(b bool) string {
	if b {
		return "On"
	}
	return "Off"
}

// enforce turns customers of suspended resellers off in 3X-UI, and back on
// when the suspension ends. Failures are tried again at the next refresh.
func (s *Service) enforce(list []store.Customer, on bool) {
	remote := s.Remote()
	for _, c := range list {
		rec := s.Live.Client(c.Email)
		if rec == nil {
			continue
		}
		if store.Bool(rec.Raw, "enable", true) != on {
			client := xui.CleanClient(rec.Raw)
			client["enable"] = on
			if rec.UUID != "" {
				client["id"] = rec.UUID
			}
			unlock := s.lock(c.Email)
			err := remote.Update(c.Email, client)
			unlock()
			if err != nil {
				continue
			}
			copy := *rec
			copy.Raw = store.Clone(rec.Raw)
			copy.Raw["enable"] = on
			s.Live.put(c.Email, &copy)
			s.noteSeen(c.Email, &copy)
		}
		s.Store.Update(func(d *store.Data) error {
			if x := d.Customer(c.ID); x != nil {
				x.ForcedOff = !on
			}
			return nil
		})
	}
}

// RemoveMissing is the admin confirming that the customers missing in 3X-UI
// were really deleted there; the next refresh forgets them.
func (s *Service) RemoveMissing(who Who) error {
	err := s.Store.Update(func(d *store.Data) error {
		if _, err := adminOK(d, who.ID); err != nil {
			return err
		}
		d.State.AllowMissing = true
		s.record(d, &who, logged{Kind: "settings", Text: fmt.Sprintf("confirmed that %d customers missing in 3X-UI were deleted there", d.State.MissingHold)})
		return nil
	})
	if err != nil {
		return err
	}
	return s.Refresh()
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
