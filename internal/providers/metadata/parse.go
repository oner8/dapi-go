package metadata

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"
)

var subjectID = regexp.MustCompile(`^[1-9][0-9]{0,11}$`)
var imdbID = regexp.MustCompile(`^tt[0-9]+$`)
var imageHost = regexp.MustCompile(`^img[0-9]+\.doubanio\.com$`)
var fullDate = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})(?:\(([^()]*)\))?$`)
var yearOnly = regexp.MustCompile(`^\d{4}(?:\([^()]*\))?$`)

func text(n *html.Node) string {
	if n.Type == html.TextNode {
		return n.Data
	}
	if n.Type == html.ElementNode && (n.Data == "script" || n.Data == "style" || n.Data == "noscript") {
		return ""
	}
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		b.WriteString(text(c))
	}
	if n.Data == "p" || n.Data == "br" || n.Data == "div" {
		b.WriteByte('\n')
	}
	return b.String()
}

func clean(s string) string {
	n, err := html.Parse(strings.NewReader(s))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(text(n))
}

func stringValue(s string) *string {
	s = clean(s)
	if s == "" {
		return nil
	}
	return &s
}

func positiveInt(s string) *int {
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return nil
	}
	return &n
}

func list(s string) []string {
	if s == "" {
		return []string{}
	}
	return unique(strings.Split(s, " / "))
}

func unique(lists ...[]string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, values := range lists {
		for _, value := range values {
			value = clean(value)
			if value != "" && !seen[value] {
				out = append(out, value)
				seen[value] = true
			}
		}
	}
	return out
}

func names(people []person) []string {
	out := make([]string, 0, len(people))
	for _, p := range people {
		out = append(out, p.Name)
	}
	return out
}

func infoTable(body []byte, title string) (map[string]string, *failure) {
	root, err := html.Parse(strings.NewReader(string(body)))
	if err != nil {
		return nil, fail("parse_failed", "invalid_description")
	}
	fields := map[string]string{}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "tr" {
			var cells []string
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				if c.Type == html.ElementNode && c.Data == "td" {
					cells = append(cells, strings.TrimSpace(text(c)))
				}
			}
			if len(cells) == 2 {
				key := strings.TrimSuffix(cells[0], "：")
				if fields[key] != "" {
					fields[key] += " / "
				}
				fields[key] += cells[1]
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	if fields["片名"] == "" || len(fields) < 3 {
		return nil, fail("parse_failed", "missing_description")
	}
	if fields["片名"] != clean(title) {
		return nil, fail("identity_mismatch", "description_title_mismatch")
	}
	return fields, nil
}

type credits struct {
	Directors []person `json:"directors"`
	Actors    []person `json:"actors"`
	Total     *int     `json:"total"`
}

func makeMovie(s subject, c credits, fields map[string]string) (*movie, *failure) {
	if c.Directors == nil || c.Actors == nil || c.Total == nil {
		return nil, fail("parse_failed", "incomplete_credits")
	}
	sourceType, runtimeKind := "Movie", "film"
	if s.Type == "tv" {
		sourceType, runtimeKind = "TVSeries", "episode"
	}
	m := &movie{
		Title: stringValue(s.Title), OriginalTitle: stringValue(s.OriginalTitle), SourceType: &sourceType,
		Year: positiveInt(s.Year), Summary: stringValue(s.Intro),
		Directors: unique(names(c.Directors), list(fields["导演"]), names(s.Directors)),
		Writers:   list(fields["编剧"]),
		Actors:    unique(names(c.Actors), list(fields["主演"]), names(s.Actors)),
		Genres:    unique(list(fields["类型"]), s.Genres), Regions: unique(list(fields["地区"]), s.Countries),
		Languages: unique(list(fields["语言"]), s.Languages), Aliases: unique(list(fields["又名"]), s.AKA),
		ReleaseDates: []releaseDate{},
	}
	poster := s.Pic.Large
	if poster == "" {
		poster = s.CoverURL
	}
	if poster != "" {
		if !validPoster(poster) {
			return nil, fail("parse_failed", "invalid_poster_source")
		}
		m.PosterSourceURL = &poster
	}
	if fields["原名"] != "" {
		m.OriginalTitle = stringValue(fields["原名"])
	}
	if s.Type == "tv" {
		m.EpisodeCount = positiveInt(fields["集数"])
		if m.EpisodeCount == nil && s.EpisodesCount > 0 {
			m.EpisodeCount = &s.EpisodesCount
		}
	}
	duration := fields["片长"]
	if s.Type == "tv" {
		duration = fields["每集"]
	}
	if duration == "" {
		duration = strings.Join(unique(s.Durations), " / ")
	}
	if duration != "" {
		m.Runtime = &runtime{Kind: runtimeKind, Text: clean(duration)}
	}
	if id := fields["IMDb"]; id != "" {
		if !imdbID.MatchString(id) {
			return nil, fail("parse_failed", "invalid_imdb_id")
		}
		m.IMDbID = &id
	}
	for _, value := range unique(list(fields["上映"]), list(fields["上映日期"]), list(fields["首播"]), s.Pubdate) {
		parts := fullDate.FindStringSubmatch(value)
		if parts == nil {
			// Only complete source dates fit releaseDates; never invent month/day for a year.
			if yearOnly.MatchString(value) {
				continue
			}
			return nil, fail("parse_failed", "invalid_release_date")
		}
		if _, err := time.Parse("2006-01-02", parts[1]); err != nil {
			return nil, fail("parse_failed", "invalid_release_date")
		}
		m.ReleaseDates = append(m.ReleaseDates, releaseDate{Date: parts[1], Region: stringValue(parts[2])})
	}
	return m, nil
}

func validPoster(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.User == nil && u.Host == u.Hostname() && imageHost.MatchString(u.Hostname()) && strings.HasPrefix(u.Path, "/view/photo/") && u.Fragment == ""
}
