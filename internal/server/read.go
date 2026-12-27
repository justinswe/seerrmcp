package server

import (
	"context"
	"net/url"
	"slices"
	"strconv"
	"sync"

	"github.com/justinswe/std/errors"
)

// requestsPerPage is the page size of list_requests.
const requestsPerPage = 10

// requestFilters are the values list_requests passes to Seerr's request filter.
var requestFilters = []string{"all", "pending", "approved", "processing", "available", "failed"}

// categories maps each discover_media category to its Seerr path.
var categories = map[string]string{
	"trending":        "/discover/trending",
	"popular_movies":  "/discover/movies",
	"upcoming_movies": "/discover/movies/upcoming",
	"popular_tv":      "/discover/tv",
	"upcoming_tv":     "/discover/tv/upcoming",
}

// categoryNames lists the categories in a fixed order, so the tool list never changes between calls.
func categoryNames() []string {
	names := make([]string, 0, len(categories))
	for name := range categories {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

type searchInput struct {
	Query string `json:"query" jsonschema:"title to look for"`
	Type  string `json:"type,omitempty" jsonschema:"return only films or only series"`
	Page  int    `json:"page,omitempty" jsonschema:"page of results, from 1"`
}

type discoverInput struct {
	Category string `json:"category" jsonschema:"which list to return"`
	Page     int    `json:"page,omitempty" jsonschema:"page of results, from 1"`
}

// mediaSummary is one title in a list.
type mediaSummary struct {
	MediaID  string `json:"media_id"`
	Title    string `json:"title"`
	Year     int    `json:"year,omitempty"`
	Status   string `json:"status"`
	Overview string `json:"overview,omitempty"`
}

type mediaList struct {
	Results  []mediaSummary `json:"results"`
	NextPage int            `json:"next_page,omitempty" jsonschema:"set when there are more results"`
}

// searchMedia implements search_media.
func (c *seerrClient) searchMedia(ctx context.Context, in searchInput) (mediaList, error) {
	query := pageQuery(in.Page)
	query.Set("query", in.Query)
	return c.list(ctx, "/search", query, in.Type)
}

// discoverMedia implements discover_media.
func (c *seerrClient) discoverMedia(ctx context.Context, in discoverInput) (mediaList, error) {
	kind := ""
	switch in.Category {
	case "popular_movies", "upcoming_movies":
		kind = kindMovie
	case "popular_tv", "upcoming_tv":
		kind = kindTV
	}
	return c.list(ctx, categories[in.Category], pageQuery(in.Page), kind)
}

// list reads one page of titles and keeps those of the given kind, or films and series when kind is empty.
func (c *seerrClient) list(ctx context.Context, path string, query url.Values, kind string) (mediaList, error) {
	var page seerrPage
	if err := c.get(ctx, path, query, &page); err != nil {
		return mediaList{}, errors.Wrap(err, "list titles")
	}
	out := mediaList{Results: []mediaSummary{}}
	for _, title := range page.Results {
		// Seerr also returns people and collections, which cannot be requested.
		if title.MediaType != kindMovie && title.MediaType != kindTV || kind != "" && title.MediaType != kind {
			continue
		}
		out.Results = append(out.Results, mediaSummary{
			MediaID:  mediaRef{kind: title.MediaType, id: title.ID}.String(),
			Title:    title.displayTitle(),
			Year:     title.year(),
			Status:   title.status(),
			Overview: shorten(string(title.Overview), listOverview),
		})
	}
	if page.Page < page.TotalPages {
		out.NextPage = page.Page + 1
	}
	return out, nil
}

type mediaInput struct {
	MediaID string `json:"media_id" jsonschema:"media_id from search_media, such as movie:438631"`
}

// season is one season of a series.
type season struct {
	Number   int    `json:"number"`
	Episodes int    `json:"episodes"`
	Status   string `json:"status"`
}

// download is one item in the download queue.
type download struct {
	Percent  int    `json:"percent"`
	Status   string `json:"status"`
	TimeLeft string `json:"time_left,omitempty"`
}

// requestSummary is one request.
type requestSummary struct {
	RequestID   int        `json:"request_id"`
	MediaID     string     `json:"media_id"`
	Title       string     `json:"title,omitempty"`
	Status      string     `json:"status"`
	MediaStatus string     `json:"media_status,omitempty"`
	Quality     string     `json:"quality,omitempty"`
	Seasons     []int      `json:"seasons,omitempty"`
	RequestedAt string     `json:"requested_at,omitempty"`
	Downloads   []download `json:"downloads,omitempty"`
}

type mediaDetails struct {
	mediaSummary
	Released       string           `json:"released,omitempty" jsonschema:"first release or air date"`
	ReleaseStatus  string           `json:"release_status,omitempty"`
	RuntimeMinutes int              `json:"runtime_minutes,omitempty"`
	Genres         []string         `json:"genres,omitempty"`
	Seasons        []season         `json:"seasons,omitempty"`
	Requests       []requestSummary `json:"requests,omitempty"`
	Downloads      []download       `json:"downloads,omitempty" jsonschema:"at most the first five"`
	DownloadCount  int              `json:"download_count,omitempty"`
	Qualities      []string         `json:"qualities,omitempty"`
	DefaultQuality string           `json:"default_quality,omitempty"`
	Note           string           `json:"note,omitempty"`
}

// getMedia implements get_media.
func (c *seerrClient) getMedia(ctx context.Context, in mediaInput) (mediaDetails, error) {
	ref, err := parseMediaID(in.MediaID)
	if err != nil {
		return mediaDetails{}, err
	}
	title, err := c.title(ctx, ref)
	if err != nil {
		return mediaDetails{}, err
	}
	out := mediaDetails{
		mediaSummary: mediaSummary{
			MediaID:  ref.String(),
			Title:    title.displayTitle(),
			Year:     title.year(),
			Status:   title.status(),
			Overview: shorten(string(title.Overview), detailOverview),
		},
		Released:       title.released(),
		ReleaseStatus:  string(title.Status),
		RuntimeMinutes: title.Runtime,
	}
	for _, genre := range title.Genres {
		out.Genres = append(out.Genres, string(genre.Name))
	}
	media := seerrMedia{}
	if title.MediaInfo != nil {
		media = *title.MediaInfo
	}
	for _, s := range title.Seasons {
		if s.SeasonNumber > 0 {
			out.Seasons = append(out.Seasons, season{
				Number: s.SeasonNumber, Episodes: s.EpisodeCount, Status: seasonStatus(media, s.SeasonNumber),
			})
		}
	}
	out.Downloads, out.DownloadCount = downloads(media)

	options, err := c.qualities(ctx, ref)
	if err != nil {
		// The title is still worth returning when Radarr or Sonarr is down.
		out.Note = err.Error()
	}
	out.Qualities, out.DefaultQuality = options.names(), options.name(options.defaultID)
	for _, request := range media.Requests {
		// Seerr also returns the requests of other people here.
		if strconv.Itoa(request.RequestedBy.ID) != c.userID {
			continue
		}
		request.ProfileName = options.name(request.ProfileID)
		out.Requests = append(out.Requests, summarize(request, ref))
	}
	return out, nil
}

// seasonStatus names the status of one season, from the library or else from an open request.
func seasonStatus(media seerrMedia, number int) string {
	for _, s := range media.Seasons {
		if s.SeasonNumber == number && max(s.Status, s.Status4K) > 1 {
			return mediaStatus(s.Status, s.Status4K)
		}
	}
	for _, request := range media.Requests {
		open := request.Status == 1 || request.Status == 2
		if open && slices.ContainsFunc(request.Seasons, func(s seerrSeason) bool { return s.SeasonNumber == number }) {
			return statusName(requestStatuses, request.Status)
		}
	}
	return mediaStatuses[1]
}

// downloads lists the first downloads of a title and counts them all.
func downloads(media seerrMedia) ([]download, int) {
	queue := slices.Concat(media.DownloadStatus, media.DownloadStatus4K)
	var out []download
	for _, item := range queue[:min(len(queue), maxDownloads)] {
		percent := 0
		if item.Size > 0 {
			percent = int(100 * (item.Size - item.SizeLeft) / item.Size)
		}
		out = append(out, download{Percent: percent, Status: string(item.Status), TimeLeft: string(item.TimeLeft)})
	}
	return out, len(queue)
}

// summarize converts a request for the title ref.
func summarize(request seerrRequest, ref mediaRef) requestSummary {
	out := requestSummary{
		RequestID:   request.ID,
		MediaID:     ref.String(),
		Status:      statusName(requestStatuses, request.Status),
		Quality:     request.ProfileName,
		RequestedAt: request.CreatedAt,
	}
	for _, s := range request.Seasons {
		out.Seasons = append(out.Seasons, s.SeasonNumber)
	}
	return out
}

type requestsInput struct {
	Filter string `json:"filter,omitempty" jsonschema:"which requests to return; all when omitted"`
	Page   int    `json:"page,omitempty" jsonschema:"page of results, from 1"`
}

type requestList struct {
	Requests []requestSummary `json:"requests"`
	Total    int              `json:"total"`
	NextPage int              `json:"next_page,omitempty" jsonschema:"set when there are more results"`
}

// listRequests implements list_requests.
func (c *seerrClient) listRequests(ctx context.Context, in requestsInput) (requestList, error) {
	page := max(in.Page, 1)
	query := url.Values{
		"take": {strconv.Itoa(requestsPerPage)},
		"skip": {strconv.Itoa((page - 1) * requestsPerPage)},
	}
	if in.Filter != "" {
		query.Set("filter", in.Filter)
	}
	var answer struct {
		PageInfo struct {
			Pages   int `json:"pages"`
			Results int `json:"results"`
		} `json:"pageInfo"`
		Results []seerrRequest `json:"results"`
	}
	if err := c.get(ctx, "/request", query, &answer); err != nil {
		return requestList{}, errors.Wrap(err, "list requests")
	}

	out := requestList{Requests: make([]requestSummary, len(answer.Results)), Total: answer.PageInfo.Results}
	var titles sync.WaitGroup
	for i, request := range answer.Results {
		titles.Go(func() {
			ref := mediaRef{kind: request.Type, id: request.Media.TMDBID}
			summary := summarize(request, ref)
			summary.MediaStatus = mediaStatus(request.Media.Status, request.Media.Status4K)
			summary.Downloads, _ = downloads(request.Media)
			// Seerr's request list has no titles; the media_id still identifies one that cannot be read.
			if title, err := c.title(ctx, ref); err == nil {
				summary.Title = title.displayTitle()
			}
			out.Requests[i] = summary
		})
	}
	titles.Wait()
	if page < answer.PageInfo.Pages {
		out.NextPage = page + 1
	}
	return out, nil
}
