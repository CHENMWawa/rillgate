package core

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"rillgate/internal/profile"
)

func TestOutboundStrategy(t *testing.T) {
	cfg := profile.Config{Host: "192.0.2.1", Listen: "::", Port: 443, SubPort: 8443, API: 10085, Timezone: "UTC", BlockedIPs: []string{"203.0.113.7"}}
	base, err := Render(cfg, nil, "/example")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, force, deny string }{
		{"system", "", ""}, {"ipv4_only", "ForceIPv4", "::/0"}, {"ipv6_only", "ForceIPv6", "0.0.0.0/0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := cfg
			if err := json.Unmarshal([]byte(`{"outbound_strategy":"`+tc.name+`"}`), &c); err != nil {
				t.Fatal(err)
			}
			if err := c.Validate(); err != nil {
				t.Fatal(err)
			}
			got, err := Render(c, nil, "/example")
			if err != nil {
				t.Fatal(err)
			}
			if tc.force == "" && !bytes.Equal(got, base) {
				t.Fatal("system changed legacy rendering")
			}
			var want, actual map[string]any
			if err := json.Unmarshal(base, &want); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(got, &actual); err != nil {
				t.Fatal(err)
			}
			o := want["outbounds"].([]any)[0].(map[string]any)
			if _, present := o["streamSettings"]; present {
				t.Fatal("implicit strategy changed")
			}
			if tc.force != "" {
				o["streamSettings"] = map[string]any{"sockopt": map[string]any{"domainStrategy": tc.force}}
				r := o["settings"].(map[string]any)["finalRules"].([]any)[0].(map[string]any)
				r["ip"] = append(r["ip"].([]any), tc.deny)
			}
			if !reflect.DeepEqual(want, actual) {
				t.Errorf("unexpected outbound change: %s", got)
			}
		})
	}
}

func TestInvalidStrategy(t *testing.T) {
	cfg := profile.Config{Host: "192.0.2.1", Listen: "::", Port: 443, SubPort: 8443, API: 10085, Timezone: "UTC"}
	if err := json.Unmarshal([]byte(`{"outbound_strategy":"ipv4_prefer"}`), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Validate() == nil {
		t.Error("unknown strategy accepted")
	}
	if _, err := Render(cfg, nil, "/example"); err == nil {
		t.Error("unknown strategy silently reverted to system")
	}
}
