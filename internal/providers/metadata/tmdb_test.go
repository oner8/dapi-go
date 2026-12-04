package metadata

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const tmdbTestKey = "tmdb-upstream-private-key"
const tmdbMovieFixture = `{
 "id":278,"title":"测试电影","original_title":"Test Movie","overview":"<p>第一段</p><script>bad()</script><p>第二段</p>",
 "release_date":"1994-09-23","runtime":142,"poster_path":"/poster.jpg","imdb_id":"tt0111161","vote_average":9.5,"vote_count":100,
 "genres":[{"id":18,"name":"剧情"}],"production_countries":[{"iso_3166_1":"US","name":"United States"}],"spoken_languages":[{"name":"English"}],
 "credits":{"id":278,"cast":[{"name":"演员甲"},{"name":"演员乙"},{"name":"演员丙"},{"name":"演员丁"}],"crew":[{"name":"导演甲","job":"Director","department":"Directing"},{"name":"编剧甲","job":"Screenplay","department":"Writing"},{"name":"原著作者","job":"Novel","department":"Writing"},{"name":"制片人","job":"Producer","department":"Production"}]},
 "alternative_titles":{"id":278,"titles":[{"title":"别名甲"},{"title":"别名乙"},{"title":"别名甲"}]},
 "external_ids":{"id":278,"imdb_id":"tt0111161"},
 "release_dates":{"id":278,"results":[{"iso_3166_1":"US","release_dates":[{"release_date":"1994-09-10T00:00:00.000Z"},{"release_date":"1994-09-23T00:00:00.000Z"},{"release_date":"1994-09-23T00:00:00.000Z"}]},{"iso_3166_1":"CN","release_dates":[{"release_date":"2026-08-28T00:00:00.000Z"}]}]}
}`
const tmdbTVFixture = `{
 "id":278,"name":"测试剧集","original_name":"Test Series","overview":"剧集简介","first_air_date":"2008-01-20","number_of_episodes":62,"episode_run_time":[45,52],"poster_path":"/tv.jpg",
 "origin_country":["US"],"genres":[{"name":"剧情"}],"spoken_languages":[{"name":"English"}],"created_by":[{"name":"仅任创作者"}],
 "credits":{"cast":[{"name":"仅最新一季演员"}],"crew":[]},
 "aggregate_credits":{"id":278,"cast":[{"name":"早期演员"},{"name":"后期演员"}],"crew":[{"name":"导演乙","department":"Directing","jobs":[{"job":"Director"}]},{"name":"编剧乙","department":"Writing","jobs":[{"job":"Writer"},{"job":"Story"}]}]},
 "alternative_titles":{"id":278,"results":[{"title":"剧集别名"}]},"external_ids":{"id":278,"imdb_id":"tt0903747"}
}`

func tmdbProvider(t *testing.T, modify func(*http.Request) *http.Response) (*Provider, *atomic.Int32) {
	t.Helper()
	p, err := NewProvider(testKey, tmdbTestKey)
	if err != nil {
		t.Fatal(err)
	}
	calls := &atomic.Int32{}
	p.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "" {
			t.Error("gateway authorization forwarded upstream")
		}
		if r.URL.Host == "api.themoviedb.org" {
			query := r.URL.Query()
			if query.Get("api_key") != tmdbTestKey || query.Get("language") != "zh-CN" {
				t.Error("missing TMDB key or language")
			}
			if !strings.Contains(query.Get("append_to_response"), "external_ids") {
				t.Error("append_to_response missing")
			}
		}
		if r.URL.Host == "image.tmdb.org" && r.URL.Query().Get("api_key") != "" {
			t.Error("TMDB key leaked to image CDN")
		}
		if modify != nil {
			if resp := modify(r); resp != nil {
				return resp, nil
			}
		}
		if r.URL.Host == "frodo.douban.com" {
			return mockResponse(r, 200, testSubject), nil
		}
		body := tmdbMovieFixture
		if strings.Contains(r.URL.Path, "/tv/") {
			body = tmdbTVFixture
		}
		return mockResponse(r, 200, body), nil
	})
	return p, calls
}

