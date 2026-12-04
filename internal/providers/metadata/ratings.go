package metadata

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"
)

var ratingIMDbID = regexp.MustCompile(`^tt(?:[0-9]{7}|[1-9][0-9]{7,11})$`)
var rtPath = regexp.MustCompile(`^(m/[a-z0-9_]+|tv/[a-z0-9_]+(?:/s[0-9]{2,3})?)$`)

func ratingResponse(source, id string) result {
	target := "https://www.imdb.com/title/" + id + "/"
	if source == "rt" {
		target = "https://www.rottentomatoes.com/" + id
	}
	return result{Source: source, SourceID: id, SourceURL: target}
}

func (p *Provider) handleRatingSource(w http.ResponseWriter, r *http.Request, parts []string) {
	source, id := parts[1], ""
	if source == "imdb" && len(parts) == 3 && r.URL.RawQuery == "" && ratingIMDbID.MatchString(parts[2]) {
		id = parts[2]
	} else if source == "rt" && len(parts) == 2 {
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err == nil && len(q) == 1 && len(q["path"]) == 1 && len(q.Get("path")) <= 200 && rtPath.MatchString(q.Get("path")) {
			id = q.Get("path")
		}
	}
	if id == "" {
		http.Error(w, `{"error":"invalid rating source id or query"}`, http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	if source == "imdb" {
		writeResult(w, p.loadIMDb(ctx, id))
		return
	}
	base := ratingResponse(source, id)
	res := p.cached(ctx, "rating/rt/"+id, base, func() result { return p.loadRT(ctx, id) })
	writeResult(w, res)
}

func retryDelay(value string) time.Duration {
	if seconds, err := strconv.ParseInt(value, 10, 32); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	if until, err := http.ParseTime(value); err == nil && time.Until(until) > 0 {
		return time.Until(until)
	}
	return time.Minute
}

func (p *Provider) fetchRatingSource(ctx context.Context, source, target string, limit int64) ([]byte, http.Header, *failure) {
	p.mu.Lock()
	blocked := p.ratingBlocked[source]
	p.mu.Unlock()
	if time.Now().Before(blocked) {
		e := fail("fetch_failed", "upstream_rate_limited")
		e.retryAfter = int(time.Until(blocked).Seconds()) + 1
		return nil, nil, e
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, nil, fail("fetch_failed", "upstream_unavailable")
	}
	req.Header.Set("User-Agent", "dapi-go")
	client := *p.client
	if source == "imdb" {
		client.Timeout = 20 * time.Second
		req.Header.Set("Accept-Encoding", "identity")
	} else {
		req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/125.0.0.0 Safari/537.36")
		req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, fail("fetch_failed", "upstream_unavailable")
	}
	defer resp.Body.Close()
	log.Printf("[INFO] metadata source=%s method=http host=%s status=%d duration_ms=%d", source, req.URL.Hostname(), resp.StatusCode, time.Since(start).Milliseconds())
	if resp.StatusCode == http.StatusTooManyRequests {
		delay := retryDelay(resp.Header.Get("Retry-After"))
		p.mu.Lock()
		p.ratingBlocked[source] = time.Now().Add(delay)
		p.mu.Unlock()
		e := fail("fetch_failed", "upstream_rate_limited")
		e.retryAfter = int(delay.Seconds()) + 1
		return nil, nil, e
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, nil, fail("identity_mismatch", "upstream_redirect")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fail("fetch_failed", "upstream_unavailable")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(body)) > limit {
		return nil, nil, fail("fetch_failed", "upstream_body_invalid")
	}
	return body, resp.Header, nil
}
