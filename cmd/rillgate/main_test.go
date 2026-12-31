package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLI(t *testing.T) {
	dir := t.TempDir()
	base := []string{"-offline", "-state", dir, "-config", filepath.Join("..", "..", "deploy", "config.example.json")}
	call := func(ok bool, args ...string) string {
		t.Helper()
		var b bytes.Buffer
		err := run(append(base, args...), &b)
		if (err == nil) != ok {
			t.Fatalf("%s: %v", args[0], err)
		}
		return b.String()
	}
	call(false, "user", "add", "first", "-1")
	call(true, "user", "add", "first", "1024")
	l := call(true, "link", "first", "sub")
	if !strings.HasPrefix(l, "https://192.0.2.1:18443/sub/") {
		t.Fatal("url")
	}
	call(true, "user", "disable", "first")
	if call(true, "link", "first", "sub") != l {
		t.Fatal("disabled link changed")
	}
	call(true, "user", "enable", "first")
	call(true, "user", "rotate", "first")
	if call(true, "link", "first", "sub") == l {
		t.Fatal("rotation")
	}
	if !strings.Contains(call(true, "user", "list"), "1024") {
		t.Fatal("usage")
	}
	call(true, "user", "delete", "first")
	call(false, "link", "first", "sub")
	call(false, "user", "delete", "first")
	call(true, "user", "add", "王.先生@example.org")
	if !strings.Contains(call(true, "link", "王.先生@example.org"), "/mihomo/") {
		t.Fatal("default format")
	}
	call(true, "user", "quota", "王.先生@example.org", "20GiB")
	base[4] = filepath.Join(dir, "missing.json")
	if !strings.Contains(call(true, "user", "list"), "21474836480") {
		t.Fatal("list without config")
	}

}

func TestLimit(t *testing.T) {
	for s, want := range map[string]int64{"0": 0, "1B": 1, "1024": 1024, "30gb": 30000000000, "2GiB": 2147483648, "4TiB": 4 << 40, "9223372036854775807": 9223372036854775807} {
		if got, e := parseLimit(s); e != nil || got != want {
			t.Errorf("%q: %d %v", s, got, e)
		}
	}
	for _, s := range []string{"-1", "KiB", "1.5GB", "9223372036854775808", "9999999999999999MiB", "10blocks", ""} {
		if _, e := parseLimit(s); e == nil {
			t.Errorf("accepted %q", s)
		}
	}
}

func TestQuietCommands(t *testing.T) {
	dir := t.TempDir()
	base := []string{"-offline", "-state", dir, "-config", filepath.Join("..", "..", "deploy", "config.example.json")}
	for _, args := range [][]string{{"user", "add", "demo"}, {"sync"}, {"user", "enable", "demo"}} {
		var b bytes.Buffer
		if err := run(append(base, args...), &b); err != nil || b.Len() != 0 {
			t.Fatal(args, err)
		}
	}
	var b bytes.Buffer
	if err := run([]string{"version"}, &b); err != nil || b.String() != "rillgate "+version+"\n" {
		t.Fatal(err)
	}
	for _, cmd := range []string{"check", "run", "xray", "all", "self"} {
		if run(append(base, "update", cmd), &b) == nil {
			t.Fatal("offline update")
		}
	}
}
