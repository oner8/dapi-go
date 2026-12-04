package metadata

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testKey = "metadata-test-key"
const testSubject = `{"id":"37218278","url":"https://movie.douban.com/subject/37218278/","type":"tv","title":"测试剧集","original_title":"Test Series","year":"2026","intro":"<p>第一段</p><script>bad()</script><p>第二段</p>","pic":{"large":"https://img3.doubanio.com/view/photo/m_ratio_poster/public/test.webp"},"actors":[{"name":"甲"},{"name":"乙"},{"name":"丙"}],"directors":[{"name":"导演甲"}],"genres":["剧情"],"countries":["英国"],"languages":["英语"],"aka":["旧别名"],"pubdate":["2026-09-06(美国)"],"durations":["52分钟"],"episodes_count":6,"rating":{"value":8.4,"count":123,"max":10}}`
const testCredits = `{"directors":[{"name":"导演甲"}],"actors":[{"name":"甲"},{"name":"丁"}],"total":3}`
const testDescription = `<html><title>测试剧集</title><table><tr><td>片名</td><td>测试剧集</td></tr><tr><td>编剧</td><td>编剧甲 / 编剧乙</td></tr><tr><td>主演</td><td>甲 / 乙</td></tr><tr><td>又名</td><td>别名一 / 别名二</td></tr><tr><td>首播</td><td>2026-09-06(美国) / 2026-09-26(英国)</td></tr><tr><td>IMDb</td><td>tt35617054</td></tr><tr><td>每集</td><td>52分钟</td></tr></table></html>`

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func mockResponse(r *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

func testProvider(t *testing.T, modify func(*http.Request) (int, string, bool)) (*Provider, *atomic.Int32) {
	t.Helper()
	p, err := NewProvider(testKey, "")
	if err != nil {
		t.Fatal(err)
	}
	count := &atomic.Int32{}
	p.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		count.Add(1)
		if r.URL.Host == "frodo.douban.com" {
			q := r.URL.Query()
			if q.Get("apiKey") != appKey || q.Get("_sig") != signature(r.URL.Path, q.Get("_ts"), appSecret) || q.Get("os_rom") != "android" {
				t.Error("missing or invalid app protocol parameters")
			}
		}
		if modify != nil {
			if status, body, ok := modify(r); ok {
				return mockResponse(r, status, body), nil
			}
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/celebrities"):
			return mockResponse(r, 200, testCredits), nil
		case strings.HasSuffix(r.URL.Path, "/desc"):
			return mockResponse(r, 200, testDescription), nil
		default:
			return mockResponse(r, 200, testSubject), nil
		}
	})
	return p, count
}

func request(p *Provider, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Header.Set("Authorization", "Bearer "+testKey)
	w := httptest.NewRecorder()
	p.Handler().ServeHTTP(w, r)
	return w
}

func decodeResult(t *testing.T, w *httptest.ResponseRecorder) result {
	t.Helper()
	var r result
	if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	return r
}

func TestSignatureKnownVector(t *testing.T) {
	if got := signature("/api/v2/movie/1292052", "1700000000", "testsecret"); got != "sXZzfKdhVKene/msyNvxGUEfZRc=" {
		t.Fatalf("unexpected signature %q", got)
	}
}

func TestCompleteMetadataAndRatingReuse(t *testing.T) {
	p, calls := testProvider(t, nil)
	w := request(p, "/douban/37218278")
	r := decodeResult(t, w)
	if w.Code != 200 || r.Status != "ok" || r.Data == nil {
		t.Fatalf("metadata status=%d result=%+v", w.Code, r)
	}
	m := r.Data
	if strings.Join(m.Actors, ",") != "甲,丁,乙,丙" || len(m.Writers) != 2 || len(m.Aliases) != 3 || len(m.ReleaseDates) != 2 || *m.IMDbID != "tt35617054" {
		t.Fatalf("incomplete metadata: %+v", m)
	}
	if *m.Summary != "第一段\n第二段" || m.Runtime.Kind != "episode" || *m.EpisodeCount != 6 {
		t.Fatalf("invalid summary/runtime: %+v", m)
	}
	if r.Cached || r.FetchedAt == nil || r.AttemptedAt != nil {
		t.Fatalf("invalid provenance: %+v", r)
	}
	second := decodeResult(t, request(p, "/douban/37218278"))
	if !second.Cached || !second.FetchedAt.Equal(*r.FetchedAt) {
		t.Fatal("cache changed successful fetch time")
	}
	score := decodeResult(t, request(p, "/ratings/douban/37218278"))
	if !score.Cached || score.Status != "ok" || *score.Rating.Votes != 123 || *score.Rating.Score != 8.4 || calls.Load() != 3 {
		t.Fatalf("rating did not reuse fetch: %+v calls=%d", score, calls.Load())
	}
}

