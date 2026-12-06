// Package xui talks to a 3X-UI panel (MHSanaei/3x-ui), any version.
//
// On first contact it finds out which API the panel has:
//
//   - client API (3X-UI 3.1 and newer): clients have their own records under
//     /panel/api/clients/*, and one client can be on several inbounds.
//   - classic API (3X-UI 2.x and 3.0): clients live inside each inbound and are
//     changed with /panel/api/inbounds/addClient, updateClient and delClient.
//     An email can be on one inbound only.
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
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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

// API modes.
const (
	ModeClients = "clients"
	ModeClassic = "classic"
)

// Protocols whose clients Relay can manage on each kind of panel.
var (
	ClientProtocols  = []string{"vmess", "vless", "trojan", "shadowsocks", "hysteria", "wireguard", "amneziawg", "mtproto", "tuic"}
	ClassicProtocols = []string{"vmess", "vless", "trojan", "shadowsocks", "hysteria", "hysteria2"}
)

// classicKey is the client setting that identifies a client in classic API paths.
var classicKey = map[string]string{"trojan": "password", "shadowsocks": "email", "hysteria": "auth", "hysteria2": "auth"}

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
	mode     string
	version  string
	removed  map[string]map[string]any // classic: last settings of clients just removed, to move them

	authMu sync.Mutex   // one sign-in or API detection at a time
	noGet  atomic.Bool  // this panel has no single-client read
	noSnap atomic.Int64 // until when (unix) to not ask for a traffic snapshot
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
		removed: map[string]map[string]any{},
	}
}

// SetTransport replaces the HTTP transport (tests use a fake panel).
func (c *Client) SetTransport(t http.RoundTripper) { c.http.Transport = t }

// Info is the detected API mode and panel version.
func (c *Client) Info() (mode, version string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mode, c.version
}

// Protocols lists the protocols this panel can manage clients for.
func (c *Client) Protocols() []string {
	if mode, _ := c.Info(); mode == ModeClassic {
		return ClassicProtocols
	}
	return ClientProtocols
}

// SingleInbound is true when each client can be on one inbound only.
func (c *Client) SingleInbound() bool { mode, _ := c.Info(); return mode == ModeClassic }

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

func (c *Client) detect() error {
	version := ""
	if raw, err := c.do("GET", "panel/api/server/status", nil, nil); err == nil {
		var status struct {
			PanelVersion string `json:"panelVersion"`
		}
		if json.Unmarshal(raw, &status) == nil && status.PanelVersion != "" {
			version = strings.TrimPrefix(status.PanelVersion, "v")
		}
	} else if Code(err) == "remote_auth" {
		return err
	}
	mode := ModeClassic
	raw, err := c.do("GET", "panel/api/clients/list", nil, nil)
	var rows []any
	switch {
	case err == nil && json.Unmarshal(raw, &rows) == nil:
		mode = ModeClients
	case err != nil && Code(err) != "remote_not_found" && Code(err) != "remote_rejected":
		return err
	default:
		raw, err = c.do("GET", "panel/api/inbounds/list", nil, nil)
		if err != nil {
			return err
		}
		if json.Unmarshal(raw, &rows) != nil {
			return fail("remote_schema")
		}
	}
	c.mu.Lock()
	c.mode, c.version = mode, version
	c.mu.Unlock()
	return nil
}

// ready signs in and detects the API when that has not happened yet.
func (c *Client) ready() (string, error) {
	if c.cfg.URL == "" {
		return "", fail("remote_unconfigured")
	}
	c.mu.Lock()
	mode, loggedIn := c.mode, c.loggedIn
	c.mu.Unlock()
	if mode != "" && (loggedIn || c.cfg.Token != "") {
		return mode, nil
	}
	c.authMu.Lock()
	defer c.authMu.Unlock()
	c.mu.Lock()
	mode, loggedIn = c.mode, c.loggedIn
	c.mu.Unlock()
	if c.cfg.Token == "" && !loggedIn {
		if err := c.login(); err != nil {
			return "", err
		}
	}
	if mode == "" {
		if err := c.detect(); err != nil {
			return "", err
		}
	}
	m, _ := c.Info()
	return m, nil
}

