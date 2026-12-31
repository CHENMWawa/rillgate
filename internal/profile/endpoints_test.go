package profile

import (
	"encoding/base64"
	"net/url"
	"strings"
	"testing"

	"rillgate/internal/store"
)

func dualConfig() Config {
	return Config{Host: "192.0.2.1", Listen: "::", Port: 443, SubPort: 8443, API: 10085, Timezone: "UTC", Endpoints: []Endpoint{
		{Name: "Rillgate", Host: "192.0.2.1", Port: 443},
		{Name: "Rillgate IPv6", Host: "2001:db8::2", Port: 443, TLSServerName: "192.0.2.1"},
	}}
}

func TestEndpointValidation(t *testing.T) {
	c := dualConfig()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", " domain", "bad\nname", "Rillgate", "GLOBAL", "DIRECT", "Rillgate-Select", "REJECT-DROP"} {
		c := dualConfig()
		c.Endpoints[1].Name = name
		if c.Validate() == nil {
			t.Errorf("accepted name %q", name)
		}
	}
	for _, e := range []Endpoint{
		{Name: "test", Host: "[2001:db8::3]", Port: 443}, {Name: "test", Host: "::", Port: 443}, {Name: "test", Host: "node.example", Port: 0}, {Name: "test", Host: "node.example", Port: 65536}, {Name: "test", Host: "192.0.2.3", Port: 443, TLSServerName: "not/a/host"},
	} {
		c := dualConfig()
		c.Endpoints[1] = e
		if c.Validate() == nil {
			t.Errorf("accepted %+v", e)
		}
	}
}

func TestDualSubscription(t *testing.T) {
	c := dualConfig()
	u := store.User{Token: strings.Repeat("t", 43), ID: "one-id", Enabled: true, Quota: 900}
	users := []store.User{u, {Token: "off"}}
	old := c
	old.Endpoints = nil
	legacy := Publish(old, users)[key(u.Token)]
	if c.Link(u, "mihomo") != old.Link(u, "mihomo") || c.Link(u, "sub") != old.Link(u, "sub") {
		t.Fatal("link changed")
	}
	f := Publish(c, users)
	e := f[key(u.Token)]
	y := e.YAML
	if len(f) != 1 || e.Info != legacy.Info || strings.Contains(y, u.Token) || strings.Count(y, `uuid: "one-id"`) != 2 || strings.Count(y, `servername: "192.0.2.1"`) != 2 || strings.Count(y, "skip-cert-verify: false") != 2 {
		t.Fatal("shared identity, quota or verification")
	}
	for _, want := range []string{"ipv6: true\n", `server: "2001:db8::2"`, "type: select\n    proxies:\n      - \"Rillgate\"\n      - \"Rillgate IPv6\"", "rules:\n  - IP-CIDR,192.0.2.1/32,DIRECT,no-resolve\n  - IP-CIDR6,2001:db8::2/128,DIRECT,no-resolve\n  - DOMAIN-SUFFIX,local,DIRECT", "MATCH,Rillgate-Select\n"} {
		if strings.Count(y, want) != 1 {
			t.Errorf("missing or repeated %q", want)
		}
	}
	raw, err := base64.StdEncoding.DecodeString(e.Raw)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(raw), "\n")
	if len(lines) != 2 || base64.StdEncoding.EncodeToString([]byte(lines[0])) != legacy.Raw {
		t.Fatal("first URI changed")
	}
	v, err := url.Parse(lines[1])
	if err != nil || v.Host != "[2001:db8::2]:443" || v.User.Username() != u.ID || v.Query().Get("sni") != "192.0.2.1" || v.Fragment != "Rillgate IPv6" || strings.Contains(lines[1], " ") {
		t.Fatal("incorrect IPv6 URI")
	}
}

func TestEndpointNamesAndFeedHost(t *testing.T) {
	c := dualConfig()
	c.Endpoints[0] = Endpoint{Name: `日本 "A" #1`, Host: "Edge.example", Port: 14443, TLSServerName: "cert.example"}
	c.Endpoints = append(c.Endpoints, Endpoint{Name: "extra", Host: "2001:0DB8:0::2", Port: 443})
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	u := store.User{Enabled: true, Token: "token", ID: "id"}
	get := func() Entry { return Publish(c, []store.User{u})[key(u.Token)] }
	e := get()
	for _, s := range []string{`name: "日本 \"A\" #1"`, `servername: "cert.example"`, "IP-CIDR6,2001:db8::2/128,DIRECT", "DOMAIN,edge.example,DIRECT", "IP-CIDR,192.0.2.1/32,DIRECT"} {
		if strings.Count(e.YAML, s) != 1 {
			t.Error(s)
		}
	}
	raw, _ := base64.StdEncoding.DecodeString(e.Raw)
	lines := strings.Split(string(raw), "\n")
	if len(lines) != 3 {
		t.Fatal("expected 3 URIs")
	}
	first, err := url.Parse(lines[0])
	if err != nil || first.Fragment != c.Endpoints[0].Name || first.Port() != "14443" || first.Query().Get("sni") != "cert.example" {
		t.Fatal("fragment escaping or public port")
	}
	c.SubBaseURL = "https://feed.example/path"
	y := get().YAML
	if !strings.Contains(y, "DOMAIN,feed.example,DIRECT") || strings.Contains(y, "DOMAIN,cert.example,") || strings.Contains(y, "IP-CIDR,192.0.2.1/32") {
		t.Fatal("feed/TLS identity used as node")
	}
}

func TestEndpointLegacyFallback(t *testing.T) {
	c := dualConfig()
	u := store.User{Enabled: true, Token: "a", ID: "id"}
	get := func() Entry { return Publish(c, []store.User{u})[key(u.Token)] }
	c.Endpoints = c.Endpoints[:1]
	one := get()
	c.Endpoints = nil
	if one != get() || strings.Contains(one.YAML, "proxy-groups:") {
		t.Fatal("explicit legacy node changed output")
	}
}

func TestInterfaceEndpoint(t *testing.T) {
	c := dualConfig()
	e := &c.Endpoints[1]
	e.IPv6Interface = "eth0"
	if c.Validate() == nil {
		t.Fatal("multiple address sources")
	}
	e.Host = ""
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	e.TLSServerName = ""
	if c.Validate() == nil {
		t.Fatal("missing verification name")
	}
	e.TLSServerName = c.Host
	e.IPv6Interface = "bad/interface"
	if c.Validate() == nil {
		t.Fatal("interface")
	}
	e.IPv6Interface = "eth0"
	c.Endpoints = c.Endpoints[1:]
	if c.Validate() == nil {
		t.Fatal("missing fixed fallback")
	}
}
