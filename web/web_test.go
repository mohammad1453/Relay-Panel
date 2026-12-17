package web

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"relay/activity"
	"relay/core"
	"relay/internal/fakexui"
	"relay/store"
)

const pass = "A-long-test-password!"

type noBot struct{}

func (noBot) NewCode(int64) (string, error) { return "", core.Err("telegram_off") }
func (noBot) BotName() string               { return "" }
func (noBot) Test(int64) error              { return nil }
func (noBot) Check() error                  { return nil }
func (noBot) SendBackup() error             { return nil }

type site struct {
	t        *testing.T
	srv      *httptest.Server
	svc      *core.Service
	panel    *fakexui.Panel
	reseller core.Who
	other    core.Who
}

func newSite(t *testing.T) *site {
	dir := t.TempDir()
	st, _ := store.Open(filepath.Join(dir, "data.json"))
	log, _ := activity.Open(filepath.Join(dir, "activity.log"), 365)
	t.Cleanup(func() { log.Close() })
	st.Update(func(d *store.Data) error {
		d.Settings.XUIURL, d.Settings.XUIToken = "http://127.0.0.1:1/x/", "t"
		return nil
	})
	panel := fakexui.New()
	svc := core.New(st, log)
	svc.Transport = panel
	svc.Connect()
	svc.Bootstrap("admin", pass)
	svc.Refresh()
	var admin core.Who
	st.Read(func(d *store.Data) { admin = core.Who{ID: d.Admin().ID} })
	exp := time.Now().Add(30 * 24 * time.Hour).Unix()
	r1, _ := svc.CreateReseller(admin, core.ResellerForm{Username: "seller", Password: pass, Tag: "seller", Volume: "100", Expires: exp, Inbounds: []int{1, 2}})
	r2, _ := svc.CreateReseller(admin, core.ResellerForm{Username: "other", Password: pass, Tag: "other", Volume: "100", Expires: exp, Inbounds: []int{1}})
	st.Update(func(d *store.Data) error {
		for _, u := range d.Users {
			u.MustChange = false
		}
		return nil
	})
	srv, err := New(svc, noBot{}, "/secret", false)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &site{t: t, srv: ts, svc: svc, panel: panel, reseller: core.Who{ID: r1}, other: core.Who{ID: r2}}
}

type browser struct {
	t    *testing.T
	c    *http.Client
	base string
	csrf string
}

var csrfRE = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