func TestTMDBMovieAndTVUseSameContract(t *testing.T) {
	p, calls := tmdbProvider(t, nil)
	for _, typ := range []string{"movie", "tv"} {
		w := request(p, "/tmdb/"+typ+"/278")
		r := decodeResult(t, w)
		if w.Code != 200 || r.Status != "ok" || r.Source != "tmdb" || r.SourceID != typ+"/278" || r.Data == nil || r.FetchedAt == nil || r.Cached {
			t.Fatalf("invalid response: status=%d result=%+v", w.Code, r)
		}
		m := r.Data
		if r.SourceURL != "https://www.themoviedb.org/"+typ+"/278" || m.Title == nil || m.OriginalTitle == nil || m.IMDbID == nil || r.Rating != nil {
			t.Fatal("contract or provenance mismatch")
		}
		if strings.Contains(w.Body.String(), "vote_average") || strings.Contains(w.Body.String(), "vote_count") {
			t.Fatal("TMDB scores mixed into metadata")
		}
		if typ == "movie" {
			if *m.SourceType != "Movie" || *m.Year != 1994 || len(m.Actors) != 4 || len(m.Writers) != 2 || len(m.Directors) != 1 || len(m.Aliases) != 2 || len(m.ReleaseDates) != 3 || *m.ReleaseDates[2].Region != "CN" || m.EpisodeCount != nil || m.Runtime.Kind != "film" || *m.Summary != "第一段\n第二段" {
				t.Fatalf("incomplete movie mapping: %+v", m)
			}
		} else {
			if *m.SourceType != "TVSeries" || *m.EpisodeCount != 62 || strings.Join(m.Actors, ",") != "早期演员,后期演员" || strings.Join(m.Directors, ",") != "导演乙" || strings.Join(m.Writers, ",") != "编剧乙" || m.Runtime.Kind != "episode" || m.Runtime.Text != "45分钟 / 52分钟" || m.ReleaseDates[0].Region != nil || m.Regions[0] != "US" {
				t.Fatalf("incomplete series mapping: %+v", m)
			}
		}
		cached := decodeResult(t, request(p, "/tmdb/"+typ+"/278"))
		if !cached.Cached || !cached.FetchedAt.Equal(*r.FetchedAt) {
			t.Fatal("cache changed provenance")
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("movie and TV cache collided or redundant calls=%d", calls.Load())
	}
}

func TestTMDBErrorsAndCredentialRedaction(t *testing.T) {
	for _, tc := range []struct {
		name               string
		http               int
		body, status, code string
		want               int
	}{
		{"not found", 404, `{"success":false,"status_code":34}`, "not_found", "upstream_not_found", 404},
		{"ambiguous 404", 404, `<html>not found</html>`, "fetch_failed", "upstream_unavailable", 502},
		{"unauthorized", 401, `{"success":false,"status_message":"` + tmdbTestKey + `"}`, "fetch_failed", "upstream_unauthorized", 502},
		{"service failure", 503, tmdbTestKey, "fetch_failed", "upstream_unavailable", 502},
		{"redirect", 302, "", "identity_mismatch", "upstream_redirect", 502},
		{"invalid JSON", 200, "{", "parse_failed", "invalid_json", 502},
		{"logical failure", 200, `{"success":false,"status_code":7}`, "fetch_failed", "upstream_rejected", 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := tmdbProvider(t, func(r *http.Request) *http.Response { return mockResponse(r, tc.http, tc.body) })
			w := request(p, "/tmdb/movie/278")
			r := decodeResult(t, w)
			if w.Code != tc.want || r.Source != "tmdb" || r.Status != tc.status || r.Error == nil || r.Error.Code != tc.code || r.FetchedAt != nil || r.AttemptedAt == nil || r.Data != nil {
				t.Fatalf("invalid error: status=%d result=%+v", w.Code, r)
			}
			if strings.Contains(w.Body.String(), tmdbTestKey) || strings.Contains(w.Body.String(), testKey) {
				t.Fatal("credential leaked")
			}
		})
	}
}

func TestTMDBRejectsIncompleteAndWrongIdentity(t *testing.T) {
	for _, mutate := range []func(map[string]interface{}){
		func(d map[string]interface{}) { d["id"] = 999 },
		func(d map[string]interface{}) { d["external_ids"].(map[string]interface{})["id"] = 999 },
		func(d map[string]interface{}) { delete(d, "credits") },
		func(d map[string]interface{}) { delete(d, "alternative_titles") },
		func(d map[string]interface{}) { delete(d, "release_dates") },
		func(d map[string]interface{}) {
			d["name"] = d["title"]
			delete(d, "title")
			delete(d, "original_title")
		},
		func(d map[string]interface{}) { d["poster_path"] = "//evil.test/secret.jpg" },
		func(d map[string]interface{}) { d["poster_path"] = "/../private.jpg" },
		func(d map[string]interface{}) { d["release_date"] = "1994-99-99" },
	} {
		var d map[string]interface{}
		_ = json.Unmarshal([]byte(tmdbMovieFixture), &d)
		mutate(d)
		body, _ := json.Marshal(d)
		p, _ := tmdbProvider(t, func(r *http.Request) *http.Response { return mockResponse(r, 200, string(body)) })
		w := request(p, "/tmdb/movie/278")
		if w.Code != 502 || decodeResult(t, w).Data != nil {
			t.Fatal("accepted partial or mismatched metadata")
		}
	}
}

