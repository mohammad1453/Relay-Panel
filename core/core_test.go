package core

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"relay/activity"
	"relay/internal/fakexui"
	"relay/store"
	"relay/xui"
)

type env struct {
	t        *testing.T
	s        *Service
	panel    *fakexui.Panel
	admin    Who
	reseller Who
	now      time.Time
}

const testPassword = "A-long-test-password!"

func setup(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "data.json"))
	if err != nil {
		t.Fatal(err)
	}
	log, err := activity.Open(filepath.Join(dir, "activity.log"), 365)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })
	e := &env{t: t, panel: fakexui.New(), now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
	st.Update(func(d *store.Data) error {
		d.Settings.XUIURL, d.Settings.XUIToken = "http://127.0.0.1:2053/x/", "token"
		return nil
	})
	e.s = New(st, log)
	e.s.Clock = func() time.Time { return e.now }
	e.s.Transport = e.panel
	e.s.Connect()
	if err := e.s.Bootstrap("admin", testPassword); err != nil {
		t.Fatal(err)
	}
	st.Read(func(d *store.Data) { e.admin = Who{ID: d.Admin().ID, IP: "10.0.0.1"} })
	e.refresh()
	id, err := e.s.CreateReseller(e.admin, ResellerForm{Username: "seller", Password: testPassword, Tag: "seller", Volume: "100",
		Expires: e.now.Unix() + 30*86400, Inbounds: []int{1, 2, 3}})
	if err != nil {
		t.Fatal(err)
	}
	e.reseller = Who{ID: id, IP: "198.51.100.7"}
	return e
}

func (e *env) refresh() {
	e.t.Helper()
	if err := e.s.Refresh(); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) plan() store.Plan {
	var p store.Plan
	e.s.Store.Read(func(d *store.Data) { p = *d.User(e.reseller.ID).Plan })
	return p
}

func (e *env) customer(id int64) *store.Customer {
	var c *store.Customer
	e.s.Store.Read(func(d *store.Data) {
		if x := d.Customer(id); x != nil {
			copy := *x
			c = &copy
		}
	})
	return c
}

func (e *env) form(gb string) CustomerForm {
	return CustomerForm{Volume: gb, Enable: true, Time: "new", Seconds: 10 * 86400, Inbounds: []int{1}}
}

func (e *env) create(name, gb string) int64 {
	e.t.Helper()
	f := e.form(gb)
	f.Email = name
	id, err := e.s.CreateCustomer(e.reseller, f)
	if err != nil {
		e.t.Fatalf("create %s: %v", name, err)
	}
	return id
}

func (e *env) last(kind string) activity.Entry {
	e.t.Helper()
	list, _ := e.s.Log.Query(activity.Filter{Kind: kind}, 0, 1)
	if len(list) == 0 {
		e.t.Fatalf("no %s in the log", kind)
	}
	return list[0]
}

func gb(n float64) int64 { return int64(n * float64(store.GB)) }

func TestCreateChargesPlanAndLogsIt(t *testing.T) {
	e := setup(t)
	id := e.create("ali-phone", "10")
	if p := e.plan(); p.Sold != gb(10) || p.Held != 0 {
		t.Fatalf("plan %+v", p)
	}
	if c := e.customer(id); c.Paid != gb(10) || e.panel.Client("ali-phone") == nil {
		t.Fatalf("customer %+v", c)
	}
	l := e.last("customer_create")
	if l.IP != "198.51.100.7" || l.Actor != "seller" || l.Charge != gb(10) || l.Left == nil || *l.Left != gb(90) || len(l.Changes) == 0 {
		t.Fatalf("log %+v", l)
	}
	f := e.form("95")
	f.Email = "too-big"
	if _, err := e.s.CreateCustomer(e.reseller, f); Code(err) != "insufficient_quota" {
		t.Fatalf("want insufficient_quota, got %v", err)
	}
}

