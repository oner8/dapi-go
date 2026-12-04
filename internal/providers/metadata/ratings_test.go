package metadata

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const ratingsTSV = "tconst\taverageRating\tnumVotes\ntt35617054\t7.7\t1327\ntt0111161\t9.3\t3254567\ntt0245429\t8.6\t989943\n"

func gzipRatings(t *testing.T, data string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write([]byte(data)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func ratingsProvider(t *testing.T, handle func(*http.Request) *http.Response) (*Provider, *atomic.Int32) {
	t.Helper()
	p, err := NewProvider(testKey, "")
	if err != nil {
		t.Fatal(err)
	}
	calls := &atomic.Int32{}
	p.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "" || r.URL.RawQuery != "" {
			t.Error("caller credentials or query forwarded upstream")
		}
		if r.URL.Host != "datasets.imdbws.com" && r.URL.Host != "www.rottentomatoes.com" {
			t.Error("unexpected rating source host")
		}
		return handle(r), nil
	})
	return p, calls
}

func TestIMDbDatasetLookupAndProvenance(t *testing.T) {
	body := gzipRatings(t, ratingsTSV)
	p, calls := ratingsProvider(t, func(r *http.Request) *http.Response {
		if r.URL.String() != imdbDatasetURL || r.Header.Get("Accept-Encoding") != "identity" {
			t.Error("unexpected dataset request")
		}
		resp := mockResponse(r, 200, string(body))
		resp.Header.Set("Last-Modified", "Mon, 19 Oct 2026 00:49:11 GMT")
		resp.Header.Set("X-Amz-Meta-Run-Date", "2026-10-18")
		return resp
	})
	first := decodeResult(t, request(p, "/ratings/imdb/tt0111161"))
	if first.Status != "ok" || first.Source != "imdb" || first.SourceID != "tt0111161" || first.SourceURL != "https://www.imdb.com/title/tt0111161/" || first.Cached || first.Rating == nil || *first.Rating.Score != 9.3 || *first.Rating.Votes != 3254567 || first.Rating.Scale != 10 || first.Rating.Average != nil || first.Data != nil || first.FetchedAt == nil || first.Dataset == nil || first.Dataset.URL != imdbDatasetURL || first.Dataset.LastModified == nil || first.Dataset.RunDate == nil || *first.Dataset.RunDate != "2026-10-18" {
		t.Fatalf("invalid IMDb result: %+v", first)
	}
	other := decodeResult(t, request(p, "/ratings/imdb/tt35617054"))
	missing := decodeResult(t, request(p, "/ratings/imdb/tt999999999"))
	if calls.Load() != 1 || !other.Cached || !other.FetchedAt.Equal(*first.FetchedAt) || *other.Rating.Score != 7.7 || missing.Status != "not_in_dataset" || missing.Error != nil || missing.Rating.Score != nil || missing.Rating.Votes != nil || missing.Dataset == nil {
		t.Fatal("dataset was re-downloaded or missing ID was misclassified")
	}
}

func TestIMDbRejectsCorruptDatasets(t *testing.T) {
	for _, data := range []string{
		"wrong\theader\n", "tconst\taverageRating\tnumVotes\n",
		strings.Replace(ratingsTSV, "tt35617054", "nm35617054", 1),
		strings.Replace(ratingsTSV, "7.7", "NaN", 1),
		strings.Replace(ratingsTSV, "7.7", "11", 1),
		strings.Replace(ratingsTSV, "1327", "0", 1),
		strings.Replace(ratingsTSV, "1327", "-1", 1),
		ratingsTSV + "tt0111161\t8.0\t10\n",
	} {
		if _, err := parseIMDb(gzipRatings(t, data)); err == nil {
			t.Fatalf("accepted corrupt TSV %q", data)
		}
	}
	good := gzipRatings(t, ratingsTSV)
	badChecksum := append([]byte(nil), good...)
	badChecksum[len(badChecksum)-8] ^= 1
	for _, data := range [][]byte{[]byte("<html>denied</html>"), good[:len(good)-4], badChecksum} {
		if _, err := parseIMDb(data); err == nil {
			t.Fatal("accepted invalid gzip or incomplete download")
		}
	}
}

