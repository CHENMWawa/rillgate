// Package core implements the Xray configuration and StatsService adapter.
package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"rillgate/internal/profile"
	"rillgate/internal/store"
)

type object map[string]any

// Render is deterministic: a change to a token or a counter alone must not
// interrupt any connections. Only the active identities go into this config.
func Render(c profile.Config, users []store.User, tlsDir, version string) ([]byte, error) {
	clients := make([]object, 0, len(users))
	for _, u := range users {
		if u.Status() == "active" {
			clients = append(clients, object{"id": u.ID, "email": u.Name, "flow": "xtls-rprx-vision"})
		}
	}
	// No external geoip.dat is needed. Xray applies these rules at the actual dial.
	blocked := []string{"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16", "224.0.0.0/4", "240.0.0.0/4", "::/128", "::1/128", "fc00::/7", "fe80::/10", "ff00::/8"}
	if ip := net.ParseIP(c.Host); ip != nil {
		blocked = append(blocked, ip.String())
	}
	blocked = append(blocked, c.BlockedIPs...)
	certificate := object{"certificateFile": filepath.Join(tlsDir, "fullchain.pem"), "keyFile": filepath.Join(tlsDir, "privkey.pem")}
	inbound := object{
		"tag": "users", "listen": c.Listen, "port": c.Port, "protocol": "vless",
		"settings":       object{"clients": clients, "decryption": "none"},
		"streamSettings": object{"network": "tcp", "security": "tls", "tlsSettings": object{"minVersion": "1.3", "certificates": []object{certificate}}},
	}
	if err := c.ValidateOutbound(); err != nil {
		return nil, err
	}
	outbound := object{"tag": "direct", "protocol": "freedom"}
	// sockopt constrains resolution, not literal IP destinations. Apply the
	// complementary deny to all transports, including individual UDP targets.
	var strategy string
	switch c.OutboundStrategy {
	case profile.OutboundIPv4:
		strategy = "ForceIPv4"
		blocked = append(blocked, "::/0")
	case profile.OutboundIPv6:
		strategy = "ForceIPv6"
		blocked = append(blocked, "0.0.0.0/0")
	}
	// The family-wide deny already covers endpoints of the other family.
	// A change in their advertised addresses must not interrupt live sessions.
	var extra []string
	for _, e := range c.Endpoints {
		ip := net.ParseIP(e.Host)
		if ip == nil || (c.OutboundStrategy == profile.OutboundIPv4 && ip.To4() == nil) || (c.OutboundStrategy == profile.OutboundIPv6 && ip.To4() != nil) {
			continue
		}
		if !slices.Contains(blocked, ip.String()) {
			extra = append(extra, ip.String())
		}
	}
	slices.Sort(extra)
	blocked = append(blocked, slices.Compact(extra)...)
	if strategy != "" {
		outbound["streamSettings"] = object{"sockopt": object{"domainStrategy": strategy}}
	}
	key := "finalRules"
	// Older Xray silently ignores firewall; newer Xray deprecates finalRules.
	if semver.Compare("v"+version, "v26.12.22") >= 0 {
		key = "firewall"
	}
	outbound["settings"] = object{key: []object{{"action": "block", "ip": blocked}}}
	return json.MarshalIndent(object{
		"log":   object{"loglevel": "warning", "access": "none"},
		"api":   object{"tag": "stats-api", "listen": fmt.Sprintf("127.0.0.1:%d", c.API), "services": []string{"StatsService"}},
		"stats": object{}, "policy": object{"levels": object{"0": object{"statsUserUplink": true, "statsUserDownlink": true}}},
		"inbounds": []object{inbound}, "outbounds": []object{outbound},
	}, "", "  ")
}

func ParseStats(data []byte) (map[string]store.Bytes, error) {
	var reply struct {
		Stat []struct {
			Name  string
			Value json.Number
		}
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		return nil, fmt.Errorf("stats response: %w", err)
	}
	counts := make(map[string]store.Bytes)
	for _, s := range reply.Stat {
		f := strings.Split(s.Name, ">>>")
		if len(f) != 4 || f[0] != "user" || f[2] != "traffic" {
			continue
		}
		if s.Value == "" {
			s.Value = "0"
		}
		n, err := s.Value.Int64()
		if err != nil || n < 0 {
			return nil, errors.New("bad Xray counter")
		}
		v := counts[f[1]]
		switch f[3] {
		case "uplink":
			v.Up = n
		case "downlink":
			v.Down = n
		default:
			continue
		}
		counts[f[1]] = v
	}
	return counts, nil
}

type System struct {
	Binary string
	Port   int
}

const Unit = "rillgate-xray.service"

func command(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if name == "systemctl" {
			return nil, fmt.Errorf("systemctl %s %s: %w; inspect systemctl status %s and journalctl -u %s", args[0], Unit, err, Unit, Unit)
		}
		return nil, fmt.Errorf("%s %s: %w", name, args[0], err)
	}
	return b, nil
}

func Version(path, name string) (string, error) {
	b, err := command(path, "version")
	if err != nil {
		return "", err
	}
	f := strings.Fields(string(b))
	if len(f) < 2 || f[0] != name || !ValidVersion(f[1]) {
		return "", fmt.Errorf("invalid %s version", name)
	}
	return f[1], nil
}

func ValidVersion(v string) bool { return v != "" && len(v) <= 96 && semver.Canonical("v"+v) == "v"+v }

func (s System) Check(path string) error {
	if _, err := command(s.Binary, "run", "-test", "-format", "json", "-c", path); err != nil {
		return fmt.Errorf("Xray configuration test failed (check certificate, key and core version): %w", err)
	}
	return nil
}

// Type=exec only confirms execve. Do not mark a restart successful until the
// new process actually answers the statistics API in a stable invocation.
func (s System) Restart() error {
	if _, err := command("systemctl", "restart", Unit); err != nil {
		return err
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		id, _, err := s.Read()
		if err == nil && id != "" {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s not ready; check journalctl -u %s", Unit, Unit)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

var ErrFailed = errors.New("Xray service failed")

func invocation() (string, error) {
	b, err := command("systemctl", "show", Unit, "-p", "LoadState", "-p", "ActiveState", "-p", "InvocationID")
	if err != nil {
		return "", err
	}
	return parseInvocation(b)
}

func parseInvocation(b []byte) (string, error) {
	state := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, _ := strings.Cut(line, "=")
		state[k] = v
	}
	if state["LoadState"] != "loaded" {
		return "", errors.New("rillgate-xray.service not loaded")
	}
	switch state["ActiveState"] {
	case "failed":
		return "", ErrFailed
	case "inactive":
		return "", nil
	case "active":
		if state["InvocationID"] != "" {
			return state["InvocationID"], nil
		}
	}
	return "", errors.New("Xray is changing state; retry sync")
}

// A process restart can reset counters even when the new value is greater than
// the previous sample. Check the systemd invocation on BOTH sides of the read.
func (s System) Read() (string, map[string]store.Bytes, error) {
	id, err := invocation()
	if err != nil || id == "" {
		return "", nil, err
	}
	b, err := command(s.Binary, "api", "statsquery", "--server=127.0.0.1:"+strconv.Itoa(s.Port), "-pattern", "user>>>")
	if err != nil {
		return "", nil, err
	}
	next, err := invocation()
	if err != nil {
		return "", nil, err
	}
	if next != id {
		return "", nil, errors.New("Xray restarted while sampling; retry sync")
	}
	v, err := ParseStats(b)
	return id, v, err
}
