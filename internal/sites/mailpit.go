package sites

// Mail catcher for tests: one shared Mailpit container (deploy/compose.yml) that
// is connected to the network of a site on demand. WordPress then sends to
// mailpit:1025. The web interface listens on 127.0.0.1 of the server only.

import (
	"context"
	"errors"
	"strings"
	"time"
)

const mailpitContainer = "mailpit"

// ErrNoMailpit is returned while the container does not exist.
var ErrNoMailpit = errors.New("Der Container mailpit läuft nicht. Auf dem Server install.sh ausführen.")

func isMissing(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no such") || strings.Contains(msg, "not found") || strings.Contains(msg, "is not connected")
}

func (s *Service) connectMailpit(ctx context.Context, site Site) error {
	err := s.run(ctx, "network", "connect", "--alias", "mailpit", site.network(), mailpitContainer)
	switch {
	case err == nil || strings.Contains(err.Error(), "already exists"):
		return nil
	case isMissing(err) && strings.Contains(err.Error(), mailpitContainer):
		return ErrNoMailpit
	}
	return err
}

func (s *Service) disconnectMailpit(ctx context.Context, site Site) error {
	if err := s.run(ctx, "network", "disconnect", "-f", site.network(), mailpitContainer); err != nil && !isMissing(err) {
		return err
	}
	return nil
}

// SetMailpit connects or disconnects the mail catcher.
func (s *Service) SetMailpit(ctx context.Context, id int64, on bool) error {
	site, err := s.idle(ctx, id)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if on {
		err = s.connectMailpit(ctx, site)
	} else {
		err = s.disconnectMailpit(ctx, site)
	}
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, "UPDATE sites SET mailpit = ? WHERE id = ?", on, id)
	return err
}
