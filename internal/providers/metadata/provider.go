package metadata

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

type cacheEntry struct {
	result  result
	expires time.Time
}
type flight struct {
	done   chan struct{}
	result result
}

type Provider struct {
	apiKey           string
	tmdbKey          string
	client           *http.Client
	mu               sync.Mutex
	cache            map[string]cacheEntry
	flights          map[string]*flight
	blockedUntil     time.Time
	tmdbBlockedUntil time.Time
	pace             chan struct{}
	nextRequest      time.Time
	ratingBlocked    map[string]time.Time
	imdb             *imdbSnapshot
	imdbLoading      chan struct{}
	imdbError        *failure
	imdbRetryAt      time.Time
}

func NewProvider(apiKey, tmdbKey string) (*Provider, error) {
	if len(apiKey) < 16 {
		return nil, fmt.Errorf("METADATA_API_KEY must be at least 16 characters")
	}
	return &Provider{
		apiKey:  apiKey,
		tmdbKey: tmdbKey,
		client:  &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		cache:   make(map[string]cacheEntry), flights: make(map[string]*flight), pace: make(chan struct{}, 1),
		ratingBlocked: make(map[string]time.Time),
	}, nil
}

func (p *Provider) Name() string   { return "metadata" }
func (p *Provider) Prefix() string { return "/metadata" }
func (p *Provider) StatusSnapshot() map[string]interface{} {
	return map[string]interface{}{"provider": p.Name(), "status": "enabled"}
}

func (p *Provider) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+p.apiKey)) != 1 {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
			return
		}
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if len(parts) == 3 && parts[0] == "discover" && parts[1] == "douban" {
			p.discoverDouban(w, r, parts[2])
			return
		}
		if len(parts) > 0 && parts[0] == "tmdb" {
			p.handleTMDB(w, r, parts)
			return
		}
		if len(parts) >= 2 && parts[0] == "ratings" && (parts[1] == "imdb" || parts[1] == "rt") {
			p.handleRatingSource(w, r, parts)
			return
		}
		var id, kind string
		switch {
		case len(parts) == 2 && parts[0] == "douban":
			id, kind = parts[1], "detail"
		case len(parts) == 3 && parts[0] == "ratings" && parts[1] == "douban":
			id, kind = parts[2], "rating"
		case len(parts) == 3 && parts[0] == "douban" && parts[2] == "poster":
			id, kind = parts[1], "poster"
		default:
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
			return
		}
		if !subjectID.MatchString(id) || r.URL.RawQuery != "" {
			http.Error(w, `{"error":"invalid subject id or query"}`, http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
		defer cancel()
		if kind == "poster" {
			p.poster(w, ctx, id)
			return
		}
		res := p.cached(ctx, kind+"/"+id, response(id), func() result { return p.load(ctx, id, kind == "detail") })
		writeResult(w, res)
	})
}

func writeResult(w http.ResponseWriter, res result) {
	if res.Error != nil {
		if res.Status == "not_found" {
			w.WriteHeader(http.StatusNotFound)
		} else if res.Error.Code == "upstream_rate_limited" {
			retryAfter := res.Error.retryAfter
			if retryAfter <= 0 {
				retryAfter = 60
			}
			w.Header().Set("Retry-After", fmt.Sprint(retryAfter))
			w.WriteHeader(http.StatusServiceUnavailable)
		} else if res.Error.Code == "tmdb_not_configured" {
			w.WriteHeader(http.StatusServiceUnavailable)
		} else {
			w.WriteHeader(http.StatusBadGateway)
		}
	}
	_ = json.NewEncoder(w).Encode(res)
}

func (p *Provider) put(key string, res result) {
	if res.Error != nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.cache) >= 256 {
		var oldest string
		var expires time.Time
		for k, entry := range p.cache {
			if oldest == "" || entry.expires.Before(expires) {
				oldest, expires = k, entry.expires
			}
		}
		delete(p.cache, oldest)
	}
	p.cache[key] = cacheEntry{result: res, expires: res.FetchedAt.Add(time.Minute)}
}

func (p *Provider) cached(ctx context.Context, key string, base result, load func() result) result {
	p.mu.Lock()
	if entry, ok := p.cache[key]; ok && time.Now().Before(entry.expires) {
		p.mu.Unlock()
		res := entry.result
		res.Cached = true
		return res
	}
	if f, ok := p.flights[key]; ok {
		p.mu.Unlock()
		select {
		case <-f.done:
			return f.result
		case <-ctx.Done():
			return base.failed(fail("fetch_failed", "upstream_timeout"))
		}
	}
	f := &flight{done: make(chan struct{})}
	p.flights[key] = f
	p.mu.Unlock()
	f.result = load()
	p.put(key, f.result)
	p.mu.Lock()
	delete(p.flights, key)
	close(f.done)
	p.mu.Unlock()
	return f.result
}

func (p *Provider) load(ctx context.Context, id string, detail bool) result {
	s, err := p.getSubject(ctx, id)
	if err != nil {
		return failed(id, err)
	}
	now := time.Now().UTC()
	res := response(id)
	res.FetchedAt = &now
	r, status, ratingErr := subjectRating(s)
	if !detail {
		if ratingErr != nil {
			return failed(id, ratingErr)
		}
		res.Status, res.Rating = status, r
		return res
	}
	if ratingErr == nil {
		score := res
		score.Status, score.Rating = status, r
		p.put("rating/"+id, score)
	}
	var c credits
	var creditErr *failure
	done := make(chan struct{})
	go func() { defer close(done); c, creditErr = p.getCredits(ctx, s.Type, id) }()
	body, descErr := p.fetch(ctx, "https://www.douban.com/doubanapp//h5/movie/"+id+"/desc", 4<<20)
	<-done
	if creditErr != nil {
		return failed(id, creditErr)
	}
	if descErr != nil && descErr.Code != "upstream_challenge" {
		return failed(id, descErr)
	}
	fields := map[string]string{}
	if descErr == nil {
		fields, err = infoTable(body, s.Title)
		if err != nil {
			return failed(id, err)
		}
	} else {
		res.Partial = true
	}
	res.Data, err = makeMovie(s, c, fields)
	if err != nil {
		return failed(id, err)
	}
	res.Status = "ok"
	return res
}

func (p *Provider) poster(w http.ResponseWriter, ctx context.Context, id string) {
	res := p.cached(ctx, "detail/"+id, response(id), func() result { return p.load(ctx, id, true) })
	if res.Error != nil {
		writeResult(w, res)
		return
	}
	if res.Data.PosterSourceURL == nil {
		writeResult(w, failed(id, fail("fetch_failed", "poster_unavailable")))
		return
	}
	target := *res.Data.PosterSourceURL
	if !validPoster(target) {
		writeResult(w, failed(id, fail("parse_failed", "invalid_poster_source")))
		return
	}
	body, err := p.fetch(ctx, target, 12<<20)
	if err != nil {
		writeResult(w, failed(id, err))
		return
	}
	if err := writePoster(w, body); err != nil {
		writeResult(w, failed(id, err))
	}
}

func writePoster(w http.ResponseWriter, body []byte) *failure {
	contentType := http.DetectContentType(body)
	if contentType != "image/jpeg" && contentType != "image/png" && contentType != "image/webp" && contentType != "image/gif" {
		return fail("parse_failed", "invalid_poster_content")
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(body)
	return nil
}