func TestTMDBUnknownFieldsAndUnregionalizedDate(t *testing.T) {
	var d tmdbDetails
	_ = json.Unmarshal([]byte(tmdbMovieFixture), &d)
	d.Overview, d.OriginalTitle, d.PosterPath, d.IMDbID, d.ExternalIDs.IMDbID, d.Runtime = "", "", "", "", "", 0
	d.Credits.Cast, d.Credits.Crew, d.AlternativeTitles.Titles, d.ReleaseDates.Results, d.Genres, d.ProductionCountries, d.SpokenLanguages = []person{}, []tmdbCrew{}, []tmdbTitle{}, d.ReleaseDates.Results[:0], nil, nil, nil
	m, err := mapTMDB(d, "movie")
	if err != nil || m.Summary != nil || m.OriginalTitle != nil || m.PosterSourceURL != nil || m.Runtime != nil || m.IMDbID != nil || len(m.ReleaseDates) != 1 || m.ReleaseDates[0].Region != nil || m.Directors == nil || m.Actors == nil || m.Genres == nil || m.Languages == nil {
		t.Fatalf("unknown data manufactured: %+v %v", m, err)
	}
	d.ReleaseDate = "2026"
	m, err = mapTMDB(d, "movie")
	if err != nil || *m.Year != 2026 || len(m.ReleaseDates) != 0 {
		t.Fatal("year-only date expanded")
	}
}

func TestTMDBRateLimitDoesNotBlockDouban(t *testing.T) {
	p, calls := tmdbProvider(t, func(r *http.Request) *http.Response {
		if r.URL.Host != "api.themoviedb.org" {
			return nil
		}
		resp := mockResponse(r, 429, "")
		resp.Header.Set("Retry-After", "120")
		return resp
	})
	for i := 0; i < 2; i++ {
		w := request(p, "/tmdb/movie/278")
		if w.Code != 503 || decodeResult(t, w).Error.Code != "upstream_rate_limited" || w.Header().Get("Retry-After") == "60" {
			t.Fatal("TMDB cooldown not respected")
		}
	}
	if calls.Load() != 1 {
		t.Fatal("TMDB contacted during cooldown")
	}
	if w := request(p, "/ratings/douban/37218278"); w.Code != 200 {
		t.Fatal("TMDB cooldown blocked Douban")
	}
}

func TestTMDBCacheCoalescingAndExpiry(t *testing.T) {
	p, calls := tmdbProvider(t, nil)
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if w := request(p, "/tmdb/movie/278"); w.Code != 200 {
				t.Errorf("status=%d", w.Code)
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatal("concurrent TMDB requests not merged")
	}
	p.mu.Lock()
	entry := p.cache["tmdb/movie/278"]
	entry.expires = time.Now().Add(-time.Second)
	p.cache["tmdb/movie/278"] = entry
	p.mu.Unlock()
	p.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) { return mockResponse(r, 403, ""), nil })
	r := decodeResult(t, request(p, "/tmdb/movie/278"))
	if r.Status != "fetch_failed" || r.FetchedAt != nil || r.Data != nil || r.Cached {
		t.Fatal("expired cache hid failure")
	}
}

func TestTMDBPosterAndMissingConfig(t *testing.T) {
	for _, body := range []string{"RIFF\x18\x00\x00\x00WEBPVP8 ", "<html>denied</html>"} {
		p, _ := tmdbProvider(t, func(r *http.Request) *http.Response {
			if r.URL.Host == "image.tmdb.org" {
				return mockResponse(r, 200, body)
			}
			return nil
		})
		w := request(p, "/tmdb/movie/278/poster")
		if strings.HasPrefix(body, "<") {
			if w.Code != 502 || decodeResult(t, w).Source != "tmdb" {
				t.Fatal("non-image poster accepted")
			}
		} else if w.Code != 200 || w.Body.String() != body || w.Header().Get("Content-Type") != "image/webp" {
			t.Fatal("poster response changed")
		}
	}
	p, _ := tmdbProvider(t, nil)
	p.tmdbKey = ""
	if w := request(p, "/tmdb/movie/278"); w.Code != 503 || decodeResult(t, w).Error.Code != "tmdb_not_configured" {
		t.Fatal("missing upstream key not reported")
	}
}

func TestTMDBValidationAndCanceledCacheWait(t *testing.T) {
	p, calls := tmdbProvider(t, nil)
	for _, path := range []string{"/tmdb/person/278", "/tmdb/movie/0", "/tmdb/movie/abc", "/tmdb/tv/2147483648", "/tmdb/movie/278?api_key=caller-supplied"} {
		if w := request(p, path); w.Code != 400 {
			t.Fatalf("invalid route accepted: %s", path)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("invalid input reached upstream")
	}
	p.flights["tmdb/movie/278"] = &flight{done: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := p.cached(ctx, "tmdb/movie/278", tmdbResponse("movie", "278"), func() result { t.Fatal("unexpected cache loader"); return result{} })
	if r.Source != "tmdb" || r.SourceID != "movie/278" || r.Error == nil {
		t.Fatal("canceled cache wait used Douban provenance")
	}
}

func TestTMDBTransportFailureIsRedacted(t *testing.T) {
	p, _ := tmdbProvider(t, nil)
	p.client.Transport = transportFunc(func(*http.Request) (*http.Response, error) { return nil, io.ErrUnexpectedEOF })
	w := request(p, "/tmdb/movie/278")
	if w.Code != 502 || strings.Contains(w.Body.String(), tmdbTestKey) {
		t.Fatal("transport failure was not sanitized")
	}
}