func TestFailureSemantics(t *testing.T) {
	tests := []struct {
		name, body, status, code string
		http                     int
	}{
		{"challenge", "<html>安全检查</html>", "fetch_failed", "upstream_challenge", 200},
		{"broken JSON", "{", "parse_failed", "invalid_json", 200},
		{"wrong id", strings.Replace(testSubject, `"id":"37218278"`, `"id":"1292052"`, 1), "identity_mismatch", "subject_id_mismatch", 200},
		{"wrong URL", strings.Replace(testSubject, "/subject/37218278/", "/subject/1292052/", 1), "identity_mismatch", "subject_url_mismatch", 200},
		{"access denied", `{"msg":"secret credential upstream error"}`, "fetch_failed", "upstream_unavailable", 403},
		{"other bad request", `{"code":1287,"msg":"invalid_request"}`, "fetch_failed", "upstream_unavailable", 400},
		{"app rejected", `{"code":997,"msg":"secret app key"}`, "fetch_failed", "upstream_rejected", 200},
		{"ambiguous 404", "", "fetch_failed", "upstream_unavailable", 404},
		{"missing score", strings.Replace(testSubject, `"value":8.4,`, "", 1), "parse_failed", "invalid_rating", 200},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, _ := testProvider(t, func(r *http.Request) (int, string, bool) { return tt.http, tt.body, true })
			w := request(p, "/ratings/douban/37218278")
			r := decodeResult(t, w)
			if w.Code != 502 || r.Status != tt.status || r.Error == nil || r.Error.Code != tt.code || r.FetchedAt != nil || r.AttemptedAt == nil {
				t.Fatalf("wrong failure response: status=%d result=%+v", w.Code, r)
			}
			for _, secret := range []string{"secret", appKey, appSecret, "_sig", testKey} {
				if strings.Contains(w.Body.String(), secret) {
					t.Fatal("response leaked credential or upstream error")
				}
			}
		})
	}
}

func TestUnratedIsNotZero(t *testing.T) {
	p, _ := testProvider(t, func(*http.Request) (int, string, bool) {
		return 200, strings.Replace(testSubject, `"value":8.4,"count":123`, `"value":0,"count":0`, 1), true
	})
	w := request(p, "/ratings/douban/37218278")
	r := decodeResult(t, w)
	if w.Code != 200 || r.Status != "unrated" || r.Rating.Score != nil || r.Rating.Votes != nil || r.Rating.Average != nil {
		t.Fatalf("zero manufactured: %+v", r)
	}
}

func TestRateLimitCooldown(t *testing.T) {
	for _, tc := range []struct {
		status     int
		body       string
		retryAfter string
	}{
		{429, "", "60"},
		{400, `{"code":1309,"msg":"subject_ip_rate_limit"}`, "600"},
	} {
		p, calls := testProvider(t, func(*http.Request) (int, string, bool) { return tc.status, tc.body, true })
		for i := 0; i < 2; i++ {
			w := request(p, "/ratings/douban/37218278")
			if w.Code != 503 || decodeResult(t, w).Error.Code != "upstream_rate_limited" || w.Header().Get("Retry-After") != tc.retryAfter {
				t.Fatal("rate limit not preserved")
			}
		}
		if calls.Load() != 1 {
			t.Fatal("cooldown still contacted upstream")
		}
	}
}

func TestExpiredCacheDoesNotHideFailure(t *testing.T) {
	var broken atomic.Bool
	p, _ := testProvider(t, func(*http.Request) (int, string, bool) { return 403, "", broken.Load() })
	first := decodeResult(t, request(p, "/ratings/douban/37218278"))
	if first.Status != "ok" {
		t.Fatal("first fetch failed")
	}
	p.mu.Lock()
	entry := p.cache["rating/37218278"]
	entry.expires = time.Now().Add(-time.Second)
	p.cache["rating/37218278"] = entry
	p.mu.Unlock()
	broken.Store(true)
	w := request(p, "/ratings/douban/37218278")
	r := decodeResult(t, w)
	if w.Code != 502 || r.FetchedAt != nil || r.Cached || r.Status != "fetch_failed" {
		t.Fatal("stale snapshot masqueraded as new success")
	}
}

