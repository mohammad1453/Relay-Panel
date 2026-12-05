package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSaveReloadAndRollback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s.Update(func(d *Data) error {
		d.Users = append(d.Users, &User{ID: d.NewID(), Username: "admin", Role: "admin"})
		return nil
	})
	// A failed change leaves nothing behind, in memory or on disk.
	err = s.Update(func(d *Data) error {
		d.Users[0].Username = "changed"
		d.Users = append(d.Users, &User{ID: 99})
		return errors.New("rule broken")
	})
	if err == nil {
		t.Fatal("error lost")
	}
	s.Read(func(d *Data) {
		if len(d.Users) != 1 || d.Users[0].Username != "admin" {
			t.Fatalf("not rolled back: %+v", d.Users)
		}
	})
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	again.Read(func(d *Data) {
		if d.Admin() == nil || d.NextID != 2 {
			t.Fatal("not saved")
		}
	})
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v", info.Mode())
	}
}

func TestRefusesNewerFormat(t *testing.T) {
	if _, err := Decode([]byte(`{"format": 99}`)); err == nil {
		t.Fatal("newer format accepted")
	}
	if _, err := Decode([]byte(`{"hello": 1}`)); err == nil {
		t.Fatal("random JSON accepted")
	}
}

func TestFailedUpdateKeepsChangesNotWrittenYet(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "data.json"))
	s.Update(func(d *Data) error { d.Users = append(d.Users, &User{ID: 1, Username: "a"}); return nil })
	s.UpdateLater(func(d *Data) { d.Users[0].LastLogin = 42 })
	s.Update(func(d *Data) error { d.Users[0].Username = "x"; return errors.New("no") })
	s.Read(func(d *Data) {
		if d.Users[0].LastLogin != 42 || d.Users[0].Username != "a" {
			t.Fatalf("%+v", d.Users[0])
		}
	})
	s.Flush()
	again, _ := Open(s.Path())
	again.Read(func(d *Data) {
		if d.Users[0].LastLogin != 42 {
			t.Fatal("not flushed")
		}
	})
}
