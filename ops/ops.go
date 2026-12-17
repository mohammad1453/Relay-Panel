package ops

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"relay/core"
	"relay/store"
	"relay/xui"
)

// Everything Relay puts on a server.
const (
	Bin      = "/usr/local/bin/relay"
	DataDir  = "/var/lib/relay"
	DataFile = DataDir + "/data.json"
	LogFile  = DataDir + "/activity.log"
	Backups  = DataDir + "/backups"
	Unit     = "/etc/systemd/system/relay.service"
	Service  = "relay.service"
	User     = "relay"
	fwFile   = DataDir + "/firewall-port" // the port the installer opened in ufw
	Repo     = "mohammad1453/Relay-Panel"
)

// The old Python version (1.x) used these.
var oldPaths = []string{"/opt/3xui-reseller", "/etc/3xui-reseller", "/var/lib/3xui-reseller", "/var/backups/3xui-reseller",
	"/etc/systemd/system/xui-reseller.service", "/etc/nginx/conf.d/3xui-reseller.conf"}

func requireRoot() error {
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		return errors.New("run this as root on the Linux server, e.g. sudo relay ...")
	}
	return nil
}

func run(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s: %v\n%s", name, strings.Join(args, " "), err, strings.TrimSpace(out.String()))
	}
	return nil
}

