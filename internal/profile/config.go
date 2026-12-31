package profile

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"rillgate/internal/store"
)

// Endpoint advertises a route to the existing inbound, not another listener.
type Endpoint struct {
	Name          string `json:"name"`
	Host          string `json:"host,omitempty"`
	IPv6Interface string `json:"ipv6_interface,omitempty"`
	Port          int    `json:"port"`
	TLSServerName string `json:"tls_server_name,omitempty"`
}

func (e Endpoint) identity() string {
	if e.TLSServerName != "" {
		return e.TLSServerName
	}
	return e.Host
}

const selectGroup = "Rillgate-Select"

type Policy struct {
	Mode     string `json:"mode,omitempty"`
	Interval string `json:"interval,omitempty"`
}

func (p Policy) Defaults() Policy {
	if p.Mode == "" {
		p.Mode = "check"
	}
	if p.Interval == "" {
		p.Interval = "24h"
	}
	return p
}

type Updates struct {
	Xray     Policy `json:"xray,omitempty"`
	Rillgate Policy `json:"rillgate,omitempty"`
	Notify   string `json:"notify_command,omitempty"`
}

func (u Updates) Validate() error {
	for _, p := range []Policy{u.Xray.Defaults(), u.Rillgate.Defaults()} {
		if p.Mode != "off" && p.Mode != "check" && p.Mode != "auto" {
			return errors.New("update mode must be off, check or auto")
		}
		if d, err := time.ParseDuration(p.Interval); err != nil || d < time.Hour {
			return errors.New("update interval must be at least 1h")
		}
	}
	if u.Notify != "" && !filepath.IsAbs(u.Notify) {
		return errors.New("notify_command must be an absolute path")
	}
	return nil
}

type Config struct {
	Updates          Updates    `json:"updates,omitempty"`
	Endpoints        []Endpoint `json:"endpoints,omitempty"`
	Host             string     `json:"host"`
	Port             int        `json:"port"`
	Listen           string     `json:"listen"`
	SubPort          int        `json:"subscription_port"`
	SubListen        string     `json:"subscription_listen,omitempty"`
	SubScheme        string     `json:"subscription_scheme,omitempty"`
	SubBaseURL       string     `json:"subscription_base_url,omitempty"`
	SubRPM           int        `json:"subscription_requests_per_minute,omitempty"`
	Timezone         string     `json:"timezone"`
	API              int        `json:"stats_port"`
	BlockedIPs       []string   `json:"blocked_ips,omitempty"`
	OutboundStrategy string     `json:"outbound_strategy,omitempty"`
}

const (
	OutboundSystem = "system"
	OutboundIPv4   = "ipv4_only"
	OutboundIPv6   = "ipv6_only"
)

func (c Config) ValidateOutbound() error {
	switch c.OutboundStrategy {
	case "", OutboundSystem, OutboundIPv4, OutboundIPv6:
		return nil
	default:
		return errors.New("outbound_strategy must be system, ipv4_only or ipv6_only")
	}
}

func (c Config) scheme() string {
	if c.SubScheme == "" {
		return "https"
	}
	return c.SubScheme
}

func (c Config) FeedIP() string {
	if c.SubListen == "" {
		return c.Listen
	}
	return c.SubListen
}

var label = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)

func validHost(host string) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	if len(host) > 253 {
		return false
	}
	for _, part := range strings.Split(host, ".") {
		if !label.MatchString(part) {
			return false
		}
	}
	return true
}

func validBase(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !validHost(u.Hostname()) || u.User != nil || strings.ContainsAny(raw, "?#\\ \t\r\n") || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return false
		}
	}
	return true
}

func (c Config) nodes() []Endpoint {
	if len(c.Endpoints) > 0 {
		return c.Endpoints
	}
	return []Endpoint{{Name: "Rillgate", Host: c.Host, Port: c.Port}}
}

