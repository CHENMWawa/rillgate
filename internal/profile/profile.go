// Package profile builds a read-only publication without raw subscription tokens.
package profile

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"rillgate/internal/store"
)

func key(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

type Entry struct{ YAML, Raw, Info string }
type Feed map[string]Entry

// In rule mode an endpoint must not be dialed through itself. Use only
// validated public hosts, never a listener, URL path or a resolved CDN range.
func endpointRule(host string) string {
	if ip := net.ParseIP(host); ip != nil {
		if ip.To4() != nil {
			return "IP-CIDR," + ip.String() + "/32,DIRECT,no-resolve"
		}
		return "IP-CIDR6," + ip.String() + "/128,DIRECT,no-resolve"
	}
	return "DOMAIN," + strings.ToLower(host) + ",DIRECT"
}

func endpointRules(c Config) string {
	var rules []string
	seen := map[string]bool{}
	add := func(host string) {
		rule := endpointRule(host)
		if !seen[rule] {
			rules = append(rules, rule)
			seen[rule] = true
		}
	}
	for _, n := range c.nodes() {
		add(n.Host)
	}
	feed := c.Host
	if c.SubBaseURL != "" {
		if base, err := url.Parse(c.SubBaseURL); err == nil {
			feed = base.Hostname()
		}
	}
	add(feed)
	return strings.Join(rules, "\n  - ")
}

func (e Endpoint) uri(id string) string {
	addr := net.JoinHostPort(e.Host, strconv.Itoa(e.Port))
	params := url.Values{"type": {"tcp"}, "security": {"tls"}, "flow": {"xtls-rprx-vision"}, "encryption": {"none"}, "sni": {e.identity()}}
	return "vless://" + id + "@" + addr + "?" + params.Encode() + "#" + url.PathEscape(e.Name)
}

// Only a fixed proxy or group name is interpolated into the MATCH rule.
func selection(nodes []Endpoint) (group, target string) {
	if len(nodes) == 1 && nodes[0].Name == "Rillgate" {
		return "", "Rillgate"
	}
	var out strings.Builder
	fmt.Fprintf(&out, "proxy-groups:\n  - name: %s\n    type: select\n    proxies:\n", selectGroup)
	for _, n := range nodes {
		fmt.Fprintf(&out, "      - %q\n", n.Name)
	}
	return out.String(), selectGroup
}

func Publish(c Config, users []store.User) Feed {
	nodes := c.nodes()
	group, target := selection(nodes)
	header := "mode: rule\nallow-lan: false\n"
	for _, e := range c.Endpoints {
		if ip := net.ParseIP(e.Host); ip != nil && ip.To4() == nil {
			header += "ipv6: true\n"
			break
		}
	}
	tail := group + fmt.Sprintf(rulesTemplate, endpointRules(c), target)
	feed := Feed{}
	for _, u := range users {
		if u.Status() != "active" {
			continue
		}
		var yaml strings.Builder
		yaml.WriteString(header + "proxies:\n")
		links := make([]string, 0, len(nodes))
		for _, e := range nodes {
			name := "Rillgate"
			if e.Name != name {
				name = strconv.Quote(e.Name)
			}
			fmt.Fprintf(&yaml, nodeTemplate, name, e.Host, e.Port, u.ID, e.identity())
			links = append(links, e.uri(u.ID))
		}
		yaml.WriteString(tail)
		feed[key(u.Token)] = Entry{YAML: yaml.String(), Raw: base64.StdEncoding.EncodeToString([]byte(strings.Join(links, "\n"))), Info: fmt.Sprintf("upload=%d; download=%d; total=%d; expire=0", u.Up, u.Down, u.Quota)}
	}
	return feed
}

const nodeTemplate = `  - name: %s
    type: vless
    server: %q
    port: %d
    uuid: %q
    network: tcp
    tls: true
    servername: %q
    skip-cert-verify: false
    flow: xtls-rprx-vision
    udp: true
    packet-encoding: xudp
`

const rulesTemplate = `rule-providers:
  cn-domain:
    type: http
    behavior: domain
    format: mrs
    path: ./rules/rillgate-domain.mrs
    url: https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/cn.mrs
    interval: 86400
  cn-ip:
    type: http
    behavior: ipcidr
    format: mrs
    path: ./rules/rillgate-ip.mrs
    url: https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geoip/cn.mrs
    interval: 86400
rules:
  - %s
  - DOMAIN-SUFFIX,local,DIRECT
  - IP-CIDR,127.0.0.0/8,DIRECT,no-resolve
  - IP-CIDR,10.0.0.0/8,DIRECT,no-resolve
  - IP-CIDR,172.16.0.0/12,DIRECT,no-resolve
  - IP-CIDR,192.168.0.0/16,DIRECT,no-resolve
  - IP-CIDR6,::1/128,DIRECT,no-resolve
  - IP-CIDR6,fc00::/7,DIRECT,no-resolve
  - IP-CIDR6,fe80::/10,DIRECT,no-resolve
  - RULE-SET,cn-domain,DIRECT
  - RULE-SET,cn-ip,DIRECT,no-resolve
  - MATCH,%s
`

// A publication is replaced by rename. Cache only the last successfully
// decoded generation and never serve it when the current file is unavailable.
type snapshot struct {
	mu      sync.Mutex
	path    string
	file    os.FileInfo
	entries Feed
}

func (s *snapshot) load() (Feed, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	file, err := os.Open(s.path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if s.file != nil && os.SameFile(info, s.file) && info.ModTime().Equal(s.file.ModTime()) && info.Size() == s.file.Size() {
		return s.entries, nil
	}
	var feed Feed
	b, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(b, &feed); err != nil || feed == nil {
		return nil, errors.New("invalid publication")
	}
	s.file, s.entries = info, feed
	return feed, nil
}

func Handler(path string) http.Handler {
	state := snapshot{path: path}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		parts := strings.SplitN(r.URL.Path, "/", 4)
		if (r.Method != "GET" && r.Method != "HEAD") || len(parts) != 3 || len(parts[2]) != 43 || (parts[1] != "mihomo" && parts[1] != "sub") {
			http.NotFound(w, r)
			return
		}
		f, err := state.load()
		if err != nil {
			http.Error(w, "unavailable", 503)
			return
		}
		e, ok := f[key(parts[2])]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Subscription-Userinfo", e.Info)
		w.Header().Set("Profile-Update-Interval", "24")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		data := e.Raw
		if parts[1] == "mihomo" {
			w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
			data = e.YAML
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		if r.Method == "GET" {
			fmt.Fprint(w, data)
		}
	})
}

// Count the TCP peer, not untrusted forwarding headers. The fixed-size
// table expires as a whole; reverse proxies can instead limit at the edge.
func limit(next http.Handler, rpm int, now func() time.Time) http.Handler {
	if rpm == 0 {
		return next
	}
	var mu sync.Mutex
	var reset time.Time
	var peers map[string]int
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip, _, _ := net.SplitHostPort(r.RemoteAddr)
		mu.Lock()
		t := now()
		if !t.Before(reset) {
			peers = make(map[string]int)
			reset = t.Add(time.Minute)
		}
		count := peers[ip]
		allowed := count < rpm && (count > 0 || len(peers) < 4096)
		if allowed {
			peers[ip]++
		}
		wait := int(reset.Sub(t).Seconds()) + 1
		mu.Unlock()
		if !allowed {
			w.Header().Set("Cache-Control", "private, no-store")
			w.Header().Set("Retry-After", strconv.Itoa(wait))
			http.Error(w, "too many requests", http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func Serve(c Config, dir, cert, keyFile string) error {
	h := Handler(filepath.Join(dir, "feed", "feed.json"))
	s := &http.Server{
		Addr:              net.JoinHostPort(c.FeedIP(), strconv.Itoa(c.SubPort)),
		Handler:           limit(h, c.SubRPM, time.Now),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	if c.scheme() == "http" {
		return s.ListenAndServe()
	}
	host := c.Host
	if c.SubBaseURL != "" {
		// A reverse proxy may use a different identity on the origin hop.
		host = ""
	}
	cfg, err := feedTLS(cert, keyFile, host, time.Now)
	if err != nil {
		return err
	}
	s.TLSConfig = cfg
	return s.ListenAndServeTLS("", "")
}
