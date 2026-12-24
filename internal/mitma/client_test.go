package mitma

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AbrahamCete/movilidad-cli/internal/mitmatest"
)

func monthlyErr(c *Client) error {
	_, err := c.Monthly(context.Background(), MonthlyQuery{Limit: 1})
	return err
}

func TestValidateLoopbackBaseURL(t *testing.T) {
	good := map[string]string{
		"http://localhost:8080":     "http://localhost:8080",
		"http://LOCALHOST:8080/":    "http://localhost:8080",
		" http://127.0.0.1:1 ":      "http://127.0.0.1:1",
		"https://[::1]:443":         "https://[::1]:443",
		"http://[::ffff:127.0.0.1]": "http://127.0.0.1",
	}
	for in, want := range good {
		if got, err := ValidateLoopbackBaseURL(in); err != nil || got != want {
			t.Errorf("%q = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"", "  ", "localhost:80", "ftp://localhost", "http://example.com", "http://localhost.example.com",
		"http://127.0.0.1.nip.io", "http://user:pw@localhost", "http://localhost/path", "http://localhost?x=1",
		"http://localhost#f", "http://localhost:", "http://localhost:0", "http://localhost:99999", "http://10.0.0.1",
		"http://0.0.0.0", "http://loc\u202ealhost", "http://\u212aocalhost", "https://movilidad-opendata.mitma.es",
	} {
		var bad *ValidationError
		if got, err := ValidateLoopbackBaseURL(in); !errors.As(err, &bad) {
			t.Errorf("%q accepted as %q", in, got)
		}
	}
}

func TestInvalidBaseURLOptionFailsClosed(t *testing.T) {
	var bad *ValidationError
	if err := monthlyErr(NewClient(WithBaseURL("http://example.com"))); !errors.As(err, &bad) {
		t.Fatalf("err = %v", err)
	}
}

func TestRequestShape(t *testing.T) {
	c, srv := newTestClient(t)
	srv.Before = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.Header.Get("User-Agent") != UserAgent || r.Header.Get("Accept-Encoding") != "identity" || r.Header.Get("Cookie") != "" {
			t.Errorf("request = %s %v", r.Method, r.Header)
		}
		http.SetCookie(w, &http.Cookie{Name: "cookiesession1", Value: "x"})
		return false
	}
	if _, err := c.Zones(context.Background(), ZonesQuery{Limit: 1}); err != nil {
		t.Fatal(err)
	}
}

func TestLoopbackIgnoresProxyAndAcceptsMixedCaseLocalhost(t *testing.T) {
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxied.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "")
	srv := mitmatest.New(t)
	u, _ := url.Parse(srv.URL)
	c := NewClient(WithBaseURL("http://LOCALHOST:" + u.Port()))
	if tr := c.httpClient.Transport.(*http.Transport); tr.Proxy != nil {
		t.Error("loopback transport has a proxy")
	}
	if err := monthlyErr(c); err != nil || proxied.Load() != 0 {
		t.Fatalf("err = %v, proxied = %d", err, proxied.Load())
	}
}

func TestLoopbackDialerRefusesOtherHosts(t *testing.T) {
	dial := makeLoopbackDialContext(nil)
	for _, addr := range []string{"example.com:80", "10.0.0.1:80", "bad"} {
		if conn, err := dial(context.Background(), "tcp", addr); err == nil {
			conn.Close()
			t.Errorf("dialed %s", addr)
		}
	}
}

