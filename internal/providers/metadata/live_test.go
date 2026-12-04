package metadata

import (
	"net/http"
	"os"
	goruntime "runtime"
	"testing"
	"time"

	"dapi-go/internal/config"
)

func TestLiveRatings(t *testing.T) {
	if os.Getenv("DAPI_METADATA_LIVE_RATINGS") != "1" {
		t.Skip("set DAPI_METADATA_LIVE_RATINGS=1 to test IMDb and Rotten Tomatoes")
	}
	p, err := NewProvider(testKey, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"/ratings/imdb/tt0111161", "/ratings/imdb/tt35617054", "/ratings/imdb/tt0245429", "/ratings/imdb/tt0944947",
		"/ratings/rt?path=m/shawshank_redemption", "/ratings/rt?path=tv/marble_hall_murders/s01", "/ratings/rt?path=m/avengers_doomsday",
		"/ratings/rt?path=tv/breaking_bad",
	} {
		t.Run(path, func(t *testing.T) {
			start := time.Now()
			w := request(p, path)
			r := decodeResult(t, w)
			if w.Code != 200 || (r.Status != "ok" && r.Status != "unrated") || r.Rating == nil || r.FetchedAt == nil {
				t.Fatalf("live rating status=%d response=%s", w.Code, w.Body.String())
			}
			if r.Status == "ok" {
				if r.Rating.Score == nil || r.Rating.Votes == nil || *r.Rating.Votes <= 0 {
					t.Fatal("live score or count missing")
				}
				t.Logf("source=%s id=%s seconds=%.4f score=%.2f scale=%d votes=%d cached=%t", r.Source, r.SourceID, time.Since(start).Seconds(), *r.Rating.Score, r.Rating.Scale, *r.Rating.Votes, r.Cached)
				if r.Rating.Average != nil {
					t.Logf("average=%.2f average_scale=%d", *r.Rating.Average, *r.Rating.AverageScale)
				}
			} else {
				t.Logf("source=%s id=%s seconds=%.4f status=unrated", r.Source, r.SourceID, time.Since(start).Seconds())
			}
			cached := decodeResult(t, request(p, path))
			if !cached.Cached || cached.FetchedAt == nil || !cached.FetchedAt.Equal(*r.FetchedAt) {
				t.Fatal("live rating cache changed fetchedAt")
			}
		})
		if t.Failed() {
			break
		}
	}
	if p.imdb != nil {
		goruntime.GC()
		var mem goruntime.MemStats
		goruntime.ReadMemStats(&mem)
		t.Logf("IMDb records=%d index_bytes=%d process_heap_bytes=%d", len(p.imdb.entries), cap(p.imdb.entries)*24, mem.HeapAlloc)
	}
}

func TestLiveTMDB(t *testing.T) {
	if os.Getenv("DAPI_METADATA_LIVE_TMDB") != "1" {
		t.Skip("set DAPI_METADATA_LIVE_TMDB=1 to test TMDB using the private .env")
	}
	t.Setenv("METADATA_API_KEY", testKey)
	cfg, err := config.LoadConfigFromFile("../../../.env")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TMDBAPIKey == "" {
		t.Fatal("TMDB_API_KEY is not configured")
	}
	p, err := NewProvider(testKey, cfg.TMDBAPIKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ id, imdb string }{
		{"movie/278", "tt0111161"}, {"tv/1399", "tt0944947"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			start := time.Now()
			w := request(p, "/tmdb/"+tc.id)
			r := decodeResult(t, w)
			if w.Code != http.StatusOK || r.Status != "ok" || r.Source != "tmdb" || r.SourceID != tc.id || r.Data == nil {
				t.Fatalf("live TMDB status=%d response=%s", w.Code, w.Body.String())
			}
			m := r.Data
			if m.Title == nil || m.IMDbID == nil || *m.IMDbID != tc.imdb || len(m.Actors) == 0 || len(m.Directors) == 0 || len(m.Writers) == 0 || len(m.ReleaseDates) == 0 {
				t.Fatal("live TMDB metadata is incomplete or identifies the wrong title")
			}
			t.Logf("id=%s title=%s detail_seconds=%.3f actors=%d directors=%d writers=%d aliases=%d dates=%d", tc.id, *m.Title, time.Since(start).Seconds(), len(m.Actors), len(m.Directors), len(m.Writers), len(m.Aliases), len(m.ReleaseDates))
			cached := decodeResult(t, request(p, "/tmdb/"+tc.id))
			if !cached.Cached || cached.FetchedAt == nil || r.FetchedAt == nil || !cached.FetchedAt.Equal(*r.FetchedAt) {
				t.Fatal("live TMDB cache did not preserve fetchedAt")
			}
			start = time.Now()
			poster := request(p, "/tmdb/"+tc.id+"/poster")
			if poster.Code != http.StatusOK || poster.Body.Len() == 0 {
				t.Fatalf("live TMDB poster status=%d", poster.Code)
			}
			t.Logf("id=%s poster_seconds=%.3f poster_bytes=%d content_type=%s", tc.id, time.Since(start).Seconds(), poster.Body.Len(), poster.Header().Get("Content-Type"))
		})
		if t.Failed() {
			break
		}
	}
}

// Run explicitly from the deployment host; never contact live sources in the default suite.
func TestLiveDouban(t *testing.T) {
	if os.Getenv("DAPI_METADATA_LIVE") != "1" {
		t.Skip("set DAPI_METADATA_LIVE=1 to test the live source")
	}
	p, err := NewProvider(testKey, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ id, imdb string }{
		{"37218278", "tt35617054"}, {"1292052", "tt0111161"}, {"1291561", "tt0245429"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			start := time.Now()
			w := request(p, "/douban/"+tc.id)
			r := decodeResult(t, w)
			if w.Code != http.StatusOK || r.Status != "ok" || r.Data == nil {
				t.Fatalf("live metadata status=%d response=%s", w.Code, w.Body.String())
			}
			m := r.Data
			if m.Title == nil || len(m.Actors) == 0 || len(m.ReleaseDates) == 0 {
				t.Fatalf("live metadata incomplete: %+v", m)
			}
			if r.Partial {
				if m.IMDbID != nil || len(m.Writers) != 0 {
					t.Fatal("blocked H5 fields were fabricated")
				}
			} else if m.IMDbID == nil || *m.IMDbID != tc.imdb || len(m.Writers) == 0 {
				t.Fatalf("live H5 fields incomplete: %+v", m)
			}
			t.Logf("id=%s title=%s detail_seconds=%.3f partial=%t actors=%d writers=%d aliases=%d dates=%d", tc.id, *m.Title, time.Since(start).Seconds(), r.Partial, len(m.Actors), len(m.Writers), len(m.Aliases), len(m.ReleaseDates))
			score := decodeResult(t, request(p, "/ratings/douban/"+tc.id))
			if score.Status != "ok" || !score.Cached || score.Rating == nil || score.Rating.Score == nil || score.Rating.Votes == nil {
				t.Fatalf("live rating invalid: %+v", score)
			}
			start = time.Now()
			poster := request(p, "/douban/"+tc.id+"/poster")
			if poster.Code != 200 {
				t.Fatalf("live poster status=%d response=%s", poster.Code, poster.Body.String())
			}
			t.Logf("id=%s score=%.1f votes=%d poster_seconds=%.3f poster_bytes=%d content_type=%s", tc.id, *score.Rating.Score, *score.Rating.Votes, time.Since(start).Seconds(), poster.Body.Len(), poster.Header().Get("Content-Type"))
		})
		if t.Failed() {
			break
		}
	}
}
