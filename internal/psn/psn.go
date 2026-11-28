// Package psn is a small client for the unofficial PSN endpoints the
// PlayStation App uses to list and download cloud captures.
//
// Requests are rate limited, and 429/5xx responses are retried with backoff.
package psn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// OAuth client of the PlayStation App.
const (
	clientID     = "09515159-7237-4370-9b40-3806e67c0891"
	clientSecret = "ucPjka5tntB2KqsP"
	redirectURI  = "com.scee.psxandroid.scecompcall://redirect"
	scope        = "psn:mobile.v2.core psn:clientapp"
	authBase     = "https://ca.account.sony.com/api/authz/v3/oauth"
	galleryURL   = "https://m.np.playstation.com/api/gameMediaService/v2/c2s/category/cloudMediaGallery/ugcType/all"
	userAgent    = "psnap (+https://github.com/prvrtl/psnap)"

	pageSize   = 100 // the gallery rejects larger pages
	maxPages   = 50
	maxRetries = 3
)

const SSOCookieURL = "https://ca.account.sony.com/api/v1/ssocookie"

var (
	ErrBadNPSSO     = errors.New("psn: NPSSO token was rejected (sign in again)")
	ErrReauth       = errors.New("psn: sign-in expired or revoked; run `psnap login`")
	ErrUnauthorized = errors.New("psn: access token rejected")
	ErrCDNForbidden = errors.New("psn: CDN refused the download (cookies expired)")
)

var npssoRe = regexp.MustCompile(`^[A-Za-z0-9]{16,256}$`)

type Tokens struct {
	AccessToken   string    `json:"access_token"`
	RefreshToken  string    `json:"refresh_token"`
	AccessExpiry  time.Time `json:"access_expiry"`
	RefreshExpiry time.Time `json:"refresh_expiry"`
}

func (t Tokens) accessValid() bool {
	return t.AccessToken != "" && time.Now().Before(t.AccessExpiry)
}

// Options set the minimum gap between requests.
type Options struct {
	APIInterval time.Duration // default 1s
	CDNInterval time.Duration // default 500ms
	Log         *slog.Logger
}

type Client struct {
	hc, noRedirect *http.Client
	api, cdn       *limiter
	log            *slog.Logger
	authBase       string
	galleryURL     string
}

