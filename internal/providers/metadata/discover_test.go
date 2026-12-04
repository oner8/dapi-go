package metadata

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestDiscoverDoubanCandidates(t *testing.T) {
	p, calls := testProvider(t, func(r *http.Request) (int, string, bool) {
		if r.URL.Path != "/api/v2/movie/recommend" {
			return 0, "", false
		}
		q := r.URL.Query()
		if q.Get("sort") != "R" || q.Get("start") != "20" || q.Get("count") != "3" {
			t.Errorf("unexpected discovery query: %v", q)
		}
		return 200, `{"total":500,"items":[{"id":"37218278","type":"movie","year":"2026"},{"title":"promo"},{"id":"12345678","type":"tv","year":"2026"}]}`, true
	})
	w := request(p, "/discover/douban/movie?start=20&count=3")
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var got discoveryResult
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status != "ok" || got.Scope != "recommendations" || got.Total != 500 || len(got.Items) != 1 || got.Items[0].ID != "37218278" || got.FetchedAt == nil || calls.Load() != 1 {
		t.Fatalf("unexpected discovery result: %+v", got)
	}
	for _, path := range []string{"/discover/douban/music?start=0&count=1", "/discover/douban/movie?start=0&count=51", "/discover/douban/movie?start=500&count=1", "/discover/douban/movie?start=0&count=1&url=http://localhost"} {
		if w := request(p, path); w.Code != 400 {
			t.Errorf("accepted invalid request %s: %d", path, w.Code)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("invalid requests reached upstream")
	}
}

func TestDiscoverDoubanRateLimit(t *testing.T) {
	p, _ := testProvider(t, func(r *http.Request) (int, string, bool) {
		if strings.HasSuffix(r.URL.Path, "/recommend") {
			return 429, ``, true
		}
		return 0, "", false
	})
	w := request(p, "/discover/douban/tv?start=0&count=1")
	if w.Code != 503 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("limit not propagated: %d %s", w.Code, w.Body.String())
	}
}
