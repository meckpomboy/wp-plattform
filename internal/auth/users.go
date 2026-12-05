package auth

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"golang.org/x/crypto/bcrypt"

	"github.com/meckpomboy/wp-plattform/internal/crypto"
)

var (
	// ErrNoUser is returned for an unknown user id.
	ErrNoUser = errors.New("no such user")
	// ErrOwnAccount protects the signed-in user: the own account is changed in the settings.
	ErrOwnAccount = errors.New("not possible for the own account")
)

// User is a panel administrator.
type User struct {
	ID        int64
	Username  string
	Created   time.Time
	LastLogin time.Time // zero if never
}

// Users lists all administrators by name.
func (s *Service) Users(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT u.id, u.username, u.created_at, coalesce((SELECT max(a.ts) FROM audit_log a
		   WHERE a.user_id = u.id AND a.action = 'login.ok' AND a.target = u.username AND a.ts >= u.created_at), 0)
		 FROM users u ORDER BY u.username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []User
	for rows.Next() {
		var u User
		var created, login int64
		if err := rows.Scan(&u.ID, &u.Username, &created, &login); err != nil {
			return nil, err
		}
		u.Created = time.Unix(created, 0)
		if login > 0 {
			u.LastLogin = time.Unix(login, 0)
		}
		all = append(all, u)
	}
	return all, rows.Err()
}

// User returns one administrator.
func (s *Service) User(ctx context.Context, id int64) (User, error) {
	u := User{ID: id}
	var created int64
	err := s.db.QueryRowContext(ctx, "SELECT username, created_at FROM users WHERE id = ?", id).Scan(&u.Username, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNoUser
	}
	u.Created = time.Unix(created, 0)
	return u, err
}

// AddUser creates an administrator on behalf of a signed-in one.
func (s *Service) AddUser(ctx context.Context, ip string, sess Session, code, username, password string) (*otp.Key, error) {
	if err := s.Confirm(ctx, ip, sess, code, "user.create", username); err != nil {
		return nil, err
	}
	return s.CreateUser(ctx, username, password)
}

// other confirms an action on somebody else's account.
func (s *Service) other(ctx context.Context, ip string, sess Session, code, action string, id int64) (User, error) {
	if id == sess.UserID {
		return User{}, ErrOwnAccount
	}
	u, err := s.User(ctx, id)
	if err != nil {
		return User{}, err
	}
	return u, s.Confirm(ctx, ip, sess, code, action, u.Username)
}

func (s *Service) endSessions(ctx context.Context, userID int64) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ?", userID)
	return err
}

// ResetPassword sets a new password for another user and signs them out.
func (s *Service) ResetPassword(ctx context.Context, ip string, sess Session, code string, id int64, password string) error {
	if len(password) < MinPasswordLen || len(password) > maxPasswordLen {
		return ErrPasswordRule
	}
	if _, err := s.other(ctx, ip, sess, code, "user.password", id); err != nil {
		return err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE users SET pw_hash = ? WHERE id = ?", hash, id); err != nil {
		return err
	}
	return s.endSessions(ctx, id)
}

// ResetTOTP gives another user a new secret, to be shown once, and signs them out.
func (s *Service) ResetTOTP(ctx context.Context, ip string, sess Session, code string, id int64) (*otp.Key, error) {
	u, err := s.other(ctx, ip, sess, code, "user.totp", id)
	if err != nil {
		return nil, err
	}
	key, err := totp.Generate(totp.GenerateOpts{Issuer: "WP-Plattform", AccountName: u.Username})
	if err != nil {
		return nil, err
	}
	sealed := s.box.Seal([]byte(key.Secret()), crypto.AAD("users", "totp_secret_enc", id))
	if _, err := s.db.ExecContext(ctx, "UPDATE users SET totp_secret_enc = ?, totp_last_step = 0 WHERE id = ?", sealed, id); err != nil {
		return nil, err
	}
	return key, s.endSessions(ctx, id)
}

// DeleteUser removes another user. Requiring the acting user to still exist in
// the same statement keeps two admins from deleting each other.
func (s *Service) DeleteUser(ctx context.Context, ip string, sess Session, code string, id int64) error {
	if _, err := s.other(ctx, ip, sess, code, "user.delete", id); err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx,
		"DELETE FROM users WHERE id = ? AND EXISTS (SELECT 1 FROM users WHERE id = ?)", id, sess.UserID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, ErrNoUser)
	}
	return nil // sessions go with the user
}