func TestIMDbConcurrentIDsShareRefreshAndFailureIsFresh(t *testing.T) {
	body := gzipRatings(t, ratingsTSV)
	p, calls := ratingsProvider(t, func(r *http.Request) *http.Response { return mockResponse(r, 200, string(body)) })
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := "tt0111161"
			if i%2 == 0 {
				id = "tt0245429"
			}
			if w := request(p, "/ratings/imdb/"+id); w.Code != 200 {
				t.Errorf("concurrent query status=%d", w.Code)
			}
		}(i)
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatal("concurrent IDs downloaded separate datasets")
	}
	p.imdb.fetchedAt = time.Now().Add(-25 * time.Hour)
	p.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return mockResponse(r, 503, ""), nil
	})
	for _, id := range []string{"tt0111161", "tt0245429"} {
		w := request(p, "/ratings/imdb/"+id)
		r := decodeResult(t, w)
		if w.Code != 502 || r.Status != "fetch_failed" || r.AttemptedAt == nil || r.FetchedAt != nil || r.Dataset != nil || r.Rating != nil || r.Cached {
			t.Fatal("old IMDb snapshot hid refresh failure")
		}
	}
	if calls.Load() != 2 {
		t.Fatal("failed full download retried for each ID")
	}
}

func rtPage(path, typ, critics, aggregate string) string {
	if aggregate != "" {
		aggregate = `,"aggregateRating":` + aggregate
	}
	return fmt.Sprintf(`<link rel="canonical" href="https://www.rottentomatoes.com/%s"><script type="application/ld+json">{"@type":%q,"name":"Test title","url":"https://www.rottentomatoes.com/%s"%s}</script><script id="media-scorecard-json" type="application/json">{"criticsScore":%s,"audienceScore":{"score":99,"reviewCount":9999}}</script>`, path, typ, path, aggregate, critics)
}

const rtScored = `{"score":"89","reviewCount":147,"averageRating":"8.40","reviewsPageUrl":"/m/test/reviews"}`
const rtScoredAggregate = `{"name":"Tomatometer","ratingValue":"89","ratingCount":147,"reviewCount":147,"bestRating":"100"}`

func TestRTCriticsScoreAverageAndUnrated(t *testing.T) {
	for _, tc := range []struct{ path, typ, critics, agg, status string }{
		{"m/test", "Movie", rtScored, rtScoredAggregate, "ok"},
		{"m/test", "Movie", `{"scorePercent":"89%","reviewCount":147,"averageRating":"8.40","reviewsPageUrl":"/m/test/reviews"}`, rtScoredAggregate, "ok"},
		{"tv/test/s01", "TVSeason", `{"score":75,"reviewCount":8,"averageRating":"7.20"}`, `{"name":"Tomatometer","ratingValue":"75","ratingCount":8}`, "ok"},
		{"tv/test", "TVSeries", `{"score":0,"reviewCount":12}`, `{"name":"Tomatometer","ratingValue":0,"ratingCount":12}`, "ok"},
		{"m/future", "Movie", `{"reviewCount":0}`, "", "unrated"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			p, calls := ratingsProvider(t, func(r *http.Request) *http.Response {
				if r.URL.Path != "/"+tc.path {
					t.Error("caller path not preserved")
				}
				return mockResponse(r, 200, rtPage(tc.path, tc.typ, tc.critics, tc.agg))
			})
			path := "/ratings/rt?path=" + tc.path
			w := request(p, path)
			r := decodeResult(t, w)
			if w.Code != 200 || r.Source != "rt" || r.SourceID != tc.path || r.Status != tc.status || r.FetchedAt == nil || r.Cached || r.Rating.Scale != 100 || r.Data != nil {
				t.Fatalf("invalid RT response %+v", r)
			}
			if tc.path == "m/test" && (*r.Rating.Score != 89 || *r.Rating.Votes != 147 || *r.Rating.Average != 8.4 || *r.Rating.AverageScale != 10) {
				t.Fatal("critics percentage, average or audience data mixed")
			}
			if tc.path == "tv/test" && (*r.Rating.Score != 0 || r.Rating.Average != nil || r.Rating.AverageScale != nil) {
				t.Fatal("zero percent or unavailable average changed")
			}
			if r.Status == "unrated" && (r.Rating.Score != nil || r.Rating.Votes != nil || r.Rating.Average != nil) {
				t.Fatal("unrated became zero-rated")
			}
			cached := decodeResult(t, request(p, path))
			if calls.Load() != 1 || !cached.Cached || !cached.FetchedAt.Equal(*r.FetchedAt) {
				t.Fatal("RT cache not reused")
			}
		})
	}
}

