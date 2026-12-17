// Package xui talks to a 3X-UI panel (MHSanaei/3x-ui), version 3.12 or newer,
// through its client API (/panel/api/clients/*): one client can be on several
// inbounds, and one client is read, changed or reset with one small request.
//
// Nothing here is retried automatically: a failed write may still have
// changed something in 3X-UI, so the caller reads back and decides.
package xui

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Error is a 3X-UI problem with a short code the panel can explain.
// Msg is what 3X-UI itself said, when it said something.
type Error struct {
	Code string
	Msg  string
}

func (e *Error) Error() string {
	if e.Msg != "" {
		return e.Code + ": " + e.Msg
	}
	return e.Code
}

// Message returns what 3X-UI said about err, or "".
func Message(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Msg
	}
	return ""
}

func fail(code string) error { return &Error{Code: code} }

// Code returns the error code of err, or "" if err is not a 3X-UI error.
func Code(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// MinVersion is the oldest 3X-UI Relay works with: 3.12 brought the client
// API Relay uses (one client read, traffic snapshot, reset, last online).
const MinVersion = "3.12.0"

// Protocols whose clients Relay can manage.
var Protocols = []string{"vmess", "vless", "trojan", "shadowsocks", "hysteria", "wireguard", "amneziawg", "mtproto", "tuic"}

// Config is how to reach the panel.
type Config struct {
	URL      string // including the web base path, e.g. http://127.0.0.1:2053/abc/
	Token    string // admin API token (preferred)
	Username string
	Password string
	LinkHost string // public host for generated links
	Timeout  time.Duration
}

// Client is a connection to one 3X-UI panel. It is safe for concurrent use.
//
// No lock is held while waiting for 3X-UI: a slow or unreachable panel only
// slows the request that talks to it, never the pages that just read Relay's data.
type Client struct {
	cfg  Config
	http *http.Client

	mu       sync.Mutex // guards the fields below; never held during network I/O
	loggedIn bool
	csrf     string
	checked  bool // the panel version was checked
	version  string

	authMu sync.Mutex // one sign-in or version check at a time
}

// Record is a client as 3X-UI reports it.
type Record struct {
	Email      string
	InboundIDs []int
	UUID       string
	SubID      string
	Up, Down   int64
	HasTraffic bool
	Expiry     int64
	Raw        map[string]any
}

// Inbound is an inbound as 3X-UI reports it.
type Inbound struct {
	ID       int
	Remark   string
	Protocol string
	Port     int
	Enable   bool
	Settings map[string]any
	Stream   map[string]any
	Raw      map[string]any
}

// New makes a client. Nothing is sent until the first call.
func New(cfg Config) *Client {
	if cfg.Timeout == 0 {
		cfg.Timeout = 20 * time.Second
	}
	jar, _ := cookiejar.New(nil)
	return &Client{
		cfg: cfg,
		http: &http.Client{
			Timeout: cfg.Timeout,
			Jar:     jar,
			// Panels redirect to the login page when the session expired.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: &http.Transport{
				Proxy:               nil, // never send 3X-UI credentials through an environment proxy
				TLSHandshakeTimeout: 10 * time.Second,
				MaxIdleConns:        4,
				IdleConnTimeout:     60 * time.Second,
			},
		},
	}
}

// SetTransport replaces the HTTP transport (tests use a fake panel).
func (c *Client) SetTransport(t http.RoundTripper) { c.http.Transport = t }

// Version is the 3X-UI version, once known.
func (c *Client) Version() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.version
}

// ----- Transport ---------------------------------------------------------------

type form = url.Values

