package mitma

import (
	"compress/gzip"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	defaultRetryDelay = 400 * time.Millisecond
	maxRedirects      = 4

	maxSmallBodyBytes    = 8 << 20   // one listing page, catalogue, or monthly file
	maxCompressedBytes   = 16 << 20  // one daily .csv.gz file on the wire
	maxDecompressedBytes = 128 << 20 // one daily file after decompression

	cacheTTL      = 30 * time.Minute
	cacheMaxItems = 8
	cacheMaxBytes = 16 << 20
)

// nonRetryableError marks failures raised inside the HTTP transport or redirect guard
// so that their message survives http.Client wrapping.
type nonRetryableError struct{ err error }

func (e *nonRetryableError) Error() string { return e.err.Error() }
func (e *nonRetryableError) Unwrap() error { return e.err }

// Client is a hardened read-only HTTP client for the MITMA open mobility data bucket.
type Client struct {
	baseURL         string
	configErr       error
	httpClient      *http.Client
	retryDelay      time.Duration
	now             func() time.Time
	cache           *bodyCache
	maxCompressed   int64
	maxDecompressed int64
}

// ClientOption configures a Client.
type ClientOption func(*Client)

// WithBaseURL points the client at a loopback server. Any other value makes every
// request fail with a ValidationError.
func WithBaseURL(raw string) ClientOption {
	return func(c *Client) { c.baseURL, c.configErr = ValidateLoopbackBaseURL(raw) }
}

// WithRetryDelay overrides the default wait before the single HTTP 503 retry.
func WithRetryDelay(d time.Duration) ClientOption {
	return func(c *Client) { c.retryDelay = max(d, 0) }
}

// WithNowFunc overrides the clock used for cache expiry and Retry-After dates.
func WithNowFunc(fn func() time.Time) ClientOption {
	return func(c *Client) { c.now = fn }
}

// NewClient constructs a hardened read-only client for the official origin, unless
// WithBaseURL selects a loopback server.
func NewClient(opts ...ClientOption) *Client {
	c := &Client{
		baseURL:         DefaultBaseURL,
		retryDelay:      defaultRetryDelay,
		now:             time.Now,
		maxCompressed:   maxCompressedBytes,
		maxDecompressed: maxDecompressedBytes,
	}
	for _, opt := range opts {
		opt(c)
	}
	c.cache = newBodyCache(cacheTTL, cacheMaxItems, cacheMaxBytes, func() time.Time { return c.now() })

	tr := http.DefaultTransport.(*http.Transport).Clone()
	// Reused connections and HTTP/2 streams can be replayed silently by net/http, and
	// implicit gzip would bypass the decompression cap.
	tr.DisableKeepAlives = true
	tr.ForceAttemptHTTP2 = false
	tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{}
	}
	tr.TLSClientConfig.NextProtos = []string{"http/1.1"}
	tr.DisableCompression = true
	if c.Loopback() {
		tr.Proxy = nil
		tr.DialContext = makeLoopbackDialContext(tr.DialContext)
	}
	c.httpClient = &http.Client{Transport: tr, CheckRedirect: makeRedirectChecker(c.baseURL)}
	return c
}

// Loopback reports whether the client uses a loopback override instead of the official origin.
func (c *Client) Loopback() bool { return c.baseURL != DefaultBaseURL }

func (c *Client) source(dataset string, cached bool, p payload, paths ...string) Source {
	s := Source{
		Provider:     "MITMA (Ministerio de Transportes, Movilidad y Agenda Urbana)",
		Dataset:      dataset,
		Attribution:  AttributionText,
		License:      LicenseURL,
		LastModified: p.lastModified,
		RetrievedAt:  p.fetchedAt.UTC().Format(time.RFC3339),
		Cached:       cached,
	}
	for _, path := range paths {
		s.URLs = append(s.URLs, c.baseURL+path)
	}
	if c.Loopback() {
		s.Transport = TransportLocalLoopbackOverride
	}
	return s
}

// open performs a GET and returns a 200 response whose body the caller must close. It
// retries once, and only after an HTTP 503 with an acceptable Retry-After.
func (c *Client) open(ctx context.Context, pathAndQuery, label string) (*http.Response, error) {
	if c.configErr != nil {
		return nil, c.configErr
	}
	for attempt := 0; ; attempt++ {
		resp, err := c.send(ctx, pathAndQuery, label)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusOK {
			return resp, nil
		}
		hint, wait, ok, present := parseRetryAfterHeaders(resp.Header.Values("Retry-After"), c.now())
		resp.Body.Close()
		if resp.StatusCode != http.StatusServiceUnavailable || !ok || attempt > 0 {
			return nil, statusError(resp.StatusCode, hint, label)
		}
		if !present {
			wait = c.retryDelay
		}
		if dl, has := ctx.Deadline(); has && time.Until(dl) <= wait {
			return nil, statusError(resp.StatusCode, hint, label)
		}
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		}
	}
}

