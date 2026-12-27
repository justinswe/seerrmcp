package server

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/justinswe/std/errors"
	"go.uber.org/zap"
)

const (
	kindMovie = "movie"
	kindTV    = "tv"

	// listOverview and detailOverview cap the plot summary, in characters.
	listOverview   = 120
	detailOverview = 400
	// maxDownloads caps the downloads listed for one title, because a season can have dozens.
	maxDownloads = 5
)

// mediaStatuses names Seerr's MediaStatus values.
var mediaStatuses = map[int]string{
	1: "not_requested",
	2: "pending_approval",
	3: "processing",
	4: "partially_available",
	5: "available",
	6: "blocklisted",
	7: "deleted",
}

// requestStatuses names Seerr's MediaRequestStatus values.
var requestStatuses = map[int]string{
	1: "pending_approval",
	2: "approved",
	3: "declined",
	4: "failed",
	5: "completed",
}

// statusName looks up a status and keeps an unknown value visible.
func statusName(names map[int]string, value int) string {
	if name, ok := names[value]; ok {
		return name
	}
	return fmt.Sprintf("unknown_%d", value)
}

// mediaStatus names the standard status, or the 4K status when Seerr has no standard one.
func mediaStatus(standard, fourK int) string {
	if standard <= 1 {
		standard = max(fourK, 1)
	}
	return statusName(mediaStatuses, standard)
}

// status names the status of a title, which has no record until someone requests it.
func (t seerrTitle) status() string {
	if t.MediaInfo == nil {
		return mediaStatuses[1]
	}
	return mediaStatus(t.MediaInfo.Status, t.MediaInfo.Status4K)
}

// managed reports whether Radarr or Sonarr already has the title.
func (t seerrTitle) managed() bool {
	return t.MediaInfo != nil && t.status() != mediaStatuses[7] &&
		(t.MediaInfo.ExternalServiceID > 0 || t.MediaInfo.ExternalServiceID4K > 0)
}

// mediaRef identifies one film or series by its TMDB ID.
type mediaRef struct {
	kind string
	id   int
}

func (r mediaRef) String() string { return r.kind + ":" + strconv.Itoa(r.id) }

// path is the title's place in the Seerr API.
func (r mediaRef) path() string { return "/" + r.kind + "/" + strconv.Itoa(r.id) }

// service names the app that downloads this kind of title.
func (r mediaRef) service() string {
	if r.kind == kindMovie {
		return "radarr"
	}
	return "sonarr"
}

// parseMediaID reads a media_id such as "movie:438631".
func parseMediaID(value string) (mediaRef, error) {
	kind, number, _ := strings.Cut(strings.TrimSpace(value), ":")
	id, err := strconv.Atoi(number)
	if err != nil || id <= 0 || (kind != kindMovie && kind != kindTV) {
		return mediaRef{}, errors.Errorf(
			`media_id %q is not valid: use a media_id from search_media, such as "movie:438631" or "tv:1396"`, value)
	}
	return mediaRef{kind: kind, id: id}, nil
}

// title reads one film or series.
func (c *seerrClient) title(ctx context.Context, ref mediaRef) (seerrTitle, error) {
	var title seerrTitle
	if err := c.get(ctx, ref.path(), nil, &title); err != nil {
		var refused *seerrError
		// Seerr answers 500 for an ID that TMDB does not know.
		if errors.As(err, &refused) && (refused.status == http.StatusNotFound || refused.status == http.StatusInternalServerError) {
			return title, errors.Errorf("look up %s: %w. Check the media_id with search_media", ref, err)
		}
		return title, errors.Wrapf(err, "look up %s", ref)
	}
	return title, nil
}

// qualities is what a request can choose from on the default server.
type qualities struct {
	serverID  int
	defaultID int
	profiles  []seerrProfile
}

// qualities reads the quality profiles of the server that takes requests for ref.
func (c *seerrClient) qualities(ctx context.Context, ref mediaRef) (qualities, error) {
	var servers []seerrService
	if err := c.get(ctx, "/service/"+ref.service(), nil, &servers); err != nil {
		return qualities{}, errors.Wrap(err, "list download servers")
	}
	index := slices.IndexFunc(servers, func(s seerrService) bool { return s.IsDefault && !s.Is4K })
	if index < 0 {
		// Seerr accepts a request without this server and then silently drops it.
		return qualities{}, errors.Errorf(
			"Seerr has no default non-4K %s server, so a request would never download. Ask an administrator to set one in the Seerr settings", ref.service())
	}
	var details struct {
		Profiles []seerrProfile `json:"profiles"`
	}
	server := servers[index]
	if err := c.get(ctx, fmt.Sprintf("/service/%s/%d", ref.service(), server.ID), nil, &details); err != nil {
		// Seerr repeats the server's internal address in this error, so the agent gets a plain one.
		zap.L().Warn("Read qualities", zap.String("service", ref.service()), zap.Error(err))
		return qualities{}, errors.Errorf("Seerr could not read the qualities of %s: it may be down, so try again later", ref.service())
	}
	return qualities{serverID: server.ID, defaultID: server.ActiveProfileID, profiles: details.Profiles}, nil
}

// names lists the qualities by name.
func (q qualities) names() []string {
	names := make([]string, 0, len(q.profiles))
	for _, profile := range q.profiles {
		names = append(names, profile.Name)
	}
	return names
}

// name returns the name of the quality with this ID, or "" when it no longer exists.
func (q qualities) name(id int) string {
	for _, profile := range q.profiles {
		if profile.ID == id {
			return profile.Name
		}
	}
	return ""
}

// find returns the quality with this name, ignoring case.
func (q qualities) find(name string) (seerrProfile, error) {
	for _, profile := range q.profiles {
		if strings.EqualFold(profile.Name, strings.TrimSpace(name)) {
			return profile, nil
		}
	}
	return seerrProfile{}, errors.Errorf("quality %q does not exist: choose one of %s, or omit quality to use %s",
		name, strings.Join(q.names(), ", "), q.name(q.defaultID))
}

// displayTitle returns the title of a film or the name of a series.
func (t seerrTitle) displayTitle() string { return string(t.Title + t.Name) }

// released returns the first release or air date.
func (t seerrTitle) released() string { return string(t.ReleaseDate + t.FirstAirDate) }

// year returns the release year, or 0 when it is not known.
func (t seerrTitle) year() int {
	year, _, _ := strings.Cut(t.released(), "-")
	number, _ := strconv.Atoi(year)
	return number
}

// shorten cuts text to limit characters.
func shorten(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return strings.TrimSpace(string(runes[:limit])) + "…"
}

// pageQuery selects one page of results.
func pageQuery(page int) url.Values { return url.Values{"page": {strconv.Itoa(max(page, 1))}} }