func TestConcurrentRequestsShareFetch(t *testing.T) {
	p, calls := testProvider(t, nil)
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if w := request(p, "/douban/37218278"); w.Code != 200 {
				t.Errorf("status=%d", w.Code)
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 3 {
		t.Fatalf("duplicated upstream requests: %d", calls.Load())
	}
}

func TestAuthAndInputBeforeUpstream(t *testing.T) {
	p, calls := testProvider(t, nil)
	w := httptest.NewRecorder()
	p.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/douban/37218278", nil))
	if w.Code != 401 {
		t.Fatal("missing authentication accepted")
	}
	for _, path := range []string{"/douban/0", "/douban/abc", "/douban/37218278?url=http://localhost", "/douban/1234567890123"} {
		if w := request(p, path); w.Code != 400 {
			t.Fatalf("accepted invalid input %s", path)
		}
	}
	r := httptest.NewRequest("POST", "/douban/37218278", nil)
	r.Header.Set("Authorization", "Bearer "+testKey)
	w = httptest.NewRecorder()
	p.Handler().ServeHTTP(w, r)
	if w.Code != 405 || calls.Load() != 0 {
		t.Fatal("invalid request reached upstream")
	}
}

func TestPosterBoundaries(t *testing.T) {
	for _, target := range []string{"http://img3.doubanio.com/view/photo/a", "https://127.0.0.1/view/photo/a", "https://img3.doubanio.com.evil.test/view/photo/a", "https://user:pass@img3.doubanio.com/view/photo/a", "https://img3.doubanio.com:443/view/photo/a", "https://img3.doubanio.com/not-a-poster"} {
		if validPoster(target) {
			t.Fatalf("accepted unsafe poster %q", target)
		}
	}
	var imageBody bytes.Buffer
	if err := png.Encode(&imageBody, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{imageBody.String(), "<html>verification</html>"} {
		p, _ := testProvider(t, func(r *http.Request) (int, string, bool) { return 200, body, r.URL.Host == "img3.doubanio.com" })
		w := request(p, "/douban/37218278/poster")
		if strings.HasPrefix(body, "<") {
			if w.Code != 502 {
				t.Fatal("accepted non-image poster")
			}
		} else if w.Code != 200 || w.Header().Get("Content-Type") != "image/png" || !bytes.Equal(w.Body.Bytes(), imageBody.Bytes()) {
			t.Fatal("poster bytes changed")
		}
	}
}

func TestIncompleteAndMismatchedDetails(t *testing.T) {
	for _, tc := range []struct{ body, suffix, want string }{
		{strings.Replace(testDescription, "测试剧集</td>", "别的作品</td>", 1), "/desc", "identity_mismatch"},
		{`{"directors":[],"actors":[],"total":100}`, "/celebrities", "parse_failed"},
		{"<html>检查页</html>", "/desc", "parse_failed"},
	} {
		p, _ := testProvider(t, func(r *http.Request) (int, string, bool) {
			return 200, tc.body, strings.HasSuffix(r.URL.Path, tc.suffix)
		})
		w := request(p, "/douban/37218278")
		if r := decodeResult(t, w); w.Code != 502 || r.Status != tc.want || r.Data != nil {
			t.Fatalf("accepted incomplete/mismatched detail: %+v", r)
		}
	}
}

func TestDescriptionChallengeReturnsVerifiedPartialDetails(t *testing.T) {
	var challenged atomic.Bool
	challenged.Store(true)
	p, _ := testProvider(t, nil)
	base := p.client.Transport
	p.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "www.douban.com" && challenged.Load() {
			resp := mockResponse(r, http.StatusFound, "")
			resp.Header.Set("Location", "https://sec.douban.com/b?r=https%3A%2F%2Fwww.douban.com")
			return resp, nil
		}
		return base.RoundTrip(r)
	})
	w := request(p, "/douban/37218278")
	r := decodeResult(t, w)
	if w.Code != 200 || r.Status != "ok" || !r.Partial || r.Data == nil || r.Data.Title == nil || *r.Data.Title != "测试剧集" || len(r.Data.Actors) != 4 || len(r.Data.Writers) != 0 || r.Data.IMDbID != nil || len(r.Data.ReleaseDates) != 1 {
		t.Fatalf("verified source fields lost or blocked values invented: %+v", r)
	}
	if cached := decodeResult(t, request(p, "/douban/37218278")); !cached.Cached || !cached.Partial {
		t.Fatal("partial response cache marker lost")
	}
	challenged.Store(false)
	p.mu.Lock()
	entry := p.cache["detail/37218278"]
	entry.expires = time.Now().Add(-time.Second)
	p.cache["detail/37218278"] = entry
	p.mu.Unlock()
	w = request(p, "/douban/37218278")
	r = decodeResult(t, w)
	if w.Code != 200 || r.Partial || r.Data == nil || r.Data.IMDbID == nil || *r.Data.IMDbID != "tt35617054" || len(r.Data.Writers) != 2 {
		t.Fatalf("full description did not replace partial result: %+v", r)
	}
}