// The reported bug: editing a customer who is online must just work.
func TestEditOnlineCustomer(t *testing.T) {
	e := setup(t)
	id := e.create("ali", "10")
	e.panel.Online = []string{"ali"}
	e.panel.SetUsage("ali", gb(3))
	e.refresh()
	f := e.form("20")
	f.Comment = "paid"
	if err := e.s.UpdateCustomer(e.reseller, id, f); err != nil {
		t.Fatalf("edit online customer: %v", err)
	}
	if got := e.panel.Client("ali"); got["totalGB"] != float64(gb(20)) || got["comment"] != "paid" {
		t.Fatalf("3X-UI has %v", got)
	}
	if p := e.plan(); p.Sold != gb(20) {
		t.Fatalf("sold %s", GBText(p.Sold))
	}
	l := e.last("customer_edit")
	if l.Charge != gb(10) || !hasChange(l, "Data limit", "10 GB", "20 GB") || !hasChange(l, "Note", "", "paid") {
		t.Fatalf("log %+v", l)
	}
}

// 3X-UI turned the customer off by itself (data used up) or the admin
// changed it there: Relay edits from what 3X-UI has now, no refusal.
func TestEditAfterChangesInXUI(t *testing.T) {
	e := setup(t)
	id := e.create("ali", "10")
	e.refresh()
	e.panel.Edit("ali", map[string]any{"enable": false, "comment": "set in panel", "totalGB": float64(gb(15))})
	f := e.form("15")
	f.Comment = "set in panel"
	if err := e.s.UpdateCustomer(e.reseller, id, f); err != nil {
		t.Fatal(err)
	}
	if e.panel.Client("ali")["enable"] != true {
		t.Fatal("not turned on")
	}
	if p := e.plan(); p.Sold != gb(10) {
		t.Fatalf("5 GB added in 3X-UI is free: sold %s", GBText(p.Sold))
	}
}

func TestEditAfterRefreshReachesXUI(t *testing.T) {
	e := setup(t)
	id := e.create("ali", "10")
	e.refresh()
	e.refresh()
	for i := 0; i < 3; i++ {
		if err := e.s.SetEnabled(e.reseller, id, i%2 == 1); err != nil {
			t.Fatalf("toggle %d: %v", i, err)
		}
	}
	if err := e.s.UpdateCustomer(e.reseller, id, e.form("30")); err != nil {
		t.Fatal(err)
	}
	if e.panel.Client("ali")["totalGB"] != float64(gb(30)) {
		t.Fatal("edit lost")
	}
}

func TestLowerLimitRefundsUnused(t *testing.T) {
	e := setup(t)
	id := e.create("ali", "30")
	e.panel.SetUsage("ali", gb(5))
	if err := e.s.UpdateCustomer(e.reseller, id, e.form("8")); err != nil {
		t.Fatal(err)
	}
	if p := e.plan(); p.Sold != gb(8) {
		t.Fatalf("30→8 with 5 used returns 22: sold %s", GBText(p.Sold))
	}
	if l := e.last("customer_edit"); l.Refund != gb(22) {
		t.Fatalf("log refund %s", GBText(l.Refund))
	}
}

func TestDeleteActiveCustomerReturnsUnusedData(t *testing.T) {
	e := setup(t)
	id := e.create("ali-phone", "10")
	e.panel.SetUsage("ali-phone", gb(3))
	if err := e.s.DeleteCustomer(e.reseller, id); err != nil {
		t.Fatal(err)
	}
	if p := e.plan(); p.Sold != gb(3) {
		t.Fatalf("sold %s", GBText(p.Sold))
	}
	if e.customer(id) != nil || e.panel.Client("ali-phone") != nil {
		t.Fatal("customer still exists")
	}
	l := e.last("customer_delete")
	if l.Refund != gb(7) || l.Flag != "quick_delete" {
		t.Fatalf("log %+v", l)
	}
}

func TestDeleteExpiredOrUsedUpReturnsNothing(t *testing.T) {
	e := setup(t)
	old := e.create("old", "10")
	heavy := e.create("heavy", "10")
	e.panel.SetUsage("heavy", gb(12))
	e.now = e.now.Add(11 * 24 * time.Hour)
	e.s.DeleteCustomer(e.reseller, old)
	e.s.DeleteCustomer(e.reseller, heavy)
	if p := e.plan(); p.Sold != gb(20) {
		t.Fatalf("sold %s", GBText(p.Sold))
	}
}

