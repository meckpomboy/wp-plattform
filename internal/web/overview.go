package web

import (
	"context"
	"log"
	"mime"

	"github.com/meckpomboy/wp-plattform/internal/sites"
)

func init() {
	// not known to every system
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
}

// badges are the counters in the navigation. A failure only hides them.
func (s *Server) badges(ctx context.Context) map[string]int {
	updates, vulns, err := s.sites.Counts(ctx)
	if err != nil {
		log.Printf("navigation counters: %v", err)
	}
	return map[string]int{"/updates": updates, "/sicherheit": vulns}
}

type siteFilter struct {
	Key, Label string
	Count      int
	Current    bool
}

// filterSites returns the sites of the selected filter and all filters with counts.
func filterSites(all []sites.Site, selected string) ([]sites.Site, []siteFilter) {
	filters := []siteFilter{{Label: "Alle"}, {Key: "ok", Label: "Läuft"}, {Key: "problem", Label: "Handlungsbedarf"}, {Key: "staging", Label: "Staging"}}
	match := func(key string, site sites.Site) bool {
		problem := site.Status == sites.Failed || site.CertError != "" || site.BackupError != "" || site.UpdateBackup != 0
		switch key {
		case "ok":
			return site.Status == sites.Active && !problem
		case "problem":
			return problem
		case "staging":
			return site.Parent != 0
		}
		return true
	}
	var list []sites.Site
	current := 0
	for i := range filters {
		if filters[i].Key == selected {
			current = i
		}
		for _, site := range all {
			if match(filters[i].Key, site) {
				filters[i].Count++
			}
		}
	}
	filters[current].Current = true
	for _, site := range all {
		if match(filters[current].Key, site) {
			list = append(list, site)
		}
	}
	return list, filters
}
