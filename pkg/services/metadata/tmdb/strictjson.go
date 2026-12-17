package tmdb

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"

	"streamnzb/pkg/services/metadata/certification"
)

// Responses whose contract is verified are read strictly
// (certification.ParseStrictJSON), and the nested shape the caller decides on
// must be present with the right types. Anything else is an error. Endpoints
// read without a check keep the lenient decode.

// decodeVerified reads data strictly, lets check judge the shape of the
// resulting top-level object, and then decodes it into dst.
func decodeVerified(data []byte, check func(root map[string]any) error, dst any) error {
	parsed, err := certification.ParseStrictJSON(data)
	if err != nil {
		return err
	}
	root, ok := parsed.(map[string]any)
	if !ok {
		return errors.New("not a JSON object")
	}
	if err := check(root); err != nil {
		return err
	}
	return json.Unmarshal(data, dst)
}

// listOf is the array under key: it must be there, and not null.
func listOf(obj map[string]any, key string) ([]any, error) {
	list, ok := obj[key].([]any)
	if !ok {
		return nil, fmt.Errorf("no %q list", key)
	}
	return list, nil
}

// eachObject calls check on every entry of list, which must all be objects.
func eachObject(list []any, what string, check func(map[string]any) error) error {
	for _, entry := range list {
		obj, ok := entry.(map[string]any)
		if !ok {
			return fmt.Errorf("a %s is not an object", what)
		}
		if err := check(obj); err != nil {
			return err
		}
	}
	return nil
}

// needString requires key to be present as a string. It may be empty: TMDB
// says "no certification" with "".
func needString(obj map[string]any, key string) error {
	if _, ok := obj[key].(string); !ok {
		return fmt.Errorf("%q is not a string", key)
	}
	return nil
}

// needInt requires key to be present as a whole number that fits an int32.
func needInt(obj map[string]any, key string) error {
	n, ok := obj[key].(float64)
	if !ok || n != math.Trunc(n) || math.Abs(n) > math.MaxInt32 {
		return fmt.Errorf("%q is not a whole number", key)
	}
	return nil
}

// checkMovieCertifications judges /movie/{id}/release_dates: a list of
// countries, each with a list of release dates that each carry a certification
// string (empty when there is none). An empty list is TMDB saying it has no
// ratings, which is an answer.
func checkMovieCertifications(root map[string]any) error {
	results, err := listOf(root, "results")
	if err != nil {
		return err
	}
	return eachObject(results, "country", func(country map[string]any) error {
		if err := needString(country, "iso_3166_1"); err != nil {
			return err
		}
		dates, err := listOf(country, "release_dates")
		if err != nil {
			return err
		}
		return eachObject(dates, "release date", func(date map[string]any) error {
			return needString(date, "certification")
		})
	})
}

// checkTVCertifications judges /tv/{id}/content_ratings: a list of countries,
// each with a rating string (empty when there is none).
func checkTVCertifications(root map[string]any) error {
	results, err := listOf(root, "results")
	if err != nil {
		return err
	}
	return eachObject(results, "country", func(country map[string]any) error {
		if err := needString(country, "iso_3166_1"); err != nil {
			return err
		}
		return needString(country, "rating")
	})
}

// checkGenreList judges /genre/{type}/list: a list of genres with a whole
// number id and a name. An empty list is an answer too.
func checkGenreList(root map[string]any) error {
	genres, err := listOf(root, "genres")
	if err != nil {
		return err
	}
	return eachObject(genres, "genre", func(genre map[string]any) error {
		if err := needInt(genre, "id"); err != nil {
			return err
		}
		return needString(genre, "name")
	})
}

// needID requires key to be want, as a whole number: an answer for another
// record is not an answer for this one.
func needID(obj map[string]any, key string, want int) error {
	if err := needInt(obj, key); err != nil {
		return err
	}
	if got := int(obj[key].(float64)); got != want {
		return fmt.Errorf("answer for %s %d, not %d", key, got, want)
	}
	return nil
}

// checkPersonCredits judges /person/{id}/combined_credits for personID: the
// person's id, and a cast and a crew list (either may be empty, neither may
// be missing or null) of credits that each name their title with a whole id
// and a media type string. A credit whose id is not positive, or whose media
// type is not movie or tv, is kept and simply never listed. Display fields
// may be missing or null, but adult, which keeps a credit off every page, is
// a bool when it is there.
func checkPersonCredits(personID int) func(map[string]any) error {
	return func(root map[string]any) error {
		if err := needID(root, "id", personID); err != nil {
			return err
		}
		for _, key := range []string{"cast", "crew"} {
			list, err := listOf(root, key)
			if err != nil {
				return err
			}
			if err := eachObject(list, "credit", func(credit map[string]any) error {
				if err := needInt(credit, "id"); err != nil {
					return err
				}
				if err := needString(credit, "media_type"); err != nil {
					return err
				}
				if adult, ok := credit["adult"]; ok {
					if _, ok := adult.(bool); !ok {
						return errors.New(`"adult" is not a bool`)
					}
				}
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	}
}

// imdbIDPattern is a well-formed IMDb title id.
var imdbIDPattern = regexp.MustCompile(`^tt[0-9]{7,}$`)

// checkExternalIDs judges /{type}/{id}/external_ids for tmdbID: the record's
// id, and an imdb_id that is a well-formed IMDb id, or null or "", which is
// TMDB's answer that the title has none. A missing imdb_id is not that answer.
func checkExternalIDs(tmdbID int) func(map[string]any) error {
	return func(root map[string]any) error {
		if err := needID(root, "id", tmdbID); err != nil {
			return err
		}
		imdb, ok := root["imdb_id"]
		if !ok {
			return errors.New(`no "imdb_id"`)
		}
		if s, isString := imdb.(string); imdb != nil && (!isString || s != "" && !imdbIDPattern.MatchString(s)) {
			return fmt.Errorf("imdb_id %v is not an IMDb id", imdb)
		}
		return nil
	}
}

// checkFindIMDb judges /find/{imdb_id}?external_source=imdb_id: the movie and
// the series records carrying the id, as two lists (either may be empty,
// neither may be missing or null) of objects with whole, positive ids. TMDB
// answers an id it does not know with both lists empty.
func checkFindIMDb(root map[string]any) error {
	for _, key := range []string{"movie_results", "tv_results"} {
		list, err := listOf(root, key)
		if err != nil {
			return err
		}
		if err := eachObject(list, "record", func(rec map[string]any) error {
			if err := needInt(rec, "id"); err != nil {
				return err
			}
			if rec["id"].(float64) <= 0 {
				return fmt.Errorf("record id %v", rec["id"])
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}