func TestAdminDeleteAlsoRefunds(t *testing.T) {
	e := setup(t)
	id := e.create("ali", "10")
	if err := e.s.DeleteCustomer(e.admin, id); err != nil {
		t.Fatal(err)
	}
	if p := e.plan(); p.Sold != 0 {
		t.Fatalf("sold %s", GBText(p.Sold))
	}
	if l := e.last("customer_delete"); l.Actor != "admin" || l.Owner != "seller" || l.Flag != "" {
		t.Fatalf("log %+v", l)
	}
}

func TestFirstUseNeverConnectedIsRefunded(t *testing.T) {
	e := setup(t)
	id, err := e.s.CreateCustomer(e.reseller, CustomerForm{Email: "new", Volume: "20", Enable: true, FirstUse: true, Seconds: 30 * 86400, Inbounds: []int{1}})
	if err != nil {
		t.Fatal(err)
	}
	e.s.DeleteCustomer(e.reseller, id)
	if p := e.plan(); p.Sold != 0 {
		t.Fatalf("sold %s", GBText(p.Sold))
	}
}

func TestGiftFromAdminIsNotRefunded(t *testing.T) {
	e := setup(t)
	id := e.create("ali", "10")
	e.panel.Edit("ali", map[string]any{"totalGB": float64(gb(50))})
	e.s.DeleteCustomer(e.reseller, id)
	if p := e.plan(); p.Sold != 0 {
		t.Fatalf("only the 10 GB paid come back: sold %s", GBText(p.Sold))
	}
}

func TestRefusedChangeShowsReasonAndChargesNothing(t *testing.T) {
	e := setup(t)
	id := e.create("ali", "10")
	e.panel.Refuse = "client subId contains an invalid character"
	err := e.s.UpdateCustomer(e.reseller, id, e.form("30"))
	if Code(err) != "remote_rejected" || xui.Message(err) != "client subId contains an invalid character" {
		t.Fatalf("got %v", err)
	}
	if p := e.plan(); p.Sold != gb(10) || p.Held != 0 {
		t.Fatalf("plan %+v", p)
	}
	l := e.last("customer_edit")
	if l.Result != "refused" || l.Reason != "client subId contains an invalid character" || !hasChange(l, "Data limit", "10 GB", "30 GB") {
		t.Fatalf("log %+v", l)
	}
}

func TestLostAnswerButAppliedIsCharged(t *testing.T) {
	e := setup(t)
	id := e.create("ali", "10")
	e.panel.Mode = "timeout" // 3X-UI applies the change, the answer is lost
	err := e.s.UpdateCustomer(e.reseller, id, e.form("20"))
	e.panel.Mode = ""
	if err == nil {
		t.Fatal("the lost answer should still be reported")
	}
	if p := e.plan(); p.Sold != gb(20) || p.Held != 0 {
		t.Fatalf("applied change must be charged: %+v", p)
	}
}

func TestUnreachableXUIChargesNothing(t *testing.T) {
	e := setup(t)
	e.panel.Mode = "unavailable"
	f := e.form("10")
	f.Email = "xx"
	if _, err := e.s.CreateCustomer(e.reseller, f); Code(err) != "remote_unavailable" {
		t.Fatal(err)
	}
	if p := e.plan(); p.Held != 0 || p.Sold != 0 {
		t.Fatalf("plan %+v", p)
	}
	if l := e.last("customer_create"); l.Result != "failed" {
		t.Fatalf("log %+v", l)
	}
}

func TestRefreshLogsChangesMadeInXUIButNotRelaysOwn(t *testing.T) {
	e := setup(t)
	id := e.create("ali", "10")
	e.refresh()
	e.s.UpdateCustomer(e.reseller, id, e.form("12"))
	e.refresh()
	if list, _ := e.s.Log.Query(activity.Filter{Kind: "xui_change"}, 0, 5); len(list) != 0 {
		t.Fatalf("Relay's own edit logged as a 3X-UI change: %+v", list)
	}
	e.panel.Edit("ali", map[string]any{"totalGB": float64(gb(40)), "enable": false})
	e.refresh()
	l := e.last("xui_change")
	if l.Owner != "seller" || !hasChange(l, "Data limit", "12 GB", "40 GB") || !hasChange(l, "Can connect", "On", "Off") {
		t.Fatalf("log %+v", l)
	}
}

