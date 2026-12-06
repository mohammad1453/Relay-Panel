package ops

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"relay/core"
	"relay/store"
)

// ----- Uninstall ---------------------------------------------------------------------------

// Uninstall removes Relay completely: service, program, data, system user and
// the firewall rule it added. It offers to keep a backup copy first.
func Uninstall(assumeYes bool) error {
	if err := requireRoot(); err != nil {
		return err
	}
	if !Installed() && !exists(DataDir) && !exists(Bin) && !hasOld() {
		say("Relay is not installed on this server.")
		return nil
	}
	if Installed() || exists(DataDir) {
		say("This removes Relay completely: the service, %s, %s (all data) and the system user '%s'.", Bin, DataDir, User)
		say("3X-UI and its clients are not touched.")
		if !assumeYes && ask("Type 'remove' to continue", "") != "remove" {
			return errors.New("cancelled; nothing was removed")
		}
		if exists(DataFile) && (assumeYes || yes("Keep a backup copy of the data in /root first?", true)) {
			if path, err := Backup(""); err == nil {
				ok("Backup saved: %s", path)
			} else {
				warn("Backup failed: %v", err)
				if !assumeYes && !yes("Remove anyway?", false) {
					return errors.New("cancelled; nothing was removed")
				}
			}
		}
		removeNew()
	}
	if hasOld() && (assumeYes || yes("Files of the old Relay (Python version) are on this server too. Remove them?", true)) {
		removeOld()
	}
	if left := leftovers(); len(left) > 0 {
		return fmt.Errorf("these could not be removed: %s", strings.Join(left, ", "))
	}
	ok("Relay is completely removed from this server.")
	return nil
}

func removeNew() {
	step("Stopping and removing the service")
	run("systemctl", "disable", "--now", Service)
	os.Remove(Unit)
	run("systemctl", "daemon-reload")
	run("systemctl", "reset-failed", Service)
	closeFirewall()
	step("Removing data, program and user")
	os.RemoveAll(DataDir)
	os.Remove(Bin)
	if quiet("id", "-u", User) != "" && !strings.Contains(quiet("id", "-u", User), "no such") {
		run("userdel", User)
	}
}

// UninstallOld removes the old Python version of Relay (1.x) after its data was moved.
func UninstallOld(assumeYes bool) error {
	if err := requireRoot(); err != nil {
		return err
	}
	if !hasOld() {
		say("The old Relay (Python version) is not on this server.")
		return nil
	}
	say("This removes the old Relay (Python version): its service, /opt/3xui-reseller, its data and backups, and the user 'xui-reseller'.")
	say("Move its data first (copy a backup made with /opt/3xui-reseller/backup.sh to the new server). 3X-UI is not touched.")
	if !assumeYes && ask("Type 'remove' to continue", "") != "remove" {
		return errors.New("cancelled; nothing was removed")
	}
	removeOld()
	ok("The old Relay is removed.")
	return nil
}

func hasOld() bool {
	for _, p := range oldPaths {
		if exists(p) {
			return true
		}
	}
	return quiet("id", "-u", "xui-reseller") != "" && !strings.Contains(quiet("id", "-u", "xui-reseller"), "no such")
}

func removeOld() {
	step("Removing the old Relay")
	run("systemctl", "disable", "--now", "xui-reseller.service")
	nginx := exists("/etc/nginx/conf.d/3xui-reseller.conf")
	for _, p := range oldPaths {
		os.RemoveAll(p)
	}
	run("systemctl", "daemon-reload")
	run("systemctl", "reset-failed", "xui-reseller.service")
	if nginx && run("nginx", "-t") == nil {
		run("systemctl", "reload", "nginx")
	}
	if quiet("id", "-u", "xui-reseller") != "" && !strings.Contains(quiet("id", "-u", "xui-reseller"), "no such") {
		run("userdel", "xui-reseller")
	}
}

// leftovers lists anything of Relay still on the server.
func leftovers() []string {
	var left []string
	for _, p := range append([]string{Bin, DataDir, Unit}, oldPaths...) {
		if exists(p) {
			left = append(left, p)
		}
	}
	if quiet("systemctl", "is-active", Service) == "active" {
		left = append(left, "service "+Service)
	}
	return left
}

// ----- Backup and restore ---------------------------------------------------------------------------

