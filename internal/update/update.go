// Package update replaces the running binary with the latest GitHub release.
package update

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	releaseURL = "https://api.github.com/repos/prvrtl/psnap/releases/latest"
	archive    = "psnap-darwin-universal.tar.gz"
	checksums  = "checksums.txt"
	maxSize    = 100 << 20
)

// ErrPermission means the binary's folder isn't writable, e.g. it was
// installed with sudo.
var ErrPermission = errors.New("no permission to replace the binary")

type Release struct {
	Version string
	assets  map[string]string
}

var client = &http.Client{Timeout: 5 * time.Minute}

// Latest returns the newest published release.
func Latest(ctx context.Context) (Release, error) {
	return latest(ctx, releaseURL)
}

func latest(ctx context.Context, url string) (Release, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return Release{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := client.Do(req)
	if err != nil {
		return Release{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Release{}, fmt.Errorf("checking for updates: %s", resp.Status)
	}
	var body struct {
		Tag    string `json:"tag_name"`
		Assets []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return Release{}, err
	}
	r := Release{Version: body.Tag, assets: map[string]string{}}
	for _, a := range body.Assets {
		r.assets[a.Name] = a.URL
	}
	return r, nil
}

var releaseRe = regexp.MustCompile(`^v(\d+)\.(\d+)\.(\d+)$`)

// Releasable reports whether v is a release build. Development builds are
// never updated automatically.
func Releasable(v string) bool { return releaseRe.MatchString(v) }

// Newer reports whether latest is a higher release than current.
func Newer(current, latest string) bool {
	c, l := releaseRe.FindStringSubmatch(current), releaseRe.FindStringSubmatch(latest)
	if c == nil || l == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		a, _ := strconv.Atoi(c[i])
		b, _ := strconv.Atoi(l[i])
		if a != b {
			return b > a
		}
	}
	return false
}

// Apply downloads r, verifies it and swaps it in for the binary at exe.
func Apply(ctx context.Context, r Release, exe string) error {
	archiveURL, sumsURL := r.assets[archive], r.assets[checksums]
	if archiveURL == "" || sumsURL == "" {
		return fmt.Errorf("release %s has no %s", r.Version, archive)
	}
	dir := filepath.Dir(exe)
	tmp, err := os.CreateTemp(dir, ".psnap-update-*")
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return ErrPermission
		}
		return err
	}
	defer os.Remove(tmp.Name())

	want, err := checksum(ctx, sumsURL)
	if err != nil {
		tmp.Close()
		return err
	}
	if err := extract(ctx, archiveURL, want, tmp); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o755); err != nil {
		return err
	}

	out, err := exec.CommandContext(ctx, tmp.Name(), "version").Output()
	if err != nil || !strings.Contains(string(out), r.Version) {
		return fmt.Errorf("downloaded binary failed its self-check")
	}
	return os.Rename(tmp.Name(), exe)
}

func get(ctx context.Context, url string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("downloading %s: %s", filepath.Base(url), resp.Status)
	}
	return resp.Body, nil
}

func checksum(ctx context.Context, url string) (string, error) {
	body, err := get(ctx, url)
	if err != nil {
		return "", err
	}
	defer body.Close()
	sc := bufio.NewScanner(io.LimitReader(body, 1<<16))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && filepath.Base(f[1]) == archive {
			return strings.ToLower(f[0]), nil
		}
	}
	return "", fmt.Errorf("no checksum for %s", archive)
}

// extract writes the psnap binary from the archive at url to dst, checking
// the archive against the expected SHA-256 first.
func extract(ctx context.Context, url, sum string, dst io.Writer) error {
	body, err := get(ctx, url)
	if err != nil {
		return err
	}
	defer body.Close()
	h := sha256.New()
	data, err := io.ReadAll(io.TeeReader(io.LimitReader(body, maxSize), h))
	if err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != sum {
		return errors.New("checksum mismatch, update aborted")
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return errors.New("archive has no psnap binary")
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag == tar.TypeReg && filepath.Base(hdr.Name) == "psnap" {
			_, err := io.Copy(dst, io.LimitReader(tr, maxSize))
			return err
		}
	}
}
