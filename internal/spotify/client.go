package spotify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const DefaultAPIURL = "https://api.spotify.com/v1"

type TokenSource interface {
	AccessToken(ctx context.Context) (string, error)
	ForceRefresh(ctx context.Context, stale string) (string, error)
}

type Client struct {
	BaseURL string
	HTTP    *http.Client
	Tokens  TokenSource
	// MaxWait caps how long a single rate-limit backoff may sleep (default
	// 30s). A longer Retry-After is returned as a *RateLimitError.
	MaxWait time.Duration
	// OnWait, if set, is told about each backoff before sleeping.
	OnWait func(d time.Duration, reason string)
	// Sleep is replaceable in tests.
	Sleep func(ctx context.Context, d time.Duration) error

	requests atomic.Int64
	sent     bucketCounts
	answered bucketCounts

	waitMu sync.Mutex
	waits  []Wait
}

// Wait is a pause the client made. Cause is rate_limited (a short
// Retry-After waited out), spotify_unavailable (before retrying a network
// error or 5xx) or readback (Pause). HTTPStatus is 0 for a network error
// and a readback; Bucket is "" when the path has none.
type Wait struct {
	At         time.Time
	Bucket     string
	Cause      string
	HTTPStatus int
	Duration   time.Duration
}

// Waits is every pause so far, in the order made.
func (c *Client) Waits() []Wait {
	c.waitMu.Lock()
	defer c.waitMu.Unlock()
	return slices.Clone(c.waits)
}

func (c *Client) logWait(w Wait) {
	c.waitMu.Lock()
	defer c.waitMu.Unlock()
	c.waits = append(c.waits, w)
}

// APIError is a non-retryable error response from the Web API.
type APIError struct {
	Status  int
	Method  string
	Path    string
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("spotify %s %s: %d %s", e.Method, e.Path, e.Status, e.Message)
}

func IsNotFound(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusNotFound
}

// RateLimitError means Spotify asked us to stop for longer than we are
// willing to wait, or the developer account's quota is used up
// (Quota is true when the 429 carried QUOTA_EXCEEDED). RetryAfter is zero
// when Spotify did not say how long to wait. Bucket is the quota bucket a
// quota error concerns; it is empty for a rate limit, which covers every
// request.
type RateLimitError struct {
	RetryAfter time.Duration
	Quota      bool
	Bucket     string
	Message    string
}

func (e *RateLimitError) Error() string {
	what := "rate limited"
	if e.Quota {
		what = "quota exceeded"
		if e.Bucket != "" {
			what += " (" + e.Bucket + ")"
		}
	}
	if e.RetryAfter > 0 {
		return fmt.Sprintf("spotify %s; retry after %s", what, e.RetryAfter.Round(time.Second))
	}
	return "spotify " + what
}

func (c *Client) Requests() int64 { return c.requests.Load() }

// Sent is every request attempt so far, by quota bucket. Requests to /me,
// which has no known bucket, count only in the total.
func (c *Client) Sent() (total int64, byBucket map[string]int64) {
	byBucket = map[string]int64{}
	for _, b := range Buckets {
		if n := c.sent.get(b); n > 0 {
			byBucket[b] = n
		}
	}
	return c.requests.Load(), byBucket
}

func (c *Client) base() string {
	if c.BaseURL != "" {
		return strings.TrimRight(c.BaseURL, "/")
	}
	return DefaultAPIURL
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 60 * time.Second}
}

