package metadata

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const frodoOrigin = "https://frodo.douban.com"
const appUserAgent = "api-client/1 com.douban.frodo/7.22.0.beta9(231) Android/23 product/Mate 40 vendor/HUAWEI model/Mate 40 brand/HUAWEI rom/android network/wifi platform/AndroidPad"

// Protocol reference: MoviePilot app/modules/douban/apiv2.py; implemented with Go's standard library.
func signature(path, timestamp, secret string) string {
	mac := hmac.New(sha1.New, []byte(secret))
	_, _ = mac.Write([]byte("GET&" + url.QueryEscape(path) + "&" + timestamp))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func signedURL(path string) string {
	u, _ := url.Parse(path)
	ts := time.Now().UTC().Format("20060102")
	q := u.Query()
	q.Set("apiKey", appKey)
	q.Set("os_rom", "android")
	q.Set("_ts", ts)
	q.Set("_sig", signature(u.Path, ts, appSecret))
	return frodoOrigin + u.Path + "?" + q.Encode()
}

func (p *Provider) fetch(ctx context.Context, target string, limit int64) ([]byte, *failure) {
	select {
	case p.pace <- struct{}{}:
	case <-ctx.Done():
		return nil, fail("fetch_failed", "upstream_timeout")
	}
	p.mu.Lock()
	remaining := time.Until(p.blockedUntil)
	p.mu.Unlock()
	if remaining > 0 {
		<-p.pace
		e := fail("fetch_failed", "upstream_rate_limited")
		e.retryAfter = int((remaining + time.Second - 1) / time.Second)
		return nil, e
	}
	timer := time.NewTimer(time.Until(p.nextRequest))
	select {
	case <-timer.C:
	case <-ctx.Done():
		timer.Stop()
		<-p.pace
		return nil, fail("fetch_failed", "upstream_timeout")
	}
	p.nextRequest = time.Now().Add(500 * time.Millisecond)
	<-p.pace
	p.mu.Lock()
	remaining = time.Until(p.blockedUntil)
	p.mu.Unlock()
	if remaining > 0 {
		e := fail("fetch_failed", "upstream_rate_limited")
		e.retryAfter = int((remaining + time.Second - 1) / time.Second)
		return nil, e
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, fail("fetch_failed", "upstream_unavailable")
	}
	req.Header.Set("User-Agent", appUserAgent)
	start := time.Now()
	resp, err := p.client.Do(req)
	if err != nil {
		// Errors from net/http can contain the signed URL; never log or return them.
		return nil, fail("fetch_failed", "upstream_unavailable")
	}
	defer resp.Body.Close()
	log.Printf("[INFO] metadata source=douban method=http host=%s status=%d duration_ms=%d", req.URL.Hostname(), resp.StatusCode, time.Since(start).Milliseconds())
	limited := resp.StatusCode == http.StatusTooManyRequests
	ipLimited := false
	if resp.StatusCode == http.StatusBadRequest {
		var rejection struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		ipLimited = json.Unmarshal(body, &rejection) == nil && rejection.Code == 1309 && rejection.Msg == "subject_ip_rate_limit"
		limited = ipLimited
	}
	if limited {
		delay := time.Minute
		if ipLimited {
			// shortcut: ten-minute fallback is based on one IP-block episode; revise after sustained recovery measurements.
			delay = 10 * time.Minute
		}
		if seconds, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && seconds > 0 {
			delay = time.Duration(seconds) * time.Second
		} else if until, err := http.ParseTime(resp.Header.Get("Retry-After")); err == nil && time.Until(until) > 0 {
			delay = time.Until(until)
		}
		p.mu.Lock()
		p.blockedUntil = time.Now().Add(delay)
		p.mu.Unlock()
		e := fail("fetch_failed", "upstream_rate_limited")
		e.retryAfter = int((delay + time.Second - 1) / time.Second)
		return nil, e
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		if location, err := resp.Location(); err == nil && (location.Hostname() == "sec.douban.com" || location.Hostname() == "accounts.douban.com") {
			return nil, fail("fetch_failed", "upstream_challenge")
		}
		e := fail("identity_mismatch", "upstream_redirect")
		e.http = resp.StatusCode
		if location, err := resp.Location(); err == nil && location.User == nil && location.Host == "frodo.douban.com" && location.Scheme == "https" {
			e.redirect = frodoOrigin + location.Path
		}
		return nil, e
	}
	if resp.StatusCode != http.StatusOK {
		e := fail("fetch_failed", "upstream_unavailable")
		e.http = resp.StatusCode
		return nil, e
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(body)) > limit {
		return nil, fail("fetch_failed", "upstream_body_invalid")
	}
	return body, nil
}

func (p *Provider) api(ctx context.Context, path string, out interface{}) *failure {
	body, err := p.fetch(ctx, signedURL(path), 4<<20)
	if err != nil {
		return err
	}
	var envelope struct {
		Code int `json:"code"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		if strings.HasPrefix(strings.TrimSpace(string(body)), "<") {
			return fail("fetch_failed", "upstream_challenge")
		}
		return fail("parse_failed", "invalid_json")
	}
	if envelope.Code != 0 {
		return fail("fetch_failed", "upstream_rejected")
	}
	if json.Unmarshal(body, out) != nil {
		return fail("parse_failed", "invalid_json")
	}
	return nil
}

type person struct {
	Name string `json:"name"`
}
type subject struct {
	ID            string `json:"id"`
	Type          string `json:"type"`
	Title         string `json:"title"`
	OriginalTitle string `json:"original_title"`
	Year          string `json:"year"`
	Intro         string `json:"intro"`
	URL           string `json:"url"`
	CoverURL      string `json:"cover_url"`
	Pic           struct {
		Large string `json:"large"`
	} `json:"pic"`
	Directors        []person `json:"directors"`
	Actors           []person `json:"actors"`
	Genres           []string `json:"genres"`
	Countries        []string `json:"countries"`
	Languages        []string `json:"languages"`
	AKA              []string `json:"aka"`
	Pubdate          []string `json:"pubdate"`
	Durations        []string `json:"durations"`
	EpisodesCount    int      `json:"episodes_count"`
	NullRatingReason string   `json:"null_rating_reason"`
	Rating           *struct {
		Value *float64 `json:"value"`
		Count *int     `json:"count"`
		Max   int      `json:"max"`
	} `json:"rating"`
}

func (p *Provider) getSubject(ctx context.Context, id string) (subject, *failure) {
	var s subject
	err := p.api(ctx, "/api/v2/movie/"+id, &s)
	if err != nil && (err.http == http.StatusNotFound || err.redirect == frodoOrigin+"/api/v2/tv/"+id) {
		err = p.api(ctx, "/api/v2/tv/"+id, &s)
	}
	if err != nil {
		return s, err
	}
	if s.ID != id {
		return s, fail("identity_mismatch", "subject_id_mismatch")
	}
	if s.URL != "https://movie.douban.com/subject/"+id+"/" {
		return s, fail("identity_mismatch", "subject_url_mismatch")
	}
	if strings.TrimSpace(s.Title) == "" || (s.Type != "movie" && s.Type != "tv") {
		return s, fail("parse_failed", "invalid_subject")
	}
	return s, nil
}

func subjectRating(s subject) (*rating, string, *failure) {
	r := &rating{Scale: 10}
	if s.Rating == nil {
		if s.NullRatingReason != "" {
			return r, "unrated", nil
		}
		return nil, "", fail("parse_failed", "missing_rating")
	}
	v := s.Rating
	if v.Count != nil && *v.Count == 0 && (v.Value == nil || *v.Value == 0) {
		return r, "unrated", nil
	}
	if v.Max != 10 || v.Count == nil || *v.Count <= 0 || v.Value == nil || *v.Value <= 0 || *v.Value > 10 {
		return nil, "", fail("parse_failed", "invalid_rating")
	}
	r.Score, r.Votes = v.Value, v.Count
	return r, "ok", nil
}

func (p *Provider) getCredits(ctx context.Context, typ, id string) (credits, *failure) {
	all := credits{Directors: []person{}, Actors: []person{}}
	for start := 0; ; start += 100 {
		var page credits
		path := "/api/v2/" + typ + "/" + id + "/celebrities?count=100&start=" + strconv.Itoa(start)
		if err := p.api(ctx, path, &page); err != nil {
			return all, err
		}
		if page.Total == nil || *page.Total < 0 || page.Directors == nil || page.Actors == nil {
			return all, fail("parse_failed", "incomplete_credits")
		}
		if all.Total != nil && *all.Total != *page.Total {
			return all, fail("parse_failed", "credits_changed")
		}
		all.Total = page.Total
		all.Directors = append(all.Directors, page.Directors...)
		all.Actors = append(all.Actors, page.Actors...)
		// total includes crew beyond the director/actor groups; it is the pagination bound.
		if start+100 >= *page.Total {
			break
		}
	}
	if *all.Total > 0 && len(all.Directors)+len(all.Actors) == 0 {
		return all, fail("parse_failed", "incomplete_credits")
	}
	return all, nil
}
