package profile

import (
	"strings"
	"testing"

	"rillgate/internal/store"
)

func TestMihomoEndpointRules(t *testing.T) {
	u := store.User{Name: "demo", Token: strings.Repeat("t", 43), ID: "demo-id", Enabled: true}
	for _, tc := range []struct{ name, host, base, want string }{
		{"same IPv4", "192.0.2.10", "", "IP-CIDR,192.0.2.10/32,DIRECT,no-resolve"},
		{"IPv6 and feed domain", "2001:db8::2", "https://Feed.Example.org:9443/links", "IP-CIDR6,2001:db8::2/128,DIRECT,no-resolve\n  - DOMAIN,feed.example.org,DIRECT"},
		{"domain and feed IPv4", "node.example.org", "http://192.0.2.20:9000/reverse", "DOMAIN,node.example.org,DIRECT\n  - IP-CIDR,192.0.2.20/32,DIRECT,no-resolve"},
		{"same domain", "Node.Example.org", "https://node.example.org/feed", "DOMAIN,node.example.org,DIRECT"},
		{"equivalent IPv6", "2001:db8::1", "https://[2001:0db8:0::1]/feed", "IP-CIDR6,2001:db8::1/128,DIRECT,no-resolve"},
		{"independent IPv6", "node.example.org", "https://[2001:db8::4]:9443/feed", "DOMAIN,node.example.org,DIRECT\n  - IP-CIDR6,2001:db8::4/128,DIRECT,no-resolve"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Config{Host: tc.host, Port: 443, Listen: "0.0.0.0", SubListen: "127.0.0.1", SubPort: 8443, SubBaseURL: tc.base, API: 10085, Timezone: "UTC"}
			if err := c.Validate(); err != nil {
				t.Fatal(err)
			}
			entry := Publish(c, []store.User{u})[key(u.Token)]
			_, r, ok := strings.Cut(entry.YAML, "\nrules:\n  - ")
			if !ok || !strings.HasPrefix(r, tc.want+"\n  - DOMAIN-SUFFIX,local,DIRECT\n") {
				t.Errorf("unexpected rule order:\n%s", r)
			}
			if strings.Contains(entry.YAML, u.Token) || strings.Contains(r, "DOMAIN-SUFFIX,example.org") {
				t.Fatal("token disclosed or exception too broad")
			}
			c.SubBaseURL = ""
			if entry.Raw != Publish(c, []store.User{u})[key(u.Token)].Raw {
				t.Fatal("changing the subscription base changed the generic node")
			}
		})
	}
}

func TestMihomoNoLookupForIPRules(t *testing.T) {
	u := store.User{Enabled: true, Token: "sample"}
	yaml := Publish(Config{Host: "node.example.org", Port: 443}, []store.User{u})[key(u.Token)].YAML
	if !strings.HasSuffix(yaml, "  - RULE-SET,cn-domain,DIRECT\n  - RULE-SET,cn-ip,DIRECT,no-resolve\n  - MATCH,Rillgate\n") {
		t.Fatal("domain, available IP, fallback order changed")
	}
	for _, line := range strings.Split(yaml, "\n") {
		if strings.HasPrefix(line, "  - IP-CIDR") && !strings.HasSuffix(line, ",no-resolve") {
			t.Errorf("unexpected lookup: %s", line)
		}
		if strings.HasPrefix(line, "dns:") || strings.Contains(line, "fake-ip") {
			t.Fatal("template must not replace the client DNS policy")
		}
	}
}
