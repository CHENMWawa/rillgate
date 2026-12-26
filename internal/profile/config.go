package profile

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"rillgate/internal/store"
)

type Config struct {
	Host             string   `json:"host"`
	Port             int      `json:"port"`
	Listen           string   `json:"listen"`
	SubPort          int      `json:"subscription_port"`
	SubListen        string   `json:"subscription_listen,omitempty"`
	SubScheme        string   `json:"subscription_scheme,omitempty"`
	SubBaseURL       string   `json:"subscription_base_url,omitempty"`
	SubRPM           int      `json:"subscription_requests_per_minute,omitempty"`
	Timezone         string   `json:"timezone"`
	API              int      `json:"stats_port"`
	BlockedIPs       []string `json:"blocked_ips,omitempty"`
	OutboundStrategy string   `json:"outbound_strategy,omitempty"`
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

func (c Config) feedIP() string {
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

func (c Config) Validate() error {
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
	}{{net.ParseIP(c.Listen), c.Port}, {net.ParseIP(c.feedIP()), c.SubPort}, {net.IPv4(127, 0, 0, 1), c.API}}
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
