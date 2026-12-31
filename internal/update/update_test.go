package update

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"rillgate/internal/control"
	"rillgate/internal/core"
	"rillgate/internal/profile"
	"rillgate/internal/store"
)

func TestChannels(t *testing.T) {
	list := []release{{Tag: "v0.1.0-alpha.10", Prerelease: true}, {Tag: "v0.1.0-alpha.9"}, {Tag: "v0.0.9"}, {Tag: "v3.0.0", Draft: true}, {Tag: "v4.0.0;bad"}}
	for pre, want := range map[bool]string{false: "0.0.9", true: "0.1.0-alpha.10"} {
		r, err := selectRelease(list, pre)
		if err != nil || r.version() != want {
			t.Fatal(pre, err, r)
		}
	}
	if !newer("26.12.10", "26.12.9") || !newer("0.1.0", "0.1.0-alpha.10") || newer("0.1.0-alpha.10", "0.1.0") {
		t.Fatal("ordering")
	}
	if _, err := selectRelease(list[:2], false); err == nil {
		t.Fatal("stable accepted prerelease")
	}
	if asset(xray, "amd64") != "Xray-linux-64.zip" || asset(xray, "arm64") != "Xray-linux-arm64-v8a.zip" || asset(self, "amd64") != "rillgate-linux-amd64" || asset(self, "arm64") != "rillgate-linux-arm64" {
		t.Fatal("asset")
	}
}

func TestPolicy(t *testing.T) {
	if p := (profile.Policy{}).Defaults(); p.Mode != "check" || p.Interval != "24h" {
		t.Fatal(p)
	}
	for _, bad := range []profile.Updates{{Notify: "relative"}, {Xray: profile.Policy{Mode: "enabled"}}, {Rillgate: profile.Policy{Interval: "0h"}}, {Xray: profile.Policy{Interval: "invalid"}}} {
		if bad.Validate() == nil {
			t.Fatal(bad)
		}
	}
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func stub(t *testing.T, fn func(string) []byte) {
	old := github.Transport
	t.Cleanup(func() { github.Transport = old })
	github.Transport = transport(func(r *http.Request) (*http.Response, error) {
		b := fn(r.URL.String())
		code := 200
		if b == nil {
			code = 503
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(bytes.NewReader(b))}, nil
	})
}
func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
}
func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
func fake(t *testing.T) updater {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	write(t, filepath.Join(dir, "xray"), "#!/bin/sh\necho Xray 26.11.9\n")
	write(t, filepath.Join(dir, "systemctl"), `#!/bin/sh
case "$2" in
rillgate-xray.service) printf 'LoadState=loaded\nActiveState=inactive\n';;
-p) echo inactive;;
*) exit 1;;
esac
`)
	c := profile.Config{Host: "192.0.2.1", Listen: "127.0.0.1", Port: 14443, SubPort: 18443, API: 10085, Timezone: "UTC"}
	return updater{control.Manager{State: dir, Config: c, Runtime: core.System{Binary: filepath.Join(dir, "xray")}}, filepath.Join(dir, "node.json"), filepath.Join(dir, "rillgate"), "0.1.0-alpha.5", new(bytes.Buffer)}
}