func TestStatusAndRetryPolicy(t *testing.T) {
	overflow := "99999999999999999999"
	tests := []struct {
		name       string
		status     int
		retryAfter []string
		hits       int32
		blocked    bool
	}{
		{"403", 403, nil, 1, true},
		{"429", 429, []string{"1"}, 1, true},
		{"400", 400, nil, 1, false},
		{"404", 404, nil, 1, false},
		{"500", 500, nil, 1, false},
		{"502", 502, nil, 1, false},
		{"504", 504, nil, 1, false},
		{"204", 204, nil, 1, false},
		{"503 without hint", 503, nil, 2, false},
		{"503 with zero", 503, []string{"0"}, 2, false},
		{"503 repeated equal", 503, []string{"0", "0"}, 2, false},
		{"503 past date", 503, []string{"Mon, 02 Jan 2006 15:04:05 GMT"}, 2, false},
		{"503 blank", 503, []string{""}, 1, false},
		{"503 conflicting", 503, []string{"0", "1"}, 1, false},
		{"503 too long", 503, []string{"6"}, 1, false},
		{"503 int64 overflow", 503, []string{overflow}, 1, false},
		{"503 duration overflow", 503, []string{"9223372036854775807"}, 1, false},
		{"503 negative", 503, []string{"-1"}, 1, false},
		{"503 fraction", 503, []string{"0.5"}, 1, false},
		{"503 far date", 503, []string{"Fri, 01 Jan 2100 00:00:00 GMT"}, 1, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, srv := newTestClient(t)
			srv.Before = func(w http.ResponseWriter, _ *http.Request) bool {
				for _, v := range tt.retryAfter {
					w.Header().Add("Retry-After", v)
				}
				w.WriteHeader(tt.status)
				return true
			}
			err := monthlyErr(c)
			var up *UpstreamError
			if !errors.As(err, &up) || up.StatusCode != tt.status || up.Blocked != tt.blocked {
				t.Fatalf("err = %#v", err)
			}
			if srv.Hits.Load() != tt.hits {
				t.Errorf("hits = %d, want %d", srv.Hits.Load(), tt.hits)
			}
		})
	}
}

func Test503ThenSuccess(t *testing.T) {
	c, srv := newTestClient(t)
	srv.Before = func(w http.ResponseWriter, _ *http.Request) bool {
		if srv.Hits.Load() == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		}
		return false
	}
	if _, err := c.Overnight(context.Background(), OvernightQuery{Date: "2025-12-08", Limit: 1}); err != nil {
		t.Fatal(err)
	}
}

func TestNetworkFailuresAreNotRetried(t *testing.T) {
	quiet := log.New(io.Discard, "", 0)
	t.Run("dropped connection", func(t *testing.T) {
		c, srv := newTestClient(t)
		srv.Before = func(http.ResponseWriter, *http.Request) bool { panic(http.ErrAbortHandler) }
		if err := monthlyErr(c); err == nil || srv.Hits.Load() != 1 {
			t.Fatalf("err = %v, hits = %d", err, srv.Hits.Load())
		}
	})
	t.Run("TLS", func(t *testing.T) {
		var conns atomic.Int32
		srv := httptest.NewUnstartedServer(http.NotFoundHandler())
		srv.Config.ErrorLog = quiet
		srv.StartTLS()
		defer srv.Close()
		c := NewClient(WithBaseURL(srv.URL))
		tr := c.httpClient.Transport.(*http.Transport)
		dial := tr.DialContext
		tr.DialContext = countingDial(dial, &conns)
		err := monthlyErr(c)
		if err == nil || !strings.Contains(err.Error(), "TLS") || conns.Load() != 1 {
			t.Fatalf("err = %v, connections = %d", err, conns.Load())
		}
	})
}