// Backup copies the data file to path (default /root/relay-backup-<date>.json).
func Backup(path string) (string, error) {
	raw, err := os.ReadFile(DataFile)
	if err != nil {
		return "", err
	}
	if path == "" {
		path = "/root/relay-backup-" + time.Now().Format("2006-01-02-1504") + ".json"
	}
	if err := store.WriteFile(path, raw, 0o600); err != nil {
		return "", err
	}
	return path, nil
}

// Restore replaces the data with a backup (or old Relay 1.x data). The
// server's own settings (port, path, address, certificate) stay as they are.
func Restore(path string) error {
	if err := requireRoot(); err != nil {
		return err
	}
	if !Installed() {
		return errors.New("Relay is not installed; run: relay install --restore " + path)
	}
	d, err := loadAny(path)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(DataFile)
	if err != nil {
		return err
	}
	current, err := store.Decode(raw)
	if err != nil {
		return err
	}
	keep := current.Settings
	d.Settings.Port, d.Settings.Path, d.Settings.PublicHost, d.Settings.TLSCert, d.Settings.TLSKey = keep.Port, keep.Path, keep.PublicHost, keep.TLSCert, keep.TLSKey
	if d.Settings.XUIURL == "" {
		d.Settings.XUIURL, d.Settings.XUIToken, d.Settings.XUIUser, d.Settings.XUIPassword = keep.XUIURL, keep.XUIToken, keep.XUIUser, keep.XUIPassword
	}
	say("This replaces Relay's data with %s (%d resellers, %d customers).", filepath.Base(path), len(d.Resellers()), len(d.Customers))
	if ask("Type 'restore' to continue", "") != "restore" {
		return errors.New("cancelled; nothing was changed")
	}
	safety := filepath.Join(Backups, "before-restore-"+time.Now().Format("2006-01-02-150405")+".json")
	if err := store.WriteFile(safety, raw, 0o600); err != nil {
		return err
	}
	run("systemctl", "stop", Service)
	out, _ := json.MarshalIndent(d, "", " ")
	if err := store.WriteFile(DataFile, out, 0o600); err != nil {
		run("systemctl", "start", Service)
		return err
	}
	run("chown", "-R", User+":"+User, DataDir)
	if err := run("systemctl", "start", Service); err != nil {
		return err
	}
	if err := waitHealthy(d.Settings); err != nil {
		return err
	}
	ok("Restored. The data from before is kept in %s", safety)
	return nil
}

// ----- Status ----------------------------------------------------------------------------------------

