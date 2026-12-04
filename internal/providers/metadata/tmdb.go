package metadata

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const tmdbOrigin = "https://api.themoviedb.org/3/"
const tmdbImageOrigin = "https://image.tmdb.org/t/p/w500"

var tmdbPosterPath = regexp.MustCompile(`^/[A-Za-z0-9_-]+\.(?:jpg|jpeg|png|webp)$`)

func tmdbResponse(typ, id string) result {
	return result{Source: "tmdb", SourceID: typ + "/" + id, SourceURL: "https://www.themoviedb.org/" + typ + "/" + id}
}

func (p *Provider) handleTMDB(w http.ResponseWriter, r *http.Request, parts []string) {
	if len(parts) != 3 && !(len(parts) == 4 && parts[3] == "poster") {
		http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
		return
	}
	typ, id := parts[1], parts[2]
	_, parseErr := strconv.ParseInt(id, 10, 32)
	if (typ != "movie" && typ != "tv") || !subjectID.MatchString(id) || parseErr != nil || r.URL.RawQuery != "" {
		http.Error(w, `{"error":"invalid TMDB type, id or query"}`, http.StatusBadRequest)
		return
	}
	base := tmdbResponse(typ, id)
	if p.tmdbKey == "" {
		writeResult(w, base.failed(fail("fetch_failed", "tmdb_not_configured")))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	res := p.cached(ctx, "tmdb/"+typ+"/"+id, base, func() result { return p.loadTMDB(ctx, typ, id) })
	if res.Error != nil || len(parts) == 3 {
		writeResult(w, res)
		return
	}
	if res.Data.PosterSourceURL == nil {
		writeResult(w, base.failed(fail("fetch_failed", "poster_unavailable")))
		return
	}
	target := *res.Data.PosterSourceURL
	if !strings.HasPrefix(target, tmdbImageOrigin) || !tmdbPosterPath.MatchString(strings.TrimPrefix(target, tmdbImageOrigin)) {
		writeResult(w, base.failed(fail("parse_failed", "invalid_poster_source")))
		return
	}
	body, err := p.fetchTMDB(ctx, target, 12<<20)
	if err == nil {
		err = writePoster(w, body)
	}
	if err != nil {
		writeResult(w, base.failed(err))
	}
}

func (p *Provider) fetchTMDB(ctx context.Context, target string, limit int64) ([]byte, *failure) {
	p.mu.Lock()
	blockedUntil := p.tmdbBlockedUntil
	p.mu.Unlock()
	if time.Now().Before(blockedUntil) {
		err := fail("fetch_failed", "upstream_rate_limited")
		err.retryAfter = int(time.Until(blockedUntil).Seconds()) + 1
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, fail("fetch_failed", "upstream_unavailable")
	}
	if req.URL.Host == "api.themoviedb.org" {
		query := req.URL.Query()
		query.Set("api_key", p.tmdbKey)
		req.URL.RawQuery = query.Encode()
	}
	req.Header.Set("User-Agent", "dapi-go")
	start := time.Now()
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fail("fetch_failed", "upstream_unavailable")
	}
	defer resp.Body.Close()
	// Query strings and upstream errors can contain the API key.
	log.Printf("[INFO] metadata source=tmdb method=http host=%s status=%d duration_ms=%d", req.URL.Hostname(), resp.StatusCode, time.Since(start).Milliseconds())
	if resp.StatusCode == http.StatusTooManyRequests {
		delay := time.Minute
		if seconds, err := strconv.ParseInt(resp.Header.Get("Retry-After"), 10, 32); err == nil && seconds > 0 {
			delay = time.Duration(seconds) * time.Second
		} else if until, err := http.ParseTime(resp.Header.Get("Retry-After")); err == nil && time.Until(until) > 0 {
			delay = time.Until(until)
		}
		p.mu.Lock()
		p.tmdbBlockedUntil = time.Now().Add(delay)
		p.mu.Unlock()
		e := fail("fetch_failed", "upstream_rate_limited")
		e.retryAfter = int(delay.Seconds()) + 1
		return nil, e
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, fail("identity_mismatch", "upstream_redirect")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(body)) > limit {
		return nil, fail("fetch_failed", "upstream_body_invalid")
	}
	var status struct {
		Success *bool `json:"success"`
		Code    int   `json:"status_code"`
	}
	if resp.StatusCode != 200 {
		if req.URL.Host == "api.themoviedb.org" && resp.StatusCode == 404 && json.Unmarshal(body, &status) == nil && status.Code == 34 && status.Success != nil && !*status.Success {
			return nil, fail("not_found", "upstream_not_found")
		}
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			return nil, fail("fetch_failed", "upstream_unauthorized")
		}
		return nil, fail("fetch_failed", "upstream_unavailable")
	}
	if req.URL.Host == "api.themoviedb.org" {
		if json.Unmarshal(body, &status) != nil {
			return nil, fail("parse_failed", "invalid_json")
		}
		if status.Success != nil && !*status.Success {
			return nil, fail("fetch_failed", "upstream_rejected")
		}
	}
	return body, nil
}