func New(o Options) *Client {
	if o.APIInterval <= 0 {
		o.APIInterval = time.Second
	}
	if o.CDNInterval <= 0 {
		o.CDNInterval = 500 * time.Millisecond
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = 60 * time.Second
	return &Client{
		hc: &http.Client{Transport: tr},
		noRedirect: &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		api:        &limiter{interval: o.APIInterval},
		cdn:        &limiter{interval: o.CDNInterval},
		log:        o.Log,
		authBase:   authBase,
		galleryURL: galleryURL,
	}
}

func (c *Client) ExchangeNPSSO(ctx context.Context, npsso string) (Tokens, error) {
	npsso = strings.TrimSpace(npsso)
	if !npssoRe.MatchString(npsso) {
		return Tokens{}, ErrBadNPSSO
	}
	q := url.Values{
		"access_type":   {"offline"},
		"client_id":     {clientID},
		"redirect_uri":  {redirectURI},
		"response_type": {"code"},
		"scope":         {scope},
	}
	resp, err := c.do(ctx, c.noRedirect, c.api, func() (*http.Request, error) {
		r, err := http.NewRequest(http.MethodGet, c.authBase+"/authorize?"+q.Encode(), nil)
		if err == nil {
			r.Header.Set("Cookie", "npsso="+npsso)
		}
		return r, err
	})
	if err != nil {
		return Tokens{}, err
	}
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if loc == nil || loc.Query().Get("code") == "" {
		return Tokens{}, ErrBadNPSSO
	}
	return c.token(ctx, url.Values{
		"code":         {loc.Query().Get("code")},
		"redirect_uri": {redirectURI},
		"grant_type":   {"authorization_code"},
		"token_format": {"jwt"},
	})
}

// Valid refreshes t if needed. changed means the new tokens should be saved.
func (c *Client) Valid(ctx context.Context, t Tokens, force bool) (_ Tokens, changed bool, _ error) {
	if !force && t.accessValid() {
		return t, false, nil
	}
	if t.RefreshToken == "" || time.Now().After(t.RefreshExpiry) {
		return t, false, ErrReauth
	}
	n, err := c.token(ctx, url.Values{
		"refresh_token": {t.RefreshToken},
		"grant_type":    {"refresh_token"},
		"scope":         {scope},
		"token_format":  {"jwt"},
	})
	if err != nil {
		return t, false, err
	}
	if n.RefreshToken == "" {
		n.RefreshToken, n.RefreshExpiry = t.RefreshToken, t.RefreshExpiry
	}
	return n, true, nil
}

func (c *Client) token(ctx context.Context, form url.Values) (Tokens, error) {
	resp, err := c.do(ctx, c.hc, c.api, func() (*http.Request, error) {
		r, err := http.NewRequest(http.MethodPost, c.authBase+"/token", strings.NewReader(form.Encode()))
		if err != nil {
			return nil, err
		}
		r.SetBasicAuth(clientID, clientSecret)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return r, nil
	})
	if err != nil {
		return Tokens{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized {
		return Tokens{}, ErrReauth
	}
	if resp.StatusCode != http.StatusOK {
		return Tokens{}, statusError(resp)
	}
	var body struct {
		AccessToken      string `json:"access_token"`
		RefreshToken     string `json:"refresh_token"`
		ExpiresIn        int    `json:"expires_in"`
		RefreshExpiresIn int    `json:"refresh_token_expires_in"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return Tokens{}, fmt.Errorf("psn: decoding token response: %w", err)
	}
	now := time.Now()
	t := Tokens{
		AccessToken:  body.AccessToken,
		RefreshToken: body.RefreshToken,
		AccessExpiry: now.Add(time.Duration(body.ExpiresIn)*time.Second - time.Minute),
	}
	if body.RefreshExpiresIn > 0 {
		t.RefreshExpiry = now.Add(time.Duration(body.RefreshExpiresIn)*time.Second - time.Minute)
	}
	return t, nil
}

type Capture struct {
	ID       string
	Game     string
	Type     int // 1 = screenshot, 2 = video
	FileType string
	URL      string
	Uploaded time.Time
	Expires  time.Time
	// False when the console never finished the upload ("upload aborted").
	Available bool
}

func (c Capture) IsPhoto() bool { return c.Type == 1 }
func (c Capture) IsVideo() bool { return c.Type == 2 }

type rawCapture struct {
	ID            string `json:"id"`
	SceTitleName  string `json:"sceTitleName"`
	UgcType       int    `json:"ugcType"`
	FileType      string `json:"fileType"`
	DownloadURL   string `json:"downloadUrl"`   // 1080p MP4, better than the 720p HLS stream
	ScreenshotURL string `json:"screenshotUrl"` // full resolution JPEG
	UploadDate    string `json:"uploadDate"`
	ExpireAt      string `json:"expireAt"`
	CloudStatus   string `json:"cloudStatus"`
	Transcode     string `json:"transcodeStatus"`
}

// Gallery also keeps the CloudFront cookies the downloads need.
type Gallery struct {
	Captures []Capture
	mu       sync.Mutex
	cookies  map[string]*http.Cookie
}

func (c *Client) ListCaptures(ctx context.Context, access string) (*Gallery, error) {
	g := &Gallery{cookies: map[string]*http.Cookie{}}
	seen := map[string]bool{}
	cursor := ""
	for page := 0; page < maxPages; page++ {
		docs, next, err := c.fetchPage(ctx, access, cursor, g)
		if err != nil {
			return nil, err
		}
		for _, d := range docs {
			if seen[d.ID] {
				continue
			}
			seen[d.ID] = true
			g.Captures = append(g.Captures, d.capture())
		}
		// The last page has nextCursorMark -1.
		if len(docs) == 0 || next == "" || next == "-1" || next == cursor {
			break
		}
		cursor = next
	}
	return g, nil
}

// RefreshCookies gets new CDN cookies when the old ones expire.
func (c *Client) RefreshCookies(ctx context.Context, access string, g *Gallery) error {
	_, _, err := c.fetchPage(ctx, access, "", g)
	return err
}

func (c *Client) fetchPage(ctx context.Context, access, cursor string, g *Gallery) ([]rawCapture, string, error) {
	q := url.Values{"includeTokenizedUrls": {"true"}, "limit": {strconv.Itoa(pageSize)}}
	if cursor != "" {
		q.Set("nextCursorMark", cursor)
	}
	resp, err := c.do(ctx, c.hc, c.api, func() (*http.Request, error) {
		r, err := http.NewRequest(http.MethodGet, c.galleryURL+"?"+q.Encode(), nil)
		if err == nil {
			r.Header.Set("Authorization", "Bearer "+access)
		}
		return r, err
	})
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, "", ErrUnauthorized
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", statusError(resp)
	}
	g.mu.Lock()
	for _, ck := range resp.Cookies() {
		if strings.HasPrefix(ck.Name, "CloudFront-") {
			g.cookies[ck.Name] = ck
		}
	}
	g.mu.Unlock()
	var body struct {
		Docs []rawCapture `json:"ugcDocument"`
		Next any          `json:"nextCursorMark"` // string or number
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, "", fmt.Errorf("psn: decoding gallery: %w", err)
	}
	next := ""
	if body.Next != nil {
		next = fmt.Sprint(body.Next)
	}
	return body.Docs, next, nil
}

func (r rawCapture) capture() Capture {
	c := Capture{ID: r.ID, Game: r.SceTitleName, Type: r.UgcType, FileType: r.FileType,
		Available: r.CloudStatus != "error" && r.Transcode != "error"}
	if c.IsVideo() {
		c.URL = r.DownloadURL
	} else {
		c.URL = r.ScreenshotURL
	}
	c.Uploaded, _ = time.Parse(time.RFC3339, r.UploadDate)
	c.Expires, _ = time.Parse(time.RFC3339, r.ExpireAt)
	return c
}

type Media struct {
	Body        io.ReadCloser
	Size        int64 // -1 if unknown
	ContentType string
}

func (c *Client) Open(ctx context.Context, g *Gallery, cp Capture) (*Media, error) {
	if cp.URL == "" {
		return nil, fmt.Errorf("psn: capture %s has no download URL", cp.ID)
	}
	resp, err := c.do(ctx, c.hc, c.cdn, func() (*http.Request, error) {
		r, err := http.NewRequest(http.MethodGet, cp.URL, nil)
		if err != nil {
			return nil, err
		}
		g.mu.Lock()
		for _, ck := range g.cookies {
			r.AddCookie(&http.Cookie{Name: ck.Name, Value: ck.Value})
		}
		g.mu.Unlock()
		return r, nil
	})
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return &Media{Body: resp.Body, Size: resp.ContentLength, ContentType: resp.Header.Get("Content-Type")}, nil
	case http.StatusForbidden:
		resp.Body.Close()
		return nil, ErrCDNForbidden
	default:
		defer resp.Body.Close()
		return nil, statusError(resp)
	}
}

// do retries 429, 5xx and network errors, honouring Retry-After. build is
// called for every attempt so request bodies can be re-read.
func (c *Client) do(ctx context.Context, hc *http.Client, lim *limiter, build func() (*http.Request, error)) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		if err := lim.wait(ctx); err != nil {
			return nil, err
		}
		req, err := build()
		if err != nil {
			return nil, err
		}
		req = req.WithContext(ctx)
		req.Header.Set("User-Agent", userAgent)
		resp, err := hc.Do(req)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		retry := err != nil || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		if !retry || attempt == maxRetries {
			return resp, err
		}
		delay := time.Duration(5<<attempt) * time.Second // 5s, 10s, 20s
		reason := fmt.Sprint(err)
		if resp != nil {
			reason = resp.Status
			if s, e := strconv.Atoi(resp.Header.Get("Retry-After")); e == nil && s > 0 && s <= 600 {
				delay = time.Duration(s) * time.Second
			}
			resp.Body.Close()
		}
		c.log.Warn("sony request failed, backing off", "host", req.URL.Host, "reason", reason, "retry_in", delay)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
	}
}

func statusError(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
	return fmt.Errorf("psn: %s %s: %s", resp.Request.URL.Host, resp.Status, strings.TrimSpace(string(b)))
}

type limiter struct {
	mu       sync.Mutex
	next     time.Time
	interval time.Duration
}

func (l *limiter) wait(ctx context.Context) error {
	l.mu.Lock()
	now := time.Now()
	at := l.next
	if at.Before(now) {
		at = now
	}
	l.next = at.Add(l.interval)
	l.mu.Unlock()
	d := time.Until(at)
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
