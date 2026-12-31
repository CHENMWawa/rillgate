package control

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"rillgate/internal/profile"
	"rillgate/internal/store"
)

func TestChooseIPv6(t *testing.T) {
	const a = "2001:db8::1"
	const b = "2001:db8::2"
	for _, tc := range []struct {
		hosts      []string
		prev, want string
	}{
		{nil, a, ""}, {[]string{"", "10.0.0.2", "::1", "fd00::1", "fe80::1", "ff02::1"}, a, ""},
		{[]string{"fd00::2", "2001:0db8:0::1"}, "", a}, {[]string{b, a}, a, a}, {[]string{b, a}, "", ""}, {[]string{b}, a, b},
	} {
		var entries []map[string]string
		for _, h := range tc.hosts {
			entries = append(entries, map[string]string{"local": h})
		}
		data, _ := json.Marshal([]any{map[string]any{"addr_info": entries}})
		if got := chooseIPv6(data, tc.prev); got != tc.want {
			t.Errorf("%v: %s", tc, got)
		}
	}
	if chooseIPv6([]byte("bad response"), a) != "" {
		t.Fatal("malformed address data")
	}
}

func TestIPv6Discovery(t *testing.T) {
	m := mgr(t, &fake{epoch: "up"})
	m.Config.OutboundStrategy = "ipv4_only"
	ipv4 := profile.Endpoint{Name: "primary", Host: m.Config.Host, Port: 443}
	ipv6 := profile.Endpoint{Name: "second", IPv6Interface: "eth0", Port: 443, TLSServerName: m.Config.Host}
	m.Config.Endpoints = []profile.Endpoint{ipv4, ipv6}
	u := store.User{Enabled: true, Name: "demo", ID: "same-id", Token: "same-token"}
	users := []store.User{u}
	var initial []byte
	probes := 0
	for _, tc := range []struct {
		host              string
		ok, live, publish bool
		calls             int
	}{
		{"2001:db8::1", true, false, false, 0}, {"2001:db8::1", true, true, true, 1}, {"2001:db8::1", false, true, true, 1},
		{"2001:db8::2", false, true, false, 2}, {"2001:db8::2", true, true, true, 3}, {"", true, true, false, 3}, {"2001:db8::3", true, true, true, 4},
	} {
		active := m
		next := active.resolveIPv6(tc.live, func(iface, previous string) string {
			if iface != "eth0" {
				t.Fatal(iface)
			}
			return tc.host
		}, func(e profile.Endpoint) bool {
			probes++
			if e.Host != tc.host || e.TLSServerName != ipv4.Host {
				t.Fatal("TLS identity")
			}
			return tc.ok
		})
		if probes != tc.calls || (len(active.Config.Endpoints) == 2) != tc.publish || active.Config.Endpoints[0] != ipv4 {
			t.Fatalf("%+v: %v, %d", tc, active.Config.Endpoints, probes)
		}
		if err := active.publish(users, true, false); err != nil {
			t.Fatal(err)
		}
		if err := next.save(m.State); err != nil {
			t.Fatal(err)
		}
		core := contents(t, m, "core/config.json")
		if initial == nil {
			initial = core
		}
		if !bytes.Equal(initial, core) || m.Runtime.(*fake).starts != 1 {
			t.Fatal("IPv6 interrupted the IPv4-only core")
		}
		var entries profile.Feed
		if err := json.Unmarshal(contents(t, m, "feed/feed.json"), &entries); err != nil || len(entries) != 1 {
			t.Fatal(err)
		}
		for _, e := range entries {
			raw, err := base64.StdEncoding.DecodeString(e.Raw)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(e.YAML, "IP-CIDR6,2001:") != tc.publish || bytes.Contains(raw, []byte("@[2001:")) != tc.publish {
				t.Fatal("inconsistent formats")
			}
			if tc.publish && (!strings.Contains(e.YAML, tc.host+"/128,DIRECT") || !bytes.Contains(raw, []byte(fmt.Sprintf("same-id@[%s]:443", tc.host)))) {
				t.Fatal("stale address")
			}
		}
	}
	var out bytes.Buffer
	m.IPv6Status(&out)
	if !strings.Contains(out.String(), "2001:db8::3") {
		t.Fatal(out.String())
	}
	if fi, err := os.Stat(ipv6Path(m.State)); err != nil || fi.Mode().Perm() != 0600 {
		t.Fatal("cache permissions")
	}
	preview := m
	preview.State = t.TempDir()
	preview.Runtime = nil
	if err := m.CopyIPv6(preview.State); err != nil {
		t.Fatal(err)
	}
	preview.resolveIPv6(false, nil, nil)
	if len(preview.Config.Endpoints) != 2 || preview.Config.Endpoints[1].Host != "2001:db8::3" {
		t.Fatal("offline preview mismatch")
	}
	if m.Config.Endpoints[1] != ipv6 {
		t.Fatal("mutated static config")
	}
	m.Config.Endpoints[1].TLSServerName = "new.example"
	m.resolveIPv6(true, func(_, old string) string {
		if old != "" {
			t.Fatal("reused old identity")
		}
		return "2001:db8::3"
	}, func(profile.Endpoint) bool { return false })
	if len(m.Config.Endpoints) != 1 {
		t.Fatal("failed TLS still published")
	}
}