func TestIndependentSchedulesAndNotification(t *testing.T) {
	u := fake(t)
	dir := u.m.State
	notify := filepath.Join(dir, "callback")
	write(t, notify, "#!/bin/sh\necho \"$@\" >> \"$0.events\"\n")
	u.m.Config.Updates = profile.Updates{Notify: notify, Rillgate: profile.Policy{Interval: "168h"}}
	count := map[string]int{}
	stub(t, func(url string) []byte {
		switch url {
		case "https://api.github.com/repos/XTLS/Xray-core/releases/latest":
			count[xray]++
			return []byte(`{"tag_name":"v26.12.31"}`)
		case "https://api.github.com/repos/CHENMWawa/rillgate/releases?per_page=30":
			count[self]++
			return []byte(`[{"tag_name":"v0.1.0-alpha.6","prerelease":true}]`)
		default:
			t.Fatal(url)
			return nil
		}
	})
	for range 2 {
		if err := u.run("update run"); err != nil {
			t.Fatal(err)
		}
	}
	if err := u.status(); err != nil || !strings.Contains(u.out.(*bytes.Buffer).String(), "update available") {
		t.Fatal(err)
	}
	if count[xray] != 1 || count[self] != 1 {
		t.Fatal(count)
	}
	r, err := u.load()
	if err != nil {
		t.Fatal(err)
	}
	for c, v := range r {
		v.Scheduled = v.Scheduled.Add(-25 * time.Hour)
		r[c] = v
	}
	b, _ := json.Marshal(r)
	write(t, u.cache(), string(b))
	if err = u.run("update run"); err != nil || count[xray] != 2 || count[self] != 1 {
		t.Fatal(err, count)
	}
	if err = u.run("update check"); err != nil || count[xray] != 3 || count[self] != 2 {
		t.Fatal(err, count)
	}
	if got := read(t, notify+".events"); got != "available xray 26.11.9 26.12.31\navailable rillgate 0.1.0-alpha.5 0.1.0-alpha.6\n" {
		t.Fatal(got)
	}
	if _, err = os.Stat(filepath.Join(dir, "private", "users.sqlite")); !os.IsNotExist(err) {
		t.Fatal("check touched DB")
	}
}

func TestCheckFailureAndOff(t *testing.T) {
	u := fake(t)
	u.m.Config.Updates.Xray.Mode = "off"
	u.m.Config.Updates.Rillgate.Mode = "off"
	calls := 0
	stub(t, func(url string) []byte {
		calls++
		if strings.Contains(url, "XTLS") {
			return nil
		}
		return []byte(`[{"tag_name":"v0.1.0"}]`)
	})
	if err := u.run("update run"); err != nil || calls != 0 {
		t.Fatal(err, calls)
	}
	if err := u.run("update check"); err == nil || calls != 2 {
		t.Fatal(err, calls)
	}
	r, err := u.load()
	if err != nil || r[xray].Failure != "check failed" || r[self].Latest != "0.1.0" {
		t.Fatal(err, r)
	}
}

