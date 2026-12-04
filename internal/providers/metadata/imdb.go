package metadata

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"log"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

const imdbDatasetURL = "https://datasets.imdbws.com/title.ratings.tsv.gz"

type imdbEntry struct {
	id    uint64
	score float64
	votes int
}

type imdbSnapshot struct {
	entries   []imdbEntry
	fetchedAt time.Time
	dataset   datasetInfo
}

func (p *Provider) loadIMDb(ctx context.Context, id string) result {
	base := ratingResponse("imdb", id)
	snapshot, cached, err := p.imdbIndex(ctx)
	if err != nil {
		return base.failed(err)
	}
	base.Status, base.Cached, base.FetchedAt, base.Dataset = "not_in_dataset", cached, &snapshot.fetchedAt, &snapshot.dataset
	base.Rating = &rating{Scale: 10}
	numericID, _ := strconv.ParseUint(id[2:], 10, 64)
	i := sort.Search(len(snapshot.entries), func(i int) bool { return snapshot.entries[i].id >= numericID })
	if i < len(snapshot.entries) && snapshot.entries[i].id == numericID {
		entry := snapshot.entries[i]
		base.Status = "ok"
		base.Rating.Score, base.Rating.Votes = &entry.score, &entry.votes
	}
	return base
}

func (p *Provider) imdbIndex(ctx context.Context) (*imdbSnapshot, bool, *failure) {
	for {
		p.mu.Lock()
		if p.imdb != nil && time.Since(p.imdb.fetchedAt) < 24*time.Hour {
			snapshot := p.imdb
			p.mu.Unlock()
			return snapshot, true, nil
		}
		if p.imdbError != nil && time.Now().Before(p.imdbRetryAt) {
			err := p.imdbError
			p.mu.Unlock()
			return nil, false, err
		}
		if done := p.imdbLoading; done != nil {
			p.mu.Unlock()
			select {
			case <-done:
				continue
			case <-ctx.Done():
				return nil, false, fail("fetch_failed", "upstream_timeout")
			}
		}
		p.imdbLoading = make(chan struct{})
		p.mu.Unlock()
		snapshot, err := p.downloadIMDb(ctx)
		p.mu.Lock()
		p.imdbError = err
		if err == nil {
			p.imdb = snapshot
		} else {
			// A failed full-file refresh must not repeat for every requested title.
			p.imdbRetryAt = time.Now().Add(time.Minute)
		}
		close(p.imdbLoading)
		p.imdbLoading = nil
		p.mu.Unlock()
		return snapshot, false, err
	}
}

func (p *Provider) downloadIMDb(ctx context.Context) (*imdbSnapshot, *failure) {
	body, headers, err := p.fetchRatingSource(ctx, "imdb", imdbDatasetURL, 32<<20)
	if err != nil {
		return nil, err
	}
	entries, err := parseIMDb(body)
	if err != nil {
		return nil, err
	}
	snapshot := &imdbSnapshot{entries: entries, fetchedAt: time.Now().UTC(), dataset: datasetInfo{URL: imdbDatasetURL}}
	if modified, err := http.ParseTime(headers.Get("Last-Modified")); err == nil {
		modified = modified.UTC()
		snapshot.dataset.LastModified = &modified
	}
	if date := headers.Get("X-Amz-Meta-Run-Date"); date != "" {
		if _, err := time.Parse("2006-01-02", date); err == nil {
			snapshot.dataset.RunDate = &date
		}
	}
	log.Printf("[INFO] metadata source=imdb method=dataset records=%d compressed_bytes=%d", len(entries), len(body))
	return snapshot, nil
}

func parseIMDb(body []byte) ([]imdbEntry, *failure) {
	gz, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, fail("parse_failed", "invalid_dataset_gzip")
	}
	defer gz.Close()
	limited := &io.LimitedReader{R: gz, N: (256 << 20) + 1}
	scanner := bufio.NewScanner(limited)
	if !scanner.Scan() || scanner.Text() != "tconst\taverageRating\tnumVotes" {
		return nil, fail("parse_failed", "invalid_dataset_header")
	}
	var entries []imdbEntry
	for scanner.Scan() {
		fields := strings.Split(scanner.Text(), "\t")
		if len(fields) != 3 || !ratingIMDbID.MatchString(fields[0]) {
			return nil, fail("parse_failed", "invalid_dataset_row")
		}
		id, _ := strconv.ParseUint(fields[0][2:], 10, 64)
		score, scoreErr := strconv.ParseFloat(fields[1], 64)
		votes, votesErr := strconv.Atoi(fields[2])
		if scoreErr != nil || votesErr != nil || math.IsNaN(score) || math.IsInf(score, 0) || score < 1 || score > 10 || votes <= 0 {
			return nil, fail("parse_failed", "invalid_dataset_rating")
		}
		entries = append(entries, imdbEntry{id: id, score: score, votes: votes})
	}
	if scanner.Err() != nil || limited.N <= 0 || len(entries) == 0 {
		return nil, fail("parse_failed", "incomplete_dataset")
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].id < entries[j].id })
	for i := 1; i < len(entries); i++ {
		if entries[i].id == entries[i-1].id {
			return nil, fail("parse_failed", "duplicate_dataset_id")
		}
	}
	return entries, nil
}
