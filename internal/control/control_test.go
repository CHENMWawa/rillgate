package control

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"rillgate/internal/core"
	"rillgate/internal/profile"
	"rillgate/internal/store"
)

type fake struct {
	readError, checkError, restartError error
	starts                              int
	epoch                               string
	up                                  int64
}

func (f *fake) Read() (string, map[string]store.Bytes, error) {
	if f.epoch == "" {
		return "", nil, f.readError
	}
	return f.epoch, map[string]store.Bytes{"a": {Up: f.up}}, f.readError
}

func (f *fake) Check(string) error { return f.checkError }
func (f *fake) Restart() error     { f.starts++; return f.restartError }
func mgr(t *testing.T, r Runtime) Manager {
	return Manager{State: t.TempDir(), Config: profile.Config{Host: "192.0.2.1", Listen: "127.0.0.1", Port: 14443, SubPort: 14444, API: 10085, Timezone: "UTC"}, TLS: "/example", Runtime: r}
}

func add(name string) Change {
	return func(d *store.DB, now time.Time) error { return d.Add(name, 100, now) }
}

func apply(t *testing.T, m Manager, c Change) {
	t.Helper()
	if err := m.Apply(c); err != nil {
		t.Fatal(err)
	}
}

func contents(t *testing.T, m Manager, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(m.State, path))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestReconcile(t *testing.T) {
	f := &fake{epoch: "boot"}
	m := mgr(t, f)
	apply(t, m, add("a"))
	apply(t, m, nil)
	prior := contents(t, m, "feed/feed.json")
	f.up = 51
	apply(t, m, nil)
	if f.starts != 1 || bytes.Equal(prior, contents(t, m, "feed/feed.json")) {
		t.Fatal("usage must only update feed")
	}
	apply(t, m, func(d *store.DB, _ time.Time) error { return d.Change("a", "rotate-token", 0) })
	if f.starts != 1 {
		t.Fatal("token restarted core")
	}
	f.up = 100
	apply(t, m, nil)
	if f.starts != 2 || string(contents(t, m, "feed/feed.json")) != "{}" || bytes.Contains(contents(t, m, "core/config.json"), []byte(`"email"`)) {
		t.Fatal("quota not applied")
	}
	f.epoch = "restart"
	f.up = 0
	apply(t, m, nil)
	if f.starts != 2 {
		t.Fatal("restart loop")
	}
	apply(t, m, func(d *store.DB, _ time.Time) error { return d.Change("a", "quota", 150) })
	if f.starts != 3 {
		t.Fatal("quota increase not applied")
	}
}

func TestRecovery(t *testing.T) {
	f := &fake{epoch: "one"}
	m := mgr(t, f)
	apply(t, m, add("a"))
	old := contents(t, m, "core/config.json")
	fail := errors.New("injected")
	f.readError = fail
	if !errors.Is(m.Apply(add("b")), fail) {
		t.Fatal("no sample failure")
	}
	f.readError = nil
	f.checkError = fail
	if !errors.Is(m.Apply(add("b")), fail) || !bytes.Equal(old, contents(t, m, "core/config.json")) {
		t.Fatal("published failed candidate")
	}
	f.checkError = nil
	f.restartError = fail
	if !errors.Is(m.Apply(nil), fail) {
		t.Fatal("restart should fail")
	}
	f.restartError = nil
	apply(t, m, nil)
	if f.starts != 3 {
		t.Fatal("failed restart not retried")
	}
}

func TestConcurrentEditors(t *testing.T) {
	m := mgr(t, nil)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := m.Apply(add(fmt.Sprint(i))); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if bytes.Count(contents(t, m, "core/config.json"), []byte(`"email"`)) != 8 {
		t.Fatal("lost change")
	}
}

func TestFailedAndStopped(t *testing.T) {
	f := &fake{}
	m := mgr(t, f)
	apply(t, m, add("a"))
	apply(t, m, nil)
	if f.starts != 0 {
		t.Fatal("started manually stopped core")
	}
	f.readError = core.ErrFailed
	f.restartError = errors.New("start limit")
	if !errors.Is(m.Apply(nil), f.restartError) {
		t.Fatal("missed failed unit")
	}
	f.restartError = nil
	apply(t, m, nil)
	f.readError = nil
	f.epoch = "recovered"
	apply(t, m, nil)
	if f.starts != 2 {
		t.Fatalf("expected one retry, got %d attempts", f.starts)
	}
}

