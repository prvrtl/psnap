package psn

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func testClient(t *testing.T, h http.Handler) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := New(Options{APIInterval: time.Millisecond, CDNInterval: time.Millisecond})
	c.galleryURL = srv.URL + "/gallery"
	c.authBase = srv.URL + "/oauth"
	return c, srv
}

func TestListCapturesPaging(t *testing.T) {
	var srvURL string
	c, srv := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gallery":
			if r.Header.Get("Authorization") != "Bearer tok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "CloudFront-Signature", Value: "sig"})
			http.SetCookie(w, &http.Cookie{Name: "other", Value: "x"})
			switch r.URL.Query().Get("nextCursorMark") {
			case "":
				fmt.Fprintf(w, `{"ugcDocument":[
					{"id":"p1","ugcType":1,"fileType":"JPEG","screenshotUrl":"%[1]s/cdn/p1.jpg","uploadDate":"2026-11-28T10:00:00Z","cloudStatus":"active"},
					{"id":"v1","ugcType":2,"fileType":"WEBM","downloadUrl":"%[1]s/cdn/v1.mp4","uploadDate":"2026-11-27T10:00:00Z","cloudStatus":"active"}
				],"nextCursorMark":"2"}`, srvURL)
			case "2":
				fmt.Fprint(w, `{"ugcDocument":[
					{"id":"p2","ugcType":1,"fileType":"JPEG","uploadDate":"2026-11-26T10:00:00Z","cloudStatus":"error","transcodeStatus":"error"}
				],"nextCursorMark":-1}`)
			default:
				t.Errorf("unexpected cursor %q", r.URL.Query().Get("nextCursorMark"))
			}
		case "/cdn/p1.jpg":
			if ck, err := r.Cookie("CloudFront-Signature"); err != nil || ck.Value != "sig" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			io.WriteString(w, "jpeg bytes")
		}
	}))
	srvURL = srv.URL

	g, err := c.ListCaptures(context.Background(), "tok")
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Captures) != 3 {
		t.Fatalf("got %d captures, want 3", len(g.Captures))
	}
	p1, v1, p2 := g.Captures[0], g.Captures[1], g.Captures[2]
	if !p1.IsPhoto() || p1.URL != srv.URL+"/cdn/p1.jpg" || !p1.Available {
		t.Errorf("photo parsed wrong: %+v", p1)
	}
	if !v1.IsVideo() || v1.URL != srv.URL+"/cdn/v1.mp4" {
		t.Errorf("video should use downloadUrl: %+v", v1)
	}
	if p2.Available {
		t.Errorf("failed upload should be unavailable: %+v", p2)
	}
	if _, ok := g.cookies["other"]; ok {
		t.Error("only CloudFront cookies should be kept")
	}

	m, err := c.Open(context.Background(), g, p1)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Body.Close()
	if b, _ := io.ReadAll(m.Body); string(b) != "jpeg bytes" {
		t.Errorf("body = %q", b)
	}
}

func TestListCapturesUnauthorized(t *testing.T) {
	c, _ := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	if _, err := c.ListCaptures(context.Background(), "bad"); err != ErrUnauthorized {
		t.Errorf("err = %v, want ErrUnauthorized", err)
	}
}

func TestOpenForbidden(t *testing.T) {
	c, srv := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	g := &Gallery{cookies: map[string]*http.Cookie{}}
	if _, err := c.Open(context.Background(), g, Capture{URL: srv.URL + "/x.jpg"}); err != ErrCDNForbidden {
		t.Errorf("err = %v, want ErrCDNForbidden", err)
	}
}

func TestRetryAfter(t *testing.T) {
	var calls atomic.Int32
	c, _ := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		fmt.Fprint(w, `{"ugcDocument":[],"nextCursorMark":-1}`)
	}))
	start := time.Now()
	if _, err := c.ListCaptures(context.Background(), "tok"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Errorf("calls = %d, want 2", calls.Load())
	}
	if time.Since(start) < time.Second {
		t.Error("Retry-After was not honoured")
	}
}

func TestExchangeNPSSO(t *testing.T) {
	c, _ := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/authorize":
			if r.Header.Get("Cookie") != "npsso=goodtoken1234567890" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Location", redirectURI+"?code=abc")
			w.WriteHeader(http.StatusFound)
		case "/oauth/token":
			if r.FormValue("code") != "abc" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fmt.Fprint(w, `{"access_token":"at","refresh_token":"rt","expires_in":3600,"refresh_token_expires_in":864000}`)
		}
	}))

	tok, err := c.ExchangeNPSSO(context.Background(), "goodtoken1234567890")
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken != "at" || tok.RefreshToken != "rt" || time.Until(tok.RefreshExpiry) < 9*24*time.Hour {
		t.Errorf("unexpected tokens: %+v", tok)
	}
	if _, err := c.ExchangeNPSSO(context.Background(), "wrongtoken123456789"); err != ErrBadNPSSO {
		t.Errorf("err = %v, want ErrBadNPSSO", err)
	}
	if _, err := c.ExchangeNPSSO(context.Background(), "bad\r\ninjected"); err != ErrBadNPSSO {
		t.Errorf("malformed token should be rejected, got %v", err)
	}
}
