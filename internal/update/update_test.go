package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestNewer(t *testing.T) {
	tests := []struct {
		cur, latest string
		want        bool
	}{
		{"v0.1.0", "v0.1.1", true},
		{"v0.1.9", "v0.2.0", true},
		{"v0.10.0", "v0.9.0", false},
		{"v1.0.0", "v1.0.0", false},
		{"dev", "v1.0.0", false},
		{"v0.1.0-3-gabc", "v0.2.0", false},
		{"v0.1.0", "", false},
	}
	for _, tt := range tests {
		if got := Newer(tt.cur, tt.latest); got != tt.want {
			t.Errorf("Newer(%q, %q) = %v, want %v", tt.cur, tt.latest, got, tt.want)
		}
	}
}

func fakeRelease(t *testing.T, script string) (archiveData []byte, sum string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: "psnap", Mode: 0o755, Size: int64(len(script)), Typeflag: tar.TypeReg})
	tw.Write([]byte(script))
	tw.Close()
	gz.Close()
	h := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(h[:])
}

func serve(t *testing.T, data []byte, sum string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest":
			fmt.Fprintf(w, `{"tag_name":"v9.9.9","assets":[
				{"name":%q,"browser_download_url":"http://%s/a"},
				{"name":"checksums.txt","browser_download_url":"http://%s/sums"}]}`, archive, r.Host, r.Host)
		case "/a":
			w.Write(data)
		case "/sums":
			fmt.Fprintf(w, "%s  %s\n", sum, archive)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestApply(t *testing.T) {
	data, sum := fakeRelease(t, "#!/bin/sh\necho psnap v9.9.9\n")
	srv := serve(t, data, sum)

	rel, err := latest(context.Background(), srv.URL+"/latest")
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(t.TempDir(), "psnap")
	os.WriteFile(exe, []byte("old"), 0o755)

	if err := Apply(context.Background(), rel, exe); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(exe); !bytes.Contains(b, []byte("v9.9.9")) {
		t.Errorf("binary was not replaced: %q", b)
	}
}

func TestApplyRejectsBadChecksum(t *testing.T) {
	data, _ := fakeRelease(t, "#!/bin/sh\necho psnap v9.9.9\n")
	srv := serve(t, data, "0000")
	rel, _ := latest(context.Background(), srv.URL+"/latest")
	exe := filepath.Join(t.TempDir(), "psnap")
	os.WriteFile(exe, []byte("old"), 0o755)

	if err := Apply(context.Background(), rel, exe); err == nil {
		t.Fatal("expected checksum error")
	}
	if b, _ := os.ReadFile(exe); string(b) != "old" {
		t.Error("binary changed despite bad checksum")
	}
}

func TestApplyRejectsWrongVersion(t *testing.T) {
	data, sum := fakeRelease(t, "#!/bin/sh\necho psnap v1.0.0\n")
	srv := serve(t, data, sum)
	rel, _ := latest(context.Background(), srv.URL+"/latest")
	exe := filepath.Join(t.TempDir(), "psnap")
	os.WriteFile(exe, []byte("old"), 0o755)

	if err := Apply(context.Background(), rel, exe); err == nil {
		t.Fatal("expected self-check error")
	}
}