// Status prints how Relay is doing.
func Status(version string) error {
	say("Relay %s", version)
	if !Installed() {
		say("Not installed on this server. Install with: relay install")
		return nil
	}
	say("Service:   %s", quiet("systemctl", "is-active", Service))
	raw, err := os.ReadFile(DataFile)
	if err != nil {
		return err
	}
	d, err := store.Decode(raw)
	if err != nil {
		return err
	}
	say("Panel:     %s", PanelURL(d.Settings))
	say("Data:      %s (%d KB) · %d resellers · %d customers", DataFile, len(raw)/1024, len(d.Resellers()), len(d.Customers))
	if info, err := os.Stat(LogFile); err == nil {
		say("Activity:  %s (%d KB, kept %d days)", LogFile, info.Size()/1024, d.Settings.LogDays)
	}
	if h, err := health(d.Settings); err != nil {
		warn("The panel does not answer: %v", err)
	} else if h.Failing {
		warn("3X-UI is failing: %s", h.Error)
	} else if h.OK > 0 {
		say("3X-UI:     %s, last read %s", firstNonEmpty(h.Version, "connected"), time.Unix(h.OK, 0).Format("2006-01-02 15:04:05"))
	}
	if d.State.LastBackupDay != "" {
		say("Telegram backup: last sent %s", d.State.LastBackupDay)
	}
	return nil
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

// ResetPassword sets a new password for a user from the console.
func ResetPassword(username string) error {
	if err := requireRoot(); err != nil {
		return err
	}
	raw, err := os.ReadFile(DataFile)
	if err != nil {
		return err
	}
	d, err := store.Decode(raw)
	if err != nil {
		return err
	}
	if username == "" {
		if a := d.Admin(); a != nil {
			username = a.Username
		}
	}
	u := d.UserByName(strings.ToLower(username))
	if u == nil {
		return fmt.Errorf("there is no user %q", username)
	}
	hint, check := "", core.HashPassword
	if u.IsAdmin() {
		hint, check = " (12 characters or more)", core.HashAdminPassword
	}
	pass := askSecret("New password for " + u.Username + hint)
	hash, err := check(pass)
	if err != nil {
		if u.IsAdmin() {
			return errors.New("use 12 to 256 characters")
		}
		return errors.New("use 1 to 256 characters")
	}
	run("systemctl", "stop", Service)
	u.PasswordHash, u.MustChange, u.Suspended = hash, u.IsAdmin(), false
	out, _ := json.MarshalIndent(d, "", " ")
	err = store.WriteFile(DataFile, out, 0o600)
	run("chown", User+":"+User, DataFile)
	run("systemctl", "start", Service)
	if err == nil {
		ok("Password changed. %s must pick a new one after signing in.", u.Username)
	}
	return err
}

// ----- Update -----------------------------------------------------------------------------------------

// Update downloads the newest release from GitHub, checks it, and swaps it in.
// If the new version does not start, the old one is put back.
func Update(current string) error {
	if err := requireRoot(); err != nil {
		return err
	}
	if !Installed() {
		return errors.New("Relay is not installed; run: relay install")
	}
	step("Looking for the newest version")
	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Get("https://api.github.com/repos/" + Repo + "/releases/latest")
	if err != nil {
		return fmt.Errorf("can't reach GitHub: %v", err)
	}
	defer resp.Body.Close()
	var release struct {
		Tag    string `json:"tag_name"`
		Assets []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil || release.Tag == "" {
		return errors.New("GitHub did not list a release")
	}
	if strings.TrimPrefix(release.Tag, "v") == strings.TrimPrefix(current, "v") {
		ok("Relay %s is already the newest version.", current)
		return nil
	}
	name := "relay-linux-" + runtime.GOARCH
	var binURL, sumURL string
	for _, a := range release.Assets {
		switch a.Name {
		case name:
			binURL = a.URL
		case name + ".sha256":
			sumURL = a.URL
		}
	}
	if binURL == "" || sumURL == "" {
		return fmt.Errorf("release %s has no %s file", release.Tag, name)
	}
	tmp, err := os.CreateTemp("", "relay-new-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	step("Downloading %s", release.Tag)
	if err := download(client, binURL, tmp); err != nil {
		return err
	}
	tmp.Close()
	var sum strings.Builder
	if err := download(client, sumURL, &sum); err != nil {
		return err
	}
	want := strings.Fields(sum.String())
	if len(want) == 0 || !strings.EqualFold(want[0], sha256File(tmp.Name())) {
		return errors.New("the download is damaged (SHA-256 does not match); nothing was changed")
	}
	return updateInPlace(tmp.Name())
}

func download(client *http.Client, url string, to io.Writer) error {
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("download failed: %s", resp.Status)
	}
	_, err = io.Copy(to, io.LimitReader(resp.Body, 200<<20))
	return err
}

// updateInPlace swaps the program for newBin and restarts, keeping the old one to roll back.
func updateInPlace(newBin string) error {
	raw, err := os.ReadFile(DataFile)
	if err != nil {
		return err
	}
	d, err := store.Decode(raw)
	if err != nil {
		return err
	}
	if newBin == Bin {
		step("Restarting Relay")
		run("systemctl", "restart", Service)
		return waitHealthy(d.Settings)
	}
	step("Updating the program")
	store.WriteFile(filepath.Join(Backups, "before-update.json"), raw, 0o600)
	old := Bin + ".old"
	if err := copyBinary(Bin, old); err != nil {
		return err
	}
	defer os.Remove(old)
	if err := copyBinary(newBin, Bin); err != nil {
		return err
	}
	writeUnit(d.Settings)
	run("systemctl", "daemon-reload")
	run("systemctl", "restart", Service)
	if err := waitHealthy(d.Settings); err != nil {
		warn("The new version did not start; putting the old one back.")
		copyBinary(old, Bin)
		run("systemctl", "restart", Service)
		return err
	}
	ok("Relay is updated and running: %s", PanelURL(d.Settings))
	return nil
}