// call runs one API request below panel/api/, signing in first if needed.
func (c *Client) call(method, path string, body any, headers map[string]string) (json.RawMessage, error) {
	if _, err := c.ready(); err != nil {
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
	if Code(err) == "remote_not_found" {
		c.mu.Lock()
		c.mode = "" // the panel was upgraded or downgraded; detect again next time
		c.mu.Unlock()
	}
	return nil, err
}

func (c *Client) currentMode() (string, error) { return c.ready() }

// Check signs in and detects the API. Used by the installer and Settings.
func (c *Client) Check() error {
	_, err := c.currentMode()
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
	mode, err := c.currentMode()
	if err != nil {
		return nil, err
	}
	if mode == ModeClassic {
		inbounds, err := c.Inbounds()
		if err != nil {
			return nil, err
		}
		return classicClients(inbounds), nil
	}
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

// Client reads one client. It returns nil, nil when 3X-UI has no client
// with that email. 3X-UI 3.12 and newer answer this with one small request;
// older versions get the full list.
func (c *Client) Client(email string) (*Record, error) {
	mode, err := c.currentMode()
	if err != nil {
		return nil, err
	}
	if mode == ModeClients && !c.noGet.Load() {
		raw, err := c.call("GET", "clients/get/"+url.PathEscape(email), nil, nil)
		if err == nil {
			if rec := parseDetail(raw); rec != nil && rec.Email == email {
				return rec, nil
			}
		}
		switch Code(err) {
		case "remote_unavailable", "remote_auth":
			return nil, err
		case "remote_not_found":
			c.noGet.Store(true) // this 3X-UI has no single-client read
			c.mu.Lock()
			c.mode = ModeClients // a 404 here does not mean the API changed
			c.mu.Unlock()
		}
		// Unknown answer, or "not found" for that email: the list decides.
	}
	records, err := c.Clients()
	if err != nil {
		return nil, err
	}
	for _, r := range records {
		if r.Email == email {
			return r, nil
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

// ClientsWith is Clients for a caller that just read the inbounds: classic
// panels keep clients inside inbounds, so they are not read a second time.
func (c *Client) ClientsWith(inbounds []*Inbound) ([]*Record, error) {
	if mode, _ := c.Info(); mode == ModeClassic && inbounds != nil {
		return classicClients(inbounds), nil
	}
	return c.Clients()
}

// Online lists the emails of connected clients.
func (c *Client) Online() ([]string, error) {
	mode, err := c.currentMode()
	if err != nil {
		return nil, err
	}
	path := "clients/onlines"
	if mode == ModeClassic {
		path = "inbounds/onlines"
	}
	raw, err := c.call("POST", path, nil, nil)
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

// ErrNoSnapshot means this 3X-UI can't give a traffic snapshot.
var ErrNoSnapshot = fail("remote_not_found")

// Snapshot reads the traffic snapshot. Passing the last revision keeps the
// answer small: 3X-UI then leaves out the inbound details. It returns
// ErrNoSnapshot when this 3X-UI has no such endpoint.
func (c *Client) Snapshot(revision string) (*Snapshot, error) {
	mode, err := c.currentMode()
	if err != nil {
		return nil, err
	}
	if mode == ModeClassic || time.Now().Unix() < c.noSnap.Load() {
		return nil, ErrNoSnapshot
	}
	path := "inbounds/trafficSnapshot?omitLastOnline=1"
	if revision != "" {
		path += "&revision=" + url.QueryEscape(revision)
	}
	raw, err := c.call("GET", path, nil, nil)
	if err != nil {
		switch Code(err) {
		case "remote_not_found", "remote_rejected", "remote_schema":
			c.noSnap.Store(time.Now().Add(30 * time.Minute).Unix()) // ask again later, in case 3X-UI is updated
			c.mu.Lock()
			c.mode = ModeClients // a 404 here does not mean the API changed
			c.mu.Unlock()
			return nil, ErrNoSnapshot
		}
		return nil, err
	}
	snap, ok := parseSnapshot(raw)
	if !ok {
		c.noSnap.Store(time.Now().Add(30 * time.Minute).Unix()) // an answer Relay doesn't understand: use the full list instead
		return nil, ErrNoSnapshot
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

// Links returns the share links of one client (client API only).
func (c *Client) Links(email string) ([]string, error) {
	mode, err := c.currentMode()
	if err != nil {
		return nil, err
	}
	if mode == ModeClassic {
		return nil, nil // classic panels have no link API; the subscription link still works
	}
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
	mode, err := c.currentMode()
	if err != nil {
		return err
	}
	if mode == ModeClassic {
		return c.classicCreate(client, inbounds)
	}
	_, err = c.call("POST", "clients/add", map[string]any{"client": CleanClient(client), "inboundIds": inbounds}, nil)
	return err
}

// Update replaces a client's settings.
func (c *Client) Update(email string, client map[string]any) error {
	mode, err := c.currentMode()
	if err != nil {
		return err
	}
	if mode == ModeClassic {
		return c.classicUpdate(email, client)
	}
	_, err = c.call("POST", "clients/update/"+url.PathEscape(email), CleanClient(client), nil)
	return err
}

// Delete removes a client everywhere.
func (c *Client) Delete(email string) error {
	mode, err := c.currentMode()
	if err != nil {
		return err
	}
	if mode == ModeClassic {
		return c.classicRemove(email, nil)
	}
	_, err = c.call("POST", "clients/del/"+url.PathEscape(email), nil, nil)
	return err
}

// ResetTraffic sets a client's usage back to 0. Classic panels count usage
// per inbound, so each of the client's inbounds is reset.
func (c *Client) ResetTraffic(email string, inbounds []int) error {
	mode, err := c.currentMode()
	if err != nil {
		return err
	}
	if mode == ModeClassic {
		for _, id := range inbounds {
			if _, err := c.call("POST", fmt.Sprintf("inbounds/%d/resetClientTraffic/%s", id, url.PathEscape(email)), nil, nil); err != nil {
				return err
			}
		}
		return nil
	}
	_, err = c.call("POST", "clients/resetTraffic/"+url.PathEscape(email), nil, nil)
	return err
}

// LastOnline is when each client was last connected (milliseconds), as far
// as 3X-UI knows. Older panels without it give an empty map.
func (c *Client) LastOnline() (map[string]int64, error) {
	mode, err := c.currentMode()
	if err != nil {
		return nil, err
	}
	path := "clients/lastOnline"
	if mode == ModeClassic {
		path = "inbounds/lastOnline"
	}
	raw, err := c.call("POST", path, nil, nil)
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
	mode, err := c.currentMode()
	if err != nil {
		return err
	}
	if mode == ModeClassic {
		return c.classicAttach(email, inbounds)
	}
	_, err = c.call("POST", "clients/"+url.PathEscape(email)+"/attach", map[string]any{"inboundIds": inbounds}, nil)
	return err
}

// Detach removes a client from some inbounds.
func (c *Client) Detach(email string, inbounds []int) error {
	mode, err := c.currentMode()
	if err != nil {
		return err
	}
	if mode == ModeClassic {
		only := map[int]bool{}
		for _, id := range inbounds {
			only[id] = true
		}
		return c.classicRemove(email, only)
	}
	_, err = c.call("POST", "clients/"+url.PathEscape(email)+"/detach", map[string]any{"inboundIds": inbounds}, nil)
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
	steps := []func() error{
		func() error {
			if len(add) == 0 {
				return nil
			}
			return c.Attach(email, add)
		},
		func() error {
			if len(remove) == 0 {
				return nil
			}
			return c.Detach(email, remove)
		},
	}
	if c.SingleInbound() {
		// Classic panels: an email can be on one inbound only, so remove first.
		steps[0], steps[1] = steps[1], steps[0]
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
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

// ----- Classic API (3X-UI 2.x and 3.0) ----------------------------------------

func clientsOf(ib *Inbound) []map[string]any {
	list, _ := ib.Settings["clients"].([]any)
	out := make([]map[string]any, 0, len(list))
	for _, v := range list {
		if m, ok := v.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// classicClients builds client-API-shaped records from the clients inside each inbound.
func classicClients(inbounds []*Inbound) []*Record {
	stats := map[string]map[string]any{}
	byEmail := map[string]*Record{}
	var order []string
	for _, ib := range inbounds {
		if list, ok := ib.Raw["clientStats"].([]any); ok {
			for _, s := range list {
				if m, ok := s.(map[string]any); ok {
					if email, ok := m["email"].(string); ok {
						if _, done := stats[email]; !done {
							stats[email] = m
						}
					}
				}
			}
		}
		for _, cl := range clientsOf(ib) {
			email, _ := cl["email"].(string)
			if email == "" {
				continue
			}
			rec := byEmail[email]
			if rec == nil {
				raw := map[string]any{}
				for k, v := range cl {
					raw[k] = v
				}
				rec = &Record{Email: email, Raw: raw}
				if ib.Protocol == "vmess" || ib.Protocol == "vless" {
					rec.UUID, _ = cl["id"].(string)
				}
				rec.SubID, _ = cl["subId"].(string)
				rec.Expiry = num(cl["expiryTime"])
				byEmail[email] = rec
				order = append(order, email)
			}
			rec.InboundIDs = append(rec.InboundIDs, ib.ID)
		}
	}
	out := make([]*Record, 0, len(order))
	for _, email := range order {
		rec := byEmail[email]
		rec.Raw["uuid"] = rec.UUID
		if st, ok := stats[email]; ok {
			rec.Up, rec.Down, rec.HasTraffic = num(st["up"]), num(st["down"]), true
			if rec.Expiry < 0 && num(st["expiryTime"]) > 0 {
				rec.Expiry = num(st["expiryTime"]) // first-use package already started
				rec.Raw["expiryTime"] = float64(rec.Expiry)
			}
		}
		out = append(out, rec)
	}
	return out
}

func findInbound(inbounds []*Inbound, id int) (*Inbound, error) {
	for _, ib := range inbounds {
		if ib.ID == id {
			for _, p := range ClassicProtocols {
				if p == ib.Protocol {
					return ib, nil
				}
			}
			return nil, fail("remote_rejected")
		}
	}
	return nil, fail("remote_not_found")
}

func classicClient(payload map[string]any, ib *Inbound, base map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range CleanClient(payload) {
		out[k] = v
	}
	switch ib.Protocol {
	case "shadowsocks":
		if s, _ := out["password"].(string); s == "" {
			method, _ := ib.Settings["method"].(string)
			out["password"] = ShadowsocksPassword(method)
		}
	case "trojan":
		if s, _ := out["password"].(string); s == "" {
			out["password"] = RandomToken(24)
		}
	case "hysteria", "hysteria2":
		if s, _ := out["auth"].(string); s == "" {
			out["auth"] = RandomToken(24)
		}
	}
	for k, v := range map[string]any{"flow": "", "limitIp": 0, "tgId": 0} {
		if _, ok := out[k]; !ok {
			out[k] = v
		}
	}
	return out
}

func (c *Client) postClient(path string, inboundID int, client map[string]any) error {
	settings, _ := json.Marshal(map[string]any{"clients": []any{client}})
	_, err := c.call("POST", path, form{"id": {strconv.Itoa(inboundID)}, "settings": {string(settings)}}, nil)
	return err
}

func (c *Client) classicCreate(client map[string]any, ids []int) error {
	inbounds, err := c.Inbounds()
	if err != nil {
		return err
	}
	for _, id := range ids {
		ib, err := findInbound(inbounds, id)
		if err != nil {
			return err
		}
		if err := c.postClient("inbounds/addClient", id, classicClient(client, ib, nil)); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) classicUpdate(email string, payload map[string]any) error {
	inbounds, err := c.Inbounds()
	if err != nil {
		return err
	}
	found := false
	for _, ib := range inbounds {
		for _, old := range clientsOf(ib) {
			if old["email"] != email {
				continue
			}
			found = true
			key := classicKey[ib.Protocol]
			if key == "" {
				key = "id"
			}
			cl := classicClient(payload, ib, old)
			cl["email"] = email
			if err := c.postClient("inbounds/updateClient/"+url.PathEscape(fmt.Sprint(old[key])), ib.ID, cl); err != nil {
				return err
			}
		}
	}
	if !found {
		return fail("remote_not_found")
	}
	return nil
}

func (c *Client) classicAttach(email string, ids []int) error {
	inbounds, err := c.Inbounds()
	if err != nil {
		return err
	}
	var source map[string]any
	for _, ib := range inbounds {
		for _, cl := range clientsOf(ib) {
			if cl["email"] == email && source == nil {
				source = cl
			}
		}
	}
	if source == nil {
		c.mu.Lock()
		source = c.removed[email]
		c.mu.Unlock()
	}
	if source == nil {
		source = map[string]any{"email": email}
	}
	for _, id := range ids {
		ib, err := findInbound(inbounds, id)
		if err != nil {
			return err
		}
		if err := c.postClient("inbounds/addClient", id, classicClient(source, ib, nil)); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) classicRemove(email string, only map[int]bool) error {
	inbounds, err := c.Inbounds()
	if err != nil {
		return err
	}
	for _, ib := range inbounds {
		if only != nil && !only[ib.ID] {
			continue
		}
		clients := clientsOf(ib)
		var target map[string]any
		for _, cl := range clients {
			if cl["email"] == email {
				target = cl
				break
			}
		}
		if target == nil {
			continue
		}
		c.mu.Lock()
		c.removed[email] = target
		c.mu.Unlock()
		if len(clients) > 1 {
			key := classicKey[ib.Protocol]
			if key == "" {
				key = "id"
			}
			if _, err := c.call("POST", fmt.Sprintf("inbounds/%d/delClient/%s", ib.ID, url.PathEscape(fmt.Sprint(target[key]))), nil, nil); err != nil {
				return err
			}
		} else if err := c.saveInbound(ib); err != nil {
			// Classic panels refuse to delete an inbound's last client; save the inbound without it.
			return err
		}
	}
	return nil
}

func (c *Client) saveInbound(ib *Inbound) error {
	settings := map[string]any{}
	for k, v := range ib.Settings {
		settings[k] = v
	}
	settings["clients"] = []any{}
	values := form{}
	for k, v := range ib.Raw {
		if k == "clientStats" || v == nil {
			continue
		}
		if k == "settings" {
			v = settings
		}
		switch x := v.(type) {
		case map[string]any, []any:
			raw, _ := json.Marshal(x)
			values.Set(k, string(raw))
		case bool:
			values.Set(k, strconv.FormatBool(x))
		case float64:
			values.Set(k, strconv.FormatFloat(x, 'f', -1, 64))
		default:
			values.Set(k, fmt.Sprint(x))
		}
	}
	_, err := c.call("POST", fmt.Sprintf("inbounds/update/%d", ib.ID), values, nil)
	return err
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
