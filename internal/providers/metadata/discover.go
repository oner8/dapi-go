package metadata

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

type discoveryItem struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Year int    `json:"year"`
}

type discoveryResult struct {
	Source    string          `json:"source"`
	Kind      string          `json:"kind"`
	Status    string          `json:"status"`
	Items     []discoveryItem `json:"items"`
	Start     int             `json:"start"`
	Count     int             `json:"count"`
	Total     int             `json:"total"`
	Scope     string          `json:"scope"`
	FetchedAt *time.Time      `json:"fetchedAt,omitempty"`
	Error     *failure        `json:"error,omitempty"`
}

func (p *Provider) discoverDouban(w http.ResponseWriter, r *http.Request, kind string) {
	if kind != "movie" && kind != "tv" {
		http.Error(w, `{"error":"invalid kind"}`, http.StatusBadRequest)
		return
	}
	q := r.URL.Query()
	if len(q) > 2 || len(q["start"]) > 1 || len(q["count"]) > 1 {
		http.Error(w, `{"error":"invalid query"}`, http.StatusBadRequest)
		return
	}
	start, err1 := strconv.Atoi(q.Get("start"))
	count, err2 := strconv.Atoi(q.Get("count"))
	if err1 != nil || err2 != nil || start < 0 || start >= 500 || count < 1 || count > 50 || start+count > 500 {
		http.Error(w, `{"error":"candidate window must be within the first 500 and count 1–50"}`, http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	var upstream struct {
		Items []struct {
			ID   string `json:"id"`
			Type string `json:"type"`
			Year string `json:"year"`
		} `json:"items"`
		Total int `json:"total"`
	}
	path := fmt.Sprintf("/api/v2/%s/recommend?sort=R&start=%d&count=%d", kind, start, count)
	res := discoveryResult{Source: "douban", Kind: kind, Status: "ok", Items: []discoveryItem{}, Start: start, Count: count, Scope: "recommendations"}
	if sourceErr := p.api(ctx, path, &upstream); sourceErr != nil {
		res.Status, res.Error = sourceErr.status, sourceErr
		if sourceErr.Code == "upstream_rate_limited" {
			w.Header().Set("Retry-After", strconv.Itoa(sourceErr.retryAfter))
			w.WriteHeader(http.StatusServiceUnavailable)
		} else {
			w.WriteHeader(http.StatusBadGateway)
		}
		_ = json.NewEncoder(w).Encode(res)
		return
	}
	if upstream.Total < 0 || len(upstream.Items) > count {
		w.WriteHeader(http.StatusBadGateway)
		res.Status, res.Error = "parse_failed", fail("parse_failed", "invalid_discovery_page")
		_ = json.NewEncoder(w).Encode(res)
		return
	}
	res.Total = upstream.Total
	for _, item := range upstream.Items {
		if item.Type != kind || !subjectID.MatchString(item.ID) {
			continue
		}
		year, err := strconv.Atoi(item.Year)
		if err != nil || year < 1880 || year > time.Now().Year()+2 {
			continue
		}
		res.Items = append(res.Items, discoveryItem{ID: item.ID, Type: item.Type, Year: year})
	}
	now := time.Now().UTC()
	res.FetchedAt = &now
	_ = json.NewEncoder(w).Encode(res)
}
