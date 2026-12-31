package update

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"rillgate/internal/control"
	"rillgate/internal/core"
	"rillgate/internal/store"
)

const feed = "rillgate-feed.service"

func systemctl(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, "systemctl", args...).Output()
	if err != nil {
		return "", fmt.Errorf("systemctl %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(b)), nil
}

func running(unit string) (bool, error) {
	s, err := systemctl("show", "-p", "ActiveState", "--value", unit)
	if err != nil {
		return false, err
	}
	switch s {
	case "active":
		return true, nil
	case "inactive":
		return false, nil
	}
	return false, fmt.Errorf("%s is %s", unit, s)
}

func (u updater) restartFeed() error {
	if _, err := systemctl("restart", feed); err != nil {
		return err
	}
	c := u.m.Config
	addr := net.JoinHostPort(c.FeedIP(), strconv.Itoa(c.SubPort))
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if conn, err := net.DialTimeout("tcp", addr, 300*time.Millisecond); err == nil {
			conn.Close()
			if live, err := running(feed); err == nil && live {
				return nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("subscription service not ready")
}

// A self-update may replace the executable, not migrate the live database.
// Exercise the candidate on a consistent SQLite copy and compare the outputs.
func (u updater) previewSelf(dir string, db *store.DB) error {
	state := filepath.Join(dir, "preview")
	private := filepath.Join(state, "private")
	if err := os.MkdirAll(private, 0700); err != nil {
		return err
	}
	// Use the same local IPv6 snapshot for the offline candidate.
	if err := u.m.CopyIPv6(state); err != nil {
		return err
	}
	path := filepath.Join(private, "users.sqlite")
	if _, err := db.Exec("VACUUM INTO ?", path); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(dir, "next"), "-offline", "-state", state, "-config", u.config, "-tls-dir", u.m.TLS, "-xray", u.binary(xray), "sync")
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("candidate offline sync: %w", err)
	}
	preview, err := store.Open(path)
	if err != nil {
		return err
	}
	defer preview.Close()
	var a, b string
	const schema = "SELECT group_concat(sql,';' ORDER BY name) FROM sqlite_schema WHERE sql IS NOT NULL"
	if err = db.QueryRow(schema).Scan(&a); err != nil {
		return err
	}
	if err = preview.QueryRow(schema).Scan(&b); err != nil {
		return err
	}
	oldUsers, err := db.List()
	if err != nil {
		return err
	}
	newUsers, err := preview.List()
	if err != nil {
		return err
	}
	if a != b || !reflect.DeepEqual(oldUsers, newUsers) {
		return errors.New("database migration requires manual deployment")
	}
	for _, file := range []string{"core/config.json", "feed/feed.json"} {
		old, err := os.ReadFile(filepath.Join(u.m.State, file))
		if err != nil {
			return err
		}
		next, err := os.ReadFile(filepath.Join(state, file))
		if err != nil {
			return err
		}
		if !bytes.Equal(old, next) {
			return errors.New("publication changes require manual deployment")
		}
	}
	return nil
}

func (u updater) install(c, current string, rel release) (string, error) {
	path := u.binary(c)
	name, unit := "Xray", core.Unit
	if c == self {
		name, unit = "rillgate", feed
	}
	dir, err := os.MkdirTemp(filepath.Dir(path), ".rillgate-*")
	if err != nil {
		return "", err
	}
	defer func() {
		if _, e := os.Stat(filepath.Join(dir, "old")); os.IsNotExist(e) {
			os.RemoveAll(dir)
		}
	}()
	next := filepath.Join(dir, "next")
	previous := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".previous")
	if rel.Tag == "" {
		err = os.Link(previous, next)
	} else {
		err = download(dir, c, rel)
	}
	if err != nil {
		return "", err
	}
	target, err := core.Version(next, name)
	if err != nil {
		return "", err
	}
	if rel.Tag != "" && target != rel.version() {
		return "", errors.New("binary version does not match release")
	}
	err = u.m.Maintain(nil, func(active control.Manager, db *store.DB, users []store.User) error {
		u.m = active
		if v, e := core.Version(path, name); e != nil || v != current {
			return errors.New("installed version changed; retry")
		}
		live, err := running(unit)
		if err != nil {
			return err
		}
		if c == self {
			if err = u.previewSelf(dir, db); err != nil {
				return err
			}
		} else {
			conf, e := core.Render(u.m.Config, users, u.m.TLS, target)
			if e != nil {
				return e
			}
			test := filepath.Join(dir, "test.json")
			if err = os.WriteFile(test, conf, 0600); err != nil {
				return err
			}
			if err = (core.System{Binary: next}).Check(test); err != nil {
				return err
			}
		}
		return swap(path, next, previous, func() error {
			if c == xray {
				return u.m.Reload(users, live)
			}
			if live {
				return u.restartFeed()
			}
			return nil
		})
	})
	return target, err
}

// Keep the previous inode on the same filesystem. An unhealthy replacement
// must not consume the existing rollback slot or revert identity changes.
func swap(path, next, previous string, reload func() error) error {
	old := filepath.Join(filepath.Dir(next), "old")
	if err := os.Link(path, old); err != nil {
		return err
	}
	if err := os.Rename(next, path); err != nil {
		os.Remove(old)
		return err
	}
	err := reload()
	if err == nil {
		err = os.Rename(old, previous)
	}
	if err == nil {
		return nil
	}
	if restore := os.Rename(old, path); restore != nil {
		return errors.Join(err, fmt.Errorf("restore binary from %s: %w", old, restore))
	}
	if restore := reload(); restore != nil {
		return errors.Join(err, fmt.Errorf("restart previous binary: %w", restore))
	}
	return fmt.Errorf("previous version restored: %w", err)
}
