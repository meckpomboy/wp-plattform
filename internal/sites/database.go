package sites

import (
	"context"
	"os"

	"github.com/meckpomboy/wp-plattform/internal/adminer"
)

// Database describes the database of a site.
type Database struct {
	Name, User string
	Size       string
}

// Database returns name, user and size.
func (s *Service) Database(ctx context.Context, site Site) (Database, error) {
	d := Database{Name: site.database(), User: site.dbUser(), Size: "unbekannt"}
	size, err := s.maria.Size(ctx, site.database())
	if err != nil {
		return d, err
	}
	d.Size = Backup{Size: size}.SizeText()
	return d, nil
}

// DatabaseLogin returns the account of the site for Adminer.
func (s *Service) DatabaseLogin(ctx context.Context, site Site) (adminer.Login, error) {
	password, err := s.dbPassword(ctx, site)
	return adminer.Login{Domain: site.Domain, User: site.dbUser(), Password: password, Database: site.database()}, err
}

// DumpFile writes a dump into a temporary file only root can read. The caller
// removes it.
func (s *Service) DumpFile(ctx context.Context, site Site) (*os.File, error) {
	dir, err := s.dumpDir()
	if err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(dir, site.Slug+"-download-*.sql")
	if err != nil {
		return nil, err
	}
	if err := s.maria.Dump(ctx, site.database(), f); err == nil {
		_, err = f.Seek(0, 0)
		if err == nil {
			return f, nil
		}
	} else {
		f.Close()
		os.Remove(f.Name())
		return nil, err
	}
	f.Close()
	os.Remove(f.Name())
	return nil, err
}
