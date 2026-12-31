// Package update manages the two local binaries using official GitHub releases.
package update

import (
	"archive/zip"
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
	"time"

	"golang.org/x/mod/semver"

	"rillgate/internal/core"
)

const (
	xray    = "xray"
	self    = "rillgate"
	maxSize = 128 << 20
)

var repositories = map[string]string{xray: "XTLS/Xray-core", self: "CHENMWawa/rillgate"}

type release struct {
	Tag        string `json:"tag_name"`
	Draft      bool
	Prerelease bool
	Assets     []struct{ Name, Digest string }
}

func asset(component, arch string) string {
	if arch != "amd64" && arch != "arm64" {
		return ""
	}
	if component == self {
		return "rillgate-linux-" + arch
	}
	if arch == "arm64" {
		return "Xray-linux-arm64-v8a.zip"
	}
	return "Xray-linux-64.zip"
}

func newer(a, b string) bool      { return semver.Compare("v"+a, "v"+b) > 0 }
func (r release) version() string { return strings.TrimPrefix(r.Tag, "v") }

func selectRelease(list []release, pre bool) (release, error) {
	var best release
	for _, r := range list {
		if r.Draft || !strings.HasPrefix(r.Tag, "v") || !core.ValidVersion(r.version()) {
			continue
		}
		if !pre && (r.Prerelease || semver.Prerelease(r.Tag) != "") {
			continue
		}
		if semver.Compare(r.Tag, best.Tag) > 0 {
			best = r
		}
	}
	if best.Tag == "" {
		return best, errors.New("no eligible GitHub release")
	}
	return best, nil
}

var github = &http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
	h := req.URL.Hostname()
	if len(via) > 5 || req.URL.Scheme != "https" || !(h == "github.com" || h == "api.github.com" || strings.HasSuffix(h, ".githubusercontent.com")) {
		return errors.New("unexpected GitHub redirect")
	}
	return nil
}}

func get(url string) (io.ReadCloser, error) {
	resp, err := github.Get(url)
	if err != nil {
		return nil, errors.New("GitHub request failed")
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("GitHub HTTP %d", resp.StatusCode)
	}
	return resp.Body, nil
}

func latest(component, current string) (release, error) {
	pre := semver.Prerelease("v"+current) != ""
	suffix := "/latest"
	if pre {
		suffix = "?per_page=30"
	}
	b, err := get("https://api.github.com/repos/" + repositories[component] + "/releases" + suffix)
	if err != nil {
		return release{}, err
	}
	defer b.Close()
	dec := json.NewDecoder(io.LimitReader(b, 8<<20))
	list := make([]release, 1)
	if pre {
		err = dec.Decode(&list)
	} else {
		err = dec.Decode(&list[0])
	}
	if err != nil {
		return release{}, errors.New("invalid GitHub response")
	}
	return selectRelease(list, pre)
}

func copyBounded(dst io.Writer, src io.Reader) error {
	n, err := io.Copy(dst, io.LimitReader(src, maxSize+1))
	if err != nil {
		return err
	}
	if n == 0 || n > maxSize {
		return errors.New("invalid release size")
	}
	return nil
}

// Hash the original asset before extracting or executing anything. Never
// materialize other archive entries or trust a path supplied by the archive.
func download(dir, component string, r release) error {
	name := asset(component, runtime.GOARCH)
	digest := ""
	for _, a := range r.Assets {
		if a.Name == name && name != "" {
			digest = a.Digest
			break
		}
	}
	if !strings.HasPrefix(digest, "sha256:") || len(digest) != 71 {
		return errors.New("missing asset or SHA-256")
	}
	b, err := get("https://github.com/" + repositories[component] + "/releases/download/" + r.Tag + "/" + name)
	if err != nil {
		return err
	}
	defer b.Close()
	path := filepath.Join(dir, "asset")
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	h := sha256.New()
	err = copyBounded(io.MultiWriter(f, h), b)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if fmt.Sprintf("sha256:%x", h.Sum(nil)) != digest {
		return errors.New("release SHA-256 mismatch")
	}
	next := filepath.Join(dir, "next")
	if component == self {
		if err = os.Rename(path, next); err != nil {
			return err
		}
	} else {
		z, err := zip.OpenReader(path)
		if err != nil {
			return err
		}
		defer z.Close()
		src, err := z.Open("xray")
		if err != nil {
			return err
		}
		defer src.Close()
		dst, err := os.Create(next)
		if err != nil {
			return err
		}
		err = copyBounded(dst, src)
		if closeErr := dst.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
	}
	return os.Chmod(next, 0755)
}