type tmdbCrew struct {
	Name       string `json:"name"`
	Job        string `json:"job"`
	Department string `json:"department"`
	Jobs       []struct {
		Job string `json:"job"`
	} `json:"jobs"`
}

type tmdbCredits struct {
	ID   *int       `json:"id"`
	Cast []person   `json:"cast"`
	Crew []tmdbCrew `json:"crew"`
}

type tmdbTitle struct {
	Title string `json:"title"`
}
type tmdbDetails struct {
	ID                  int          `json:"id"`
	Title               string       `json:"title"`
	Name                string       `json:"name"`
	OriginalTitle       string       `json:"original_title"`
	OriginalName        string       `json:"original_name"`
	Overview            string       `json:"overview"`
	PosterPath          string       `json:"poster_path"`
	ReleaseDate         string       `json:"release_date"`
	FirstAirDate        string       `json:"first_air_date"`
	Runtime             int          `json:"runtime"`
	EpisodeRunTime      []int        `json:"episode_run_time"`
	NumberOfEpisodes    int          `json:"number_of_episodes"`
	IMDbID              string       `json:"imdb_id"`
	Genres              []person     `json:"genres"`
	ProductionCountries []person     `json:"production_countries"`
	OriginCountry       []string     `json:"origin_country"`
	SpokenLanguages     []person     `json:"spoken_languages"`
	Credits             *tmdbCredits `json:"credits"`
	AggregateCredits    *tmdbCredits `json:"aggregate_credits"`
	AlternativeTitles   *struct {
		ID      *int        `json:"id"`
		Titles  []tmdbTitle `json:"titles"`
		Results []tmdbTitle `json:"results"`
	} `json:"alternative_titles"`
	ExternalIDs *struct {
		ID     *int   `json:"id"`
		IMDbID string `json:"imdb_id"`
	} `json:"external_ids"`
	ReleaseDates *struct {
		ID      *int `json:"id"`
		Results []struct {
			Region string `json:"iso_3166_1"`
			Dates  []struct {
				Date string `json:"release_date"`
			} `json:"release_dates"`
		} `json:"results"`
	} `json:"release_dates"`
}

func (p *Provider) loadTMDB(ctx context.Context, typ, id string) result {
	base := tmdbResponse(typ, id)
	appendToResponse := "credits,alternative_titles,external_ids,release_dates"
	if typ == "tv" {
		appendToResponse = "aggregate_credits,alternative_titles,external_ids"
	}
	query := url.Values{"language": {"zh-CN"}, "append_to_response": {appendToResponse}}
	body, err := p.fetchTMDB(ctx, tmdbOrigin+typ+"/"+id+"?"+query.Encode(), 16<<20)
	if err != nil {
		return base.failed(err)
	}
	var details tmdbDetails
	if json.Unmarshal(body, &details) != nil {
		return base.failed(fail("parse_failed", "invalid_json"))
	}
	want, _ := strconv.Atoi(id)
	if details.ID != want {
		return base.failed(fail("identity_mismatch", "subject_id_mismatch"))
	}
	base.Data, err = mapTMDB(details, typ)
	if err != nil {
		return base.failed(err)
	}
	now := time.Now().UTC()
	base.Status, base.FetchedAt = "ok", &now
	return base
}

