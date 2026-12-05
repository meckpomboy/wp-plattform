package packages

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Hit is one search result of wordpress.org.
type Hit struct {
	Slug     string `json:"slug"`
	Name     string `json:"name"`
	Version  string `json:"version"`
	Installs int64  `json:"active_installs"`
}

// SearchWPOrg asks the wordpress.org API. The browser never talks to it.
func SearchWPOrg(ctx context.Context, kind, term string) ([]Hit, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	query := url.Values{
		"action":                           {"query_" + kind + "s"},
		"request[search]":                  {term},
		"request[per_page]":                {"12"},
		"request[fields][active_installs]": {"1"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"https://api.wordpress.org/"+kind+"s/info/1.2/?"+query.Encode(), nil)
	if err != nil {
		return nil, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("wordpress.org answered %d", res.StatusCode)
	}
	return parseHits(io.LimitReader(res.Body, 8<<20))
}

func parseHits(r io.Reader) ([]Hit, error) {
	var answer struct {
		Plugins []Hit `json:"plugins"`
		Themes  []Hit `json:"themes"`
	}
	if err := json.NewDecoder(r).Decode(&answer); err != nil {
		return nil, err
	}
	var hits []Hit
	for _, h := range append(answer.Plugins, answer.Themes...) {
		if !slugRe.MatchString(h.Slug) {
			continue
		}
		// Names arrive with HTML entities; the template escapes them again.
		h.Name = strings.Map(func(c rune) rune {
			if unicode.IsControl(c) {
				return -1
			}
			return c
		}, html.UnescapeString(h.Name))
		if utf8.RuneCountInString(h.Name) > 100 {
			h.Name = string([]rune(h.Name)[:100]) + " …"
		}
		hits = append(hits, h)
	}
	return hits, nil
}
