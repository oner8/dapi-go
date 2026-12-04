package metadata

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"
)

type rtAggregate struct {
	Name        string          `json:"name"`
	Score       json.RawMessage `json:"ratingValue"`
	Count       json.RawMessage `json:"ratingCount"`
	ReviewCount json.RawMessage `json:"reviewCount"`
	Scale       json.RawMessage `json:"bestRating"`
}

type rtEntity struct {
	Type      string       `json:"@type"`
	Name      string       `json:"name"`
	URL       string       `json:"url"`
	Aggregate *rtAggregate `json:"aggregateRating"`
}

type rtCritics struct {
	Score        json.RawMessage `json:"score"`
	ScorePercent string          `json:"scorePercent"`
	Count        json.RawMessage `json:"reviewCount"`
	Average      json.RawMessage `json:"averageRating"`
	Reviews      string          `json:"reviewsPageUrl"`
}

func (p *Provider) loadRT(ctx context.Context, path string) result {
	base := ratingResponse("rt", path)
	body, _, err := p.fetchRatingSource(ctx, "rt", base.SourceURL, 8<<20)
	if err != nil {
		return base.failed(err)
	}
	base.Rating, base.Status, err = parseRT(body, path)
	if err != nil {
		return base.failed(err)
	}
	now := time.Now().UTC()
	base.FetchedAt = &now
	return base
}

func parseRT(body []byte, path string) (*rating, string, *failure) {
	canonical, scorecard := "", ""
	var entities []rtEntity
	z := html.NewTokenizer(bytes.NewReader(body))
	for {
		tokenType := z.Next()
		if tokenType == html.ErrorToken {
			if z.Err() != io.EOF {
				return nil, "", fail("parse_failed", "invalid_rt_html")
			}
			break
		}
		if tokenType != html.StartTagToken && tokenType != html.SelfClosingTagToken {
			continue
		}
		token := z.Token()
		attrs := map[string]string{}
		for _, attr := range token.Attr {
			attrs[attr.Key] = attr.Val
		}
		if token.Data == "link" && attrs["rel"] == "canonical" {
			if canonical != "" && canonical != attrs["href"] {
				return nil, "", fail("identity_mismatch", "rt_canonical_mismatch")
			}
			canonical = attrs["href"]
		}
		if token.Data != "script" || (attrs["id"] != "media-scorecard-json" && attrs["type"] != "application/ld+json") {
			continue
		}
		if z.Next() != html.TextToken {
			continue
		}
		raw := z.Text()
		if attrs["id"] == "media-scorecard-json" {
			if scorecard != "" {
				return nil, "", fail("parse_failed", "duplicate_rt_scorecard")
			}
			scorecard = string(raw)
		} else {
			var entity rtEntity
			if json.Unmarshal(raw, &entity) == nil && (entity.Type == "Movie" || entity.Type == "TVSeries" || entity.Type == "TVSeason") {
				entities = append(entities, entity)
			}
		}
	}
	target := ratingResponse("rt", path).SourceURL
	if canonical == "" || scorecard == "" || len(entities) != 1 {
		return nil, "", fail("parse_failed", "missing_rt_metadata")
	}
	entity := entities[0]
	wantType := "Movie"
	if strings.HasPrefix(path, "tv/") {
		wantType = "TVSeries"
		if strings.Count(path, "/") == 2 {
			wantType = "TVSeason"
		}
	}
	if strings.TrimSuffix(canonical, "/") != target || strings.TrimSuffix(entity.URL, "/") != target || entity.Type != wantType {
		return nil, "", fail("identity_mismatch", "rt_subject_mismatch")
	}
	if strings.TrimSpace(entity.Name) == "" {
		return nil, "", fail("parse_failed", "missing_rt_title")
	}
	var card struct {
		Critics *rtCritics `json:"criticsScore"`
	}
	if json.Unmarshal([]byte(scorecard), &card) != nil || card.Critics == nil {
		return nil, "", fail("parse_failed", "invalid_rt_scorecard")
	}
	c := card.Critics
	if c.Reviews != "" && c.Reviews != "/"+path+"/reviews" {
		return nil, "", fail("identity_mismatch", "rt_scorecard_mismatch")
	}
	if len(c.Score) == 0 && c.ScorePercent != "" {
		if !strings.HasSuffix(c.ScorePercent, "%") {
			return nil, "", fail("parse_failed", "invalid_rt_score")
		}
		c.Score = json.RawMessage(strings.TrimSuffix(c.ScorePercent, "%"))
	}
	score, err := rtNumber(c.Score, 100)
	if err != nil || (score != nil && *score != math.Trunc(*score)) {
		return nil, "", fail("parse_failed", "invalid_rt_score")
	}
	count, err := rtNumber(c.Count, math.MaxInt32)
	if err != nil || count == nil || *count != math.Trunc(*count) {
		return nil, "", fail("parse_failed", "invalid_rt_review_count")
	}
	average, err := rtNumber(c.Average, 10)
	if err != nil {
		return nil, "", err
	}
	r := &rating{Scale: 100}
	status := "unrated"
	if score == nil {
		if *count != 0 || average != nil {
			return nil, "", fail("parse_failed", "incomplete_rt_rating")
		}
	} else {
		if *count <= 0 {
			return nil, "", fail("parse_failed", "incomplete_rt_rating")
		}
		votes := int(*count)
		r.Score, r.Votes, r.Average, status = score, &votes, average, "ok"
		if average != nil {
			scale := 10
			r.AverageScale = &scale
		}
	}
	if agg := entity.Aggregate; agg != nil {
		if agg.Name != "Tomatometer" {
			return nil, "", fail("parse_failed", "invalid_rt_rating_source")
		}
		value, err := rtNumber(agg.Score, 100)
		if err != nil || (value == nil) != (score == nil) || (value != nil && *value != *score) {
			return nil, "", fail("parse_failed", "rt_rating_conflict")
		}
		for _, raw := range []json.RawMessage{agg.Count, agg.ReviewCount} {
			value, err := rtNumber(raw, math.MaxInt32)
			if err != nil || (value != nil && *value != *count) {
				return nil, "", fail("parse_failed", "rt_rating_conflict")
			}
		}
		value, err = rtNumber(agg.Scale, 100)
		if err != nil || (value != nil && *value != 100) {
			return nil, "", fail("parse_failed", "invalid_rt_rating_scale")
		}
	}
	return r, status, nil
}

func rtNumber(raw json.RawMessage, max float64) (*float64, *failure) {
	s := string(raw)
	if s == "" || s == "null" {
		return nil, nil
	}
	if strings.HasPrefix(s, `"`) {
		if json.Unmarshal(raw, &s) != nil {
			return nil, fail("parse_failed", "invalid_rt_number")
		}
	}
	if s == "" {
		return nil, nil
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n > max {
		return nil, fail("parse_failed", "invalid_rt_number")
	}
	return &n, nil
}
