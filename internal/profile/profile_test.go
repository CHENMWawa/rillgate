package profile

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"rillgate/internal/store"
	"strings"
	"testing"
	"time"
)

func TestConfig(t *testing.T) {
	c := Config{Host: "192.0.2.1", Listen: "127.0.0.1", Port: 443, SubPort: 8443, API: 10085, Timezone: "UTC"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"", "/path", "a\tname", "example.com:1234", "https://test"} {
		bad := c
		bad.Host = host
		if bad.Validate() == nil {
			t.Fatalf("accepted %q", host)
		}
	}
	c.Port = c.API
	if c.Validate() == nil {
		t.Fatal("port collision")
	}
}

func TestFeedIsolation(t *testing.T) {
	a := store.User{Name: "a", ID: "aa-uuid", Enabled: true, Token: strings.Repeat("a", 43), Quota: 100, Bytes: store.Bytes{Up: 1, Down: 3}}
	b := store.User{Name: "b", ID: "bb-uuid", Enabled: true, Token: strings.Repeat("b", 43)}
	c := Config{Host: "192.0.2.1", Port: 443, SubPort: 8443}
	file := filepath.Join(t.TempDir(), "feed.json")
	h := Handler(file)
	write := func() {
		buf, err := json.Marshal(Publish(c, []store.User{a, b}))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(buf), a.Token) {
			t.Fatal("stored original token")
		}
		if err = os.WriteFile(file, buf, 0600); err != nil {
			t.Fatal(err)
		}
	}
	get := func(method, url string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, url, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("status %d, want %d", w.Code, status)
		}
		return w
	}
	url := c.Link(a, "mihomo")
	get("GET", url, 503)
	write()
	w := get("GET", url, 200)
	if !strings.HasPrefix(w.Header().Get("Content-Type"), "application/yaml") {
		t.Fatal("wrong media type")
	}
	s := w.Body.String()
	if !strings.Contains(s, a.ID) || strings.Contains(s, b.ID) || !strings.Contains(s, "skip-cert-verify: false") || !strings.Contains(s, "MATCH,Rillgate") {
		t.Fatal("wrong YAML")
	}
	if w.Header().Get("Subscription-Userinfo") != "upload=1; download=3; total=100; expire=0" || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatal("headers")
	}
	b64 := get("GET", c.Link(a, "sub"), 200).Body.String()
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || !strings.HasPrefix(string(raw), "vless://aa-uuid@192.0.2.1:443?") || !strings.Contains(string(raw), "flow=xtls-rprx-vision") {
		t.Fatal("invalid generic subscription")
	}
	if get("HEAD", url, 200).Body.Len() != 0 {
		t.Fatal("HEAD has body")
	}
	get("POST", url, 404)
	get("GET", url+"/", 404)
	get("GET", "/sub/"+strings.Repeat("x", 43), 404)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	get("GET", url, 503)
	if err := os.WriteFile(file, []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	get("GET", url, 503)
	a.Enabled = false
	write()
	get("GET", url, 404)
	get("GET", c.Link(b, "mihomo"), 200)
	a.Enabled = true
	a.Down = 99
	write()
	get("GET", url, 404)
}

func TestSubscriptionTransport(t *testing.T) {
	c := Config{Host: "2001:db8::1", Listen: "127.0.0.1", Port: 443, SubListen: "127.0.0.2", SubPort: 443, API: 12345, Timezone: "UTC"}
	u := store.User{Token: "demo"}
	for _, v := range []struct {
		scheme, base string
		port         int
		want         string
	}{
		{"", "", 443, "https://[2001:db8::1]"}, {"http", "", 80, "http://[2001:db8::1]"}, {"http", "", 8080, "http://[2001:db8::1]:8080"}, {"http", "https://feed.example.org/service/", 8080, "https://feed.example.org/service"},
	} {
		c.SubScheme, c.SubBaseURL, c.SubPort = v.scheme, v.base, v.port
		if e := c.Validate(); e != nil {
			t.Fatal(e)
		}
		if got := c.Link(u, "sub"); got != v.want+"/sub/demo" {
			t.Error(got)
		}
	}
	for _, s := range []string{"ftp://feed", "//node", "https://u:p@host", "https://host?x", "http://host:65536", "https://host/#a", "http://foo:0"} {
		c.SubBaseURL = s
		if c.Validate() == nil {
			t.Error(s)
		}
	}
	c.SubBaseURL = ""
	c.SubScheme = "auto"
	if c.Validate() == nil {
		t.Fatal("unexpected downgrade mode")
	}
	c.SubScheme = "http"
	c.BlockedIPs = []string{"example.org"}
	if c.Validate() == nil {
		t.Fatal("invalid IP")
	}
	c.BlockedIPs = nil
	c.SubPort = 443
	c.Listen = "0.0.0.0"
	if c.Validate() == nil {
		t.Fatal("wildcard overlap")
	}
}

func TestRateLimit(t *testing.T) {
	now := time.Now()
	h := limit(http.NotFoundHandler(), 1, func() time.Time { return now })
	req := func(ip, forwarded string, want int) {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = ip + ":123"
		r.Header.Set("X-Forwarded-For", forwarded)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("got %d want %d", w.Code, want)
		}
	}
	req("127.0.0.1", "a", 404)
	req("127.0.0.1", "b", 429)
	req("127.0.0.2", "a", 404)
	now = now.Add(time.Minute)
	req("127.0.0.1", "a", 404)
}
