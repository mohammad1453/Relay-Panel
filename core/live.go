package core

import (
	"strconv"
	"sync"

	"relay/store"
	"relay/xui"
)

// Live is what 3X-UI reported at the last refresh, kept in memory only.
// Pages read it; nothing in it is ever written to disk.
type Live struct {
	mu       sync.RWMutex
	clients  map[string]*xui.Record
	inbounds []store.Inbound
	online   map[string]bool
	at       int64  // time of the last good refresh
	errCode  string // why the last refresh failed, "" when it worked
	errAt    int64
	mode     string
	version  string
	ready    bool // at least one good refresh happened
}

func newLive() *Live { return &Live{clients: map[string]*xui.Record{}, online: map[string]bool{}} }

// Client is one client as 3X-UI last reported it, or nil.
func (l *Live) Client(email string) *xui.Record {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.clients[email]
}

// Online reports whether a client was connected at the last refresh.
func (l *Live) Online(email string) bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.online[email]
}

// Inbounds returns the 3X-UI inbounds.
func (l *Live) Inbounds() []store.Inbound {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.inbounds
}

// Inbound finds one inbound, or nil.
func (l *Live) Inbound(id int) *store.Inbound {
	l.mu.RLock()
	defer l.mu.RUnlock()
	for i := range l.inbounds {
		if l.inbounds[i].ID == id {
			ib := l.inbounds[i]
			return &ib
		}
	}
	return nil
}

// InboundName is an inbound's name, or "#id" when unknown.
func (l *Live) InboundName(id int) string {
	if ib := l.Inbound(id); ib != nil && ib.Name != "" {
		return ib.Name
	}
	return "#" + strconv.Itoa(id)
}

// Status says how the connection to 3X-UI is doing.
type Status struct {
	OK      int64 // time of the last good refresh
	Failing bool
	Code    string
	Mode    string
	Version string
	Ready   bool
}

// Status returns the connection status.
func (l *Live) Status() Status {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return Status{OK: l.at, Failing: l.errCode != "" && l.errAt >= l.at, Code: l.errCode, Mode: l.mode, Version: l.version, Ready: l.ready}
}

// put stores one client after Relay changed it (nil removes it).
func (l *Live) put(email string, rec *xui.Record) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if rec == nil {
		delete(l.clients, email)
		return
	}
	if old := l.clients[email]; old != nil && !rec.HasTraffic {
		rec.Up, rec.Down, rec.HasTraffic = old.Up, old.Down, old.HasTraffic
	}
	l.clients[email] = rec
}
