// Package control reconciles a local SQLite store with two read-only consumers.
package control

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"rillgate/internal/core"
	"rillgate/internal/profile"
	"rillgate/internal/store"
)

type Runtime interface {
	Read() (string, map[string]store.Bytes, error)
	Check(string) error
	Restart() error
}

type Manager struct {
	State, TLS string
	Config     profile.Config
	Runtime    Runtime // nil for explicit offline rendering only
}

type Change func(*store.DB, time.Time) error

// Apply serializes sampling and edits, including publication. Consumers only
// ever open files that have already been written and closed in full.
func (m Manager) Apply(change Change) error {
	private := filepath.Join(m.State, "private")
	if err := os.MkdirAll(private, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(private, "lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	db, err := store.Open(filepath.Join(private, "users.sqlite"))
	if err != nil {
		return err
	}
	defer db.Close()
	var failed bool
	var epoch string
	var counts map[string]store.Bytes
	if m.Runtime != nil {
		epoch, counts, err = m.Runtime.Read()
		failed = errors.Is(err, core.ErrFailed)
		if err != nil && !failed {
			return fmt.Errorf("sample before change: %w", err)
		}
	}
	loc, err := time.LoadLocation(m.Config.Timezone)
	if err != nil {
		return err
	}
	now := time.Now().In(loc)
	if err = db.Sample(now, epoch, counts); err != nil {
		return err
	}
	// A rejected edit must not suppress a quota transition just sampled.
	var editErr error
	if change != nil {
		editErr = change(db, now)
	}
	users, err := db.List()
	if err != nil {
		return err
	}
	if err = m.publish(users, epoch != "", failed); err != nil {
		return errors.Join(editErr, fmt.Errorf("state saved but not fully applied; fix and run sync: %w", err))
	}
	return editErr
}

// Withdraw obsolete credentials before testing or restarting the core. New
// credentials are only published after reconciliation. A broken feed must
// not prevent Xray from enforcing revocations, or vice versa.
func (m Manager) publish(users []store.User, live, failed bool) error {
	path := filepath.Join(m.State, "feed", "feed.json")
	next := profile.Publish(m.Config, users)
	withdrawErr := withdraw(path, next)
	if err := m.applyCore(users, live, failed); err != nil {
		return errors.Join(err, withdrawErr)
	}
	return publishFeed(path, next)
}

func withdraw(path string, next profile.Feed) error {
	old, err := read(path)
	if err != nil {
		return err
	}
	if old == nil {
		return nil
	}
	var current profile.Feed
	if err = json.Unmarshal(old, &current); err != nil {
		return replace(path, []byte("{}"), 0640, nil)
	}
	changed := false
	for token, entry := range current {
		if e, ok := next[token]; !ok || entry.Raw != e.Raw {
			delete(current, token)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return publishFeed(path, current)
}

func publishFeed(path string, entries profile.Feed) error {
	data, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	old, err := read(path)
	if err != nil {
		return err
	}
	if bytes.Equal(data, old) {
		return nil
	}
	return replace(path, data, 0640, nil)
}

func (m Manager) applyCore(users []store.User, live, failed bool) error {
	conf, err := core.Render(m.Config, users, m.TLS)
	if err != nil {
		return err
	}
	path := filepath.Join(m.State, "core", "config.json")
	marker := filepath.Join(m.State, "private", "applied")
	sum := fmt.Sprintf("%x", sha256.Sum256(conf))
	previous, err := read(marker)
	if err != nil {
		return err
	}
	old, err := read(path)
	if err != nil {
		return err
	}
	different := !bytes.Equal(old, conf)
	pending := sum != string(previous)
	if different || (m.Runtime != nil && (pending || failed)) {
		var check func(string) error
		if m.Runtime != nil {
			check = m.Runtime.Check
		}
		if err = replace(path, conf, 0640, check); err != nil {
			return err
		}
	}
	if m.Runtime == nil {
		return nil
	}
	// Inactive means deliberately stopped or not installed yet. A failed
	// service, unlike an inactive one, needs recovery even with no config diff.
	if failed || (live && (different || pending)) {
		if !pending {
			if err = replace(marker, nil, 0600, nil); err != nil {
				return err
			}
			pending = true
		}
		if err = m.Runtime.Restart(); err != nil {
			return err
		}
	}
	if pending {
		return replace(marker, []byte(sum), 0600, nil)
	}
	return nil
}

func read(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return b, err
}

func replace(path string, b []byte, mode os.FileMode, check func(string) error) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0750); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".staging-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if check != nil {
		if err = check(f.Name()); err != nil {
			return err
		}
	}
	return os.Rename(f.Name(), path)
}
