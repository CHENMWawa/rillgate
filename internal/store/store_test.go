package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func one(t *testing.T, d *DB) User {
	t.Helper()
	u, err := d.List()
	must(t, err)
	if len(u) != 1 {
		t.Fatalf("got %d users", len(u))
	}
	return u[0]
}

func TestLifecycle(t *testing.T) {
	d := newDB(t)
	now := time.Now()
	for _, name := range []string{"", "a>>>b", "a/b", "name\n", "a b"} {
		if d.Add(name, 0, now) == nil {
			t.Errorf("accepted %q", name)
		}
	}
	must(t, d.Add("alpha-1", 100, now))
	a := one(t, d)
	if a.Status() != "active" || len(a.Token) != 43 {
		t.Fatal("bad default identity")
	}
	if d.Add(a.Name, 0, now) == nil || d.Change("nobody", "delete", 0) == nil {
		t.Fatal("missing error")
	}
	must(t, d.Change(a.Name, "rotate-token", 0))
	b := one(t, d)
	if a.Token == b.Token || a.ID != b.ID {
		t.Fatal("token rotation")
	}
	must(t, d.Change(a.Name, "rotate-id", 0))
	c := one(t, d)
	if c.Token != b.Token || c.ID == b.ID {
		t.Fatal("id rotation")
	}
	must(t, d.Change(a.Name, "rotate", 0))
	v := one(t, d)
	if c.Token == v.Token || c.ID == v.ID {
		t.Fatal("full rotation")
	}
	must(t, d.Change(a.Name, "delete", 0))
	all, err := d.List()
	must(t, err)
	if len(all) != 0 {
		t.Fatal("not deleted")
	}
}

func TestDurableCursor(t *testing.T) {
	p := filepath.Join(t.TempDir(), "usage.sqlite")
	now := time.Now()
	db, err := Open(p)
	must(t, err)
	must(t, db.Add("A", 100, now))
	must(t, db.Close())
	for _, s := range []struct {
		epoch      string
		read, want Bytes
	}{
		{"a", Bytes{10, 15}, Bytes{10, 15}}, {"a", Bytes{10, 15}, Bytes{10, 15}}, {"a", Bytes{20, 17}, Bytes{20, 17}},
		{"b", Bytes{28, 21}, Bytes{48, 38}}, {"b", Bytes{2, 23}, Bytes{50, 40}}, {"b", Bytes{12, 23}, Bytes{60, 40}},
	} {
		d, err := Open(p)
		must(t, err)
		must(t, d.Sample(now, s.epoch, map[string]Bytes{"A": s.read}))
		u := one(t, d)
		if u.Bytes != s.want {
			t.Errorf("got %v want %v", u.Bytes, s.want)
		}
		if (u.Status() == "exhausted") != (s.want.Up+s.want.Down >= 100) {
			t.Error("quota boundary")
		}
		must(t, d.Close())
	}
}

func TestMonthAndDisable(t *testing.T) {
	d := newDB(t)
	now := time.Date(2026, 12, 31, 23, 59, 59, 0, time.FixedZone("east", 28800))
	must(t, d.Add("A", 30, now))
	must(t, d.Sample(now, "a", map[string]Bytes{"A": {10, 20}}))
	if one(t, d).Status() != "exhausted" {
		t.Fatal("expected depleted")
	}
	must(t, d.Sample(now.Add(time.Second), "a", map[string]Bytes{"A": {13, 25}}))
	u := one(t, d)
	if u.Status() != "active" || u.Bytes != (Bytes{3, 5}) {
		t.Fatal("bad month boundary")
	}
	must(t, d.Change("A", "disable", 0))
	later := now.AddDate(0, 4, 0)
	must(t, d.Sample(later, "", nil))
	u = one(t, d)
	if u.Status() != "disabled" || u.Bytes != (Bytes{}) {
		t.Fatal("offline catch-up changed manual disable")
	}
	must(t, d.Change("A", "enable", 0))
	must(t, d.Change("A", "quota", 0))
	must(t, d.Sample(later, "new", map[string]Bytes{"A": {100, 200}}))
	if one(t, d).Status() != "active" {
		t.Fatal("unlimited")
	}
}

func TestBadSampleRollsBackMonth(t *testing.T) {
	d := newDB(t)
	now := time.Now()
	must(t, d.Add("a", 0, now))
	must(t, d.Sample(now, "one", map[string]Bytes{"a": {9, 6}}))
	if d.Sample(now.AddDate(0, 2, 0), "two", map[string]Bytes{"a": {-1, 100}}) == nil {
		t.Fatal("negative")
	}
	if one(t, d).Bytes != (Bytes{9, 6}) {
		t.Fatal("non-atomic")
	}
}

func TestNames(t *testing.T) {
	d := newDB(t)
	now := time.Now()
	for _, s := range []string{"张三", "user.123@example.org", "Даша", ".alpha", strings.Repeat("a", 64), "alice."} {
		must(t, d.Add(s, 0, now))
	}
	for _, s := range []string{"User.123@example.org", "ДАША", ".", "..", "x>", "a\\b", "a\x00b", "a\u202eb", "a\u00a0b", "\xff"} {
		if d.Add(s, 0, now) == nil {
			t.Errorf("accepted %q", s)
		}
	}
}

func TestPrivateDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test #1?db.sqlite")
	db, err := Open(path)
	must(t, err)
	must(t, db.Add("a", 0, time.Now()))
	must(t, db.Close())
	must(t, os.Chmod(path, 0644))
	db, err = Open(path)
	must(t, err)
	defer db.Close()
	st, err := os.Stat(path)
	must(t, err)
	if st.Mode().Perm() != 0600 || st.Size() == 0 || one(t, db).Name != "a" {
		t.Fatal("incorrect database file or permissions")
	}
}