func mockRelease(t *testing.T, c, v string, b []byte, bad bool) {
	name := asset(c, runtime.GOARCH)
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(b))
	if bad {
		digest = "sha256:" + strings.Repeat("0", 64)
	}
	meta := fmt.Sprintf(`{"tag_name":"v%s","assets":[{"name":"%s","digest":"%s"}]}`, v, name, digest)
	stub(t, func(url string) []byte {
		if strings.HasPrefix(url, "https://api.github.com/") {
			if c == self {
				return []byte("[" + meta + "]")
			}
			return []byte(meta)
		}
		if !strings.HasSuffix(url, "/v"+v+"/"+name) {
			t.Fatal(url)
		}
		return b
	})
}
func archive(t *testing.T, script string) []byte {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	f, err := z.Create("xray")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.WriteString(f, script); err != nil {
		t.Fatal(err)
	}
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestAutoAndRollback(t *testing.T) {
	u := fake(t)
	u.m.Config.Updates.Xray.Mode = "auto"
	u.m.Config.Updates.Rillgate.Mode = "off"
	mockRelease(t, xray, "26.12.31", archive(t, "#!/bin/sh\necho Xray 26.12.31\n"), false)
	if err := u.m.Apply(func(d *store.DB, now time.Time) error { return d.Add("test", 123, now) }); err != nil {
		t.Fatal(err)
	}
	corePath := filepath.Join(u.m.State, "core", "config.json")
	feedPath := filepath.Join(u.m.State, "feed", "feed.json")
	before, sub := read(t, corePath), read(t, feedPath)
	if err := u.run("update run"); err != nil {
		t.Fatal(err)
	}
	if read(t, corePath) != strings.Replace(before, `"finalRules"`, `"firewall"`, 1) {
		t.Fatal("rules changed")
	}
	if err := u.run("rollback xray"); err != nil {
		t.Fatal(err)
	}
	if read(t, corePath) != before || read(t, feedPath) != sub {
		t.Fatal("state changed")
	}
}

func TestRejectedUpdate(t *testing.T) {
	for _, tc := range []string{"digest", "archive", "version", "config"} {
		t.Run(tc, func(t *testing.T) {
			u := fake(t)
			notify := filepath.Join(u.m.State, "callback")
			write(t, notify, "#!/bin/sh\necho \"$@\" > \"$0.event\"\n")
			u.m.Config.Updates = profile.Updates{Notify: notify, Xray: profile.Policy{Mode: "auto"}, Rillgate: profile.Policy{Mode: "off"}}
			script := "#!/bin/sh\necho Xray 26.12.31\n"
			if tc == "version" {
				script = "#!/bin/sh\necho Xray 26.12.30\n"
			}
			if tc == "config" {
				script += "test \"$1\" = version\n"
			}
			b := archive(t, script)
			if tc == "archive" {
				b = []byte("not zip")
			}
			mockRelease(t, xray, "26.12.31", b, tc == "digest")
			before := read(t, u.binary(xray))
			if err := u.run("update run"); err == nil {
				t.Fatal("accepted")
			}
			if read(t, u.binary(xray)) != before || read(t, notify+".event") != "failed xray 26.11.9 26.12.31\n" {
				t.Fatal("replacement or callback")
			}
		})
	}
}

func TestFailedRestartRestoresBinary(t *testing.T) {
	dir := t.TempDir()
	path, next, prev := filepath.Join(dir, "active"), filepath.Join(dir, "next"), filepath.Join(dir, "prev")
	write(t, path, "stable")
	write(t, next, "broken")
	write(t, prev, "prior")
	calls := 0
	err := swap(path, next, prev, func() error {
		calls++
		if read(t, path) == "broken" {
			return errors.New("unhealthy")
		}
		return nil
	})
	if err == nil || calls != 2 || read(t, path) != "stable" || read(t, prev) != "prior" {
		t.Fatal(err, calls)
	}
}

// Exercise the real SQLite preview path with a stand-in for a compatible
// candidate. The helper runs in a child process, never against the live DB.
func TestPreviewProcess(t *testing.T) {
	dir := os.Getenv("RG_TEST_PREVIEW")
	if dir == "" {
		return
	}
	var cfg profile.Config
	if err := json.Unmarshal([]byte(read(t, filepath.Join(dir, "node.json"))), &cfg); err != nil {
		t.Fatal(err)
	}
	m := control.Manager{Config: cfg, State: os.Getenv("RG_TEST_STATE"), Xray: filepath.Join(dir, "xray")}
	if err := m.Apply(nil); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("RG_TEST_BREAK") != "" {
		write(t, filepath.Join(m.State, "feed", "feed.json"), "{}")
	}
}

func TestSelfPreviewInstallRollback(t *testing.T) {
	u := fake(t)
	dir := u.m.State
	t.Setenv("RG_TEST_PREVIEW", dir)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("RG_TEST_BIN", exe)
	script := `#!/bin/sh
if [ "$1" = version ];then echo rillgate 0.1.0-alpha.5;exit;fi
[ "$1" = -offline ] && [ "$2" = -state ] || exit 1
export RG_TEST_STATE="$3"
exec "$RG_TEST_BIN" -test.run '^TestPreviewProcess$'
`
	write(t, u.program, script)
	cfg, err := json.Marshal(u.m.Config)
	if err != nil {
		t.Fatal(err)
	}
	write(t, u.config, string(cfg))
	if err = u.m.Apply(func(d *store.DB, now time.Time) error { return d.Add("demo", 0, now) }); err != nil {
		t.Fatal(err)
	}
	mockRelease(t, self, "0.1.0-alpha.6", []byte(strings.ReplaceAll(script, "alpha.5", "alpha.6")), false)
	t.Setenv("RG_TEST_BREAK", "1")
	if err = u.run("update self"); err == nil || !strings.Contains(err.Error(), "publication changes") || read(t, u.program) != script {
		t.Fatal("incompatible preview", err)
	}
	t.Setenv("RG_TEST_BREAK", "")
	if err = u.run("update self"); err != nil {
		t.Fatal(err)
	}
	if v, err := core.Version(u.program, "rillgate"); err != nil || v != "0.1.0-alpha.6" {
		t.Fatal(v, err)
	}
	u.version = "0.1.0-alpha.6"
	if err = u.run("rollback self"); err != nil || read(t, u.program) != script {
		t.Fatal(err)
	}
}