func TestWithdrawBeforeRestart(t *testing.T) {
	f := &fake{epoch: "one"}
	m := mgr(t, f)
	apply(t, m, add("a"))
	apply(t, m, add("b"))
	fail := errors.New("failed check")
	f.checkError = fail
	if !errors.Is(m.Apply(func(d *store.DB, _ time.Time) error { return d.Change("a", "rotate", 0) }), fail) {
		t.Fatal("no failure")
	}
	if bytes.Count(contents(t, m, "feed/feed.json"), []byte("xtls-rprx-vision")) != 1 {
		t.Fatal("stale, premature or missing unrelated feed")
	}
	f.checkError = nil
	apply(t, m, nil)
	if bytes.Count(contents(t, m, "feed/feed.json"), []byte("xtls-rprx-vision")) != 2 {
		t.Fatal("missing after retry")
	}
	f.restartError = fail
	if !errors.Is(m.Apply(func(d *store.DB, _ time.Time) error { return d.Change("a", "disable", 0) }), fail) {
		t.Fatal("no restart failure")
	}
	if bytes.Count(contents(t, m, "feed/feed.json"), []byte("xtls-rprx-vision")) != 1 {
		t.Fatal("stale subscription after failed restart")
	}
}

func TestBadEditDoesNotDelayQuota(t *testing.T) {
	f := &fake{epoch: "one"}
	m := mgr(t, f)
	apply(t, m, add("a"))
	f.up = 100
	if m.Apply(add("a")) == nil {
		t.Fatal("duplicate accepted")
	}
	if string(contents(t, m, "feed/feed.json")) != "{}" || f.starts != 2 {
		t.Fatal("missed quota on bad edit")
	}
}

func TestOnlySubscriptionBaseChanges(t *testing.T) {
	f := &fake{epoch: "running"}
	m := mgr(t, f)
	apply(t, m, add("a"))
	coreBefore := contents(t, m, "core/config.json")
	starts := f.starts
	m.Config.SubBaseURL = "https://feed.example.org/links"
	apply(t, m, nil)
	if f.starts != starts || !bytes.Equal(coreBefore, contents(t, m, "core/config.json")) {
		t.Fatal("feed-only change disturbed the core")
	}
	if !bytes.Contains(contents(t, m, "feed/feed.json"), []byte("DOMAIN,feed.example.org,DIRECT")) {
		t.Fatal("feed endpoint rule was not updated")
	}
}

func TestOutboundChanges(t *testing.T) {
	f := &fake{epoch: "boot"}
	m := mgr(t, f)
	apply(t, m, add("a"))
	feed := contents(t, m, "feed/feed.json")
	for _, step := range []struct {
		strategy string
		starts   int
	}{{"system", 1}, {"ipv4_only", 2}, {"ipv4_only", 2}, {"ipv6_only", 3}, {"", 4}} {
		m.Config.OutboundStrategy = step.strategy
		apply(t, m, nil)
		if f.starts != step.starts || !bytes.Equal(feed, contents(t, m, "feed/feed.json")) {
			t.Fatalf("%q: starts=%d or changed feed", step.strategy, f.starts)
		}
	}
}

func TestEndpointRepublishAndQuota(t *testing.T) {
	f := &fake{epoch: "boot"}
	m := mgr(t, f)
	m.Config.OutboundStrategy = "ipv4_only"
	apply(t, m, add("a"))
	coreBefore := contents(t, m, "core/config.json")
	m.Config.Endpoints = []profile.Endpoint{{Name: "Rillgate", Host: m.Config.Host, Port: m.Config.Port}, {Name: "IPv6", Host: "2001:db8::1", Port: m.Config.Port, TLSServerName: m.Config.Host}}
	for _, host := range []string{"2001:db8::1", "2001:db8::2"} {
		m.Config.Endpoints[1].Host = host
		f.up += 20
		apply(t, m, nil)
		feed := contents(t, m, "feed/feed.json")
		if !bytes.Contains(feed, []byte(host)) || bytes.Count(feed, []byte("xtls-rprx-vision")) != 2 || !bytes.Equal(coreBefore, contents(t, m, "core/config.json")) || f.starts != 1 {
			t.Fatal("publication changed identity or restarted core")
		}
	}
	f.up = 100
	apply(t, m, nil)
	if f.starts != 2 || string(contents(t, m, "feed/feed.json")) != "{}" {
		t.Fatal("quota must withdraw both nodes together")
	}
}
