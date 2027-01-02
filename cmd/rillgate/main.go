// Command rillgate manages one local Debian node. It has no network admin API.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"rillgate/internal/control"
	"rillgate/internal/core"
	"rillgate/internal/profile"
	"rillgate/internal/store"
	"rillgate/internal/update"
)

const version = "0.1.0-alpha.7"
const usage = `Rillgate — single-node Xray management
Usage: rillgate [options] COMMAND
  version
  status                         services and cached updates
  update status                  local versions and last checks
  update check                   refresh both versions from GitHub
  update xray|self|all           install newer releases
  update run                     run scheduled policies if due
  rollback xray|self             restore previous binary
  sync                           sample counters and reconcile outputs
  user list                      show last saved usage (bytes)
  user add NAME [LIMIT]          default 0 = unlimited
  user quota NAME LIMIT          bytes or integer units, e.g. 20GB, 20GiB
  user enable|disable|delete NAME
  user rotate|rotate-id|rotate-token NAME
  link NAME [mihomo|sub]         print secret URL (default: mihomo)
  serve                          serve the read-only subscription snapshot
Options:`

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "rillgate:", err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("rillgate", flag.ContinueOnError)
	fs.SetOutput(out)
	config := fs.String("config", "/etc/rillgate/config.json", "node configuration")
	state := fs.String("state", "/var/lib/rillgate", "state root")
	tlsDir := fs.String("tls-dir", "/etc/rillgate/tls", "fullchain.pem and privkey.pem directory")
	binary := fs.String("xray", "/usr/local/bin/xray", "Xray executable")
	offline := fs.Bool("offline", false, "render only, without a live Xray (staging only)")
	fs.Usage = func() { fmt.Fprintln(out, usage); fs.PrintDefaults() }
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return err
	}
	a := fs.Args()
	if len(a) == 0 {
		fs.Usage()
		return nil
	}
	if len(a) == 1 && a[0] == "version" {
		fmt.Fprintln(out, "rillgate", version)
		return nil
	}
	if len(a) == 2 && a[0] == "user" && a[1] == "list" {
		return report(*state, profile.Config{}, a, out)
	}
	if len(a) == 2 && a[0] == "link" {
		a = append(a, "mihomo")
	}
	f, err := os.Open(*config)
	if err != nil {
		return err
	}
	defer f.Close()
	var cfg profile.Config
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if err = dec.Decode(&cfg); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF {
		return errors.New("unexpected data after config")
	}
	if err = cfg.Validate(); err != nil {
		return err
	}
	dir, err := filepath.Abs(*tlsDir)
	if err != nil {
		return err
	}
	if len(a) == 1 && a[0] == "serve" {
		return profile.Serve(cfg, *state, filepath.Join(dir, "fullchain.pem"), filepath.Join(dir, "privkey.pem"))
	}
	m := control.Manager{State: *state, TLS: dir, Config: cfg}
	if !*offline {
		m.Runtime = core.System{Binary: *binary, Port: cfg.API}
	} else {
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "xray" {
				m.Xray = *binary
			}
		})
	}
	if a[0] == "status" || a[0] == "update" || a[0] == "rollback" {
		if *offline {
			return errors.New("updates and status require online mode")
		}
		if len(a) == 1 && a[0] == "status" {
			m.IPv6Status(out)
		}
		return update.Run(m, *config, version, a, out)
	}
	switch {
	case len(a) == 1 && a[0] == "sync":
		return m.Apply(nil)
	case len(a) == 3 && a[0] == "link" && (a[2] == "mihomo" || a[2] == "sub"):
		return report(*state, cfg, a, out)
	case len(a) >= 3 && a[0] == "user":
		op, name := a[1], a[2]
		var limit int64
		switch op {
		case "add", "quota":
			if len(a) == 3 && op == "add" {
				break
			}
			if len(a) != 4 {
				return errors.New("expected user name and monthly limit")
			}
			limit, err = parseLimit(a[3])
			if err != nil {
				return err
			}
		case "enable", "disable", "rotate", "rotate-id", "rotate-token", "delete":
			if len(a) != 3 {
				return errors.New("expected one user name")
			}
		default:
			return errors.New("unknown user operation; see -h")
		}
		return m.Apply(func(db *store.DB, now time.Time) error {
			if op == "add" {
				return db.Add(name, limit, now)
			}
			return db.Change(name, op, limit)
		})
	default:
		return errors.New("invalid command; see -h")
	}
}

func report(state string, c profile.Config, args []string, out io.Writer) error {
	path := filepath.Join(state, "private", "users.sqlite")
	if _, err := os.Stat(path); err != nil {
		return err
	}
	db, err := store.Open(path)
	if err != nil {
		return err
	}
	defer db.Close()
	users, err := db.List()
	if err != nil {
		return err
	}
	if args[0] == "link" {
		for _, u := range users {
			if u.Name == args[1] {
				_, err = fmt.Fprintln(out, c.Link(u, args[2]))
				return err
			}
		}
		return errors.New("unknown user")
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tSTATUS\tUP\tDOWN\tLIMIT")
	for _, u := range users {
		fmt.Fprintf(w, "%s\t%s\t%d\t%d\t%d\n", u.Name, u.Status(), u.Up, u.Down, u.Quota)
	}
	return w.Flush()
}

func parseLimit(raw string) (int64, error) {
	const invalid = "expected non-negative integer bytes or a size such as 10GB or 10GiB"
	i := 0
	for i < len(raw) && raw[i] >= '0' && raw[i] <= '9' {
		i++
	}
	n, err := strconv.ParseInt(raw[:i], 10, 64)
	scale := map[string]int64{"": 1, "B": 1, "KB": 1e3, "MB": 1e6, "GB": 1e9, "TB": 1e12, "KIB": 1 << 10, "MIB": 1 << 20, "GIB": 1 << 30, "TIB": 1 << 40}[strings.ToUpper(raw[i:])]
	if err != nil || scale == 0 || n > math.MaxInt64/scale {
		return 0, errors.New(invalid)
	}
	return n * scale, nil
}
