package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"golang.org/x/crypto/bcrypt"

	"github.com/meckpomboy/wp-plattform/internal/crypto"
)

var (
	// ErrUsernameRule is returned for a name with other characters or too long.
	ErrUsernameRule = errors.New("username: 1-32 characters a-z, 0-9, '.', '_' or '-'")
	// ErrNameTaken is returned if the user cannot be stored, normally a duplicate name.
	ErrNameTaken = errors.New("create user (does the name already exist?)")
)

// ErrPasswordRule is returned for a new password of the wrong length.
var ErrPasswordRule = fmt.Errorf("password must have %d to %d bytes", MinPasswordLen, maxPasswordLen)

// ChangePassword needs the current password and a fresh TOTP code. All other
// sessions of the user end.
func (s *Service) ChangePassword(ctx context.Context, ip string, sess Session, current, next, code string) error {
	if len(next) < MinPasswordLen || len(next) > maxPasswordLen {
		return ErrPasswordRule
	}
	attempt, err := s.reserve(ctx, ip)
	if err != nil {
		return err
	}
	s.delay(ctx, sess.Username)
	var hash []byte
	if err := s.db.QueryRowContext(ctx, "SELECT pw_hash FROM users WHERE id = ?", sess.UserID).Scan(&hash); err != nil {
		return err
	}
	if bcrypt.CompareHashAndPassword(hash, []byte(current)) != nil {
		s.countFailure(sess.Username, true)
		return ErrInvalid
	}
	if err := s.release(ctx, attempt); err != nil {
		return err
	}
	if err := s.Confirm(ctx, ip, sess, code, "account.password", sess.Username); err != nil {
		return err
	}
	hash, err = bcrypt.GenerateFromPassword([]byte(next), bcryptCost)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE users SET pw_hash = ? WHERE id = ?", hash, sess.UserID); err != nil {
		return err
	}
	return s.endOtherSessions(ctx, sess)
}

func (s *Service) endOtherSessions(ctx context.Context, sess Session) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ? AND id_hash <> ?", sess.UserID, sess.IDHash)
	return err
}

// NewTOTP returns a new secret. It changes nothing: SetTOTP stores it once the
// app has proven that it knows it, so a failed setup cannot lock the user out.
func (s *Service) NewTOTP(ctx context.Context, ip string, sess Session, code string) (*otp.Key, error) {
	if err := s.Confirm(ctx, ip, sess, code, "account.totp.start", sess.Username); err != nil {
		return nil, err
	}
	return totp.Generate(totp.GenerateOpts{Issuer: "WP-Plattform", AccountName: sess.Username})
}

// SetTOTP stores the secret if the code was made with it.
func (s *Service) SetTOTP(ctx context.Context, sess Session, secret, code string) error {
	current := s.Now().Unix() / totpPeriod
	for step := current - 1; step <= current+1; step++ {
		want, err := totp.GenerateCode(secret, time.Unix(step*totpPeriod, 0))
		if err != nil {
			return errors.New("invalid TOTP secret")
		}
		if !codeRe.MatchString(code) || want != code {
			continue
		}
		sealed := s.box.Seal([]byte(secret), crypto.AAD("users", "totp_secret_enc", sess.UserID))
		if _, err := s.db.ExecContext(ctx, "UPDATE users SET totp_secret_enc = ?, totp_last_step = ? WHERE id = ?",
			sealed, step, sess.UserID); err != nil {
			return err
		}
		s.audit(ctx, sess.UserID, "account.totp", sess.Username, "")
		return s.endOtherSessions(ctx, sess)
	}
	return ErrInvalid
}