func (c Config) validateEndpoints() error {
	fixed := 0
	seen := map[string]bool{"DIRECT": true, "REJECT": true, "REJECT-DROP": true, "PASS": true, "COMPATIBLE": true, "GLOBAL": true, "DNS": true, selectGroup: true}
	for i, e := range c.Endpoints {
		if e.Name == "" || strings.TrimSpace(e.Name) != e.Name || strings.IndexFunc(e.Name, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 || seen[e.Name] {
			return fmt.Errorf("endpoints[%d]: invalid, repeated or reserved name", i)
		}
		seen[e.Name] = true
		if e.IPv6Interface != "" {
			if strings.ContainsAny(e.IPv6Interface, "/\x00") || strings.IndexFunc(e.IPv6Interface, func(r rune) bool { return !unicode.IsPrint(r) || unicode.IsSpace(r) }) >= 0 {
				return fmt.Errorf("endpoints[%d]: invalid ipv6_interface", i)
			}
			if e.Host != "" || e.TLSServerName == "" {
				return fmt.Errorf("endpoints[%d]: ipv6_interface replaces host and requires tls_server_name", i)
			}
		} else {
			fixed++
			if !validHost(e.Host) || net.ParseIP(e.Host).IsUnspecified() {
				return fmt.Errorf("endpoints[%d]: invalid host", i)
			}
		}
		if e.Port < 1 || e.Port > 65535 {
			return fmt.Errorf("endpoints[%d]: expected port 1..65535", i)
		}
		if !validHost(e.identity()) || net.ParseIP(e.identity()).IsUnspecified() {
			return fmt.Errorf("endpoints[%d]: invalid tls_server_name", i)
		}
	}
	if len(c.Endpoints) > 0 && fixed == 0 {
		return errors.New("ipv6_interface requires a fixed endpoint")
	}
	return nil
}

func (c Config) Validate() error {
	if err := c.Updates.Validate(); err != nil {
		return err
	}
	if err := c.validateEndpoints(); err != nil {
		return err
	}
	if err := c.ValidateOutbound(); err != nil {
		return err
	}
	if !validHost(c.Host) {
		return errors.New("invalid host")
	}
	if c.scheme() != "http" && c.scheme() != "https" {
		return errors.New("subscription_scheme must be http or https")
	}
	if c.SubBaseURL != "" && !validBase(c.SubBaseURL) {
		return errors.New("subscription_base_url must be an HTTP(S) base URL without credentials, query or fragment")
	}
	if c.SubRPM < 0 {
		return errors.New("negative subscription_requests_per_minute")
	}
	endpoints := []struct {
		ip   net.IP
		port int
	}{{net.ParseIP(c.Listen), c.Port}, {net.ParseIP(c.FeedIP()), c.SubPort}, {net.IPv4(127, 0, 0, 1), c.API}}
	for i, e := range endpoints {
		if e.ip == nil || e.port < 1 || e.port > 65535 {
			return errors.New("listener requires an IP and port 1..65535")
		}
		for _, prev := range endpoints[:i] {
			if e.port == prev.port && (e.ip.Equal(prev.ip) || e.ip.IsUnspecified() || prev.ip.IsUnspecified()) {
				return fmt.Errorf("listener conflict on port %d", e.port)
			}
		}
	}
	for _, s := range c.BlockedIPs {
		if _, err := netip.ParsePrefix(s); err != nil && net.ParseIP(s) == nil {
			return fmt.Errorf("invalid blocked_ips entry: %q", s)
		}
	}
	if c.Timezone == "" {
		return errors.New("timezone required")
	}
	_, err := time.LoadLocation(c.Timezone)
	return err
}

// The public URL may include a path prefix stripped by a reverse proxy. It
// never changes the listener or trusts a client-supplied Host/Forwarded header.
func (c Config) Link(u store.User, format string) string {
	base := strings.TrimRight(c.SubBaseURL, "/")
	if base == "" {
		scheme := c.scheme()
		host := net.JoinHostPort(c.Host, strconv.Itoa(c.SubPort))
		if (scheme == "http" && c.SubPort == 80) || (scheme == "https" && c.SubPort == 443) {
			host = strings.TrimSuffix(host, ":"+strconv.Itoa(c.SubPort))
		}
		base = scheme + "://" + host
	}
	return base + "/" + format + "/" + u.Token
}