func quiet(name string, args ...string) string {
	out, _ := exec.Command(name, args...).CombinedOutput()
	return strings.TrimSpace(string(out))
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

// Installed reports whether Relay is installed on this server.
func Installed() bool { return exists(Unit) && exists(Bin) }

// ----- Install ---------------------------------------------------------------------------

// Install sets Relay up, or updates the program when it is already installed.
// restore is an optional data file: a Relay backup, or old Relay 1.x data.
func Install(restore string) error {
	if err := requireRoot(); err != nil {
		return err
	}
	if Installed() {
		if restore != "" {
			return Restore(restore)
		}
		return updateInPlace(selfPath())
	}
	if quiet("systemctl", "--version") == "" {
		return errors.New("this server has no systemd; Relay needs a Debian or Ubuntu server")
	}
	say("")
	say("\033[1mRelay installer\033[0m — answer the questions, or press Enter to keep the value in [brackets].")
	say("")

	d := store.New()
	if restore != "" {
		loaded, err := loadAny(restore)
		if err != nil {
			return err
		}
		d = loaded
		ok("Loaded %d resellers and %d customers from %s", len(d.Resellers()), len(d.Customers), filepath.Base(restore))
	}
	st := &d.Settings

	// The panel address.
	if st.Port == 0 || !portFree(st.Port) {
		st.Port = randomPort()
	}
	for {
		p, err := strconv.Atoi(ask("Panel port", strconv.Itoa(st.Port)))
		if err == nil && p > 0 && p < 65536 && portFree(p) {
			st.Port = p
			break
		}
		warn("That port is not a number or is already used. Pick another one.")
	}
	if st.Path == "" || st.Path == "/" {
		st.Path = "/" + xui.RandomToken(9)
	}
	st.Path = "/" + strings.Trim(ask("Secret web path (keeps the panel hidden)", st.Path), "/")
	if st.Path == "/" {
		st.Path = ""
	}
	if st.PublicHost == "" {
		st.PublicHost = publicIP()
	}
	st.PublicHost = ask("This server's IP address or domain", st.PublicHost)
	if yes("Use HTTPS with your own certificate files?", st.TLSCert != "") {
		for {
			st.TLSCert = ask("  Certificate file (fullchain)", st.TLSCert)
			st.TLSKey = ask("  Private key file", st.TLSKey)
			if _, err := tls.LoadX509KeyPair(st.TLSCert, st.TLSKey); err == nil {
				break
			}
			warn("These files can't be read as a certificate and key. Check the paths.")
		}
	} else {
		st.TLSCert, st.TLSKey = "", ""
	}

	// 3X-UI.
	say("")
	say("3X-UI: the address you open 3X-UI at, including its web path, e.g. http://127.0.0.1:2053/abc/")
	for {
		typed := ask("3X-UI address", st.XUIURL)
		url, linkHost, err := core.NormalizeXUIURL(typed)
		if err != nil {
			warn("%s", explain(err))
			continue
		}
		if linkHost != "" {
			ok("3X-UI runs on this server: Relay connects to it at %s (customer links keep %s)", url, linkHost)
			st.LinkHost = linkHost
		}
		st.XUIURL = url
		keep := (st.XUIToken != "" || st.XUIPassword != "") && yes("Keep the 3X-UI login from the backup?", true)
		if !keep {
			st.XUIToken = askSecret("3X-UI API token (Enter to use username and password instead)")
			st.XUIUser, st.XUIPassword = "", ""
			if st.XUIToken == "" {
				st.XUIUser = ask("3X-UI username", "")
				st.XUIPassword = askSecret("3X-UI password")
			}
		}
		step("Checking the connection to 3X-UI…")
		c := xui.New(xui.Config{URL: st.XUIURL, Token: st.XUIToken, Username: st.XUIUser, Password: st.XUIPassword, Timeout: 15 * time.Second})
		if err := c.Check(); err != nil {
			warn("Can't use 3X-UI: %s", explain(err))
			if yes("Try again?", true) {
				continue
			}
			warn("Continuing; fix it later in Settings.")
		} else {
			ok("Connected to 3X-UI %s", c.Version())
		}
		break
	}
	st.SubURL = ask("Subscription address, e.g. https://sub.example.com/sub/ (Enter for none)", st.SubURL)

	// The admin account.
	if d.Admin() == nil {
		say("")
		name := ask("Admin username", "admin")
		for {
			pass := askSecret("Admin password (12 characters or more)")
			hash, err := core.HashAdminPassword(pass)
			if err != nil {
				warn("Use 12 to 256 characters.")
				continue
			}
			if askSecret("Type it again") != pass {
				warn("The two passwords are different.")
				continue
			}
			id, _ := core.Identifier(name)
			if id == "" {
				id = "admin"
			}
			d.Users = append(d.Users, &store.User{ID: d.NewID(), Username: id, PasswordHash: hash, Role: "admin", Created: time.Now().Unix()})
			break
		}
	}

	say("")
	step("Installing")
	if err := installFiles(d); err != nil {
		return err
	}
	return finish(d)
}

func installFiles(d *store.Data) error {
	if quiet("id", "-u", User) == "" || strings.Contains(quiet("id", "-u", User), "no such") {
		if err := run("useradd", "--system", "--no-create-home", "--home-dir", DataDir, "--shell", "/usr/sbin/nologin", User); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(Backups, 0o700); err != nil {
		return err
	}
	raw, _ := json.MarshalIndent(d, "", " ")
	if err := store.WriteFile(DataFile, raw, 0o600); err != nil {
		return err
	}
	if err := run("chown", "-R", User+":"+User, DataDir); err != nil {
		return err
	}
	os.Chmod(DataDir, 0o700)
	if err := copyBinary(selfPath(), Bin); err != nil {
		return err
	}
	if err := writeUnit(d.Settings); err != nil {
		return err
	}
	if err := run("systemctl", "daemon-reload"); err != nil {
		return err
	}
	if err := run("systemctl", "enable", "--now", Service); err != nil {
		return err
	}
	openFirewall(d.Settings.Port)
	return nil
}

func finish(d *store.Data) error {
	step("Starting")
	if err := waitHealthy(d.Settings); err != nil {
		say("%s", quiet("journalctl", "-u", Service, "-n", "30", "--no-pager"))
		return err
	}
	admin := d.Admin()
	say("")
	ok("Relay is running.")
	say("")
	say("  Open:      \033[1m%s\033[0m", PanelURL(d.Settings))
	say("  Sign in:   %s", admin.Username)
	say("  Data file: %s (all data and settings; back it up or move it with: relay backup)", DataFile)
	say("")
	say("  Status: relay status    Update: relay update    Remove completely: relay uninstall")
	if hasOld() {
		say("")
		warn("Files of the old Relay (Python) are still on this server. Remove them with: relay uninstall-old")
	}
	return nil
}

// PanelURL is the address people open the panel at.
func PanelURL(st store.Settings) string {
	scheme := "http"
	if st.TLSCert != "" {
		scheme = "https"
	}
	host := st.PublicHost
	if host == "" {
		host = "SERVER-IP"
	}
	return fmt.Sprintf("%s://%s/", scheme, net.JoinHostPort(host, strconv.Itoa(st.Port))+st.Path)
}

func writeUnit(st store.Settings) error {
	var extra []string
	if st.TLSCert != "" {
		// systemd reads the certificate as root and hands a copy to Relay; restart Relay after renewing it.
		extra = append(extra, "LoadCredential=tls.crt:"+st.TLSCert, "LoadCredential=tls.key:"+st.TLSKey)
	}
	caps := "CapabilityBoundingSet="
	if st.Port < 1024 {
		caps = "CapabilityBoundingSet=CAP_NET_BIND_SERVICE\nAmbientCapabilities=CAP_NET_BIND_SERVICE"
	}
	unit := `[Unit]
Description=Relay reseller panel for 3X-UI
After=network-online.target
Wants=network-online.target

[Service]
User=relay
Group=relay
ExecStart=` + Bin + ` serve --data ` + DataFile + `
Restart=on-failure
RestartSec=3
UMask=0077
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
PrivateDevices=true
ReadWritePaths=` + DataDir + `
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
RestrictNamespaces=true
LockPersonality=true
MemoryDenyWriteExecute=true
` + caps + `
` + strings.Join(extra, "\n") + `

[Install]
WantedBy=multi-user.target
`
	return os.WriteFile(Unit, []byte(unit), 0o644)
}

func waitHealthy(st store.Settings) error {
	scheme := "http"
	if st.TLSCert != "" {
		scheme = "https"
	}
	url := fmt.Sprintf("%s://127.0.0.1:%d%s/healthz", scheme, st.Port, st.Path)
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} // local check only
	for i := 0; i < 20; i++ {
		resp, err := client.Get(url)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return nil
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	return errors.New("Relay did not start; see the log above (journalctl -u relay)")
}

type healthInfo struct {
	OK      int64  `json:"xui_ok"`
	Failing bool   `json:"xui_failing"`
	Error   string `json:"xui_error"`
	Version string `json:"xui_version"`
}

// health asks the running panel how it and its 3X-UI connection are doing.
func health(st store.Settings) (*healthInfo, error) {
	scheme := "http"
	if st.TLSCert != "" {
		scheme = "https"
	}
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} // local check only
	resp, err := client.Get(fmt.Sprintf("%s://127.0.0.1:%d%s/healthz", scheme, st.Port, st.Path))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var h healthInfo
	err = json.NewDecoder(resp.Body).Decode(&h)
	return &h, err
}

// ----- Firewall ---------------------------------------------------------------------------------

func openFirewall(port int) {
	if !strings.Contains(quiet("ufw", "status"), "Status: active") {
		return
	}
	if run("ufw", "allow", strconv.Itoa(port)+"/tcp") == nil {
		os.WriteFile(fwFile, []byte(strconv.Itoa(port)), 0o600)
		ok("Opened port %d in the ufw firewall", port)
	}
}

func closeFirewall() {
	raw, err := os.ReadFile(fwFile)
	if err != nil {
		return
	}
	if port := strings.TrimSpace(string(raw)); port != "" {
		run("ufw", "--force", "delete", "allow", port+"/tcp")
	}
}

// ----- Small helpers ------------------------------------------------------------------------------

func selfPath() string {
	p, err := os.Executable()
	if err != nil {
		return os.Args[0]
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

func copyBinary(from, to string) error {
	if from == to {
		return nil
	}
	raw, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	return store.WriteFile(to, raw, 0o755)
}

func portFree(port int) bool {
	l, err := net.Listen("tcp", ":"+strconv.Itoa(port))
	if err != nil {
		return false
	}
	l.Close()
	return true
}

func randomPort() int {
	for i := 0; i < 50; i++ {
		n, _ := rand.Int(rand.Reader, big.NewInt(30000))
		if p := 20000 + int(n.Int64()); portFree(p) {
			return p
		}
	}
	return 8095
}

// publicIP guesses this server's address from the route to the internet (no packet is sent).
func publicIP() string {
	conn, err := net.Dial("udp", "1.1.1.1:53")
	if err != nil {
		return ""
	}
	defer conn.Close()
	return conn.LocalAddr().(*net.UDPAddr).IP.String()
}

func explain(err error) string {
	switch core.Code(err) {
	case "invalid_xui_url":
		return "That doesn't look like a 3X-UI address. Example: http://127.0.0.1:2053/abc/"
	case "xui_needs_https":
		return "3X-UI on another server needs an https:// address. If it runs on this server, use http://127.0.0.1:PORT/PATH/"
	case "remote_auth":
		return "3X-UI refused the login (wrong token, username or password)."
	case "remote_unavailable":
		return "3X-UI did not answer at this address. Check the port and web path."
	case "remote_not_found":
		return "Nothing found at this address. Check the web path."
	case "remote_too_old":
		return "Relay needs 3X-UI 3.12 or newer. Update 3X-UI first (" + xui.Message(err) + " found)."
	}
	return err.Error()
}

// loadAny reads a Relay backup (this version: .json or .json.gz).
func loadAny(path string) (*store.Data, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if bytes.HasPrefix(raw, []byte("SQLite format 3")) || strings.HasSuffix(path, ".tar.gz") || strings.HasSuffix(path, ".tgz") {
		return nil, errors.New("this is data of the old Relay (1.x). Import it once with Relay 2.0.0, then update:\n" +
			"  RELAY_VERSION=v2.0.0 bash <(curl -Ls https://raw.githubusercontent.com/" + Repo + "/main/install-online.sh) --restore " + path)
	}
	return store.Decode(raw)
}

func sha256File(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil))
}