func TestRTRejectsMissingConflictingAndWrongIdentity(t *testing.T) {
	good := rtPage("m/test", "Movie", rtScored, rtScoredAggregate)
	for _, body := range []string{
		`<html>Verify you are human</html>`,
		strings.Replace(good, "media-scorecard-json", "missing", 1),
		strings.Replace(good, "criticsScore", "audienceAll", 1),
		strings.Replace(good, `"89"`, `"not a score"`, 1),
		strings.Replace(good, `"8.40"`, `"NaN"`, 1),
		strings.Replace(good, `"8.40"`, `"89"`, 1),
		strings.Replace(good, `"reviewCount":147`, `"reviewCount":148`, 1),
		strings.Replace(good, `"reviewCount":147`, `"reviewCount":0`, -1),
		strings.Replace(good, `"Tomatometer"`, `"Popcornmeter"`, 1),
		strings.Replace(good, "https://www.rottentomatoes.com/m/test", "https://www.rottentomatoes.com/m/wrong", 1),
		rtPage("tv/test/s02", "TVSeason", `{"score":75,"reviewCount":8}`, ""),
		rtPage("m/test", "TVSeason", rtScored, ""),
		rtPage("m/test", "Movie", `{"reviewCount":4}`, ""),
	} {
		if _, _, err := parseRT([]byte(body), "m/test"); err == nil {
			t.Fatal("accepted a challenge, conflicting score, or wrong identity")
		}
	}
	_, _, err := parseRT([]byte(rtPage("tv/test/s02", "TVSeason", `{"reviewCount":0}`, "")), "tv/test/s01")
	if err == nil || err.status != "identity_mismatch" {
		t.Fatal("different season accepted")
	}
}

func TestRatingSourceValidationAuthenticationAndCooldown(t *testing.T) {
	p, calls := ratingsProvider(t, func(r *http.Request) *http.Response {
		resp := mockResponse(r, 429, "")
		resp.Header.Set("Retry-After", "120")
		return resp
	})
	for _, path := range []string{
		"/ratings/imdb/tt1", "/ratings/imdb/tt00111161", "/ratings/imdb/tt0111161?key=x",
		"/ratings/rt", "/ratings/rt?path=m/test&extra=x", "/ratings/rt?path=m/test&path=m/other",
		"/ratings/rt?path=https://evil.test/m/test", "/ratings/rt?path=m/../private", "/ratings/rt?path=tv/test/s01/e01",
		"/ratings/rt?path=m%2Ftest%3Fsecret=x", "/ratings/rt?path=m/test%00",
	} {
		if w := request(p, path); w.Code != 400 {
			t.Fatalf("accepted invalid path %s", path)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("invalid rating input reached upstream")
	}
	for i := 0; i < 2; i++ {
		w := request(p, "/ratings/rt?path=m/test")
		if w.Code != 503 || w.Header().Get("Retry-After") == "" || decodeResult(t, w).Status != "fetch_failed" {
			t.Fatal("RT cooldown ignored")
		}
	}
	if calls.Load() != 1 {
		t.Fatal("RT requested during cooldown")
	}
	request(p, "/ratings/imdb/tt0111161")
	if calls.Load() != 2 {
		t.Fatal("RT cooldown blocked IMDb")
	}
}

func TestRatingSourceErrorsAndCanceledIMDbWait(t *testing.T) {
	for _, status := range []int{302, 403, 404, 503} {
		p, _ := ratingsProvider(t, func(r *http.Request) *http.Response { return mockResponse(r, status, "unavailable") })
		r := decodeResult(t, request(p, "/ratings/rt?path=m/test"))
		if r.Error == nil || r.FetchedAt != nil || r.AttemptedAt == nil || r.Status == "not_found" || r.Status == "unrated" {
			t.Fatal("HTTP error became missing or unrated")
		}
	}
	p, _ := NewProvider(testKey, "")
	p.imdbLoading = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := p.loadIMDb(ctx, "tt0111161")
	if r.Error == nil || r.Source != "imdb" || r.SourceID != "tt0111161" {
		t.Fatal("canceled wait lost provenance")
	}
	p.imdbLoading = nil
	p.client.Transport = transportFunc(func(*http.Request) (*http.Response, error) { return nil, io.ErrUnexpectedEOF })
	r = p.loadIMDb(context.Background(), "tt0111161")
	if r.Error == nil || r.Status != "fetch_failed" {
		t.Fatal("transport error ignored")
	}
}

func TestRTExpiredCacheDoesNotHideParseFailure(t *testing.T) {
	p, _ := ratingsProvider(t, func(r *http.Request) *http.Response {
		return mockResponse(r, 200, rtPage("m/test", "Movie", rtScored, rtScoredAggregate))
	})
	request(p, "/ratings/rt?path=m/test")
	entry := p.cache["rating/rt/m/test"]
	entry.expires = time.Now().Add(-time.Second)
	p.cache["rating/rt/m/test"] = entry
	p.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		return mockResponse(r, 200, "<html>challenge</html>"), nil
	})
	w := request(p, "/ratings/rt?path=m/test")
	r := decodeResult(t, w)
	if w.Code != 502 || r.Status != "parse_failed" || r.Rating != nil || r.Cached || r.FetchedAt != nil {
		t.Fatal("RT old score hid parse failure")
	}
	var raw map[string]interface{}
	if json.Unmarshal(w.Body.Bytes(), &raw) != nil || raw["error"] == nil {
		t.Fatal("missing stable failure")
	}
}
