package core

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"relay/internal/fakexui"
	"relay/store"
	"relay/xui"
)

type env struct {
	t        *testing.T
	s        *Service
	panel    *fakexui.Panel
	admin    int64
	reseller int64
	now      time.Time
}

const testPassword = "A-long-test-password!"

func setup(t *testing.T) *env {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "data.json"))
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, panel: fakexui.New(), now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
	st.Update(func(d *store.Data) error {
		d.Settings.XUIURL = "http://127.0.0.1:2053/x/"
		d.Settings.XUIToken = "token"
		return nil
	})
	e.s = New(st)
	e.s.Clock = func() time.Time { return e.now }
	e.s.Transport = e.panel
	e.s.Connect()
	if err := e.s.Bootstrap("admin", testPassword); err != nil {
		t.Fatal(err)
	}
	st.Read(func(d *store.Data) { e.admin = d.Admin().ID })
	e.sync()
	id, err := e.s.CreateReseller(e.admin, ResellerForm{Username: "seller", Password: testPassword, Tag: "seller", Volume: "100",
		Expires: e.now.Unix() + 30*86400, Inbounds: []int{1, 2, 3}})
	if err != nil {
		t.Fatal(err)
	}
	e.reseller = id
	return e
}

func (e *env) sync() {
	e.t.Helper()
	if err := e.s.Sync(); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) plan() store.Plan {
	var p store.Plan
	e.s.Store.Read(func(d *store.Data) { p = *d.User(e.reseller).Plan })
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

func (e *env) create(name, gb string) int64 {
	e.t.Helper()
	id, result, err := e.s.CreateCustomer(e.reseller, CustomerForm{Email: name, Volume: gb, Enable: true, Expiry: (e.now.Unix() + 10*86400) * 1000, Inbounds: []int{1}})
	if err != nil || result != Done {
		e.t.Fatalf("create %s: %v %s", name, err, result)
	}
	return id
}

func gb(n float64) int64 { return int64(n * float64(store.GB)) }

func TestCreateChargesPlan(t *testing.T) {
	e := setup(t)
	id := e.create("ali-phone", "10")
	if p := e.plan(); p.Sold != gb(10) || p.Held != 0 {
		t.Fatalf("plan %+v", p)
	}
	c := e.customer(id)
	if c.Paid != gb(10) || c.Limit != gb(10) || e.panel.Client("ali-phone") == nil {
		t.Fatalf("customer %+v", c)
	}
	if _, _, err := e.s.CreateCustomer(e.reseller, CustomerForm{Email: "big", Volume: "95", Enable: true, Expiry: (e.now.Unix() + 86400) * 1000, Inbounds: []int{1}}); Code(err) != "insufficient_quota" {
		t.Fatalf("want insufficient_quota, got %v", err)
	}
}

func TestDeleteActiveCustomerReturnsUnusedData(t *testing.T) {
	e := setup(t)
	id := e.create("ali-phone", "10")
	e.panel.SetUsage("ali-phone", gb(3))
	if result, err := e.s.DeleteCustomer(e.reseller, id); err != nil || result != Done {
		t.Fatal(err, result)
	}
	if p := e.plan(); p.Sold != gb(3) {
		t.Fatalf("want 3 GB sold after refund of 7 GB, got %s", GBText(p.Sold))
	}
	if e.customer(id) != nil || e.panel.Client("ali-phone") != nil {
		t.Fatal("customer still exists")
	}
}

func TestDeleteExpiredCustomerReturnsNothing(t *testing.T) {
	e := setup(t)
	id := e.create("old", "10")
	e.panel.SetUsage("old", gb(1))
	e.now = e.now.Add(11 * 24 * time.Hour) // past the customer's end, plan still active
	if _, err := e.s.DeleteCustomer(e.reseller, id); err != nil {
		t.Fatal(err)
	}
	if p := e.plan(); p.Sold != gb(10) {
		t.Fatalf("expired customer must not refund, sold=%s", GBText(p.Sold))
	}
}

func TestDeleteUsedUpCustomerReturnsNothing(t *testing.T) {
	e := setup(t)
	id := e.create("heavy", "10")
	e.panel.SetUsage("heavy", gb(12))
	if _, err := e.s.DeleteCustomer(e.reseller, id); err != nil {
		t.Fatal(err)
	}
	if p := e.plan(); p.Sold != gb(10) {
		t.Fatalf("sold=%s", GBText(p.Sold))
	}
}

func TestAdminDeleteAlsoRefunds(t *testing.T) {
	e := setup(t)
	id := e.create("ali", "10")
	if _, err := e.s.DeleteCustomer(e.admin, id); err != nil {
		t.Fatal(err)
	}
	if p := e.plan(); p.Sold != 0 {
		t.Fatalf("sold=%s", GBText(p.Sold))
	}
}

func TestFirstUseCustomerNeverConnectedIsRefunded(t *testing.T) {
	e := setup(t)
	id, _, err := e.s.CreateCustomer(e.reseller, CustomerForm{Email: "new", Volume: "20", Enable: true, FirstUse: true, Days: 30, Inbounds: []int{1}})
	if err != nil {
		t.Fatal(err)
	}
	e.s.DeleteCustomer(e.reseller, id)
	if p := e.plan(); p.Sold != 0 {
		t.Fatalf("sold=%s", GBText(p.Sold))
	}
}

func TestEditChargesIncreaseAndRefundsDecrease(t *testing.T) {
	e := setup(t)
	id := e.create("ali", "10")
	c := e.customer(id)
	form := CustomerForm{Volume: "30", Enable: true, Expiry: store.Int(c.Client, "expiryTime"), Inbounds: []int{1, 2}}
	if r, err := e.s.UpdateCustomer(e.reseller, id, form); err != nil || r != Done {
		t.Fatal(err, r)
	}
	if p := e.plan(); p.Sold != gb(30) {
		t.Fatalf("sold=%s", GBText(p.Sold))
	}
	e.panel.SetUsage("ali", gb(5))
	form.Volume = "8"
	if _, err := e.s.UpdateCustomer(e.reseller, id, form); err != nil {
		t.Fatal(err)
	}
	if p := e.plan(); p.Sold != gb(8) {
		t.Fatalf("reduce 30->8 with 5 used returns 22, sold=%s", GBText(p.Sold))
	}
	if got := e.panel.Client("ali")["inboundIds"].([]any); len(got) != 2 {
		t.Fatalf("inbounds %v", got)
	}
}

func TestGiftFromAdminIsNotRefunded(t *testing.T) {
	e := setup(t)
	id := e.create("ali", "10")
	e.panel.Edit("ali", map[string]any{"totalGB": float64(gb(50))}) // admin adds 40 GB in 3X-UI
	e.sync()
	c := e.customer(id)
	if c.Limit != gb(50) || c.Paid != gb(10) || c.Undo == nil {
		t.Fatalf("accept: %+v", c)
	}
	e.s.DeleteCustomer(e.reseller, id)
	if p := e.plan(); p.Sold != 0 {
		t.Fatalf("only the 10 GB paid come back, sold=%s", GBText(p.Sold))
	}
}

func TestUndoRemoteChange(t *testing.T) {
	e := setup(t)
	id := e.create("ali", "10")
	e.panel.Edit("ali", map[string]any{"totalGB": float64(gb(50)), "comment": "vip"})
	e.sync()
	if err := e.s.UndoRemote(e.admin, id); err != nil {
		t.Fatal(err)
	}
	if c := e.customer(id); c.Limit != gb(10) || e.panel.Client("ali")["comment"] != "" {
		t.Fatalf("undo: %+v %v", c, e.panel.Client("ali"))
	}
}

func TestAskModeWaitsForAdmin(t *testing.T) {
	e := setup(t)
	e.s.Store.Update(func(d *store.Data) error { d.Settings.RemoteChanges = "ask"; return nil })
	id := e.create("ali", "10")
	e.panel.Edit("ali", map[string]any{"enable": false})
	e.sync()
	if c := e.customer(id); c.Issue != "changed" {
		t.Fatalf("issue %q", c.Issue)
	}
	if _, err := e.s.SetEnabled(e.reseller, id, true); Code(err) != "remote_changed" {
		t.Fatalf("edit while changed: %v", err)
	}
	if err := e.s.AcceptRemote(e.admin, id); err != nil {
		t.Fatal(err)
	}
	if c := e.customer(id); c.Issue != "" || store.Bool(c.Client, "enable", true) {
		t.Fatalf("after accept %+v", c)
	}
}

func TestCustomerDeletedInXUIIsRemovedWithoutRefund(t *testing.T) {
	e := setup(t)
	id := e.create("ali", "10")
	e.create("other", "5")
	e.panel.Remove("ali")
	e.sync()
	if e.customer(id) != nil {
		t.Fatal("still there")
	}
	if p := e.plan(); p.Sold != gb(15) {
		t.Fatalf("sold=%s", GBText(p.Sold))
	}
}

func TestEmptyClientListNeedsTwoSyncs(t *testing.T) {
	e := setup(t)
	id := e.create("ali", "10")
	e.panel.Remove("ali")
	e.sync()
	if e.customer(id) == nil {
		t.Fatal("removed after one empty list")
	}
	e.sync()
	if e.customer(id) != nil {
		t.Fatal("kept after two empty lists")
	}
}

func TestLostCreateIsCancelledAfterSyncs(t *testing.T) {
	e := setup(t)
	e.create("keep", "1")
	e.panel.Mode = "drop"
	id, result, err := e.s.CreateCustomer(e.reseller, CustomerForm{Email: "lost", Volume: "10", Enable: true, Expiry: (e.now.Unix() + 86400) * 1000, Inbounds: []int{1}})
	if err != nil || result != Waiting {
		t.Fatal(err, result)
	}
	if p := e.plan(); p.Held != gb(10) {
		t.Fatalf("held %s", GBText(p.Held))
	}
	e.panel.Mode = ""
	for i := 0; i < 3; i++ {
		e.now = e.now.Add(30 * time.Second)
		e.sync()
	}
	if e.customer(id) != nil {
		t.Fatal("lost create not cancelled")
	}
	if p := e.plan(); p.Held != 0 || p.Sold != gb(1) {
		t.Fatalf("plan %+v", p)
	}
}

// The answer to a create is lost but 3X-UI applied it: reading back confirms it.
func TestTimedOutCreateIsConfirmed(t *testing.T) {
	e := setup(t)
	e.panel.Mode = "timeout"
	id, result, _ := e.s.CreateCustomer(e.reseller, CustomerForm{Email: "slow", Volume: "10", Enable: true, Expiry: (e.now.Unix() + 86400) * 1000, Inbounds: []int{1}})
	if result != Done {
		t.Fatal(result)
	}
	e.panel.Mode = ""
	e.sync()
	if c := e.customer(id); c == nil || c.Pending != nil {
		t.Fatalf("%+v", c)
	}
	if p := e.plan(); p.Sold != gb(10) || p.Held != 0 {
		t.Fatalf("plan %+v", p)
	}
}

func TestUnreachableXUIChargesNothing(t *testing.T) {
	e := setup(t)
	e.panel.Mode = "unavailable"
	if _, _, err := e.s.CreateCustomer(e.reseller, CustomerForm{Email: "xx", Volume: "10", Enable: true, Expiry: (e.now.Unix() + 86400) * 1000, Inbounds: []int{1}}); Code(err) != "remote_unavailable" {
		t.Fatal(err)
	}
	if p := e.plan(); p.Held != 0 || p.Sold != 0 {
		t.Fatalf("plan %+v", p)
	}
}

func TestSuspendedResellerCustomersTurnOff(t *testing.T) {
	e := setup(t)
	e.create("ali", "10")
	e.s.UpdateReseller(e.admin, e.reseller, ResellerForm{Username: "seller", Suspended: true, Inbounds: []int{1, 2, 3}})
	e.sync()
	if e.panel.Client("ali")["enable"] != false {
		t.Fatal("not turned off")
	}
	e.s.UpdateReseller(e.admin, e.reseller, ResellerForm{Username: "seller", Suspended: false, Inbounds: []int{1, 2, 3}})
	e.sync()
	if e.panel.Client("ali")["enable"] != true {
		t.Fatal("not turned back on")
	}
}

func TestPlanExpiredBlocksSales(t *testing.T) {
	e := setup(t)
	e.now = e.now.Add(31 * 24 * time.Hour)
	if _, _, err := e.s.CreateCustomer(e.reseller, CustomerForm{Email: "xx", Volume: "1", Enable: true, Expiry: (e.now.Unix() + 86400) * 1000, Inbounds: []int{1}}); Code(err) != "plan_expired" {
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
}

func TestBulkMove(t *testing.T) {
	e := setup(t)
	a := e.create("aa", "1")
	b := e.create("bb", "1")
	plan, err := e.s.PlanBulk(e.reseller, []int64{a, b}, "move", []int{2})
	if err != nil {
		t.Fatal(err)
	}
	id, err := e.s.StartBulk(e.reseller, "move", []int{2}, plan, "Move to Inbound 2")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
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

func TestRefundFormula(t *testing.T) {
	cases := []struct{ old, new, used, paid, want int64 }{
		{100, 70, 10, 100, 30},
		{100, 5, 80, 100, 20},
		{50, 0, 5, 10, 5},  // 40 GB gift is given up first
		{10, 0, 12, 10, 0}, // used it all
		{10, 0, 0, 10, 10},
		{10, 20, 0, 10, 0},
	}
	for _, c := range cases {
		if got := Refund(c.old, c.new, c.used, c.paid); got != c.want {
			t.Errorf("Refund(%d,%d,%d,%d)=%d want %d", c.old, c.new, c.used, c.paid, got, c.want)
		}
	}
}

func TestPasswordHashFromOldVersion(t *testing.T) {
	// Made by the Python version (argon2-cffi) for "A-long-test-password!".
	old := "$argon2id$v=19$m=65536,t=3,p=2$fwoUmXLt9JA4gRmDX+uCAg$mZEH3ihG+gL1VTckd1MXUmSGAcja06R8PEdMbkV4jP4"
	if !CheckPassword(old, testPassword) || CheckPassword(old, "wrong-password-123") {
		t.Fatal("old hash check")
	}
	hash, _ := HashPassword(testPassword)
	if !CheckPassword(hash, testPassword) || CheckPassword(hash, "wrong-password-123") {
		t.Fatal("hash check")
	}
}

func TestManyMissingCustomersAreKeptUntilConfirmed(t *testing.T) {
	e := setup(t)
	var ids []int64
	for _, n := range []string{"c1", "c2", "c3", "c4", "c5"} {
		ids = append(ids, e.create(n, "1"))
	}
	for _, n := range []string{"c1", "c2", "c3", "c4", "c5"} {
		e.panel.Remove(n)
	}
	e.sync()
	e.sync()
	e.sync()
	if e.customer(ids[0]) == nil {
		t.Fatal("customers removed although all went missing at once")
	}
	var hold int
	e.s.Store.Read(func(d *store.Data) { hold = d.State.MissingHold })
	if hold != 5 {
		t.Fatalf("hold %d", hold)
	}
	if err := e.s.RemoveMissing(e.admin); err != nil {
		t.Fatal(err)
	}
	if e.customer(ids[0]) != nil {
		t.Fatal("not removed after the admin confirmed")
	}
}

// Real 3X-UI lists allowedIPs as text but wants a list when a client is
// changed. Relay used to send the text back, and 3X-UI refused every edit
// of a customer after its first sync.
func TestEditAfterSyncReachesXUI(t *testing.T) {
	e := setup(t)
	id := e.create("ali", "10")
	e.sync()
	e.sync()
	c := e.customer(id)
	form := CustomerForm{Volume: "20", Enable: true, Comment: "paid", Expiry: store.Int(c.Client, "expiryTime"), Inbounds: []int{1}}
	if r, err := e.s.UpdateCustomer(e.reseller, id, form); err != nil || r != Done {
		t.Fatalf("edit after sync: %v %s", err, r)
	}
	if got := e.panel.Client("ali"); got["comment"] != "paid" || got["totalGB"] != float64(gb(20)) {
		t.Fatalf("3X-UI has %v", got)
	}
	if _, err := e.s.SetEnabled(e.reseller, id, false); err != nil {
		t.Fatal(err)
	}
	if e.panel.Client("ali")["enable"] != false {
		t.Fatal("turn off did not reach 3X-UI")
	}
	// A 3X-UI change accepted automatically, then undone, also reaches 3X-UI.
	e.panel.Edit("ali", map[string]any{"comment": "changed in panel"})
	e.sync()
	if err := e.s.UndoRemote(e.admin, id); err != nil {
		t.Fatal(err)
	}
}

// 3X-UI refuses a change: the person sees 3X-UI's reason at once and nothing is charged.
func TestRefusedChangeShowsReasonAndChargesNothing(t *testing.T) {
	e := setup(t)
	id := e.create("ali", "10")
	c := e.customer(id)
	e.panel.Refuse = "client subId contains an invalid character"
	_, err := e.s.UpdateCustomer(e.reseller, id, CustomerForm{Volume: "30", Enable: true, Expiry: store.Int(c.Client, "expiryTime"), Inbounds: []int{1}})
	if Code(err) != "remote_rejected" || xui.Message(err) != "client subId contains an invalid character" {
		t.Fatalf("got %v", err)
	}
	if p := e.plan(); p.Sold != gb(10) || p.Held != 0 {
		t.Fatalf("plan %+v", p)
	}
	if e.customer(id).Pending != nil {
		t.Fatal("still pending")
	}
}

// Changed in 3X-UI just before an edit: Relay takes the 3X-UI values and asks to save again.
func TestEditRightAfterChangeInXUI(t *testing.T) {
	e := setup(t)
	id := e.create("ali", "10")
	c := e.customer(id)
	e.panel.Edit("ali", map[string]any{"comment": "from panel"})
	_, err := e.s.UpdateCustomer(e.reseller, id, CustomerForm{Volume: "10", Enable: true, Expiry: store.Int(c.Client, "expiryTime"), Inbounds: []int{1}})
	if Code(err) != "remote_changed_taken" {
		t.Fatalf("got %v", err)
	}
	if store.Str(e.customer(id).Client, "comment") != "from panel" {
		t.Fatal("3X-UI values not taken")
	}
	c = e.customer(id)
	if r, err := e.s.UpdateCustomer(e.reseller, id, CustomerForm{Volume: "12", Enable: true, Comment: "from panel", Expiry: store.Int(c.Client, "expiryTime"), Inbounds: []int{1}}); err != nil || r != Done {
		t.Fatalf("second save: %v %s", err, r)
	}
}

// In "Ask me first" mode a waiting customer must not look changed again on
// every sync just because its traffic grows (the bot would alert every minute).
func TestWaitingCustomerStaysStableWhileTrafficGrows(t *testing.T) {
	e := setup(t)
	e.s.Store.Update(func(d *store.Data) error { d.Settings.RemoteChanges = "ask"; return nil })
	id := e.create("ali", "10")
	e.panel.Edit("ali", map[string]any{"comment": "edited"})
	e.sync()
	first := fmt.Sprint(e.customer(id).Remote)
	e.panel.SetUsage("ali", gb(2))
	e.sync()
	if got := fmt.Sprint(e.customer(id).Remote); got != first {
		t.Fatalf("snapshot changed with traffic:\n%s\n%s", first, got)
	}
}
