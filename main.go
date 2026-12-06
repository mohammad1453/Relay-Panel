// Relay: a reseller panel for 3X-UI, in one program.
//
//	relay install [--restore FILE]   set up Relay on this server (or update it)
//	relay serve                      run the panel (systemd does this)
//	relay status | update | backup | restore FILE | reset-password [USER]
//	relay uninstall                  remove Relay completely
//	relay uninstall-old              remove the old Python version (1.x)
//	relay demo                       try the panel with a fake 3X-UI
package main

import (
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"relay/activity"
	"relay/bot"
	"relay/core"
	"relay/internal/fakexui"
	"relay/ops"
	"relay/store"
	"relay/web"
)

// version is set when a release is built: -ldflags "-X main.version=1.3.0".
var version = "dev"

func main() {
	web.Version = version
	args := os.Args[1:]
	cmd := "help"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "install":
		fs := flag.NewFlagSet("install", flag.ExitOnError)
		restore := fs.String("restore", "", "a Relay backup (.json or .json.gz)")
		fs.Parse(args)
		err = ops.Install(*restore)
	case "serve":
		fs := flag.NewFlagSet("serve", flag.ExitOnError)
		data := fs.String("data", ops.DataFile, "data file")
		fs.Parse(args)
		err = serve(*data, nil)
	case "demo":
		fs := flag.NewFlagSet("demo", flag.ExitOnError)
		port := fs.Int("port", 8095, "port")
		fs.Parse(args)
		err = demo(*port)
	case "status":
		err = ops.Status(version)
	case "update":
		err = ops.Update(version)
	case "backup":
		var path string
		if len(args) > 0 {
			path = args[0]
		}
		if path, err = ops.Backup(path); err == nil {
			fmt.Println("Backup saved:", path)
			fmt.Println("To move Relay: copy this file and this program to the new server, then run: ./relay install --restore", filepath.Base(path))
		}
	case "restore":
		if len(args) == 0 {
			err = errors.New("usage: relay restore FILE")
		} else {
			err = ops.Restore(args[0])
		}
	case "reset-password":
		var name string
		if len(args) > 0 {
			name = args[0]
		}
		err = ops.ResetPassword(name)
	case "uninstall":
		err = ops.Uninstall(len(args) > 0 && args[0] == "--yes")
	case "uninstall-old":
		err = ops.UninstallOld(len(args) > 0 && args[0] == "--yes")
	case "version", "--version", "-v":
		fmt.Println("Relay", version)
	default:
		fmt.Print(`Relay ` + version + ` — reseller panel for 3X-UI

  relay install                   set up Relay on this server (run it again to update)
  relay install --restore FILE    set up Relay with the data of a backup (.json or .json.gz)
  relay status                    is it running, where to open it
  relay update                    download and install the newest version
  relay backup [FILE]             save all data to one file (to keep, or to move servers)
  relay restore FILE              put a backup back
  relay reset-password [USER]     forgotten password
  relay uninstall                 remove Relay completely from this server
  relay uninstall-old             remove the old Python version of Relay
  relay demo                      try the panel with a fake 3X-UI on http://127.0.0.1:8095
`)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "\033[31mError:\033[0m", err)
		os.Exit(1)
	}
}

// serve runs the panel until it gets a stop signal.
func serve(dataPath string, transport http.RoundTripper) error {
	st, err := store.Open(dataPath)
	if err != nil {
		return err
	}
	var settings store.Settings
	st.Read(func(d *store.Data) { settings = d.Settings })
	if settings.Port == 0 {
		return errors.New("no port in the data file; install Relay with: relay install")
	}
	actLog, err := activity.Open(filepath.Join(filepath.Dir(dataPath), "activity.log"), settings.LogDays)
	if err != nil {
		return err
	}
	defer actLog.Close()
	moveOldEvents(st, actLog)
	svc := core.New(st, actLog)
	if transport != nil {
		svc.Transport = transport
		svc.Connect()
	}
	svc.InterruptJobs()
	tg := bot.New(svc, func() string {
		var s store.Settings
		st.Read(func(d *store.Data) { s = d.Settings })
		if s.PublicHost == "" || s.PublicHost == "127.0.0.1" || s.PublicHost == "localhost" {
			return ""
		}
		return strings.TrimRight(ops.PanelURL(s), "/")
	})
	certFile, keyFile := settings.TLSCert, settings.TLSKey
	if dir := os.Getenv("CREDENTIALS_DIRECTORY"); dir != "" && certFile != "" {
		certFile, keyFile = filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	}
	panel, err := web.New(svc, tg, settings.Path, certFile != "")
	if err != nil {
		return err
	}
	srv := &http.Server{
		Addr:              ":" + strconv.Itoa(settings.Port),
		Handler:           panel.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      90 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          log.New(os.Stderr, "http: ", 0),
	}
	if certFile != "" {
		srv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}

	stop := make(chan struct{})
	go refreshLoop(svc, stop)
	go chores(svc, tg, dataPath, stop)
	go tg.Run(stop)
	defer st.Flush() // usage and online status not written yet

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	errc := make(chan error, 1)
	go func() {
		log.Printf("Relay %s listening on %s%s/", version, srv.Addr, settings.Path)
		if certFile != "" {
			errc <- srv.ListenAndServeTLS(certFile, keyFile)
		} else {
			errc <- srv.ListenAndServe()
		}
	}()
	select {
	case err := <-errc:
		close(stop)
		return err
	case <-ctx.Done():
	}
	close(stop)
	shutdown, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	return srv.Shutdown(shutdown)
}