func (s *site) browser() *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{t: s.t, base: s.srv.URL + "/secret", c: &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (b *browser) get(path string) (int, string) {
	resp, err := b.c.Get(b.base + path)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if m := csrfRE.FindSubmatch(raw); m != nil {
		b.csrf = string(m[1])
	}
	return resp.StatusCode, string(raw)
}

func (b *browser) post(path string, form url.Values) (int, string) {
	if form.Get("csrf") == "" {
		form.Set("csrf", b.csrf)
	}
	req, _ := http.NewRequest("POST", b.base+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := b.c.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location") + string(raw)
}

func (b *browser) login(user string) {
	b.get("/login")
	code, where := b.post("/login", url.Values{"username": {user}, "password": {pass}})
	if code != 303 || !strings.HasPrefix(where, "/secret/") {
		b.t.Fatalf("login %s: %d %s", user, code, where)
	}
	b.get("/")
}

func TestPanelIsHiddenWithoutSecretPath(t *testing.T) {
	s := newSite(t)
	resp, _ := http.Get(s.srv.URL + "/login")
	if resp.StatusCode != 404 {
		t.Fatalf("got %d", resp.StatusCode)
	}
}

func TestLoginAndHeaders(t *testing.T) {
	s := newSite(t)
	b := s.browser()
	code, _ := b.get("/")
	if code != 303 {
		t.Fatalf("anonymous dashboard: %d", code)
	}
	b.get("/login")
	if code, body := b.post("/login", url.Values{"username": {"admin"}, "password": {"wrong-password-xx"}}); code != 401 || !strings.Contains(body, "Wrong username") {
		t.Fatalf("bad login: %d", code)
	}
	b.login("admin")
	resp, _ := b.c.Get(b.base + "/")
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") || resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Fatal("missing security headers")
	}
}

func TestLoginRateLimit(t *testing.T) {
	s := newSite(t)
	b := s.browser()
	for i := 0; i < 8; i++ {
		b.get("/login")
		b.post("/login", url.Values{"username": {"admin"}, "password": {"nope-nope-nope"}})
	}
	b.get("/login")
	if code, _ := b.post("/login", url.Values{"username": {"admin"}, "password": {pass}}); code != 429 {
		t.Fatalf("9th attempt from one address should be blocked, got %d", code)
	}
}

func TestCSRFIsChecked(t *testing.T) {
	s := newSite(t)
	b := s.browser()
	b.login("seller")
	code, where := b.post("/customers/new", url.Values{"csrf": {"forged"}, "email": {"evil"}, "volume": {"1"}})
	if code != 303 || !strings.Contains(where, "session_expired") {
		t.Fatalf("forged form: %d %s", code, where)
	}
	var n int
	s.svc.Store.Read(func(d *store.Data) { n = len(d.Customers) })
	if n != 0 {
		t.Fatal("forged form created a customer")
	}
}

func TestResellerSeesOnlyOwnCustomersAndNoAdminPages(t *testing.T) {
	s := newSite(t)
	cid, err := s.svc.CreateCustomer(s.other, core.CustomerForm{Email: "not-yours", Volume: "1", Enable: true, Seconds: 48 * 3600, Inbounds: []int{1}})
	if err != nil {
		t.Fatal(err)
	}
	b := s.browser()
	b.login("seller")
	if code, _ := b.get("/customers/" + itoa(cid)); code != 404 {
		t.Fatalf("other reseller's customer: %d", code)
	}
	if _, body := b.get("/customers"); strings.Contains(body, "not-yours") {
		t.Fatal("list shows another reseller's customer")
	}
	for _, p := range []string{"/resellers", "/settings", "/requests", "/inbounds", "/settings/backup/download"} {
		if code, _ := b.get(p); code != 403 {
			t.Fatalf("%s: %d", p, code)
		}
	}
	if code, _ := b.post("/customers/"+itoa(cid)+"/delete", url.Values{}); code != 303 {
		t.Fatal("delete of another's customer")
	}
	var still bool
	s.svc.Store.Read(func(d *store.Data) { still = d.Customer(cid) != nil })
	if !still {
		t.Fatal("reseller deleted another reseller's customer")
	}
}

func TestCreateCustomerThroughForm(t *testing.T) {
	s := newSite(t)
	b := s.browser()
	b.login("seller")
	b.get("/customers/new")
	code, where := b.post("/customers/new", url.Values{"email": {"ali-phone"}, "volume": {"10"}, "enable": {"on"}, "time": {"new"}, "days": {"3"}, "hours": {"6"}, "inbounds": {"1"}})
	if code != 303 || !strings.Contains(where, "customer_created") {
		t.Fatalf("create: %d %s", code, where)
	}
	if s.panel.Client("ali-phone") == nil {
		t.Fatal("not in 3X-UI")
	}
	// Too much data: the form comes back with the error next to the field.
	b.get("/customers/new")
	code, body := b.post("/customers/new", url.Values{"email": {"big-one"}, "volume": {"500"}, "enable": {"on"}, "days": {"3"}, "inbounds": {"1"}})
	if code != 400 || !strings.Contains(body, "Not enough data left") || !strings.Contains(body, `value="big-one"`) {
		t.Fatalf("quota error: %d", code)
	}
	c := s.panel.Client("ali-phone")
	end := int64(c["expiryTime"].(float64))
	if want := time.Now().Add(78 * time.Hour).UnixMilli(); end < want-60000 || end > want+60000 {
		t.Fatalf("3 days 6 hours ended at %d, want about %d", end, want)
	}
	// Edit: "keep" leaves the end alone; "add" stacks on what is left.
	var cid int64
	s.svc.Store.Read(func(d *store.Data) { cid = d.CustomerByEmail("ali-phone").ID })
	edit := "/customers/" + itoa(cid) + "/edit"
	_, page := b.get(edit)
	if !strings.Contains(page, "Keep as it is") || strings.Contains(page, `type="datetime-local"`) {
		t.Fatal("edit form has no keep choice or still a date picker")
	}
	b.post(edit, url.Values{"volume": {"10"}, "enable": {"on"}, "time": {"keep"}, "days": {"99"}, "inbounds": {"1"}})
	if got := int64(s.panel.Client("ali-phone")["expiryTime"].(float64)); got != end {
		t.Fatalf("keep moved the end by %d ms", got-end)
	}
	b.post(edit, url.Values{"volume": {"10"}, "enable": {"on"}, "time": {"add"}, "days": {"1"}, "hours": {"0"}, "inbounds": {"1"}})
	if got := int64(s.panel.Client("ali-phone")["expiryTime"].(float64)); got != end+86400000 {
		t.Fatalf("add moved the end by %d ms", got-end)
	}
	code, body = b.post(edit, url.Values{"volume": {"10"}, "enable": {"on"}, "time": {"new"}, "days": {"0"}, "hours": {"0"}, "inbounds": {"1"}})
	if code != 400 || !strings.Contains(body, "at least 1 hour") {
		t.Fatalf("zero time accepted: %d", code)
	}
}

func TestBulkPageLetsYouPickCustomers(t *testing.T) {
	s := newSite(t)
	var ids []int64
	for _, n := range []string{"c-one", "c-two", "c-three"} {
		id, err := s.svc.CreateCustomer(s.reseller, core.CustomerForm{Email: n, Volume: "1", Enable: true, Seconds: 48 * 3600, Inbounds: []int{1}})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	b := s.browser()
	b.login("seller")
	b.get("/customers")
	// From the list with one ticked: all are listed, only that one is ticked.
	code, page := b.post("/bulk", url.Values{"stage": {"choose"}, "ids": {itoa(ids[1])}})
	if code != 200 || strings.Count(page, `class="pick-row"`) != 3 || strings.Count(page, " checked>") < 1 || !strings.Contains(page, `value="`+itoa(ids[1])+`" checked`) {
		t.Fatalf("picker: %d", code)
	}
	// Nothing ticked on the bulk page: nothing happens.
	code, page = b.post("/bulk", url.Values{"stage": {"preview"}, "picking": {"1"}, "action": {"disable"}})
	if !strings.Contains(page, "Tick at least one customer") {
		t.Fatalf("empty pick: %d", code)
	}
	code, page = b.post("/bulk", url.Values{"stage": {"preview"}, "picking": {"1"}, "action": {"time"}, "days": {"2"}, "ids": {itoa(ids[0]), itoa(ids[2])}})
	if code != 200 || !strings.Contains(page, "2 will change") {
		t.Fatalf("time preview: %d", code)
	}
}

func TestEveryPageRenders(t *testing.T) {
	s := newSite(t)
	cid, _ := s.svc.CreateCustomer(s.reseller, core.CustomerForm{Email: "ali-phone", Volume: "5", Enable: true, Seconds: 48 * 3600, Inbounds: []int{1}})
	s.svc.CreateRequest(s.other, "10", 5, "please")
	admin := s.browser()
	admin.login("admin")
	for _, p := range []string{"/", "/customers", "/customers?view=expiring&sort=name", "/customers/new", "/customers/" + itoa(cid), "/customers/" + itoa(cid) + "/edit",
		"/customers/" + itoa(cid) + "/links", "/resellers", "/resellers/new", "/resellers/" + itoa(s.reseller.ID), "/resellers/" + itoa(s.reseller.ID) + "?tab=plan",
		"/resellers/" + itoa(s.reseller.ID) + "?tab=activity", "/resellers/" + itoa(s.reseller.ID) + "?tab=danger", "/inbounds", "/requests",
		"/activity", "/activity?problems=1&type=customers&from=2020-01-01", "/activity.csv", "/settings", "/account", "/bulk"} {
		if code, body := admin.get(p); code != 200 || strings.Contains(body, "page error") {
			t.Fatalf("admin %s: %d", p, code)
		}
	}
	seller := s.browser()
	seller.login("seller")
	for _, p := range []string{"/", "/customers", "/customers/" + itoa(cid), "/customers/" + itoa(cid) + "/edit", "/activity", "/activity.csv", "/account", "/requests/new"} {
		if code, _ := seller.get(p); code != 200 {
			t.Fatalf("reseller %s: %d", p, code)
		}
	}
	code, where := seller.post("/bulk", url.Values{"stage": {"preview"}, "action": {"disable"}, "ids": {itoa(cid)}})
	if code != 200 || !strings.Contains(where, "will change") {
		t.Fatalf("bulk preview: %d", code)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// A slow 3X-UI must not slow down pages: Relay used to hold a lock while
// waiting for 3X-UI, and every page that needed it waited too.
func TestPagesStayFastWhileXUIIsSlow(t *testing.T) {
	s := newSite(t)
	b := s.browser()
	b.login("seller")
	s.panel.SetDelay(3 * time.Second)
	go s.svc.Refresh() // a background refresh now waits 3 s for each 3X-UI answer
	time.Sleep(100 * time.Millisecond)
	for _, p := range []string{"/", "/customers", "/customers/new", "/activity"} {
		start := time.Now()
		if code, _ := b.get(p); code != 200 {
			t.Fatalf("%s: %d", p, code)
		}
		if took := time.Since(start); took > time.Second {
			t.Fatalf("%s took %v while 3X-UI was slow", p, took)
		}
	}
	s.panel.SetDelay(0)
}

func TestCompressedPagesAndCachedFiles(t *testing.T) {
	s := newSite(t)
	req, _ := http.NewRequest("GET", s.srv.URL+"/secret/login", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatal("page not compressed")
	}
	req, _ = http.NewRequest("GET", s.srv.URL+"/secret/static/app.css?v=1", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err = http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("Content-Encoding") != "gzip" || !strings.Contains(resp.Header.Get("Cache-Control"), "immutable") {
		t.Fatalf("css headers: %v", resp.Header)
	}
}

func TestPagesReadXUIOnlyWhenDataIsOld(t *testing.T) {
	s := newSite(t)
	var mu sync.Mutex
	clock := time.Now()
	s.svc.Clock = func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	later := func(d time.Duration) { mu.Lock(); clock = clock.Add(d); mu.Unlock() }
	cid, _ := s.svc.CreateCustomer(s.reseller, core.CustomerForm{Email: "ali-phone", Volume: "5", Enable: true, Seconds: 48 * 3600, Inbounds: []int{1}})
	s.svc.Refresh()
	b := s.browser()
	b.login("seller")

	// Fresh data (read less than a minute ago): pages don't ask 3X-UI.
	s.panel.ClearCalls()
	for _, p := range []string{"/", "/customers", "/customers/" + itoa(cid)} {
		b.get(p)
	}
	if n := s.panel.Count(""); n != 0 {
		t.Fatalf("fresh pages asked 3X-UI %d times", n)
	}

	// Data older than a minute: the page reads first and shows the new usage.
	s.panel.SetUsage("ali-phone", 3*store.GB)
	later(2 * time.Minute)
	_, page := b.get("/customers")
	if s.panel.Count("") == 0 || !strings.Contains(page, "3 <span") || strings.Contains(page, "data-syncing") {
		t.Fatalf("old data was not read before the page (%d calls)", s.panel.Count(""))
	}
	s.panel.ClearCalls()
	b.get("/customers")
	if s.panel.Count("") != 0 {
		t.Fatal("read again within a minute")
	}

	// A slow 3X-UI: the page comes from memory, marked to reload once the read ends.
	s.panel.SetDelay(2500 * time.Millisecond)
	later(2 * time.Minute)
	start := time.Now()
	_, page = b.get("/customers")
	if time.Since(start) > 2400*time.Millisecond || !strings.Contains(page, `data-syncing="/secret/sync/wait"`) || !strings.Contains(page, "Syncing") {
		t.Fatalf("slow read: waited %v, marked %v", time.Since(start), strings.Contains(page, "data-syncing"))
	}
	if code, _ := b.get("/sync/wait"); code != 204 {
		t.Fatalf("sync/wait %d", code)
	}
	s.panel.SetDelay(0)
	if _, page = b.get("/customers"); strings.Contains(page, "data-syncing") {
		t.Fatal("still syncing after the read ended")
	}
	// Pages that don't show customers never read 3X-UI.
	later(2 * time.Minute)
	s.panel.ClearCalls()
	b.get("/account")
	b.get("/activity")
	if s.panel.Count("") != 0 {
		t.Fatalf("account/activity asked 3X-UI")
	}
}

func TestQRCode(t *testing.T) {
	svg := string(qrSVG("vless://3be2451b-490a-4de2-9d89-5c9ded7e6b5e@example.com:443?type=ws#ali"))
	if !strings.HasPrefix(svg, `<svg class="qr"`) || !strings.Contains(svg, "h1v1h-1z") {
		t.Fatalf("no QR drawn: %.80s", svg)
	}
	if qrSVG("") != "" || qrSVG(strings.Repeat("x", 5000)) != "" {
		t.Fatal("empty or too long text should draw nothing")
	}
}
