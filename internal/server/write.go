package server

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/justinswe/std/errors"
)

type requestInput struct {
	MediaID string `json:"media_id" jsonschema:"media_id from search_media, such as movie:438631"`
	Quality string `json:"quality,omitempty" jsonschema:"a quality from get_media; omit for the default"`
	Seasons []int  `json:"seasons,omitempty" jsonschema:"series only: season numbers to request; omit for all"`
}

// requestMedia implements request_media.
func (c *seerrClient) requestMedia(ctx context.Context, in requestInput) (requestSummary, error) {
	ref, err := parseMediaID(in.MediaID)
	if err != nil {
		return requestSummary{}, err
	}
	if ref.kind == kindMovie && len(in.Seasons) > 0 {
		return requestSummary{}, errors.New("seasons applies only to a series: omit it for a film")
	}
	title, err := c.title(ctx, ref)
	if err != nil {
		return requestSummary{}, err
	}
	if err := requestable(title, ref, in); err != nil {
		return requestSummary{}, err
	}
	options, err := c.qualities(ctx, ref)
	if err != nil {
		return requestSummary{}, err
	}
	body := map[string]any{"mediaType": ref.kind, "mediaId": ref.id, "is4k": false}
	if in.Quality != "" {
		profile, err := options.find(in.Quality)
		if err != nil {
			return requestSummary{}, err
		}
		body["serverId"], body["profileId"] = options.serverID, profile.ID
	}
	if ref.kind == kindTV {
		body["seasons"] = "all"
		if len(in.Seasons) > 0 {
			// Seerr stores a repeated season once per mention.
			seasons := slices.Clone(in.Seasons)
			slices.Sort(seasons)
			body["seasons"] = slices.Compact(seasons)
		}
	}
	var created seerrRequest
	if err := c.do(ctx, http.MethodPost, "/request", nil, body, &created); err != nil {
		return requestSummary{}, errors.Wrapf(err, "request %s", ref)
	}
	// A title that Radarr or Sonarr already has keeps its own quality, which Seerr does not report.
	if !title.managed() {
		// An override rule in Seerr can choose the profile, so the answer is the authority on it.
		if created.ProfileName = options.name(created.ProfileID); created.ProfileName == "" {
			created.ProfileName = options.name(options.defaultID)
		}
	}
	out := summarize(created, ref)
	out.Title = title.displayTitle()
	return out, nil
}

// requestable rejects requests that Seerr would accept and then not carry out.
func requestable(title seerrTitle, ref mediaRef, in requestInput) error {
	if ref.kind == kindMovie && title.status() == mediaStatuses[5] {
		return errors.Errorf("%s is already in the library, and Seerr cannot replace it", title.displayTitle())
	}
	if ref.kind == kindTV && title.MediaInfo != nil && title.MediaInfo.Status == 5 {
		return errors.Errorf("%s is complete in the library: a new season can be requested after Seerr's next library scan, but specials cannot", title.displayTitle())
	}
	if in.Quality != "" && title.managed() {
		return errors.Errorf("%s already has %s and keeps the quality set there: omit quality to request it as it is",
			ref.service(), title.displayTitle())
	}
	var numbers []int
	for _, s := range title.Seasons {
		numbers = append(numbers, s.SeasonNumber)
	}
	for _, number := range in.Seasons {
		if !slices.Contains(numbers, number) {
			return errors.Errorf("%s has no season %d: choose from %v", title.displayTitle(), number, numbers)
		}
	}
	return nil
}

type cancelInput struct {
	RequestID int `json:"request_id" jsonschema:"request_id from list_requests"`
}

type cancelOutput struct {
	RequestID int  `json:"request_id"`
	Canceled  bool `json:"canceled"`
}

// cancelRequest implements cancel_request.
func (c *seerrClient) cancelRequest(ctx context.Context, in cancelInput) (cancelOutput, error) {
	if err := c.do(ctx, http.MethodDelete, fmt.Sprintf("/request/%d", in.RequestID), nil, nil, nil); err != nil {
		// One answer for both, so that nobody can probe which requests exist.
		var refused *seerrError
		if errors.As(err, &refused) && (refused.status == http.StatusUnauthorized || refused.status == http.StatusNotFound) {
			return cancelOutput{}, errors.Errorf("request %d is not one of yours that waits for approval: see list_requests", in.RequestID)
		}
		return cancelOutput{}, errors.Wrapf(err, "cancel request %d", in.RequestID)
	}
	return cancelOutput{RequestID: in.RequestID, Canceled: true}, nil
}