// refreshLoop reads 3X-UI: usage and online status every 10 seconds (one
// small request), everything else every minute or as soon as 3X-UI says
// something changed. It slows down while 3X-UI is down. What it reads is
// kept in memory only; nothing is written to disk unless a customer or an
// inbound went away.
func refreshLoop(svc *core.Service, stop <-chan struct{}) {
	failures := 0
	for {
		delay := 10 * time.Second
		var err error
		if svc.SinceFull() >= time.Minute {
			err = svc.Refresh()
		} else {
			err = svc.Pulse()
		}
		if err != nil {
			failures++
			if failures == 1 || failures%20 == 0 {
				log.Printf("reading 3X-UI failed: %s", core.Code(err))
			}
			delay = min(15*time.Second<<min(failures, 4), 5*time.Minute) // try soon, then up to 5 minutes apart
		} else {
			failures = 0
		}
		select {
		case <-stop:
			return
		case <-time.After(delay):
		}
	}
}

// chores writes waiting changes to disk, trims the activity log once a day
// and makes the daily backups. It runs apart from the refresh, so a slow
// Telegram upload never delays reading 3X-UI.
func chores(svc *core.Service, tg *bot.Bot, dataPath string, stop <-chan struct{}) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	pruned := ""
	for {
		if err := svc.Store.Flush(); err != nil {
			log.Printf("saving data failed: %v", err)
		}
		if day := time.Now().Format("2006-01-02"); day != pruned {
			pruned = day
			if err := svc.Log.Prune(); err != nil {
				log.Printf("trimming the activity log failed: %v", err)
			}
		}
		localBackup(svc.Store, filepath.Join(filepath.Dir(dataPath), "backups"))
		tg.DailyBackup(time.Now())
		select {
		case <-stop:
			return
		case <-tick.C:
		}
	}
}

// moveOldEvents moves the activity lines of Relay 2.0/2.1 into the activity log, once.
func moveOldEvents(st *store.Store, l *activity.Log) {
	var old []json.RawMessage
	st.Read(func(d *store.Data) { old = d.OldEvents })
	if len(old) == 0 {
		return
	}
	for _, raw := range old {
		var e struct {
			At        int64  `json:"at"`
			ActorID   int64  `json:"actor"`
			ActorName string `json:"actor_name"`
			OwnerID   int64  `json:"owner"`
			Text      string `json:"text"`
			Kind      string `json:"kind"`
		}
		if json.Unmarshal(raw, &e) != nil || e.Text == "" {
			continue
		}
		kind := map[string]string{"customer_update": "customer_edit", "customer_missing": "xui_delete", "customer_changed": "xui_change",
			"customer_lost": "customer_edit", "plan_change": "plan_change", "bulk": "bulk_done"}[e.Kind]
		if kind == "" {
			kind = e.Kind
		}
		l.Add(activity.Entry{At: e.At, ActorID: e.ActorID, Actor: e.ActorName, OwnerID: e.OwnerID, Kind: kind, Text: e.Text})
	}
	st.Update(func(d *store.Data) error { d.OldEvents = nil; return nil })
}

