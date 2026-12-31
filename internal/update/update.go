package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"rillgate/internal/control"
	"rillgate/internal/core"
	"rillgate/internal/profile"
)

type record struct {
	Checked   time.Time `json:"checked"`
	Scheduled time.Time `json:"scheduled"`
	Latest    string    `json:"latest,omitempty"`
	Notified  string    `json:"notified,omitempty"`
	Failure   string    `json:"failure,omitempty"`
}

type updater struct {
	m                        control.Manager
	config, program, version string
	out                      io.Writer
}

func Run(m control.Manager, config, version string, args []string, out io.Writer) error {
	u := updater{m, config, "/usr/local/bin/rillgate", version, out}
	cmd := strings.Join(args, " ")
	if len(args) == 1 && cmd == "status" {
		for _, unit := range []string{core.Unit, feed, "rillgate-sync.timer", "rillgate-update.timer"} {
			s, err := systemctl("show", "-p", "ActiveState", "--value", unit)
			if err != nil {
				s = "unknown"
			}
			fmt.Fprintln(out, unit, s)
		}
		return u.status()
	}
	if len(args) != 2 {
		return errors.New("invalid update command; see -h")
	}
	switch cmd {
	case "update status":
		return u.status()
	case "update check", "update run", "update all", "update xray", "update self", "rollback xray", "rollback self":
		return control.WithLock(filepath.Join(m.State, "private", "update.lock"), func() error { return u.run(cmd) })
	}
	return errors.New("invalid update command; see -h")
}

func (u updater) policy(c string) profile.Policy {
	if c == xray {
		return u.m.Config.Updates.Xray.Defaults()
	}
	return u.m.Config.Updates.Rillgate.Defaults()
}

func (u updater) binary(c string) string {
	if c == xray {
		return u.m.Runtime.(core.System).Binary
	}
	return u.program
}

func (u updater) current(c string) (string, error) {
	if c == self {
		return u.version, nil
	}
	return core.Version(u.binary(c), "Xray")
}

func (u updater) cache() string { return filepath.Join(u.m.State, "private", "updates.json") }

func (u updater) load() (map[string]record, error) {
	records := map[string]record{}
	b, err := os.ReadFile(u.cache())
	if errors.Is(err, os.ErrNotExist) {
		return records, nil
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(b, &records); err != nil || records == nil {
		return nil, errors.New("invalid update cache")
	}
	return records, nil
}

func (u updater) status() error {
	records, err := u.load()
	if err != nil {
		return err
	}
	for _, c := range []string{xray, self} {
		r := records[c]
		p := u.policy(c)
		v, e := u.current(c)
		if e != nil {
			v = "unknown"
			err = errors.Join(err, e)
		}
		fmt.Fprintf(u.out, "%s %s  %s %s", c, v, p.Mode, p.Interval)
		if r.Latest != "" {
			fmt.Fprintf(u.out, "  latest %s", r.Latest)
			if e == nil && newer(r.Latest, v) {
				fmt.Fprint(u.out, " (update available)")
			}
		}
		if r.Checked.IsZero() {
			fmt.Fprint(u.out, "  not checked")
		} else {
			fmt.Fprint(u.out, "  checked ", r.Checked.Format(time.RFC3339))
		}
		if r.Failure != "" {
			fmt.Fprint(u.out, "  ", r.Failure)
		}
		fmt.Fprintln(u.out)
	}
	return err
}

func (u updater) run(cmd string) error {
	records, err := u.load()
	if err != nil {
		return err
	}
	for _, c := range []string{xray, self} {
		if strings.HasSuffix(cmd, " xray") && c != xray || strings.HasSuffix(cmd, " self") && c != self {
			continue
		}
		p := u.policy(c)
		r := records[c]
		now := time.Now().UTC()
		if cmd == "update run" {
			interval, _ := time.ParseDuration(p.Interval)
			if p.Mode == "off" || now.Before(r.Scheduled.Add(interval)) {
				continue
			}
			r.Scheduled = now
		}
		if e := u.one(cmd, c, p, &r); e != nil {
			err = errors.Join(err, fmt.Errorf("%s: %w", c, e))
		}
		records[c] = r
		b, e := json.Marshal(records)
		if e != nil {
			return e
		}
		if e = control.Replace(u.cache(), b, 0600, nil); e != nil {
			return errors.Join(err, e)
		}
	}
	if cmd == "update check" {
		err = errors.Join(err, u.status())
	}
	return err
}

func (u updater) one(cmd, c string, p profile.Policy, r *record) error {
	current, err := u.current(c)
	if err != nil {
		r.Failure = "local version failed"
		return err
	}
	if strings.HasPrefix(cmd, "rollback ") {
		target, e := u.install(c, current, release{})
		if e != nil {
			return e
		}
		r.Failure = ""
		fmt.Fprintln(u.out, c, current, "->", target)
		return nil
	}
	rel, err := latest(c, current)
	if err != nil {
		r.Failure = "check failed"
		return err
	}
	r.Checked = time.Now().UTC()
	r.Latest = rel.version()
	if r.Failure != "install failed" || !newer(r.Latest, current) {
		r.Failure = ""
	}
	if !newer(r.Latest, current) {
		r.Notified = ""
		return nil
	}
	if cmd == "update check" || cmd == "update run" && p.Mode == "check" {
		if r.Notified != r.Latest && u.m.Config.Updates.Notify != "" {
			if err = u.notify("available", c, current, r.Latest); err != nil {
				r.Failure = "notification failed"
				return err
			}
			r.Notified = r.Latest
		}
		return nil
	}
	if _, err = u.install(c, current, rel); err != nil {
		r.Failure = "install failed"
		if cmd == "update run" {
			err = errors.Join(err, u.notify("failed", c, current, r.Latest))
		}
		return err
	}
	r.Notified = ""
	r.Failure = ""
	fmt.Fprintln(u.out, c, current, "->", r.Latest)
	return nil
}

func (u updater) notify(event, c, old, next string) error {
	path := u.m.Config.Updates.Notify
	if path == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, event, c, old, next)
	cmd.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("notify_command: %w", err)
	}
	return nil
}
