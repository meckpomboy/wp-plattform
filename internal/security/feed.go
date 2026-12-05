// Package security reads the vulnerability feed and the fail2ban state.
package security

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// FeedURL is the scanner feed of Wordfence Intelligence v3.
const FeedURL = "https://www.wordfence.com/api/intelligence/v3/vulnerabilities/scanner"

const (
	maxFeed = 500 << 20
	// Wordfence limits how often the feed may be fetched.
	reuseFor = time.Hour
)

// Package identifies installed software; Kind is core, plugin or theme.
type Package struct{ Kind, Slug string }

// Finding is one vulnerability affecting one installed version.
type Finding struct {
	Package
	Version string // installed
	FixedIn string // empty if no fix is known
	Title   string
	Rating  string
	Score   float64
	URL     string
	Notice  string // copyright notices that must be shown with the data
}

// The key names follow the data model of the official wordfence-cli.
type record struct {
	Title         string `json:"title"`
	Informational bool   `json:"informational"`
	Software      []struct {
		Type     string `json:"type"`
		Slug     string `json:"slug"`
		Affected map[string]struct {
			From          string `json:"from_version"`
			FromInclusive bool   `json:"from_inclusive"`
			To            string `json:"to_version"`
			ToInclusive   bool   `json:"to_inclusive"`
		} `json:"affected_versions"`
		Patched []string `json:"patched_versions"`
	} `json:"software"`
	References []string `json:"references"`
	CVSS       *struct {
		Score  json.Number `json:"score"`
		Rating string      `json:"rating"`
	} `json:"cvss"`
	Copyrights map[string]json.RawMessage `json:"copyrights"`
}

// Download stores the feed in file unless a fresh copy is already there. The
// key never appears in errors.
func Download(ctx context.Context, key, file string) error {
	if info, err := os.Stat(file); err == nil && time.Since(info.ModTime()) < reuseFor {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, FeedURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return errors.New("Wordfence lehnt den API-Schlüssel ab")
	case http.StatusTooManyRequests:
		return errors.New("zu viele Abrufe bei Wordfence, bitte später erneut prüfen")
	default:
		return fmt.Errorf("Wordfence antwortete mit Status %d", res.StatusCode)
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), "feed-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	n, err := io.Copy(tmp, io.LimitReader(res.Body, maxFeed+1))
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	if n > maxFeed {
		return errors.New("der Feed ist unerwartet groß")
	}
	return os.Rename(tmp.Name(), file)
}

// Match reads the feed record by record and returns what affects the installed
// versions.
func Match(feed io.Reader, installed map[Package][]string) ([]Finding, error) {
	dec := json.NewDecoder(feed)
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errors.New("der Feed hat ein unbekanntes Format")
	}
	var found []Finding
	records, usable := 0, 0
	for dec.More() {
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		var r record
		if err := dec.Decode(&r); err != nil {
			return nil, fmt.Errorf("der Feed hat ein unbekanntes Format: %w", err)
		}
		records++
		for _, sw := range r.Software {
			if sw.Slug == "" || len(sw.Affected) == 0 {
				continue
			}
			usable++
			p := Package{sw.Type, sw.Slug}
			for _, version := range installed[p] {
				affected := false
				for _, a := range sw.Affected {
					affected = affected || inRange(version, a.From, a.FromInclusive, a.To, a.ToInclusive)
				}
				if !affected || r.Informational {
					continue
				}
				f := Finding{Package: p, Version: version, Title: r.Title, Notice: notices(r.Copyrights)}
				for _, patched := range sw.Patched {
					if Compare(patched, version) > 0 && (f.FixedIn == "" || Compare(patched, f.FixedIn) < 0) {
						f.FixedIn = patched
					}
				}
				if r.CVSS != nil {
					f.Rating = r.CVSS.Rating
					f.Score, _ = strconv.ParseFloat(r.CVSS.Score.String(), 64)
				}
				if len(r.References) > 0 && strings.HasPrefix(r.References[0], "https://") {
					f.URL = r.References[0]
				}
				found = append(found, f)
			}
		}
	}
	// Never report "no vulnerabilities" because the format changed.
	if records == 0 || usable == 0 {
		return nil, errors.New("der Feed enthält keine auswertbaren Einträge")
	}
	return found, nil
}

func notices(all map[string]json.RawMessage) string {
	var out []string
	for _, key := range []string{"defiant", "mitre"} {
		var c struct {
			Notice string `json:"notice"`
		}
		if json.Unmarshal(all[key], &c) == nil && c.Notice != "" {
			out = append(out, c.Notice)
		}
	}
	return strings.Join(out, " ")
}

func inRange(v, from string, fromInclusive bool, to string, toInclusive bool) bool {
	if from != "*" {
		if c := Compare(v, from); c < 0 || c == 0 && !fromInclusive {
			return false
		}
	}
	if to != "*" {
		if c := Compare(v, to); c > 0 || c == 0 && !toInclusive {
			return false
		}
	}
	return true
}

// parts splits a version like PHP's version_compare: at separators and between
// digits and letters.
func parts(v string) []string {
	var out []string
	var word []rune
	digit := false
	flush := func() {
		if len(word) > 0 {
			out = append(out, string(word))
			word = word[:0]
		}
	}
	for _, c := range strings.ToLower(v) {
		isDigit := c >= '0' && c <= '9'
		if !isDigit && (c < 'a' || c > 'z') {
			flush()
			continue
		}
		if len(word) > 0 && isDigit != digit {
			flush()
		}
		digit = isDigit
		word = append(word, c)
	}
	flush()
	return out
}

// rank orders the special words of version_compare; numbers rank as "#".
func rank(p string) int {
	if p[0] >= '0' && p[0] <= '9' {
		return 5
	}
	switch p {
	case "dev":
		return 1
	case "alpha", "a":
		return 2
	case "beta", "b":
		return 3
	case "rc":
		return 4
	case "pl", "p":
		return 6
	}
	return 0
}

// Compare orders two versions like PHP's version_compare.
func Compare(a, b string) int {
	x, y := parts(a), parts(b)
	for i := range min(len(x), len(y)) {
		p, q := x[i], y[i]
		if rank(p) == 5 && rank(q) == 5 {
			p, q = strings.TrimLeft(p, "0"), strings.TrimLeft(q, "0")
			if len(p) != len(q) {
				return sign(len(p) - len(q))
			}
			if c := strings.Compare(p, q); c != 0 {
				return c
			}
		} else if c := sign(rank(p) - rank(q)); c != 0 {
			return c
		}
	}
	switch {
	case len(x) > len(y):
		if rank(x[len(y)]) >= 5 {
			return 1
		}
		return -1
	case len(y) > len(x):
		if rank(y[len(x)]) >= 5 {
			return -1
		}
		return 1
	}
	return 0
}

func sign(n int) int {
	return min(1, max(-1, n))
}
