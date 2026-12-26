// Package store owns user state and the non-destructive Xray counter cursor.
package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

type DB struct{ *sql.DB }
type Bytes struct{ Up, Down int64 }
type User struct {
	Name, ID, Token string
	Enabled         bool
	Quota           int64
	Bytes
}

func (u User) Status() string {
	if !u.Enabled {
		return "disabled"
	}
	if u.Quota > 0 && u.Up >= u.Quota-u.Down {
		return "exhausted"
	}
	return "active"
}

func Open(path string) (*DB, error) {
	// SQLite otherwise creates a world-readable database under umask 022.
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(absolute, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	err = file.Chmod(0600)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	uri := url.URL{Scheme: "file", Path: absolute}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`PRAGMA busy_timeout=5000;
 CREATE TABLE IF NOT EXISTS users(
 name TEXT PRIMARY KEY, uuid TEXT NOT NULL UNIQUE, token TEXT NOT NULL UNIQUE,
 enabled INTEGER NOT NULL DEFAULT 1, quota INTEGER NOT NULL CHECK(quota>=0),
 month TEXT NOT NULL, up INTEGER NOT NULL DEFAULT 0, down INTEGER NOT NULL DEFAULT 0,
 epoch TEXT NOT NULL DEFAULT '', last_up INTEGER NOT NULL DEFAULT 0, last_down INTEGER NOT NULL DEFAULT 0);`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &DB{db}, nil
}

// Xray indexes VLESS emails by strings.ToLower, but exports the original
// spelling in stats. Validate under the management lock before insertion.
func (d *DB) checkName(name string) error {
	if name == "" || name == "." || name == ".." || !utf8.ValidString(name) || strings.ContainsAny(name, `/\>`) || strings.IndexFunc(name, func(r rune) bool { return !unicode.IsPrint(r) || unicode.IsSpace(r) }) >= 0 {
		return errors.New("invalid user name: use printable characters without whitespace, slashes or '>'")
	}
	rows, err := d.Query(`SELECT name FROM users`)
	if err != nil {
		return err
	}
	defer rows.Close()
	key := strings.ToLower(name)
	for rows.Next() {
		var existing string
		if err = rows.Scan(&existing); err != nil {
			return err
		}
		if strings.ToLower(existing) == key {
			return fmt.Errorf("name conflicts with %q in Xray", existing)
		}
	}
	return rows.Err()
}

func token() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func (d *DB) Add(name string, quota int64, now time.Time) error {
	if err := d.checkName(name); err != nil {
		return err
	}
	_, err := d.Exec(`INSERT INTO users(name,uuid,token,quota,month) VALUES(?,?,?,?,?)`, name, uuid.NewString(), token(), quota, now.Format("2006-01"))
	return err
}

func (d *DB) Change(name, op string, quota int64) error {
	var r sql.Result
	var err error
	switch op {
	case "enable", "disable":
		r, err = d.Exec(`UPDATE users SET enabled=? WHERE name=?`, op == "enable", name)
	case "quota":
		r, err = d.Exec(`UPDATE users SET quota=? WHERE name=?`, quota, name)
	case "rotate-token":
		r, err = d.Exec(`UPDATE users SET token=? WHERE name=?`, token(), name)
	case "rotate-id":
		r, err = d.Exec(`UPDATE users SET uuid=? WHERE name=?`, uuid.NewString(), name)
	case "rotate":
		r, err = d.Exec(`UPDATE users SET uuid=?, token=? WHERE name=?`, uuid.NewString(), token(), name)
	case "delete":
		r, err = d.Exec(`DELETE FROM users WHERE name=?`, name)
	default:
		return errors.New("unknown operation")
	}
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("unknown user: %q", name)
	}
	return nil
}

func (d *DB) List() ([]User, error) {
	rows, err := d.Query(`SELECT name,uuid,token,enabled,quota,up,down FROM users ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []User
	for rows.Next() {
		var u User
		if err = rows.Scan(&u.Name, &u.ID, &u.Token, &u.Enabled, &u.Quota, &u.Up, &u.Down); err != nil {
			return nil, err
		}
		all = append(all, u)
	}
	return all, rows.Err()
}

// Sample advances counters and totals in the same transaction. The first sample
// after midnight attributes the complete interval to the new month.
func (d *DB) Sample(now time.Time, epoch string, counters map[string]Bytes) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	m := now.Format("2006-01")
	if _, err = tx.Exec(`UPDATE users SET month=?, up=0,down=0 WHERE month<?`, m, m); err != nil {
		return err
	}
	for name, v := range counters {
		if epoch == "" || v.Up < 0 || v.Down < 0 {
			return errors.New("invalid counter sample")
		}
		_, err = tx.Exec(`UPDATE users SET
 up=up+CASE WHEN epoch=? AND last_up<=? THEN ?-last_up ELSE ? END,
 down=down+CASE WHEN epoch=? AND last_down<=? THEN ?-last_down ELSE ? END,
 epoch=?,last_up=?,last_down=? WHERE name=? AND (epoch!=? OR last_up!=? OR last_down!=?)`, epoch, v.Up, v.Up, v.Up, epoch, v.Down, v.Down, v.Down, epoch, v.Up, v.Down, name, epoch, v.Up, v.Down)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}