func TestDailyFileCaps(t *testing.T) {
	body := mitmatest.Gzip(mitmatest.Overnight)
	plain := int64(len(mitmatest.Overnight))
	tests := []struct {
		name               string
		compressed, plain  int64
		chunked, wantError bool
	}{
		{"exact limits", int64(len(body)), plain, false, false},
		{"exact limits chunked", int64(len(body)), plain, true, false},
		{"compressed by length", int64(len(body)) - 1, plain, false, true},
		{"compressed while reading", int64(len(body)) - 1, plain, true, true},
		{"decompressed", int64(len(body)), plain - 1, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, srv := newTestClient(t)
			c.maxCompressed, c.maxDecompressed = tt.compressed, tt.plain
			srv.Before = func(w http.ResponseWriter, _ *http.Request) bool {
				if tt.chunked {
					w.(http.Flusher).Flush()
				}
				return false
			}
			_, err := c.Overnight(context.Background(), OvernightQuery{Date: "2025-12-08", Limit: 10})
			if (err != nil) != tt.wantError || (err != nil && !strings.Contains(err.Error(), "size safety limit")) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestCorruptGzip(t *testing.T) {
	good := mitmatest.Gzip(mitmatest.Overnight)
	badSum := bytes.Clone(good)
	badSum[len(badSum)-6] ^= 0xff
	for name, body := range map[string][]byte{
		"not gzip":     []byte("<html>blocked</html>"),
		"truncated":    good[:len(good)/2],
		"bad checksum": badSum,
		"trailing":     append(bytes.Clone(good), "garbage-after-the-stream"...),
		"empty":        {},
	} {
		c, srv := newTestClient(t)
		srv.Bodies[mitmatest.OvernightPath] = body
		_, err := c.Overnight(context.Background(), OvernightQuery{Date: "2025-12-08", Limit: 10})
		var up *UpstreamError
		if !errors.As(err, &up) || srv.Hits.Load() != 1 {
			t.Errorf("%s: err = %v after %d requests", name, err, srv.Hits.Load())
		}
	}
}

func TestSmallBodyRejectsEncodingAndSize(t *testing.T) {
	c, srv := newTestClient(t)
	srv.Before = func(w http.ResponseWriter, _ *http.Request) bool {
		w.Header().Set("Content-Encoding", "gzip")
		return false
	}
	if err := monthlyErr(c); err == nil || !strings.Contains(err.Error(), "content encoding") {
		t.Errorf("encoding: %v", err)
	}
	c, srv = newTestClient(t)
	srv.Bodies[mitmatest.MonthlyPath] = make([]byte, maxSmallBodyBytes+1)
	if err := monthlyErr(c); err == nil || !strings.Contains(err.Error(), "size safety limit") {
		t.Errorf("size: %v", err)
	}
}

// TestDailyStreamKeepsMemoryFlat reads a 26 MB file and checks that the client never
// holds more than a small part of it.
func TestDailyStreamKeepsMemoryFlat(t *testing.T) {
	if testing.Short() {
		t.Skip("large stream")
	}
	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	_, _ = io.WriteString(zw, overnightHeader+"\n")
	chunk := []byte(strings.Repeat("20251208|2807901|28079|1.5\n", 40_000))
	for range 24 {
		_, _ = zw.Write(chunk)
	}
	_ = zw.Close()
	c, srv := newTestClient(t)
	srv.Bodies[mitmatest.OvernightPath] = zipped.Bytes()

	var peak atomic.Uint64
	stop, stopped := make(chan struct{}), make(chan struct{})
	var base runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&base)
	go func() {
		defer close(stopped)
		for {
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			peak.Store(max(peak.Load(), m.HeapAlloc))
			select {
			case <-stop:
				return
			case <-time.After(2 * time.Millisecond):
			}
		}
	}()
	res, err := c.Overnight(context.Background(), OvernightQuery{Date: "2025-12-08", Limit: 5})
	close(stop)
	<-stopped
	if err != nil || res.TotalMatched != 24*40_000 || len(res.Rows) != 5 {
		t.Fatalf("result = %+v, %v", res, err)
	}
	if grown := int64(peak.Load()) - int64(base.HeapAlloc); grown > 8<<20 {
		t.Errorf("heap grew by %d bytes", grown)
	}
}

func TestRedirectGuard(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("cross-origin redirect was followed")
	}))
	defer other.Close()
	tests := []struct {
		name, location string
		ok             bool
	}{
		{"same path", mitmatest.MonthlyPath, true},
		{"cross origin", other.URL + mitmatest.MonthlyPath, false},
		{"other path", mitmatest.ZoneMapPath, false},
		{"added query", mitmatest.MonthlyPath + "?x=1", false},
		{"bare question mark", mitmatest.MonthlyPath + "?", false},
		{"fragment", mitmatest.MonthlyPath + "#x", false},
		{"encoded slash", strings.Replace(mitmatest.MonthlyPath, "/datos", "%2Fdatos", 1), false},
		{"dot segments", "/x/.." + mitmatest.MonthlyPath, false},
		{"credentials", "http://user:pw@{host}" + mitmatest.MonthlyPath, false},
		{"other scheme", "https://{host}" + mitmatest.MonthlyPath, false},
		{"malformed", "http://[::1", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, srv := newTestClient(t)
			srv.Before = func(w http.ResponseWriter, r *http.Request) bool {
				if srv.Hits.Load() > 1 {
					return false
				}
				w.Header().Set("Location", strings.Replace(tt.location, "{host}", r.Host, 1))
				w.WriteHeader(http.StatusFound)
				return true
			}
			err := monthlyErr(c)
			if (err == nil) != tt.ok {
				t.Fatalf("err = %v", err)
			}
			if !tt.ok && srv.Hits.Load() != 1 {
				t.Errorf("hits = %d", srv.Hits.Load())
			}
		})
	}

	t.Run("listing query must not change", func(t *testing.T) {
		c, srv := newTestClient(t)
		srv.Before = func(w http.ResponseWriter, r *http.Request) bool {
			w.Header().Set("Location", "/?list-type=2&prefix=other%2F")
			w.WriteHeader(http.StatusFound)
			return true
		}
		if _, err := c.Dates(context.Background(), DatesQuery{Dataset: "people", Month: "2024-12"}); err == nil || srv.Hits.Load() != 1 {
			t.Fatalf("err = %v, hits = %d", err, srv.Hits.Load())
		}
	})
	t.Run("loop", func(t *testing.T) {
		c, srv := newTestClient(t)
		srv.Before = func(w http.ResponseWriter, r *http.Request) bool {
			w.Header().Set("Location", r.URL.String())
			w.WriteHeader(http.StatusFound)
			return true
		}
		if err := monthlyErr(c); err == nil || srv.Hits.Load() != maxRedirects+1 {
			t.Fatalf("err = %v, hits = %d", err, srv.Hits.Load())
		}
	})
}

