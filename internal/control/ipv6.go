package control

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"rillgate/internal/profile"
)

// Keep discovery local to the management process. Never hand a client a
// reassigned address just because it was present in an earlier snapshot.
func discover(iface, previous string) string {
	data, err := exec.Command("ip", "-j", "-6", "addr", "show", "up", "dev", iface, "scope", "global", "-temporary", "-deprecated", "-tentative", "-dadfailed").Output()
	if err != nil {
		return ""
	}
	route, err := exec.Command("ip", "-6", "route", "show", "default", "dev", iface).Output()
	if err != nil || len(route) == 0 {
		return ""
	}
	return chooseIPv6(data, previous)
}

func chooseIPv6(data []byte, previous string) string {
	var links []struct {
		Addresses []struct{ Local string } `json:"addr_info"`
	}
	if json.Unmarshal(data, &links) != nil || len(links) != 1 {
		return ""
	}
	public := netip.MustParsePrefix("2000::/3")
	var candidate string
	count := 0
	for _, entry := range links[0].Addresses {
		addr, err := netip.ParseAddr(entry.Local)
		if err != nil || !public.Contains(addr) {
			continue
		}
		if addr.String() == previous {
			return previous
		}
		candidate = addr.String()
		count++
	}
	if count != 1 {
		return ""
	}
	return candidate
}

func checkIPv6(e profile.Endpoint) bool {
	addr := net.JoinHostPort(e.Host, strconv.Itoa(e.Port))
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 2 * time.Second}, "tcp6", addr, &tls.Config{ServerName: e.TLSServerName, MinVersion: tls.VersionTLS13})
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

type bindings map[string]profile.Endpoint

func ipv6Path(state string) string { return filepath.Join(state, "private", "ipv6.json") }

func (m Manager) bindings() bindings {
	var b bindings
	if data, err := read(ipv6Path(m.State)); err == nil && json.Unmarshal(data, &b) == nil {
		return b
	}
	return nil
}

func (b bindings) cached(e profile.Endpoint) string {
	prev := b[e.Name]
	host := prev.Host
	prev.Host = ""
	if prev != e {
		return ""
	}
	return host
}

// Resolve only explicitly opted-in endpoints. Offline previews reuse a copy
// of the last verified snapshot, without probing the build host's network.
func (m *Manager) resolveIPv6(live bool, lookup func(string, string) string, verify func(profile.Endpoint) bool) bindings {
	var old, next bindings
	var resolved []profile.Endpoint
	for i, e := range m.Config.Endpoints {
		if e.IPv6Interface == "" {
			if next != nil {
				resolved = append(resolved, e)
			}
			continue
		}
		if next == nil {
			old = m.bindings()
			next = bindings{}
			resolved = append(resolved, m.Config.Endpoints[:i]...)
		}
		prior := old.cached(e)
		e.Host = prior
		if m.Runtime != nil {
			e.Host = lookup(e.IPv6Interface, prior)
			if e.Host != "" && e.Host != prior && (!live || !verify(e)) {
				e.Host = ""
			}
		}
		next[e.Name] = e
		if e.Host != "" {
			resolved = append(resolved, e)
		}
	}
	if next != nil {
		m.Config.Endpoints = resolved
	}
	return next
}

func (b bindings) save(state string) error {
	if b == nil {
		return nil
	}
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	path := ipv6Path(state)
	old, err := read(path)
	if err != nil {
		return err
	}
	if bytes.Equal(old, data) {
		return nil
	}
	return Replace(path, data, 0600, nil)
}

// CopyIPv6 seeds a self-update preview under the management lock.
func (m Manager) CopyIPv6(state string) error {
	for _, e := range m.Config.Endpoints {
		if e.IPv6Interface != "" {
			return m.bindings().save(state)
		}
	}
	return nil
}

func (m Manager) IPv6Status(out io.Writer) {
	var b bindings
	for _, e := range m.Config.Endpoints {
		if e.IPv6Interface == "" {
			continue
		}
		if b == nil {
			b = m.bindings()
		}
		host := b.cached(e)
		if host == "" {
			host = "not published"
		}
		fmt.Fprintf(out, "%s (%s)  %s\n", e.Name, e.IPv6Interface, host)
	}
}
