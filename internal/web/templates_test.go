package web

import (
	"io"
	"testing"

	"github.com/meckpomboy/wp-plattform/internal/config"
	"github.com/meckpomboy/wp-plattform/internal/sites"
)

// Template errors only show when a page is executed with data.
func TestSiteTemplatesRender(t *testing.T) {
	s, err := New(config.Config{}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ext := []sites.Extension{{Name: "akismet", Status: "inactive", Update: "available", Version: "1", UpdateVersion: "2"}}
	p := page{User: "admin", Path: "/sites/1/users", Site: &sites.Site{ID: 1, Status: sites.Active, UpdateBackup: 1},
		Software: &sites.Software{Core: "6.9", CoreUpdate: "6.9.1", Plugins: ext, Themes: ext},
		Users:    []sites.User{{ID: "1", Login: "a", Roles: "administrator"}, {ID: "2", Login: "b", Roles: "editor"}},
		Roles:    []sites.Role{{Name: "Editor", Slug: "editor"}},
		Backups:  []sites.Backup{{ID: 1, SiteID: 1, Kind: "pre-update"}}, BackupsEnabled: true,
	}
	for _, name := range []string{"site", "software", "users"} {
		if err := s.pages[name].ExecuteTemplate(io.Discard, "layout", p); err != nil {
			t.Error(name, err)
		}
	}
}