// do sends one request. body is either nil, form values, or anything for JSON.
func (c *Client) do(method, path string, body any, headers map[string]string) (json.RawMessage, error) {
	base := strings.TrimRight(c.cfg.URL, "/") + "/"
	var reader io.Reader
	contentType := ""
	switch b := body.(type) {
	case nil:
	case form:
		reader = strings.NewReader(b.Encode())
		contentType = "application/x-www-form-urlencoded"
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			return nil, fail("remote_schema")
		}
		reader = bytes.NewReader(raw)
		contentType = "application/json"
	}
	req, err := http.NewRequest(method, base+path, reader)
	if err != nil {
		return nil, fail("remote_unconfigured")
	}
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.cfg.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	}
	c.mu.Lock()
	csrf := c.csrf
	c.mu.Unlock()
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	for k, v := range headers {
		if strings.EqualFold(k, "Host") {
			req.Host = v
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fail("remote_unavailable")
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == 401 || resp.StatusCode == 403 || resp.StatusCode >= 300 && resp.StatusCode < 400:
		c.mu.Lock()
		c.loggedIn = false
		c.mu.Unlock()
		return nil, fail("remote_auth")
	case resp.StatusCode == 404:
		return nil, fail("remote_not_found")
	case resp.StatusCode >= 400:
		return nil, fail("remote_unavailable")
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, fail("remote_unavailable")
	}
	var envelope struct {
		Success bool            `json:"success"`
		Msg     string          `json:"msg"`
		Obj     json.RawMessage `json:"obj"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fail("remote_unavailable")
	}
	if !envelope.Success {
		msg := strings.TrimSpace(envelope.Msg)
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return nil, &Error{Code: "remote_rejected", Msg: msg}
	}
	return envelope.Obj, nil
}

func (c *Client) setCSRF(raw json.RawMessage) {
	var token string
	if json.Unmarshal(raw, &token) == nil && token != "" {
		c.mu.Lock()
		c.csrf = token
		c.mu.Unlock()
	}
}

func (c *Client) login() error {
	// Newer panels want a CSRF token for the login form; older ones have no such endpoint.
	if raw, err := c.do("GET", "csrf-token", nil, nil); err == nil {
		c.setCSRF(raw)
	} else if code := Code(err); code != "remote_not_found" && code != "remote_rejected" && code != "remote_unavailable" {
		return err
	}
	if _, err := c.do("POST", "login", form{"username": {c.cfg.Username}, "password": {c.cfg.Password}}, nil); err != nil {
		return err
	}
	if raw, err := c.do("GET", "csrf-token", nil, nil); err == nil {
		c.setCSRF(raw)
	}
	c.mu.Lock()
	c.loggedIn = true
	c.mu.Unlock()
	return nil
}

// checkVersion reads the 3X-UI version and refuses versions older than MinVersion.
func (c *Client) checkVersion() error {
	raw, err := c.do("GET", "panel/api/server/status", nil, nil)
	if err != nil {
		return err
	}
	var status struct {
		PanelVersion string `json:"panelVersion"`
	}
	if json.Unmarshal(raw, &status) != nil {
		return fail("remote_schema")
	}
	version := strings.TrimPrefix(strings.TrimSpace(status.PanelVersion), "v")
	if version != "" && olderThan(version, MinVersion) {
		return &Error{Code: "remote_too_old", Msg: "3X-UI " + version}
	}
	c.mu.Lock()
	c.checked, c.version = true, version
	c.mu.Unlock()
	return nil
}

// olderThan compares dotted versions like "3.11.2" and "3.12.0".
func olderThan(v, min string) bool {
	parse := func(x string) [3]int {
		var out [3]int
		for i, part := range strings.SplitN(x, ".", 3) {
			n := 0
			for _, r := range part {
				if r < '0' || r > '9' {
					break
				}
				n = n*10 + int(r-'0')
			}
			out[i] = n
		}
		return out
	}
	a, b := parse(v), parse(min)
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// ready signs in and checks the version when that has not happened yet.
func (c *Client) ready() error {
	if c.cfg.URL == "" {
		return fail("remote_unconfigured")
	}
	c.mu.Lock()
	checked, loggedIn := c.checked, c.loggedIn
	c.mu.Unlock()
	if checked && (loggedIn || c.cfg.Token != "") {
		return nil
	}
	c.authMu.Lock()
	defer c.authMu.Unlock()
	c.mu.Lock()
	checked, loggedIn = c.checked, c.loggedIn
	c.mu.Unlock()
	if c.cfg.Token == "" && !loggedIn {
		if err := c.login(); err != nil {
			return err
		}
	}
	if !checked {
		return c.checkVersion()
	}
	return nil
}

// call runs one API request below panel/api/, signing in first if needed.
func (c *Client) call(method, path string, body any, headers map[string]string) (json.RawMessage, error) {
	if err := c.ready(); err != nil {
		return nil, err
	}
	raw, err := c.do(method, "panel/api/"+path, body, headers)
	if err == nil {
		return raw, nil
	}
	if Code(err) == "remote_auth" && c.cfg.Token == "" {
		// The session expired: sign in again and repeat a read.
		c.authMu.Lock()
		lerr := c.login()
		c.authMu.Unlock()
		if lerr != nil {
			return nil, lerr
		}
		if method == "GET" {
			return c.do(method, "panel/api/"+path, body, headers)
		}
	}
	return nil, err
}

// Check signs in and checks the version. Used by the installer and Settings.
func (c *Client) Check() error {
	err := c.ready()
	if err == nil {
		_, err = c.Inbounds()
	}
	return err
}

// ----- Reads -------------------------------------------------------------------

// Inbounds lists all inbounds.
func (c *Client) Inbounds() ([]*Inbound, error) {
	raw, err := c.call("GET", "inbounds/list", nil, nil)
	if err != nil {
		return nil, err
	}
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, fail("remote_schema")
	}
	seen := map[int]bool{}
	out := make([]*Inbound, 0, len(rows))
	for _, r := range rows {
		id, ok := r["id"].(float64)
		proto, ok2 := r["protocol"].(string)
		if !ok || !ok2 || seen[int(id)] {
			return nil, fail("remote_schema")
		}
		seen[int(id)] = true
		ib := &Inbound{ID: int(id), Protocol: proto, Raw: r}
		ib.Remark, _ = r["remark"].(string)
		if p, ok := r["port"].(float64); ok {
			ib.Port = int(p)
		}
		ib.Enable, _ = r["enable"].(bool)
		var err error
		if ib.Settings, err = jsonField(r["settings"]); err != nil {
			return nil, err
		}
		if ib.Stream, err = jsonField(r["streamSettings"]); err != nil {
			return nil, err
		}
		out = append(out, ib)
	}
	return out, nil
}

// jsonField reads a field that panels send either as an object or as a JSON string.
func jsonField(v any) (map[string]any, error) {
	switch x := v.(type) {
	case nil:
		return map[string]any{}, nil
	case map[string]any:
		return x, nil
	case string:
		if x == "" {
			return map[string]any{}, nil
		}
		out := map[string]any{}
		if err := json.Unmarshal([]byte(x), &out); err != nil {
			return nil, fail("remote_schema")
		}
		return out, nil
	}
	return nil, fail("remote_schema")
}

// Clients lists every client.
func (c *Client) Clients() ([]*Record, error) {
	raw, err := c.call("GET", "clients/list", nil, nil)
	if err != nil {
		return nil, err
	}
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, fail("remote_schema")
	}
	seen := map[string]bool{}
	out := make([]*Record, 0, len(rows))
	for _, r := range rows {
		email, ok := r["email"].(string)
		ids, ok2 := r["inboundIds"].([]any)
		if !ok || !ok2 || seen[email] {
			return nil, fail("remote_schema")
		}
		seen[email] = true
		rec := &Record{Email: email, Raw: r}
		for _, v := range ids {
			if f, ok := v.(float64); ok {
				rec.InboundIDs = append(rec.InboundIDs, int(f))
			}
		}
		rec.UUID, _ = r["uuid"].(string)
		rec.SubID, _ = r["subId"].(string)
		rec.Expiry = num(r["expiryTime"])
		if t, ok := r["traffic"].(map[string]any); ok {
			up, okU := t["up"].(float64)
			down, okD := t["down"].(float64)
			if okU && okD && up >= 0 && down >= 0 {
				rec.Up, rec.Down, rec.HasTraffic = int64(up), int64(down), true
			}
		}
		out = append(out, rec)
	}
	return out, nil
}

// Num reads a number from a 3X-UI answer.
func Num(v any) int64 { return num(v) }

func num(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int64:
		return x
	case int:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	}
	return 0
}

// Client reads one client with one small request. It returns nil, nil when
// 3X-UI has no client with that email.
func (c *Client) Client(email string) (*Record, error) {
	raw, err := c.call("GET", "clients/get/"+url.PathEscape(email), nil, nil)
	if err == nil {
		if rec := parseDetail(raw); rec != nil && rec.Email == email {
			return rec, nil
		}
		return nil, fail("remote_schema")
	}
	if Code(err) != "remote_rejected" {
		return nil, err
	}
	// 3X-UI answers "not found" as a refusal; the list tells a missing client
	// apart from any other refusal.
	records, lerr := c.Clients()
	if lerr != nil {
		return nil, lerr
	}
	for _, r := range records {
		if r.Email == email {
			return nil, err // it exists, so the refusal was real
		}
	}
	return nil, nil
}

// parseDetail reads 3X-UI's single-client answer: {client, inboundIds, usedTraffic}.
func parseDetail(raw json.RawMessage) *Record {
	var d struct {
		Client     map[string]any `json:"client"`
		InboundIDs []int          `json:"inboundIds"`
		Used       *int64         `json:"usedTraffic"`
	}
	if json.Unmarshal(raw, &d) != nil || d.Client == nil || d.InboundIDs == nil {
		return nil
	}
	email, _ := d.Client["email"].(string)
	if email == "" {
		return nil
	}
	rec := &Record{Email: email, Raw: d.Client, InboundIDs: d.InboundIDs}
	rec.UUID, _ = d.Client["uuid"].(string)
	rec.SubID, _ = d.Client["subId"].(string)
	rec.Expiry = num(d.Client["expiryTime"])
	if d.Used != nil {
		rec.Down, rec.HasTraffic = *d.Used, true
	}
	return rec
}

// Online lists the emails of connected clients.
func (c *Client) Online() ([]string, error) {
	raw, err := c.call("POST", "clients/onlines", nil, nil)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var out []string
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fail("remote_schema")
	}
	return out, nil
}

// Snapshot is usage and online status of every client, read in one small
// request (3X-UI 3.12 and newer). Revision changes whenever anything other
// than usage changes in 3X-UI: a limit, an end date, on/off, a client added,
// deleted or moved.
type Snapshot struct {
	Revision string
	Traffic  map[string][2]int64 // email -> up, down
	Online   []string
}

// Snapshot reads the traffic snapshot. Passing the last revision keeps the
// answer small: 3X-UI then leaves out the inbound details.
func (c *Client) Snapshot(revision string) (*Snapshot, error) {
	path := "inbounds/trafficSnapshot?omitLastOnline=1"
	if revision != "" {
		path += "&revision=" + url.QueryEscape(revision)
	}
	raw, err := c.call("GET", path, nil, nil)
	if err != nil {
		return nil, err
	}
	snap, ok := parseSnapshot(raw)
	if !ok {
		return nil, fail("remote_schema")
	}
	return snap, nil
}

func parseSnapshot(raw json.RawMessage) (*Snapshot, bool) {
	var d struct {
		Version  int    `json:"version"`
		Revision string `json:"revision"`
		Clients  []struct {
			Email string `json:"email"`
			Up    *int64 `json:"up"`
			Down  *int64 `json:"down"`
		} `json:"clients"`
		OnlineEmails []string            `json:"onlineEmails"`
		OnlineTree   map[string][]string `json:"onlineTree"`
	}
	if json.Unmarshal(raw, &d) != nil || d.Version != 1 || d.Revision == "" || d.Clients == nil {
		return nil, false
	}
	snap := &Snapshot{Revision: d.Revision, Traffic: make(map[string][2]int64, len(d.Clients))}
	for _, cl := range d.Clients {
		if cl.Email == "" || cl.Up == nil || cl.Down == nil || *cl.Up < 0 || *cl.Down < 0 {
			return nil, false
		}
		snap.Traffic[cl.Email] = [2]int64{*cl.Up, *cl.Down}
	}
	seen := map[string]bool{}
	for _, e := range d.OnlineEmails {
		if !seen[e] {
			seen[e] = true
			snap.Online = append(snap.Online, e)
		}
	}
	for _, list := range d.OnlineTree { // with extra 3X-UI servers (nodes), online clients are listed per server
		for _, e := range list {
			if !seen[e] {
				seen[e] = true
				snap.Online = append(snap.Online, e)
			}
		}
	}
	return snap, true
}

// Links returns the share links of one client.
func (c *Client) Links(email string) ([]string, error) {
	var headers map[string]string
	if c.cfg.LinkHost != "" {
		headers = map[string]string{"Host": c.cfg.LinkHost}
	}
	raw, err := c.call("GET", "clients/links/"+url.PathEscape(email), nil, headers)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var out []string
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fail("remote_schema")
	}
	return out, nil
}

// ----- Writes ------------------------------------------------------------------

// Create adds a client on the given inbounds.
func (c *Client) Create(client map[string]any, inbounds []int) error {
	_, err := c.call("POST", "clients/add", map[string]any{"client": CleanClient(client), "inboundIds": inbounds}, nil)
	return err
}

// Update replaces a client's settings.
func (c *Client) Update(email string, client map[string]any) error {
	_, err := c.call("POST", "clients/update/"+url.PathEscape(email), CleanClient(client), nil)
	return err
}

// Delete removes a client everywhere.
func (c *Client) Delete(email string) error {
	_, err := c.call("POST", "clients/del/"+url.PathEscape(email), nil, nil)
	return err
}

// ResetTraffic sets a client's usage back to 0.
func (c *Client) ResetTraffic(email string) error {
	_, err := c.call("POST", "clients/resetTraffic/"+url.PathEscape(email), nil, nil)
	return err
}

// LastOnline is when each client was last connected (milliseconds).
func (c *Client) LastOnline() (map[string]int64, error) {
	raw, err := c.call("POST", "clients/lastOnline", nil, nil)
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	if len(raw) == 0 || string(raw) == "null" {
		return out, nil
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fail("remote_schema")
	}
	return out, nil
}

// Attach puts an existing client on more inbounds.
func (c *Client) Attach(email string, inbounds []int) error {
	_, err := c.call("POST", "clients/"+url.PathEscape(email)+"/attach", map[string]any{"inboundIds": inbounds}, nil)
	return err
}

// Detach removes a client from some inbounds.
func (c *Client) Detach(email string, inbounds []int) error {
	_, err := c.call("POST", "clients/"+url.PathEscape(email)+"/detach", map[string]any{"inboundIds": inbounds}, nil)
	return err
}

// Move puts a client on exactly the wanted inbounds (attach new ones, detach old ones).
func (c *Client) Move(email string, have, want []int) error {
	var add, remove []int
	for _, id := range want {
		if !contains(have, id) {
			add = append(add, id)
		}
	}
	for _, id := range have {
		if !contains(want, id) {
			remove = append(remove, id)
		}
	}
	if len(add) > 0 {
		if err := c.Attach(email, add); err != nil {
			return err
		}
	}
	if len(remove) > 0 {
		return c.Detach(email, remove)
	}
	return nil
}

func contains(list []int, v int) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// ----- Credentials ---------------------------------------------------------------

// RandomToken returns a random URL-safe string made from n random bytes.
func RandomToken(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// ShadowsocksPassword makes a password that fits the cipher (2022 ciphers need a key of a fixed size).
func ShadowsocksPassword(method string) string {
	if strings.HasPrefix(method, "2022-blake3-") {
		size := 32
		if strings.Contains(method, "aes-128") {
			size = 16
		}
		b := make([]byte, size)
		rand.Read(b)
		return base64.StdEncoding.EncodeToString(b)
	}
	return RandomToken(16)
}