func mapTMDB(d tmdbDetails, typ string) (*movie, *failure) {
	if (typ == "tv" && d.Name == "" && d.OriginalName == "" && (d.Title != "" || d.OriginalTitle != "")) || (typ == "movie" && d.Title == "" && d.OriginalTitle == "" && (d.Name != "" || d.OriginalName != "")) {
		return nil, fail("identity_mismatch", "subject_type_mismatch")
	}
	title, originalTitle, date, sourceType, runtimeKind, c := d.Title, d.OriginalTitle, d.ReleaseDate, "Movie", "film", d.Credits
	if typ == "tv" {
		title, originalTitle, date, sourceType, runtimeKind, c = d.Name, d.OriginalName, d.FirstAirDate, "TVSeries", "episode", d.AggregateCredits
	}
	if title == "" {
		title = originalTitle
	}
	if title == "" || c == nil || c.Cast == nil || c.Crew == nil || d.AlternativeTitles == nil || d.ExternalIDs == nil {
		return nil, fail("parse_failed", "incomplete_tmdb_details")
	}
	for _, id := range []*int{c.ID, d.AlternativeTitles.ID, d.ExternalIDs.ID} {
		if id != nil && *id != d.ID {
			return nil, fail("identity_mismatch", "appended_id_mismatch")
		}
	}
	m := &movie{
		Title: stringValue(title), OriginalTitle: stringValue(originalTitle), SourceType: &sourceType,
		Summary: stringValue(d.Overview), Directors: []string{}, Writers: []string{}, Actors: unique(names(c.Cast)),
		Genres: unique(names(d.Genres)), Regions: unique(names(d.ProductionCountries)), Languages: unique(names(d.SpokenLanguages)),
		Aliases: []string{}, ReleaseDates: []releaseDate{},
	}
	if typ == "tv" && len(m.Regions) == 0 {
		m.Regions = unique(d.OriginCountry)
	}
	for _, crew := range c.Crew {
		jobs := []string{crew.Job}
		for _, job := range crew.Jobs {
			jobs = append(jobs, job.Job)
		}
		for _, job := range jobs {
			if job == "Director" {
				m.Directors = append(m.Directors, crew.Name)
			}
			if job == "Writer" || job == "Screenplay" || job == "Story" || job == "Teleplay" {
				m.Writers = append(m.Writers, crew.Name)
			}
		}
		if crew.Department == "Writing" {
			m.Writers = append(m.Writers, crew.Name)
		}
	}
	m.Directors, m.Writers = unique(m.Directors), unique(m.Writers)
	titles := d.AlternativeTitles.Titles
	if typ == "tv" {
		titles = d.AlternativeTitles.Results
	}
	if titles == nil {
		return nil, fail("parse_failed", "missing_alternative_titles")
	}
	for _, title := range titles {
		m.Aliases = append(m.Aliases, title.Title)
	}
	m.Aliases = unique(m.Aliases)
	if d.PosterPath != "" {
		if !tmdbPosterPath.MatchString(d.PosterPath) {
			return nil, fail("parse_failed", "invalid_poster_source")
		}
		poster := tmdbImageOrigin + d.PosterPath
		m.PosterSourceURL = &poster
	}
	imdb := d.ExternalIDs.IMDbID
	if typ == "movie" && d.IMDbID != "" {
		if imdb != "" && imdb != d.IMDbID {
			return nil, fail("identity_mismatch", "imdb_id_mismatch")
		}
		imdb = d.IMDbID
	}
	if imdb != "" {
		if !imdbID.MatchString(imdb) {
			return nil, fail("parse_failed", "invalid_imdb_id")
		}
		m.IMDbID = &imdb
	}
	if _, err := tmdbDate(date); err != nil {
		return nil, err
	}
	if len(date) >= 4 {
		m.Year = positiveInt(date[:4])
	}
	if typ == "tv" {
		if d.NumberOfEpisodes > 0 {
			m.EpisodeCount = &d.NumberOfEpisodes
		}
		var durations []string
		for _, minutes := range d.EpisodeRunTime {
			if minutes > 0 {
				durations = append(durations, strconv.Itoa(minutes)+"分钟")
			}
		}
		if len(durations) > 0 {
			m.Runtime = &runtime{Kind: runtimeKind, Text: strings.Join(unique(durations), " / ")}
		}
	} else if d.Runtime > 0 {
		m.Runtime = &runtime{Kind: runtimeKind, Text: strconv.Itoa(d.Runtime) + "分钟"}
	}
	if typ == "movie" {
		if d.ReleaseDates == nil || d.ReleaseDates.Results == nil {
			return nil, fail("parse_failed", "missing_release_dates")
		}
		if d.ReleaseDates.ID != nil && *d.ReleaseDates.ID != d.ID {
			return nil, fail("identity_mismatch", "appended_id_mismatch")
		}
		seen := map[string]bool{}
		for _, group := range d.ReleaseDates.Results {
			for _, release := range group.Dates {
				value, err := tmdbDate(release.Date)
				if err != nil {
					return nil, err
				}
				key := value + "/" + group.Region
				if value != "" && !seen[key] {
					m.ReleaseDates = append(m.ReleaseDates, releaseDate{Date: value, Region: stringValue(group.Region)})
					seen[key] = true
				}
			}
		}
	}
	value, _ := tmdbDate(date)
	represented := false
	for _, release := range m.ReleaseDates {
		if release.Date == value {
			represented = true
			break
		}
	}
	if value != "" && !represented {
		m.ReleaseDates = append(m.ReleaseDates, releaseDate{Date: value})
	}
	return m, nil
}

func tmdbDate(value string) (string, *failure) {
	if value == "" || (len(value) == 4 && yearOnly.MatchString(value)) {
		return "", nil
	}
	for _, layout := range []string{"2006-01-02", time.RFC3339Nano} {
		if date, err := time.Parse(layout, value); err == nil {
			return date.Format("2006-01-02"), nil
		}
	}
	return "", fail("parse_failed", "invalid_release_date")
}
