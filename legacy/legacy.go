// Package legacy imports data from Relay 1.x (the Python version): its
// SQLite database app.db, or a backup archive made by its backup.sh
// (relay-*.tar.gz, which holds app.db and app.env).
package legacy

import (
	"archive/tar"
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"relay/store"
)

// Is reports whether a file looks like old Relay data (SQLite or a backup archive).
func Is(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 16)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	if strings.HasPrefix(string(head), "SQLite format 3") {
		return true
	}
	return len(head) > 2 && head[0] == 0x1f && head[1] == 0x8b && strings.HasSuffix(path, ".tar.gz")
}

// Import reads old Relay data and returns it in the new format.
func Import(path string) (*store.Data, error) {
	dbPath, env := path, map[string]string{}
	if strings.HasSuffix(path, ".tar.gz") || strings.HasSuffix(path, ".tgz") {
		dir, err := os.MkdirTemp("", "relay-import-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(dir)
		if err := extract(path, dir); err != nil {
			return nil, err
		}
		dbPath = filepath.Join(dir, "app.db")
		env = readEnv(filepath.Join(dir, "app.env"))
	} else if e := readEnv(filepath.Join(filepath.Dir(path), "app.env")); len(e) > 0 {
		env = e
	} else {
		env = readEnv("/etc/3xui-reseller/app.env")
	}
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var appID int64
	if err := db.QueryRow("PRAGMA application_id").Scan(&appID); err != nil || appID != 0x58525253 {
		return nil, errors.New("this is not a Relay 1.x database")
	}
	return convert(db, env)
}

// extract takes app.db and app.env out of an old backup archive.
func extract(archive, dir string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	tr := tar.NewReader(zr)
	found := false
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		name := filepath.Base(h.Name)
		if h.Typeflag != tar.TypeReg || (name != "app.db" && name != "app.env") {
			continue // only these two files, never paths from the archive
		}
		out, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, io.LimitReader(tr, 4<<30))
		out.Close()
		if err != nil {
			return err
		}
		found = found || name == "app.db"
	}
	if !found {
		return errors.New("the archive has no app.db; is it a Relay backup?")
	}
	return nil
}

func readEnv(path string) map[string]string {
	out := map[string]string{}
	raw, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(raw), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || strings.HasPrefix(k, "#") {
			continue
		}
		if strings.HasPrefix(v, `"`) {
			var s string
			if json.Unmarshal([]byte(v), &s) == nil {
				v = s
			}
		}
		out[k] = v
	}
	return out
}