func TestDeletedInXUIIsForgottenWithoutRefund(t *testing.T) {
	e := setup(t)
	id := e.create("ali", "10")
	e.create("other", "5")
	e.panel.Remove("ali")
	e.refresh()
	if e.customer(id) != nil {
		t.Fatal("still there")
	}
	if p := e.plan(); p.Sold != gb(15) {
		t.Fatalf("sold %s", GBText(p.Sold))
	}
	e.last("xui_delete")
}

func TestEmptyListNeedsTwoRefreshes(t *testing.T) {
	e := setup(t)
	id := e.create("ali", "10")
	e.panel.Remove("ali")
	e.refresh()
	if e.customer(id) == nil {
		t.Fatal("forgotten after one empty list")
	}
	e.refresh()
	if e.customer(id) != nil {
		t.Fatal("kept after two empty lists")
	}
}

func TestManyMissingAreKeptUntilConfirmed(t *testing.T) {
	e := setup(t)
	names := []string{"c1", "c2", "c3", "c4", "c5"}
	var ids []int64
	for _, n := range names {
		ids = append(ids, e.create(n, "1"))
	}
	for _, n := range names {
		e.panel.Remove(n)
	}
	e.refresh()
	e.refresh()
	e.refresh()
	if e.customer(ids[0]) == nil {
		t.Fatal("forgotten although all went missing at once")
	}
	if err := e.s.RemoveMissing(e.admin); err != nil {
		t.Fatal(err)
	}
	if e.customer(ids[0]) != nil {
		t.Fatal("kept after the admin confirmed")
	}
}

func TestSuspendedResellerCustomersTurnOffAndBackOn(t *testing.T) {
	e := setup(t)
	id := e.create("ali", "10")
	e.refresh()
	e.s.UpdateReseller(e.admin, e.reseller.ID, ResellerForm{Username: "seller", Suspended: true, Inbounds: []int{1, 2, 3}})
	e.refresh()
	if e.panel.Client("ali")["enable"] != false || !e.customer(id).ForcedOff {
		t.Fatal("not turned off")
	}
	if l := e.last("reseller_suspend"); !hasChange(l, "Suspended", "No", "Yes") {
		t.Fatalf("log %+v", l)
	}
	e.s.UpdateReseller(e.admin, e.reseller.ID, ResellerForm{Username: "seller", Suspended: false, Inbounds: []int{1, 2, 3}})
	e.refresh()
	if e.panel.Client("ali")["enable"] != true || e.customer(id).ForcedOff {
		t.Fatal("not turned back on")
	}
}

func TestPlanExpiredBlocksSales(t *testing.T) {
	e := setup(t)
	e.now = e.now.Add(31 * 24 * time.Hour)
	f := e.form("1")
	f.Email = "xx"
	if _, err := e.s.CreateCustomer(e.reseller, f); Code(err) != "plan_expired" {
		t.Fatal(err)
	}
}

func TestRequestApproval(t *testing.T) {
	e := setup(t)
	if err := e.s.CreateRequest(e.reseller, "50", 10, "busy"); err != nil {
		t.Fatal(err)
	}
	var rid int64
	e.s.Store.Read(func(d *store.Data) { rid = d.Requests[0].ID })
	if err := e.s.DecideRequest(e.admin, rid, true, "", "", "ok"); err != nil {
		t.Fatal(err)
	}
	if p := e.plan(); p.Size != gb(150) || p.Expires != e.now.Unix()+40*86400 {
		t.Fatalf("plan %+v", p)
	}
	if l := e.last("request_approved"); l.Left == nil || len(l.Changes) == 0 {
		t.Fatalf("log %+v", l)
	}
}

