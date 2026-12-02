package legacy

import (
	"testing"

	"relay/core"
	"relay/store"
)

// testdata/old-app.db was made by Relay 1.2.1 (the Python version) with its
// demo fixture: an admin, two resellers and customers in different states.

func TestImportOldDatabase(t *testing.T) {
	if !Is("testdata/old-app.db") {
		t.Fatal("not recognised as old data")
	}
	d, err := Import("testdata/old-app.db")
	if err != nil {
		t.Fatal(err)
	}
	check(t, d)
}

func TestImportOldBackupArchive(t *testing.T) {
	if !Is("testdata/old-backup.tar.gz") {
		t.Fatal("not recognised as old backup")
	}
	d, err := Import("testdata/old-backup.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	check(t, d)
	if d.Settings.XUIURL != "http://127.0.0.1:2053/abc/" || d.Settings.XUIToken != "tok123" || d.Settings.SubURL != "https://sub.example.com/i/" || d.Settings.Port != 8095 {
		t.Fatalf("settings from app.env: %+v", d.Settings)
	}
}

func check(t *testing.T, d *store.Data) {
	t.Helper()
	admin := d.Admin()
	if admin == nil || admin.Username != "review-admin" {
		t.Fatalf("admin: %+v", admin)
	}
	if !core.CheckPassword(admin.PasswordHash, "A-long-test-password!") {
		t.Fatal("old password does not work")
	}
	if len(d.Resellers()) != 2 {
		t.Fatalf("resellers: %d", len(d.Resellers()))
	}
	seller := d.UserByName("review-reseller")
	if seller.Plan == nil || seller.Plan.Size != 500*store.GB || seller.Tag != "review-team" || len(seller.Inbounds) == 0 {
		t.Fatalf("reseller: %+v plan %+v", seller, seller.Plan)
	}
	byName := map[string]*store.Customer{}
	for _, c := range d.Customers {
		byName[c.Email] = c
	}
	for _, name := range []string{"ali-phone", "sara-laptop", "reza-tv", "maryam", "office-router"} {
		if byName[name] == nil {
			t.Fatalf("customer %s missing; have %v", name, len(d.Customers))
		}
	}
	ali := byName["ali-phone"]
	if ali.Limit != 40*store.GB || ali.Paid != 40*store.GB || len(ali.Inbound) == 0 || store.Str(ali.Client, "subId") == "" || ali.OwnerID != seller.ID {
		t.Fatalf("ali-phone: %+v", ali)
	}
	var sold int64
	for _, c := range d.Customers {
		if c.OwnerID == seller.ID {
			sold += c.Paid
		}
	}
	if seller.Plan.Sold < sold {
		t.Fatalf("plan sold %d less than customers paid %d", seller.Plan.Sold, sold)
	}
	ids := map[int64]bool{}
	for _, c := range d.Customers {
		if ids[c.ID] {
			t.Fatal("duplicate customer id")
		}
		ids[c.ID] = true
		if c.ID >= d.NextID {
			t.Fatal("NextID too small")
		}
	}
}