// localBackup keeps one compressed copy of the data per day on the server, for 7 days.
func localBackup(st *store.Store, dir string) {
	day := time.Now().Format("2006-01-02")
	path := filepath.Join(dir, "relay-"+day+".json.gz")
	if _, err := os.Stat(path); err == nil {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	f, err := os.CreateTemp(dir, ".backup-*")
	if err != nil {
		return
	}
	w := gzip.NewWriter(f)
	w.Write(st.Snapshot())
	w.Close()
	f.Close()
	if os.Rename(f.Name(), path) != nil {
		os.Remove(f.Name())
		return
	}
	old, _ := filepath.Glob(filepath.Join(dir, "relay-*.json.gz"))
	sort.Strings(old)
	for len(old) > 7 {
		os.Remove(old[0])
		old = old[1:]
	}
}

// demo runs the panel with a fake 3X-UI and sample data.
func demo(port int) error {
	dir, err := os.MkdirTemp("", "relay-demo-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	panel := fakexui.New()
	path := filepath.Join(dir, "data.json")
	st, err := store.Open(path)
	if err != nil {
		return err
	}
	st.Update(func(d *store.Data) error {
		d.Settings.Port, d.Settings.PublicHost = port, "127.0.0.1"
		d.Settings.XUIURL, d.Settings.XUIToken = "http://127.0.0.1:2053/demo/", "demo"
		d.Settings.SubURL = "https://sub.example.com/sub/"
		return nil
	})
	l, err := activity.Open(filepath.Join(dir, "activity.log"), 365)
	if err != nil {
		return err
	}
	svc := core.New(st, l)
	svc.Transport = panel
	svc.Connect()
	const pass = "A-long-test-password!"
	svc.Bootstrap("admin", pass)
	if err := svc.Refresh(); err != nil {
		return err
	}
	var admin core.Who
	st.Read(func(d *store.Data) { admin = core.Who{ID: d.Admin().ID, IP: "127.0.0.1"} })
	now := time.Now()
	seller, _ := svc.CreateReseller(admin, core.ResellerForm{Username: "ali-shop", Password: pass, Tag: "ali-shop", Volume: "500", Expires: now.Add(23 * 24 * time.Hour).Unix(), Inbounds: []int{1, 2, 3, 4}})
	small, _ := svc.CreateReseller(admin, core.ResellerForm{Username: "sara-net", Password: pass, Tag: "sara-net", Volume: "100", Expires: now.Add(2 * 24 * time.Hour).Unix(), Inbounds: []int{1, 3}})
	st.Update(func(d *store.Data) error {
		for _, u := range d.Users {
			u.MustChange = false
		}
		return nil
	})
	samples := []struct {
		owner int64
		name  string
		gb    string
		days  int
		used  float64
		ib    int
	}{
		{seller, "ali-phone", "50", 25, 12.4, 1}, {seller, "maryam-laptop", "30", 2, 28.1, 1}, {seller, "reza-tv", "100", 40, 3.2, 2},
		{seller, "office-router", "200", 12, 0, 1}, {seller, "sara-tablet", "20", 18, 20, 3}, {small, "home-pc", "40", 9, 7.7, 1},
	}
	for _, c := range samples {
		who := core.Who{ID: c.owner, IP: "198.51.100.23"}
		if _, err := svc.CreateCustomer(who, core.CustomerForm{Email: c.name, Volume: c.gb, Enable: true, Seconds: int64(c.days) * 86400, Inbounds: []int{c.ib}}); err == nil {
			panel.SetUsage(c.name, int64(c.used*float64(store.GB)))
		}
	}
	svc.Refresh()
	sellerWho := core.Who{ID: seller, IP: "198.51.100.23"}
	var ali int64
	st.Read(func(d *store.Data) { ali = d.CustomerByEmail("ali-phone").ID })
	f := core.CustomerForm{Volume: "60", Enable: true, Comment: "paid for June", Time: "new", Seconds: 55 * 86400, Inbounds: []int{1, 2}}
	svc.UpdateCustomer(sellerWho, ali, f)
	panel.Online = []string{"ali-phone", "reza-tv"}
	panel.Seen = map[string]int64{"maryam-laptop": now.Add(-25 * time.Minute).UnixMilli(), "sara-tablet": now.Add(-3 * time.Hour).UnixMilli(),
		"home-pc": now.Add(-26 * time.Hour).UnixMilli()}
	panel.Edit("reza-tv", map[string]any{"totalGB": float64(150 * store.GB), "comment": "VIP"})
	svc.CreateRequest(core.Who{ID: small, IP: "203.0.113.40"}, "100", 30, "Many new customers this month")
	svc.Login("ali-shop", "wrong-password-1", "203.0.113.99")
	svc.Refresh()
	l.Close()
	fmt.Printf("Demo panel: http://127.0.0.1:%d/  (admin / ali-shop, password %s)\n", port, pass)
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return err
	}
	ln.Close()
	go func() { // keep the demo moving: usage grows and people come and go, as on a real server
		used := 12.0
		for i := 0; ; i++ {
			time.Sleep(5 * time.Second)
			used += 0.25
			panel.SetUsage("ali-phone", int64(used*float64(store.GB)))
			if i%2 == 0 {
				panel.SetOnline("ali-phone", "reza-tv")
			} else {
				panel.SetOnline("reza-tv")
			}
		}
	}()
	return serve(path, panel)
}
