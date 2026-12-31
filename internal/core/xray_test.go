package core

import (
	"encoding/json"
	"errors"
	"rillgate/internal/profile"
	"rillgate/internal/store"
	"strings"
	"testing"
)

func TestParseStats(t *testing.T) {
	got, err := ParseStats([]byte(`{"stat":[{"name":"user>>>a>>>traffic>>>uplink","value":"12000000000"},{"name":"user>>>a>>>traffic>>>downlink","value":5},{"name":"user>>>b>>>traffic>>>uplink"},{"name":"outbound>>>direct>>>traffic>>>uplink","value":999}]}`))
	if err != nil || len(got) != 2 || got["a"] != (store.Bytes{Up: 12000000000, Down: 5}) {
		t.Fatalf("%v %v", got, err)
	}
	if empty, err := ParseStats([]byte(`{}`)); err != nil || len(empty) != 0 {
		t.Fatal("empty stats")
	}
	for _, bad := range []string{`not-json`, `{"stat":[{"name":"user>>>a>>>traffic>>>uplink","value":-5}]}`} {
		if _, err := ParseStats([]byte(bad)); err == nil {
			t.Error("bad stats accepted")
		}
	}
}

func TestConfigBoundary(t *testing.T) {
	a := store.User{Name: "test", ID: "visible-id", Token: "sealed-token", Enabled: true}
	b := store.User{Name: "other", ID: "blocked-id", Enabled: true, Quota: 100, Bytes: store.Bytes{Up: 100}}
	cfg := profile.Config{Listen: "127.0.0.1", Host: "192.0.2.1", Port: 14443, API: 10085, BlockedIPs: []string{"203.0.113.77"}}
	raw, err := Render(cfg, []store.User{a, b}, "/example", "")
	if err != nil || !json.Valid(raw) {
		t.Fatal(err)
	}
	s := string(raw)
	for _, want := range []string{"127.0.0.1:10085", "visible-id", "xtls-rprx-vision", "169.254.0.0/16", "192.0.2.1", "StatsService", "203.0.113.77"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s", want)
		}
	}
	for _, bad := range []string{"blocked-id", "sealed-token", "HandlerService", "0.0.0.0:10085"} {
		if strings.Contains(s, bad) {
			t.Errorf("unexpected %s", bad)
		}
	}
}

func TestInvocation(t *testing.T) {
	for _, v := range []struct {
		status, id       string
		failed, otherErr bool
	}{{"failed", "", true, false}, {"inactive", "", false, false}, {"activating", "", false, true}, {"active", "boot", false, false}} {
		id, err := parseInvocation([]byte("LoadState=loaded\nActiveState=" + v.status + "\nInvocationID=boot\n"))
		if id != v.id || errors.Is(err, ErrFailed) != v.failed || (err != nil) != (v.failed || v.otherErr) {
			t.Errorf("%s: %q %v", v.status, id, err)
		}
	}
}