func convert(db *sql.DB, env map[string]string) (*store.Data, error) {
	d := store.New()
	d.State.ImportedFrom = "Relay 1.x on " + time.Now().Format("2006-01-02")
	var maxID int64
	seen := func(id int64) {
		if id > maxID {
			maxID = id
		}
	}

	// Settings from the old configuration file and the old Settings page.
	st := &d.Settings
	st.XUIURL, st.XUIToken, st.XUIUser, st.XUIPassword = env["XUI_URL"], env["XUI_TOKEN"], env["XUI_USERNAME"], env["XUI_PASSWORD"]
	st.LinkHost, st.SubURL = env["XUI_LINK_HOST"], env["XUI_SUB_URL"]
	st.Port, _ = strconv.Atoi(env["APP_PORT"])
	st.Path = env["APP_BASE_PATH"]
	state := map[string]string{}
	rows, err := db.Query("SELECT key, value FROM state")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var k, v string
		rows.Scan(&k, &v)
		state[k] = v
	}
	rows.Close()
	if v, ok := state["setting:sub_url"]; ok && v != "" {
		st.SubURL = v
	}
	if state["setting:remote_changes"] == "ask" {
		st.RemoteChanges = "ask"
	}
	st.TelegramToken = state["setting:tg_token"]
	st.TelegramOn = state["setting:tg_enabled"] == "1"
	if h, err := strconv.Atoi(state["setting:tg_report_hour"]); err == nil {
		st.ReportHour = h
	}

	// Inbounds.
	rows, err = db.Query("SELECT id, name, protocol, port, available, metadata FROM inbounds")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var ib store.Inbound
		var meta string
		var available int
		rows.Scan(&ib.ID, &ib.Name, &ib.Protocol, &ib.Port, &available, &meta)
		ib.Enabled = available == 1
		ib.Network, ib.Path = streamOf(meta)
		d.Inbounds = append(d.Inbounds, &ib)
	}
	rows.Close()

	// Users (deleted resellers are left out).
	users := map[int64]*store.User{}
	rows, err = db.Query("SELECT id, username, password_hash, role, coalesce(tag,''), suspended, must_change, notes, created, coalesce(last_login,0) FROM users WHERE deleted=0")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		u := &store.User{}
		var suspended, must int
		rows.Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Role, &u.Tag, &suspended, &must, &u.Notes, &u.Created, &u.LastLogin)
		u.Suspended, u.MustChange = suspended == 1, must == 1
		users[u.ID] = u
		d.Users = append(d.Users, u)
		seen(u.ID)
	}
	rows.Close()
	rows, err = db.Query("SELECT user_id, inbound_id FROM permissions ORDER BY inbound_id")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var uid int64
		var iid int
		rows.Scan(&uid, &iid)
		if u := users[uid]; u != nil {
			u.Inbounds = append(u.Inbounds, iid)
		}
	}
	rows.Close()

	// One plan per reseller: their newest grant. Changes that were still waiting
	// for 3X-UI count as sold, so the plan is never too generous.
	rows, err = db.Query("SELECT user_id, allowance, sold, reserved, starts, expires FROM grants ORDER BY closed DESC, id")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var uid int64
		p := &store.Plan{}
		var sold, reserved int64
		rows.Scan(&uid, &p.Size, &sold, &reserved, &p.Started, &p.Expires)
		p.Sold = sold + reserved
		if u := users[uid]; u != nil && u.Role == "reseller" {
			u.Plan = p // later rows (open, newest) win
		}
	}
	rows.Close()
	for _, u := range users {
		if u.Role == "reseller" && u.Plan == nil {
			u.Plan = &store.Plan{Size: store.GB, Started: u.Created, Expires: u.Created + 1}
		}
	}

	// What each customer paid for, from the old ledger.
	paid := map[int64]int64{}
	rows, err = db.Query("SELECT customer_id, kind, amount FROM ledger WHERE customer_id IS NOT NULL AND kind IN ('sale','refund')")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var cid, amount int64
		var kind string
		rows.Scan(&cid, &kind, &amount)
		if kind == "sale" {
			paid[cid] += amount
		} else {
			paid[cid] -= amount
		}
	}
	rows.Close()

	// Customers that exist (active, or still being set up).
	placements := map[int64][]int{}
	rows, err = db.Query("SELECT customer_id, inbound_id FROM placements ORDER BY inbound_id")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var cid int64
		var iid int
		rows.Scan(&cid, &iid)
		placements[cid] = append(placements[cid], iid)
	}
	rows.Close()
	rows, err = db.Query("SELECT id, user_id, email, payload, package, created, coalesce(used,0), coalesce(telemetry_at,0), coalesce(remote_expiry,0), coalesce(online,0) FROM customers WHERE status IN ('active','pending') ORDER BY id")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		c := &store.Customer{}
		var payload string
		var online int
		rows.Scan(&c.ID, &c.OwnerID, &c.Email, &payload, &c.Limit, &c.Created, &c.Used, &c.Seen, &c.Expiry, &online)
		owner := users[c.OwnerID]
		if owner == nil {
			continue
		}
		if err := json.Unmarshal([]byte(payload), &c.Client); err != nil || c.Client == nil {
			continue
		}
		c.Online = online == 1
		c.Inbound = placements[c.ID]
		if c.Expiry == 0 {
			c.Expiry = store.Int(c.Client, "expiryTime")
		}
		if owner.Role == "reseller" {
			c.Paid = min(max(0, paid[c.ID]), c.Limit)
		}
		d.Customers = append(d.Customers, c)
		seen(c.ID)
	}
	rows.Close()

	// Requests.
	rows, err = db.Query("SELECT id, user_id, volume, days, note, status, created, coalesce(decided_by,0), coalesce(decided,0), answer FROM requests ORDER BY id")
	if err == nil {
		for rows.Next() {
			r := &store.Request{}
			rows.Scan(&r.ID, &r.UserID, &r.Volume, &r.Days, &r.Note, &r.Status, &r.Created, &r.DecidedBy, &r.Decided, &r.Answer)
			if users[r.UserID] != nil {
				d.Requests = append(d.Requests, r)
				seen(r.ID)
			}
		}
		rows.Close()
	}

	// Telegram links.
	rows, err = db.Query("SELECT user_id, chat_id, name, prefs, linked FROM telegram_links")
	if err == nil {
		for rows.Next() {
			var uid int64
			l := &store.TGLink{Prefs: map[string]bool{}}
			var prefs string
			rows.Scan(&uid, &l.ChatID, &l.Name, &prefs, &l.Linked)
			json.Unmarshal([]byte(prefs), &l.Prefs)
			if u := users[uid]; u != nil {
				u.Telegram = l
			}
		}
		rows.Close()
	}

	// Plan movements (the last 1000) so resellers keep their recent history.
	rows, err = db.Query(`SELECT l.user_id, l.kind, l.amount, l.created, coalesce(c.email,''), coalesce(a.username,'Relay')
		FROM ledger l LEFT JOIN customers c ON c.id=l.customer_id LEFT JOIN users a ON a.id=l.actor
		WHERE l.kind IN ('grant','adjust','sale','refund') ORDER BY l.id DESC LIMIT 1000`)
	if err == nil {
		var moves []*store.Move
		for rows.Next() {
			m := &store.Move{}
			rows.Scan(&m.UserID, &m.Kind, &m.Amount, &m.At, &m.Customer, &m.By)
			if m.Kind == "grant" {
				m.Kind = "plan"
			}
			m.Customer, _, _ = strings.Cut(m.Customer, "~deleted-")
			if users[m.UserID] != nil {
				moves = append(moves, m)
			}
		}
		rows.Close()
		for i := len(moves) - 1; i >= 0; i-- {
			d.Moves = append(d.Moves, moves[i])
		}
	}

	if d.Admin() == nil {
		return nil, errors.New("the old database has no admin account")
	}
	d.NextID = maxID + 1
	d.Events = append(d.Events, &store.Event{ID: d.NewID(), At: time.Now().Unix(), Kind: "import", Category: "system", Icon: "download", Tone: "info",
		Text: fmt.Sprintf("data was imported from Relay 1.x: %d resellers, %d customers", len(d.Resellers()), len(d.Customers))})
	return d, nil
}

// streamOf reads the transport and path of an inbound from the old metadata.
func streamOf(meta string) (network, path string) {
	var m map[string]any
	if json.Unmarshal([]byte(meta), &m) != nil {
		return "", ""
	}
	stream, _ := m["streamSettings"].(map[string]any)
	if s, ok := m["streamSettings"].(string); ok {
		json.Unmarshal([]byte(s), &stream)
	}
	if stream == nil {
		return "", ""
	}
	network, _ = stream["network"].(string)
	for _, key := range []string{"wsSettings", "httpupgradeSettings", "xhttpSettings", "splithttpSettings"} {
		if x, ok := stream[key].(map[string]any); ok {
			if p, ok := x["path"].(string); ok && p != "" {
				path = p
			}
		}
	}
	if x, ok := stream["grpcSettings"].(map[string]any); ok {
		if p, ok := x["serviceName"].(string); ok && p != "" {
			path = p
		}
	}
	return network, path
}
