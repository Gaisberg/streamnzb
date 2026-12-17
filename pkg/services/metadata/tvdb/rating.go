package tvdb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"streamnzb/pkg/services/metadata/certification"
	"streamnzb/pkg/services/metadata/metacache"
)

// GetSeriesRating reads one series' content ratings strictly, for a decision
// that gates content: the record the detail page judges
// (/series/{id}/extended), read under ctx. found is false when TVDB answers
// that it has no such series (404). Otherwise the body must be one JSON
// object, with no field twice and well-formed Unicode
// (certification.ParseStrictJSON), status "success", and data the series
// asked for (its whole-number id) with a contentRatings field: null or an
// empty list is TVDB saying the series has no rating, and each rating is an
// object with name and country strings. Anything else (a field missing or of
// another type, another record, a damaged body, an HTTP error) is an error,
// never "unrated", and is not cached.
//
// The record is cached under its own key, "rating/" plus a digest of this
// client's endpoint and API key plus ctx's scope (metacache.WithScope) plus
// the path: the display reads of the same record never write it, another
// source or scope never reads it, and a cached body is
// checked again on every read (one that fails is a miss). Reads of one key run
// one at a time (metacache Exclusive), so a slow, older answer cannot
// overwrite a newer one.
func (c *Client) GetSeriesRating(ctx context.Context, seriesID string) (ratings []ContentRating, found bool, err error) {
	if !c.Configured() {
		return nil, false, fmt.Errorf("TVDB API key not configured")
	}
	want, err := strconv.Atoi(seriesID)
	if err != nil || want <= 0 {
		return nil, false, fmt.Errorf("invalid TVDB series id %q", seriesID)
	}
	path := "/series/" + seriesID + "/extended"
	key := "rating/" + c.Source() + metacache.Scope(ctx) + path
	err = c.cache.Exclusive(ctx, key, func() error {
		if body, ok, _ := c.cache.GetContext(ctx, key); ok {
			if r, err := parseSeriesRating(body, want); err == nil {
				ratings, found = r, true
				return nil
			}
		}
		resp, err := c.doRequestCtx(ctx, http.MethodGet, path, nil)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return nil
		}
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("TVDB %s returned status: %d", path, resp.StatusCode)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return err
		}
		r, err := parseSeriesRating(body, want)
		if err != nil {
			return fmt.Errorf("invalid TVDB response: %w", err)
		}
		ratings, found = r, true
		_ = c.cache.PutContext(ctx, key, body, metadataCacheTTL) // a failed store loses only the cache entry
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return ratings, found, nil
}

// Source identifies the TVDB account and endpoint this client talks to, as a
// digest of both that reveals neither: the same for two clients built from
// the same settings, different when the key or endpoint changes. "" for a
// client without a key, which cannot read anything.
func (c *Client) Source() string {
	if !c.Configured() {
		return ""
	}
	sum := sha256.Sum256([]byte(c.BaseURL + "\x00" + c.apiKey))
	return hex.EncodeToString(sum[:])
}

// parseSeriesRating is GetSeriesRating's check of one body.
func parseSeriesRating(body []byte, want int) ([]ContentRating, error) {
	parsed, err := certification.ParseStrictJSON(body)
	if err != nil {
		return nil, err
	}
	root, _ := parsed.(map[string]any)
	if status, _ := root["status"].(string); status != successVal {
		return nil, fmt.Errorf("status %v", root["status"])
	}
	data, ok := root["data"].(map[string]any)
	if !ok {
		return nil, errors.New("no series record")
	}
	if id, _ := data["id"].(float64); id != float64(want) {
		return nil, fmt.Errorf("answer for series %v, not %d", data["id"], want)
	}
	raw, present := data["contentRatings"]
	if !present {
		return nil, errors.New(`no "contentRatings"`)
	}
	if raw == nil {
		return nil, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, errors.New(`"contentRatings" is not a list`)
	}
	out := make([]ContentRating, 0, len(list))
	for _, item := range list {
		obj, ok := item.(map[string]any)
		if !ok {
			return nil, errors.New("a content rating is not an object")
		}
		name, okName := obj["name"].(string)
		country, okCountry := obj["country"].(string)
		if !okName || !okCountry {
			return nil, errors.New("a content rating without name and country strings")
		}
		out = append(out, ContentRating{Name: name, Country: country})
	}
	return out, nil
}
