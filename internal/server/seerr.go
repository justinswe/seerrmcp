package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/justinswe/std/errors"
	"go.uber.org/zap"
)

const (
	// seerrTimeout bounds one Seerr call, which may wait on TMDB, Radarr or Sonarr.
	seerrTimeout = 25 * time.Second
	// maxSeerrResponse caps a Seerr response; the largest title pages are a few hundred kilobytes.
	maxSeerrResponse = 8 << 20
)

// seerrClient calls the Seerr API as one Seerr user.
type seerrClient struct {
	baseURL string
	apiKey  string
	userID  string
	http    *http.Client
}

// newSeerrClient validates the connection settings and returns a client.
func newSeerrClient(baseURL, apiKey string, userID int) (*seerrClient, error) {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, errors.New("--seerr-url must be an http or https URL")
	}
	if strings.TrimSpace(apiKey) == "" {
		return nil, errors.New("--seerr-api-key is required")
	}
	if userID <= 1 {
		return nil, errors.New("--seerr-user-id must name a user other than 1, which is Seerr's original administrator")
	}
	return &seerrClient{
		baseURL: strings.TrimSuffix(parsed.String(), "/") + "/api/v1",
		apiKey:  strings.TrimSpace(apiKey),
		userID:  strconv.Itoa(userID),
		http: &http.Client{
			Timeout: seerrTimeout,
			// Following a redirect would send the API key to another host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// seerrError is a request that Seerr answered but did not carry out.
type seerrError struct {
	status  int
	message string
}

func (e *seerrError) Error() string { return fmt.Sprintf("Seerr: %s (HTTP %d)", e.message, e.status) }

// get reads path into out.
func (c *seerrClient) get(ctx context.Context, path string, query url.Values, out any) error {
	return c.do(ctx, http.MethodGet, path, query, nil, out)
}

// do sends one request and decodes a JSON answer into out, unless out is nil.
func (c *seerrClient) do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	target := c.baseURL + path
	if len(query) > 0 {
		// Seerr rejects "+" in a query string, so spaces must be sent as %20.
		target += "?" + strings.ReplaceAll(query.Encode(), "+", "%20")
	}
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return errors.Wrap(err, "encode Seerr request")
		}
		payload = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, payload)
	if err != nil {
		return errors.Wrap(err, "build Seerr request")
	}
	req.Header.Set("X-Api-Key", c.apiKey)
	req.Header.Set("X-Api-User", c.userID)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	status, text, err := c.send(req)
	if err != nil {
		// The cause names internal addresses, so it goes to the log and not to the agent.
		zap.L().Warn("Seerr did not answer", zap.Error(err))
		return errors.New("Seerr did not answer: it may be down, so try again later")
	}
	switch status {
	case http.StatusNoContent:
		return nil
	case http.StatusOK, http.StatusCreated:
		if out == nil {
			return nil
		}
		return errors.Wrap(json.Unmarshal(text, out), "decode Seerr response")
	}
	// Seerr answers 202 with a message when it had nothing to do, so that is a refusal too.
	return &seerrError{status: status, message: refusal(status, text)}
}

// send returns the status and body that Seerr answers with.
func (c *seerrClient) send(req *http.Request) (int, []byte, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	text, err := io.ReadAll(io.LimitReader(resp.Body, maxSeerrResponse))
	return resp.StatusCode, text, err
}

// maxOutsideText caps one piece of outside text, in characters.
const maxOutsideText = 500

// outsideText is text that anyone may have written, such as a title from TMDB. Decoding it
// caps its length and drops invisible characters, which can hide instructions to an agent.
type outsideText string

// UnmarshalJSON cleans the text.
func (t *outsideText) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	clean := strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.In(r, unicode.C, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point):
			return -1
		}
		return r
	}, raw)
	*t = outsideText(shorten(clean, maxOutsideText))
	return nil
}

// refusal extracts Seerr's message from an error body.
func refusal(status int, text []byte) string {
	var body struct {
		Message outsideText `json:"message"`
		Error   outsideText `json:"error"`
	}
	// A body that is not JSON leaves both fields empty.
	_ = json.Unmarshal(text, &body)
	for _, message := range []string{string(body.Message), string(body.Error), http.StatusText(status)} {
		if message != "" {
			return message
		}
	}
	return "unexpected response"
}

// seerrPage is one page of search or discover results.
type seerrPage struct {
	Page       int          `json:"page"`
	TotalPages int          `json:"totalPages"`
	Results    []seerrTitle `json:"results"`
}

// seerrTitle holds the fields the tools use from a film or series; films set title and series set name.
type seerrTitle struct {
	ID           int         `json:"id"`
	MediaType    string      `json:"mediaType"`
	Title        outsideText `json:"title"`
	Name         outsideText `json:"name"`
	ReleaseDate  outsideText `json:"releaseDate"`
	FirstAirDate outsideText `json:"firstAirDate"`
	Overview     outsideText `json:"overview"`
	Runtime      int         `json:"runtime"`
	Status       outsideText `json:"status"`
	Genres       []struct {
		Name outsideText `json:"name"`
	} `json:"genres"`
	Seasons []struct {
		SeasonNumber int `json:"seasonNumber"`
		EpisodeCount int `json:"episodeCount"`
	} `json:"seasons"`
	MediaInfo *seerrMedia `json:"mediaInfo"`
}

// seerrMedia is Seerr's own record of a title it tracks. Seerr files a copy from
// a server marked as 4K under the separate fields that end in 4K.
type seerrMedia struct {
	TMDBID              int             `json:"tmdbId"`
	Status              int             `json:"status"`
	Status4K            int             `json:"status4k"`
	Seasons             []seerrSeason   `json:"seasons"`
	Requests            []seerrRequest  `json:"requests"`
	DownloadStatus      []seerrDownload `json:"downloadStatus"`
	DownloadStatus4K    []seerrDownload `json:"downloadStatus4k"`
	ExternalServiceID   int             `json:"externalServiceId"`
	ExternalServiceID4K int             `json:"externalServiceId4k"`
}

// seerrSeason is the status of one season, in the media or the request numbering.
type seerrSeason struct {
	SeasonNumber int `json:"seasonNumber"`
	Status       int `json:"status"`
	Status4K     int `json:"status4k"`
}

// seerrDownload is one item in the Radarr or Sonarr queue. Its title is left out,
// because whoever uploads a torrent chooses that name.
type seerrDownload struct {
	Size     float64     `json:"size"`
	SizeLeft float64     `json:"sizeLeft"`
	Status   outsideText `json:"status"`
	TimeLeft outsideText `json:"timeLeft"`
}

// seerrRequest is one media request.
type seerrRequest struct {
	ID          int           `json:"id"`
	Type        string        `json:"type"`
	Status      int           `json:"status"`
	CreatedAt   string        `json:"createdAt"`
	ProfileID   int           `json:"profileId"`
	ProfileName string        `json:"profileName"`
	Media       seerrMedia    `json:"media"`
	Seasons     []seerrSeason `json:"seasons"`
	RequestedBy struct {
		ID int `json:"id"`
	} `json:"requestedBy"`
}

// seerrService is a Radarr or Sonarr server that Seerr sends requests to.
type seerrService struct {
	ID              int  `json:"id"`
	Is4K            bool `json:"is4k"`
	IsDefault       bool `json:"isDefault"`
	ActiveProfileID int  `json:"activeProfileId"`
}

// seerrProfile is one quality profile of a Radarr or Sonarr server.
type seerrProfile struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}