func TestErrorsDoNotLeakURLs(t *testing.T) {
	c, srv := newTestClient(t)
	srv.Close()
	if err := monthlyErr(c); err == nil || strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("err = %v", err)
	}
}

func TestDeadlineAndCancellation(t *testing.T) {
	c, srv := newTestClient(t)
	srv.Before = func(_ http.ResponseWriter, r *http.Request) bool { <-r.Context().Done(); return true }
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.Monthly(ctx, MonthlyQuery{Limit: 1}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel2)
	if _, err := c.Overnight(ctx2, OvernightQuery{Date: "2025-12-08", Limit: 1}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestCacheCoalescesConcurrentRequests(t *testing.T) {
	c, srv := newTestClient(t)
	release := make(chan struct{})
	srv.Before = func(http.ResponseWriter, *http.Request) bool { <-release; return false }
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := monthlyErr(c); err != nil {
				t.Error(err)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if srv.Hits.Load() != 1 {
		t.Fatalf("hits = %d", srv.Hits.Load())
	}
	res, err := c.Monthly(context.Background(), MonthlyQuery{Limit: 1})
	if err != nil || !res.Source.Cached {
		t.Fatalf("second read is not marked as cached: %+v, %v", res, err)
	}
}

func TestCacheSkipsErrorsAndMalformedBodies(t *testing.T) {
	c, srv := newTestClient(t)
	good := srv.Bodies[mitmatest.MonthlyPath]
	srv.Bodies[mitmatest.MonthlyPath] = []byte("oops")
	if monthlyErr(c) == nil {
		t.Fatal("malformed body accepted")
	}
	srv.Bodies[mitmatest.MonthlyPath] = good
	if err := monthlyErr(c); err != nil || srv.Hits.Load() != 2 {
		t.Fatalf("err = %v, hits = %d", err, srv.Hits.Load())
	}
}

func TestCacheWaitersSurviveACanceledOwner(t *testing.T) {
	c, srv := newTestClient(t)
	started := make(chan struct{})
	srv.Before = func(_ http.ResponseWriter, r *http.Request) bool {
		if srv.Hits.Load() == 1 {
			close(started)
			<-r.Context().Done()
			return true
		}
		return false
	}
	ownerCtx, cancelOwner := context.WithCancel(context.Background())
	owner, waiter := make(chan error, 1), make(chan error, 1)
	go func() { _, err := c.Monthly(ownerCtx, MonthlyQuery{Limit: 1}); owner <- err }()
	<-started
	go func() { waiter <- monthlyErr(c) }()
	time.Sleep(30 * time.Millisecond)
	cancelOwner()
	if err := <-owner; !errors.Is(err, context.Canceled) {
		t.Errorf("owner: %v", err)
	}
	if err := <-waiter; err != nil || srv.Hits.Load() != 2 {
		t.Errorf("waiter: %v after %d requests", err, srv.Hits.Load())
	}
}

func TestCacheExpiryAndLimits(t *testing.T) {
	now := time.Unix(0, 0)
	cache := newBodyCache(cacheTTL, 2, 10, func() time.Time { return now })
	loads := 0
	get := func(key string, size int) bool {
		_, cached, err := cache.get(context.Background(), key, func(context.Context) (payload, error) {
			loads++
			return payload{body: make([]byte, size)}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return cached
	}
	get("a", 4)
	now = now.Add(time.Minute)
	get("b", 4)
	now = now.Add(time.Minute)
	if !get("a", 4) {
		t.Error("a is not cached")
	}
	now = now.Add(time.Minute)
	get("c", 4) // evicts b, the least recently used
	if !get("a", 4) || get("b", 4) {
		t.Error("wrong entry evicted")
	}
	get("huge", 11)
	if get("huge", 11) || len(cache.entries) > 2 || cache.totalBytes > 10 {
		t.Errorf("limits broken: %d entries, %d bytes", len(cache.entries), cache.totalBytes)
	}
	now = now.Add(cacheTTL)
	if get("b", 4) {
		t.Error("expired entry served")
	}
}

func TestCacheOwnerPanicReleasesWaiters(t *testing.T) {
	cache := newBodyCache(cacheTTL, 2, 10, time.Now)
	func() {
		defer func() { _ = recover() }()
		_, _, _ = cache.get(context.Background(), "k", func(context.Context) (payload, error) { panic("boom") })
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, _, err := cache.get(ctx, "k", func(context.Context) (payload, error) { return payload{}, nil }); err != nil {
		t.Fatalf("key is still locked: %v", err)
	}
}

func TestHTTP1ALPNWithHTTP2Server(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 1 {
			t.Errorf("negotiated HTTP/%d, want HTTP/1.1", r.ProtoMajor)
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		_, _ = io.WriteString(w, mitmatest.Monthly)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	c := NewClient(WithBaseURL(srv.URL))
	tr := c.httpClient.Transport.(*http.Transport)
	if len(tr.TLSClientConfig.NextProtos) != 1 || tr.TLSClientConfig.NextProtos[0] != "http/1.1" {
		t.Fatalf("NextProtos = %v, want [http/1.1]", tr.TLSClientConfig.NextProtos)
	}
	tr.TLSClientConfig.RootCAs = srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs

	res, err := c.Monthly(context.Background(), MonthlyQuery{Limit: 10})
	if err != nil {
		t.Fatalf("Monthly against HTTP/2-capable TLS server failed: %v", err)
	}
	if len(res.Rows) == 0 {
		t.Fatalf("expected non-empty rows")
	}
}