func (c *Client) sleep(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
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

// Pause waits for d, or until ctx is done, with the client's Sleep.
func (c *Client) Pause(ctx context.Context, d time.Duration) error {
	c.logWait(Wait{At: time.Now(), Cause: "readback", Duration: d})
	return c.sleep(ctx, d)
}

func (c *Client) maxWait() time.Duration {
	if c.MaxWait > 0 {
		return c.MaxWait
	}
	return DefaultMaxWait
}

// DefaultMaxWait is the longest Retry-After the client waits out in
// process; a longer one fails with a RateLimitError.
const DefaultMaxWait = 30 * time.Second

func (c *Client) wait(ctx context.Context, d time.Duration, reason string, w Wait) error {
	w.At, w.Duration = time.Now(), d
	c.logWait(w)
	if c.OnWait != nil {
		c.OnWait(d, reason)
	}
	return c.sleep(ctx, d)
}

const maxAttempts = 6

// Do sends one API request. It retries 429s (honouring Retry-After) and a
// single 401 (after refreshing the token) for every method, since Spotify did
// not act on those. Network errors and 5xx responses are retried only for
// GET: a write may have been applied before the failure, and repeating it
// could, for example, add tracks twice. body, if non-nil, is sent as JSON;
// out, if non-nil, receives the decoded JSON response.
func (c *Client) Do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return err
		}
	}
	u := c.base() + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	token, err := c.Tokens.AccessToken(ctx)
	if err != nil {
		return err
	}
	refreshed := false
	backoff := time.Second
	for attempt := 1; ; attempt++ {
		var rdr io.Reader
		if payload != nil {
			rdr = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, u, rdr)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		c.requests.Add(1)
		c.sent.add(BucketOf(path))
		resp, err := c.httpClient().Do(req)
		if err != nil {
			if ctx.Err() != nil || attempt >= maxAttempts || method != http.MethodGet {
				return fmt.Errorf("spotify %s %s: %w", method, path, err)
			}
			if err := c.wait(ctx, backoff, "network error", Wait{Bucket: BucketOf(path), Cause: "spotify_unavailable"}); err != nil {
				return err
			}
			backoff *= 2
			continue
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		resp.Body.Close()
		if err != nil {
			return err
		}
		if resp.StatusCode != http.StatusTooManyRequests {
			c.answered.add(BucketOf(path))
		}
		switch {
		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			if out == nil || len(bytes.TrimSpace(data)) == 0 {
				return nil
			}
			if err := json.Unmarshal(data, out); err != nil {
				return fmt.Errorf("decoding spotify %s %s: %w", method, path, err)
			}
			return nil

		case resp.StatusCode == http.StatusUnauthorized && !refreshed:
			refreshed = true
			if token, err = c.Tokens.ForceRefresh(ctx, token); err != nil {
				return err
			}
			continue

		case resp.StatusCode == http.StatusTooManyRequests:
			header := retryAfter(resp.Header.Get("Retry-After"))
			if bytes.Contains(data, []byte("QUOTA_EXCEEDED")) {
				return &RateLimitError{RetryAfter: header, Quota: true, Bucket: BucketOf(path), Message: errorMessage(data)}
			}
			wait := header
			if wait == 0 {
				wait = backoff
			}
			if wait > c.maxWait() || attempt >= maxAttempts {
				return &RateLimitError{RetryAfter: header, Message: errorMessage(data)}
			}
			if err := c.wait(ctx, wait, "rate limited", Wait{Bucket: BucketOf(path), Cause: "rate_limited", HTTPStatus: resp.StatusCode}); err != nil {
				return err
			}
			backoff *= 2
			continue

		case resp.StatusCode >= 500 && attempt < maxAttempts && method == http.MethodGet:
			if err := c.wait(ctx, backoff, fmt.Sprintf("server error %d", resp.StatusCode), Wait{Bucket: BucketOf(path), Cause: "spotify_unavailable", HTTPStatus: resp.StatusCode}); err != nil {
				return err
			}
			backoff *= 2
			continue
		}
		return &APIError{Status: resp.StatusCode, Method: method, Path: path, Message: errorMessage(data)}
	}
}

// retryAfter parses a Retry-After header, which RFC 9110 allows as
// delta-seconds or an HTTP-date. Zero means absent, unparseable or not in
// the future, so the caller's default applies.
func retryAfter(h string) time.Duration {
	h = strings.TrimSpace(h)
	if secs, err := strconv.Atoi(h); err == nil {
		return max(time.Duration(secs)*time.Second, 0)
	}
	t, err := http.ParseTime(h)
	if err != nil {
		return 0
	}
	d := time.Until(t)
	if d <= 0 {
		return 0
	}
	// The date has whole seconds; round the wait up to one too.
	return (d + time.Second - 1).Truncate(time.Second)
}

func errorMessage(body []byte) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
			Reason  string `json:"reason"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil && e.Error.Message != "" {
		if e.Error.Reason != "" {
			return e.Error.Message + " (" + e.Error.Reason + ")"
		}
		return e.Error.Message
	}
	s := strings.TrimSpace(string(body))
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}
