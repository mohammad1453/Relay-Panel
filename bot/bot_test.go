package bot

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"relay/core"
	"relay/internal/fakexui"
	"relay/store"
)

// fakeTelegram records what the bot sends and hands out queued updates.
type fakeTelegram struct {
	mu      sync.Mutex
	sent    []string
	docs    []string
	updates []map[string]any
}

func (f *fakeTelegram) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	var result any = true
	switch method {
	case "getMe":
		result = map[string]any{"username": "relay_test_bot"}
	case "getUpdates":
		result = f.updates
		f.updates = nil
	case "sendMessage":
		var m map[string]any
		raw, _ := io.ReadAll(r.Body)
		json.Unmarshal(raw, &m)
		f.sent = append(f.sent, m["text"].(string))
	case "sendDocument":
		r.ParseMultipartForm(10 << 20)
		_, h, _ := r.FormFile("document")
		f.docs = append(f.docs, h.Filename)
	}
	json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": result})
}

func (f *fakeTelegram) messages() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.sent, "\n---\n")
}

func TestLinkAlertsAndDailyBackup(t *testing.T) {
	st, _ := store.Open(filepath.Join(t.TempDir(), "data.json"))
	st.Update(func(d *store.Data) error {
		d.Settings.XUIURL, d.Settings.XUIToken = "http://127.0.0.1:1/x/", "t"
		d.Settings.TelegramToken, d.Settings.TelegramOn, d.Settings.BackupTime = "1:abc", true, "03:30"
		return nil
	})
	panel := fakexui.New()
	svc := core.New(st)
	svc.Transport = panel
	svc.Connect()
	svc.Bootstrap("admin", "A-long-test-password!")
	svc.Sync()
	var admin int64
	st.Read(func(d *store.Data) { admin = d.Admin().ID })

	tg := &fakeTelegram{}
	srv := httptest.NewServer(tg)
	defer srv.Close()
	b := New(svc, func() string { return "http://203.0.113.5:2096/p" })
	b.APIBase = srv.URL

	// The admin links their chat with a code from the Account page.
	code, err := b.NewCode(admin)
	if err != nil {
		t.Fatal(err)
	}
	tg.updates = []map[string]any{{"update_id": 1, "message": map[string]any{"text": "/start " + code, "chat": map[string]any{"id": 42, "type": "private", "first_name": "Ad"}}}}
	if err := b.step(0); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tg.messages(), "Connected to Relay as <b>admin</b>") {
		t.Fatalf("link reply: %s", tg.messages())
	}

	// A reseller asks for data: the admin gets the request with buttons.
	b.scanEvents() // sets the starting point
	id, _ := svc.CreateReseller(admin, core.ResellerForm{Username: "seller", Password: "A-long-test-password!", Tag: "seller", Volume: "10", Expires: time.Now().Add(48 * time.Hour).Unix(), Inbounds: []int{1}})
	if err := svc.CreateRequest(id, "50", 0, "more please"); err != nil {
		t.Fatal(err)
	}
	b.scanEvents()
	b.flush()
	if !strings.Contains(tg.messages(), "<b>seller</b> asks for <b>50 GB</b>") {
		t.Fatalf("request alert missing: %s", tg.messages())
	}

	// The daily backup goes out once, at the chosen time.
	b.DailyBackup(time.Date(2026, 6, 1, 3, 0, 0, 0, time.Local))
	b.DailyBackup(time.Date(2026, 6, 1, 3, 31, 0, 0, time.Local))
	b.DailyBackup(time.Date(2026, 6, 1, 4, 30, 0, 0, time.Local))
	if len(tg.docs) != 1 || !strings.HasPrefix(tg.docs[0], "relay-backup-") {
		t.Fatalf("backups sent: %v", tg.docs)
	}
}