func TestUnknownValuesAndYearOnlyDate(t *testing.T) {
	var s subject
	_ = json.Unmarshal([]byte(testSubject), &s)
	s.Year, s.Intro, s.OriginalTitle, s.Pic.Large, s.Pubdate, s.Durations, s.EpisodesCount = "", "", "", "", []string{"2026"}, nil, 0
	m, err := makeMovie(s, credits{Directors: []person{}, Actors: []person{}, Total: new(int)}, map[string]string{})
	if err != nil || m.Year != nil || m.Summary != nil || m.Runtime != nil || m.EpisodeCount != nil || len(m.ReleaseDates) != 0 || m.Writers == nil || m.ReleaseDates == nil {
		t.Fatalf("unknown fields manufactured: %+v %v", m, err)
	}
}

func TestCanceledFetchDoesNotReachUpstream(t *testing.T) {
	p, calls := testProvider(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p.nextRequest = time.Now().Add(time.Second)
	_, err := p.fetch(ctx, frodoOrigin, 10)
	if err == nil || calls.Load() != 0 {
		t.Fatal("canceled request reached upstream")
	}
}

func TestCreditsPaginationAndMovieDates(t *testing.T) {
	var pages atomic.Int32
	p, _ := testProvider(t, func(r *http.Request) (int, string, bool) {
		if !strings.HasSuffix(r.URL.Path, "/celebrities") {
			return 0, "", false
		}
		pages.Add(1)
		if r.URL.Query().Get("count") != "100" {
			t.Error("credits page size missing")
		}
		if r.URL.Query().Get("start") == "0" {
			return 200, `{"directors":[{"name":"导演"}],"actors":[{"name":"第一页"}],"total":101}`, true
		}
		if r.URL.Query().Get("start") != "100" {
			t.Error("invalid credits offset")
		}
		return 200, `{"directors":[],"actors":[{"name":"第二页"}],"total":101}`, true
	})
	c, err := p.getCredits(context.Background(), "movie", "1292052")
	if err != nil || pages.Load() != 2 || len(c.Actors) != 2 {
		t.Fatalf("credits truncated: %+v %v", c, err)
	}
	var s subject
	_ = json.Unmarshal([]byte(testSubject), &s)
	s.Type, s.Pubdate = "movie", []string{"2026-08-28(中国大陆)"}
	m, err := makeMovie(s, c, map[string]string{"上映": "2026-08-28(中国大陆) / 1994-09-10(多伦多电影节) / 1994-10-14(美国)"})
	if err != nil || len(m.ReleaseDates) != 3 || m.ReleaseDates[1].Date != "1994-09-10" || m.Runtime.Kind != "film" || m.EpisodeCount != nil {
		t.Fatalf("movie dates lost: %+v %v", m, err)
	}
}

func TestRedirectsAreRestrictedAndResigned(t *testing.T) {
	for _, target := range []string{
		frodoOrigin + "/api/v2/tv/37218278?apiKey=do-not-forward",
		frodoOrigin + "/api/v2/tv/1292052",
		"https://evil.test/api/v2/tv/37218278",
		"https://sec.douban.com/c",
	} {
		p, _ := testProvider(t, nil)
		base := p.client.Transport
		var requests atomic.Int32
		p.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
			requests.Add(1)
			if r.URL.Host != "frodo.douban.com" || r.URL.Query().Get("apiKey") == "do-not-forward" {
				t.Fatal("unsafe redirect followed")
			}
			if strings.Contains(r.URL.Path, "/movie/") {
				resp := mockResponse(r, 301, "")
				resp.Header.Set("Location", target)
				return resp, nil
			}
			return base.RoundTrip(r)
		})
		w := request(p, "/ratings/douban/37218278")
		if strings.Contains(target, "do-not-forward") {
			if w.Code != 200 || requests.Load() != 2 {
				t.Fatal("canonical same-ID TV redirect rejected")
			}
		} else {
			if w.Code != 502 || requests.Load() != 1 {
				t.Fatal("unapproved redirect contacted")
			}
			if strings.Contains(target, "sec.douban.com") && decodeResult(t, w).Status != "fetch_failed" {
				t.Fatal("challenge misclassified as missing work")
			}
		}
	}
}

func TestBodySizeLimit(t *testing.T) {
	p, _ := testProvider(t, func(*http.Request) (int, string, bool) { return 200, strings.Repeat("x", 4<<20+1), true })
	w := request(p, "/ratings/douban/37218278")
	if w.Code != 502 || decodeResult(t, w).Error.Code != "upstream_body_invalid" {
		t.Fatal("oversized body accepted")
	}
}
