package metadata

import "time"

type result struct {
	Source      string       `json:"source"`
	SourceID    string       `json:"sourceId"`
	SourceURL   string       `json:"sourceUrl"`
	Status      string       `json:"status"`
	FetchedAt   *time.Time   `json:"fetchedAt,omitempty"`
	AttemptedAt *time.Time   `json:"attemptedAt,omitempty"`
	Cached      bool         `json:"cached"`
	Partial     bool         `json:"partial,omitempty"`
	Data        *movie       `json:"data,omitempty"`
	Rating      *rating      `json:"rating,omitempty"`
	Error       *failure     `json:"error,omitempty"`
	Dataset     *datasetInfo `json:"dataset,omitempty"`
}

type datasetInfo struct {
	URL          string     `json:"url"`
	LastModified *time.Time `json:"lastModified"`
	RunDate      *string    `json:"runDate"`
}

type movie struct {
	Title           *string       `json:"title"`
	OriginalTitle   *string       `json:"originalTitle"`
	SourceType      *string       `json:"sourceType"`
	Year            *int          `json:"year"`
	PosterSourceURL *string       `json:"posterSourceUrl"`
	Summary         *string       `json:"summary"`
	Directors       []string      `json:"directors"`
	Writers         []string      `json:"writers"`
	Actors          []string      `json:"actors"`
	Genres          []string      `json:"genres"`
	Regions         []string      `json:"regions"`
	Languages       []string      `json:"languages"`
	Aliases         []string      `json:"aliases"`
	ReleaseDates    []releaseDate `json:"releaseDates"`
	EpisodeCount    *int          `json:"episodeCount"`
	Runtime         *runtime      `json:"runtime"`
	IMDbID          *string       `json:"imdbId"`
}

type releaseDate struct {
	Date   string  `json:"date"`
	Region *string `json:"region"`
}

type runtime struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

type rating struct {
	Score        *float64 `json:"score"`
	Scale        int      `json:"scale"`
	Votes        *int     `json:"votes"`
	Average      *float64 `json:"average"`
	AverageScale *int     `json:"averageScale"`
}

type failure struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	status     string
	http       int
	redirect   string
	retryAfter int
}

func (e *failure) Error() string { return e.Code }

func fail(status, code string) *failure {
	return &failure{Code: code, Message: "来源未返回可用的目标作品资料", status: status}
}

func response(id string) result {
	return result{Source: "douban", SourceID: id, SourceURL: "https://movie.douban.com/subject/" + id + "/"}
}

func failed(id string, err *failure) result {
	return response(id).failed(err)
}

func (r result) failed(err *failure) result {
	now := time.Now().UTC()
	r.Status, r.AttemptedAt, r.Error = err.status, &now, err
	r.FetchedAt, r.Data, r.Rating, r.Cached, r.Partial = nil, nil, nil, false, false
	r.Dataset = nil
	return r
}