func statusError(status int, retryAfter, label string) error {
	e := &UpstreamError{StatusCode: status}
	switch status {
	case http.StatusNotFound:
		return &NotFoundError{Message: "MITMA does not publish " + label + " (HTTP 404)"}
	case http.StatusForbidden, http.StatusTooManyRequests:
		e.Blocked, e.RetryAfter = true, retryAfter
		e.Message = fmt.Sprintf("MITMA blocked or rate-limited %s (HTTP %d)", label, status)
	case http.StatusServiceUnavailable:
		e.RetryAfter = retryAfter
		e.Message = "MITMA service unavailable for " + label + " (HTTP 503)"
	default:
		e.Message = fmt.Sprintf("MITMA returned unexpected HTTP %d for %s", status, label)
	}
	return e
}

func (c *Client) send(ctx context.Context, pathAndQuery, label string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+pathAndQuery, nil)
	if err != nil {
		return nil, &UpstreamError{Message: "failed to build the request for " + label}
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := c.httpClient.Do(req)
	if err == nil {
		return resp, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var guard *nonRetryableError
	var netErr net.Error
	switch {
	case errors.As(err, &guard):
		return nil, guard.err
	case isMalformedRedirectError(err):
		return nil, &UpstreamError{Message: "upstream returned a malformed redirect target for " + label}
	case isPermanentTLSError(err):
		return nil, &UpstreamError{Message: "TLS verification failed fetching " + label}
	case errors.As(err, &netErr) && netErr.Timeout():
		return nil, context.DeadlineExceeded
	}
	return nil, &UpstreamError{Message: "network error fetching " + label}
}

func lastModified(resp *http.Response) *string {
	t, err := http.ParseTime(resp.Header.Get("Last-Modified"))
	if err != nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

// fetchSmall returns a bounded body through the in-process cache. A body is cached only
// if check accepts it.
func (c *Client) fetchSmall(ctx context.Context, path string, query url.Values, label string, check func([]byte) error) (payload, bool, error) {
	target := path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	return c.cache.get(ctx, target, func(ctx context.Context) (payload, error) {
		resp, err := c.open(ctx, target, label)
		if err != nil {
			// These objects always exist, so a 404 is an upstream failure.
			var nf *NotFoundError
			if errors.As(err, &nf) {
				err = &UpstreamError{StatusCode: http.StatusNotFound, Message: nf.Message}
			}
			return payload{}, err
		}
		defer resp.Body.Close()
		if enc := resp.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
			return payload{}, &UpstreamError{Message: "MITMA returned an unexpected content encoding for " + label}
		}
		body, err := readAllCapped(resp.Body, resp.ContentLength, maxSmallBodyBytes)
		if err != nil {
			return payload{}, readError(ctx, err, label)
		}
		if err := check(body); err != nil {
			return payload{}, readError(ctx, err, label)
		}
		return payload{body: body, lastModified: lastModified(resp), fetchedAt: c.now()}, nil
	})
}

// streamGzip decompresses a daily file and passes the plain text to scan without ever
// holding the file in memory. Both sides of the decompressor are capped.
func (c *Client) streamGzip(ctx context.Context, path, label string, scan func(io.Reader) error) (payload, error) {
	resp, err := c.open(ctx, path, label)
	if err != nil {
		return payload{}, err
	}
	defer resp.Body.Close()
	if resp.ContentLength > c.maxCompressed {
		return payload{}, readError(ctx, errBodyTooLarge, label)
	}
	zr, err := gzip.NewReader(newCappedReader(resp.Body, c.maxCompressed))
	if err != nil {
		return payload{}, readError(ctx, err, label)
	}
	if err := scan(newCappedReader(zr, c.maxDecompressed)); err != nil {
		return payload{}, readError(ctx, err, label)
	}
	if err := ctx.Err(); err != nil {
		return payload{}, err
	}
	return payload{lastModified: lastModified(resp), fetchedAt: c.now()}, nil
}

var errBodyTooLarge = errors.New("body exceeds the safety limit")

// cappedReader fails with errBodyTooLarge, instead of a silent EOF, once the source
// yields more than the cap.
type cappedReader struct{ lr *io.LimitedReader }

func newCappedReader(r io.Reader, limit int64) *cappedReader {
	return &cappedReader{lr: io.LimitReader(r, limit+1).(*io.LimitedReader)}
}

func (r *cappedReader) Read(p []byte) (int, error) {
	n, err := r.lr.Read(p)
	if r.lr.N <= 0 {
		return 0, errBodyTooLarge
	}
	return n, err
}

func readAllCapped(r io.Reader, contentLength, limit int64) ([]byte, error) {
	if contentLength > limit {
		return nil, errBodyTooLarge
	}
	return io.ReadAll(newCappedReader(r, limit))
}

// readError maps a body-reading failure to a public error without echoing its details.
func readError(ctx context.Context, err error, label string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var up *UpstreamError
	var bad *formatError
	switch {
	case errors.As(err, &up):
		return up
	case errors.As(err, &bad):
		return &UpstreamError{Message: fmt.Sprintf("unexpected format in %s: %s", label, bad.msg)}
	case errors.Is(err, errBodyTooLarge):
		return &UpstreamError{Message: "MITMA response exceeded the size safety limit for " + label}
	case isPermanentEncodingError(err):
		return &UpstreamError{Message: "corrupt gzip data in " + label}
	}
	return &UpstreamError{Message: "truncated or interrupted response reading " + label}
}

func withDefaultTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, DefaultTimeout)
}
