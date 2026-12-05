package activity

import (
	"path/filepath"
	"testing"
	"time"
)

func TestAddQueryReloadAndPrune(t *testing.T) {
	path := filepath.Join(t.TempDir(), "activity.log")
	l, err := Open(path, 30)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	l.Now = func() time.Time { return now }
	l.Add(Entry{At: now.Add(-40 * 24 * time.Hour).Unix(), Kind: "customer_create", Actor: "seller", ActorID: 2, Customer: "old", Text: "created customer **old**"})
	l.Add(Entry{Kind: "customer_create", Actor: "seller", ActorID: 2, IP: "198.51.100.7", Customer: "ali", Text: "created customer **ali**"})
	l.Add(Entry{Kind: "login_failed", Actor: "admin", IP: "203.0.113.9", Text: "failed sign-in as **admin**", Result: "failed"})
	if list, _ := l.Query(Filter{UserID: 2}, 0, 10); len(list) != 2 || list[0].Customer != "ali" {
		t.Fatalf("by reseller: %+v", list)
	}
	if list, _ := l.Query(Filter{Text: "203.0.113"}, 0, 10); len(list) != 1 {
		t.Fatalf("search by IP: %+v", list)
	}
	if list, _ := l.Query(Filter{Category: "signin"}, 0, 10); len(list) != 1 {
		t.Fatalf("category: %+v", list)
	}
	l.Close()

	again, err := Open(path, 30)
	if err != nil {
		t.Fatal(err)
	}
	again.Now = func() time.Time { return now }
	e := again.Add(Entry{Kind: "logout", Text: "signed out"})
	if e.ID != 4 {
		t.Fatalf("ids continue after a restart: %d", e.ID)
	}
	if err := again.Prune(); err != nil {
		t.Fatal(err)
	}
	var count int
	again.Each(Filter{}, func(Entry) { count++ })
	if count != 3 {
		t.Fatalf("after pruning 40-day-old entry: %d", count)
	}
	again.Add(Entry{Kind: "logout", Text: "signed out"})
	count = 0
	again.Each(Filter{}, func(Entry) { count++ })
	if count != 4 {
		t.Fatalf("writing after prune: %d", count)
	}
	again.Close()
}