func TestBulkMove(t *testing.T) {
	e := setup(t)
	a := e.create("aa", "1")
	b := e.create("bb", "1")
	e.refresh()
	plan, err := e.s.PlanBulk(e.reseller, []int64{a, b}, "move", []int{2}, BulkExtra{})
	if err != nil {
		t.Fatal(err)
	}
	id, err := e.s.StartBulk(e.reseller, "move", plan, "Move to Inbound 2")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		done := false
		e.s.Store.Read(func(d *store.Data) { done = d.Job(id).Status == "finished" })
		if done {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := e.panel.Client("bb")["inboundIds"].([]any); len(got) != 1 || got[0] != float64(2) {
		t.Fatalf("inbounds %v", got)
	}
}

func TestFailedSignInIsLoggedWithIP(t *testing.T) {
	e := setup(t)
	if e.s.Login("seller", "wrong-password-123", "203.0.113.9") != 0 {
		t.Fatal("wrong password accepted")
	}
	l := e.last("login_failed")
	if l.IP != "203.0.113.9" || l.Reason != "wrong password" || l.Owner != "seller" {
		t.Fatalf("log %+v", l)
	}
}

func TestRefundFormula(t *testing.T) {
	cases := []struct{ old, new, used, paid, want int64 }{
		{100, 70, 10, 100, 30}, {100, 5, 80, 100, 20}, {50, 0, 5, 10, 5}, {10, 0, 12, 10, 0}, {10, 0, 0, 10, 10}, {10, 20, 0, 10, 0},
	}
	for _, c := range cases {
		if got := Refund(c.old, c.new, c.used, c.paid); got != c.want {
			t.Errorf("Refund(%d,%d,%d,%d)=%d want %d", c.old, c.new, c.used, c.paid, got, c.want)
		}
	}
}

func TestPasswordHashFromOldVersion(t *testing.T) {
	old := "$argon2id$v=19$m=65536,t=3,p=2$fwoUmXLt9JA4gRmDX+uCAg$mZEH3ihG+gL1VTckd1MXUmSGAcja06R8PEdMbkV4jP4"
	if !CheckPassword(old, testPassword) || CheckPassword(old, "wrong-password-123") {
		t.Fatal("old hash check")
	}
}

func hasChange(e activity.Entry, field, before, after string) bool {
	for _, c := range e.Changes {
		if c[0] == field && strings.TrimSpace(c[1]) == before && strings.TrimSpace(c[2]) == after {
			return true
		}
	}
	return false
}

func (e *env) pulse() {
	e.t.Helper()
	if err := e.s.Pulse(); err != nil {
		e.t.Fatal(err)
	}
}

func TestPulseReadsUsageAndOnlineInOneSmallRequest(t *testing.T) {
	e := setup(t)
	e.create("ali", "10")
	e.refresh()
	e.pulse() // learns 3X-UI's revision
	e.panel.SetUsage("ali", gb(3))
	e.panel.SetOnline("ali")
	e.panel.ClearCalls()
	e.pulse()
	if n := e.panel.Count("GET clients/list") + e.panel.Count("GET inbounds/list"); n != 0 {
		t.Fatalf("pulse did a full read (%d list requests)", n)
	}
	if e.panel.Count("GET inbounds/trafficSnapshot") != 1 {
		t.Fatalf("calls %v", e.panel.Calls)
	}
	rec := e.s.Live.Client("ali")
	if rec == nil || rec.Up+rec.Down != gb(3) || !e.s.Live.Online("ali") {
		t.Fatalf("live record %+v online=%v", rec, e.s.Live.Online("ali"))
	}
	e.panel.SetOnline()
	e.pulse()
	if e.s.Live.Online("ali") {
		t.Fatal("still online")
	}
}

func TestPulseDoesFullReadWhenSomethingElseChangedInXUI(t *testing.T) {
	e := setup(t)
	e.create("ali", "10")
	e.refresh()
	e.pulse()
	e.pulse()
	e.panel.Edit("ali", map[string]any{"totalGB": float64(gb(40))})
	e.panel.ClearCalls()
	e.pulse()
	if e.panel.Count("GET clients/list") != 1 {
		t.Fatalf("no full read after a change: %v", e.panel.Calls)
	}
	if got := xui.Num(e.s.Live.Client("ali").Raw["totalGB"]); got != gb(40) {
		t.Fatalf("limit %d", got)
	}
	if l := e.last("xui_change"); !hasChange(l, "Data limit", "10 GB", "40 GB") {
		t.Fatalf("log %+v", l)
	}
	e.panel.ClearCalls()
	e.pulse()
	if e.panel.Count("GET clients/list") != 0 {
		t.Fatal("full read repeated without a change")
	}
}

func TestOlderXUIIsRefused(t *testing.T) {
	e := setup(t)
	e.panel.Version = "3.11.2"
	e.s.Connect() // a fresh connection checks the version again
	if err := e.s.Refresh(); Code(err) != "remote_too_old" {
		t.Fatalf("got %v", err)
	}
}

func TestPulseWhileXUIDownKeepsLastValues(t *testing.T) {
	e := setup(t)
	e.create("ali", "10")
	e.refresh()
	e.pulse()
	e.panel.Mode = "unavailable"
	if err := e.s.Pulse(); err == nil {
		t.Fatal("no error")
	}
	if e.s.Live.Client("ali") == nil || !e.s.Live.Status().Failing {
		t.Fatal("lost the last values or no failure shown")
	}
	e.panel.Mode = ""
	e.pulse()
	if e.s.Live.Status().Failing {
		t.Fatal("still failing")
	}
}

func TestPulseFallsBackWhenQuickReadBreaks(t *testing.T) {
	e := setup(t)
	e.create("ali", "10")
	e.refresh()
	e.pulse()
	e.panel.NoSnap = true // 3X-UI now answers the quick read with "not found"
	e.panel.SetUsage("ali", gb(4))
	e.pulse()
	if rec := e.s.Live.Client("ali"); rec.Up+rec.Down != gb(4) || e.s.Live.Status().Failing {
		t.Fatalf("usage %d failing %v", rec.Up+rec.Down, e.s.Live.Status().Failing)
	}
}

func TestTimeKeepNewAddAndFirstUseAfterConnecting(t *testing.T) {
	e := setup(t)
	id := e.create("ali", "10") // ends in 10 days
	end := e.s.Live.Client("ali").Expiry
	keep := e.form("12")
	keep.Time = "keep"
	if err := e.s.UpdateCustomer(e.reseller, id, keep); err != nil || e.s.Live.Client("ali").Expiry != end {
		t.Fatalf("keep moved the end: %v", err)
	}
	add := e.form("12")
	add.Time, add.Seconds = "add", 3*3600
	if err := e.s.UpdateCustomer(e.reseller, id, add); err != nil || e.s.Live.Client("ali").Expiry != end+3*3600*1000 {
		t.Fatalf("add: %v %d", err, e.s.Live.Client("ali").Expiry-end)
	}
	// Already connected: "start at first connection" means from now, no error.
	e.panel.SetUsage("ali", gb(1))
	e.refresh()
	again := e.form("12")
	again.Time, again.Seconds, again.FirstUse = "new", 2*86400+5*3600, true
	if err := e.s.UpdateCustomer(e.reseller, id, again); err != nil {
		t.Fatal(err)
	}
	if got := e.s.Live.Client("ali").Expiry; got != e.now.UnixMilli()+(2*86400+5*3600)*1000 {
		t.Fatalf("expiry %d", got)
	}
	// Never connected: waits for the first connection; hours are kept.
	wid, err := e.s.CreateCustomer(e.reseller, CustomerForm{Email: "test", Volume: "0.5", Enable: true, FirstUse: true, Seconds: 3 * 3600, Inbounds: []int{1}})
	if err != nil || e.s.Live.Client("test").Expiry != -3*3600*1000 {
		t.Fatalf("first use: %v", err)
	}
	add.Volume = "0.5"
	if err := e.s.UpdateCustomer(e.reseller, wid, add); err != nil || e.s.Live.Client("test").Expiry != -6*3600*1000 {
		t.Fatalf("add to waiting: %v %d", err, e.s.Live.Client("test").Expiry)
	}
	if _, err := e.s.CreateCustomer(e.reseller, CustomerForm{Email: "tiny", Volume: "1", Enable: true, Seconds: 1800, Inbounds: []int{1}}); Code(err) != "invalid_expiry" {
		t.Fatalf("30 minutes accepted: %v", err)
	}
}

func TestBulkAddTime(t *testing.T) {
	e := setup(t)
	a, b := e.create("a1", "5"), e.create("b1", "5")
	endA := e.s.Live.Client("a1").Expiry
	plan, err := e.s.PlanBulk(e.reseller, []int64{a}, "time", nil, BulkExtra{Seconds: 7 * 86400})
	if err != nil || len(plan) != 1 {
		t.Fatalf("plan %v %d", err, len(plan))
	}
	job, err := e.s.StartBulk(e.reseller, "time", plan, "Add time")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		done := false
		e.s.Store.Read(func(d *store.Data) { done = d.Job(job).Status == "finished" })
		if done {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := e.s.Live.Client("a1").Expiry; got != endA+7*86400*1000 {
		t.Fatalf("a1 end moved by %d", got-endA)
	}
	if e.customer(b) == nil || e.s.Live.Client("b1").Expiry != endA {
		t.Fatal("b1 was not picked but changed")
	}
}

func TestResellerPasswordsAreFreeAdminOnesAreNot(t *testing.T) {
	e := setup(t)
	id, err := e.s.CreateReseller(e.admin, ResellerForm{Username: "easy", Password: "1234", Tag: "easy", Volume: "10",
		Expires: e.now.Unix() + 86400, Inbounds: []int{1}})
	if err != nil {
		t.Fatalf("short reseller password refused: %v", err)
	}
	e.s.Store.Read(func(d *store.Data) {
		if d.User(id).MustChange {
			t.Fatal("reseller must change the password at first sign-in")
		}
	})
	if err := e.s.ChangePassword(Who{ID: id}, "1234", "a"); err != nil {
		t.Fatalf("one-letter reseller password refused: %v", err)
	}
	if err := e.s.ChangePassword(e.admin, testPassword, "short"); Code(err) != "admin_password_policy" {
		t.Fatalf("short admin password: %v", err)
	}
	if _, err := e.s.CreateReseller(e.admin, ResellerForm{Username: "empty", Password: "", Tag: "empty", Volume: "10",
		Expires: e.now.Unix() + 86400, Inbounds: []int{1}}); err == nil {
		t.Fatal("empty password accepted")
	}
}

func TestResetUsageChargesWhatWasUsed(t *testing.T) {
	e := setup(t)
	id := e.create("ali", "10")
	if err := e.s.ResetUsage(e.reseller, id); Code(err) != "nothing_to_reset" {
		t.Fatalf("reset with no usage: %v", err)
	}
	e.panel.SetUsage("ali", gb(4))
	e.refresh()
	before := e.plan().Sold
	if err := e.s.ResetUsage(e.reseller, id); err != nil {
		t.Fatal(err)
	}
	if rec := e.s.Live.Client("ali"); rec.Up+rec.Down != 0 {
		t.Fatalf("still used %d", rec.Up+rec.Down)
	}
	if got := e.plan().Sold - before; got != gb(4) {
		t.Fatalf("charged %s GB, want 4", GBText(got))
	}
	if c := e.customer(id); c.Paid != gb(14) {
		t.Fatalf("paid %s", GBText(c.Paid))
	}
	l := e.last("customer_reset")
	if l.Charge != gb(4) || !hasChange(l, "Used", "4 GB", "0 GB") || l.IP != e.reseller.IP {
		t.Fatalf("log %+v", l)
	}
	// Deleting right after gives back the whole limit: it was paid twice over.
	e.s.DeleteCustomer(e.reseller, id)
	if p := e.plan(); p.Sold != gb(4) {
		t.Fatalf("after delete sold %s, want 4 (the data really used)", GBText(p.Sold))
	}
}

func TestResetUsageNeedsPlanRoom(t *testing.T) {
	e := setup(t)
	id := e.create("big", "95")
	e.panel.SetUsage("big", gb(50))
	e.refresh()
	if err := e.s.ResetUsage(e.reseller, id); Code(err) != "insufficient_quota" {
		t.Fatalf("got %v", err)
	}
	if rec := e.s.Live.Client("big"); rec.Up+rec.Down != gb(50) {
		t.Fatal("reset without paying")
	}
}

func TestBulkAddDataChargesThePlan(t *testing.T) {
	e := setup(t)
	a := e.create("a1", "5")
	before := e.plan().Sold
	plan, err := e.s.PlanBulk(e.reseller, []int64{a}, "data", nil, BulkExtra{Bytes: gb(3)})
	if err != nil || len(plan) != 1 || plan[0].State != "waiting" {
		t.Fatalf("plan %v", err)
	}
	job, err := e.s.StartBulk(e.reseller, "data", plan, "Add data")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		done := false
		e.s.Store.Read(func(d *store.Data) { done = d.Job(job).Status == "finished" })
		if done {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := xui.Num(e.s.Live.Client("a1").Raw["totalGB"]); got != gb(8) {
		t.Fatalf("limit %s", GBText(got))
	}
	if got := e.plan().Sold - before; got != gb(3) {
		t.Fatalf("charged %s", GBText(got))
	}
}

func TestLastOnlineFromXUIAndFromPulses(t *testing.T) {
	e := setup(t)
	e.create("ali", "10")
	e.create("sara", "10")
	e.panel.Seen = map[string]int64{"ali": 1_700_000_000_000}
	e.refresh()
	if got := e.s.Live.LastSeen("ali"); got != 1_700_000_000_000 {
		t.Fatalf("ali last seen %d", got)
	}
	e.pulse()
	e.panel.SetOnline("sara")
	e.pulse()
	if got := e.s.Live.LastSeen("sara"); got != e.now.UnixMilli() {
		t.Fatalf("sara last seen %d, want now", got)
	}
}

func TestResetRefusedWhenTimeEnded(t *testing.T) {
	e := setup(t)
	id := e.create("old", "10")
	e.panel.SetUsage("old", gb(10))
	e.panel.Edit("old", map[string]any{"expiryTime": float64(e.now.Add(-time.Hour).UnixMilli())})
	e.refresh()
	before := e.plan().Sold
	if err := e.s.ResetUsage(e.reseller, id); Code(err) != "reset_expired" {
		t.Fatalf("got %v", err)
	}
	if e.plan().Sold != before {
		t.Fatal("charged anyway")
	}
	// After adding time the reset works.
	f := e.form("10")
	f.Time, f.Seconds = "add", 30*86400
	if err := e.s.UpdateCustomer(e.reseller, id, f); err != nil {
		t.Fatal(err)
	}
	if err := e.s.ResetUsage(e.reseller, id); err != nil {
		t.Fatalf("reset after adding time: %v", err)
	}
}

func TestEventSyncReadsOnceForManyAndOnlyWhenOld(t *testing.T) {
	e := setup(t)
	e.create("ali", "10")
	e.refresh()
	e.panel.ClearCalls()
	if !e.s.SyncIfOld(time.Minute, time.Second) || e.panel.Count("") != 0 {
		t.Fatal("fresh data was read again")
	}
	e.now = e.now.Add(2 * time.Minute)
	e.panel.SetDelay(200 * time.Millisecond)
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); e.s.SyncIfOld(time.Minute, 2*time.Second) }()
	}
	wg.Wait()
	e.panel.SetDelay(0)
	if n := e.panel.Count("GET inbounds/trafficSnapshot") + e.panel.Count("GET clients/list"); n == 0 || n > 2 {
		t.Fatalf("10 pages at once made %d reads", n)
	}
	// Nothing happens without an event: no reads while Relay sits idle.
	e.panel.ClearCalls()
	time.Sleep(300 * time.Millisecond)
	if e.panel.Count("") != 0 {
		t.Fatal("read 3X-UI without an event")
	}
}
