// Package auth implements login, TOTP, sessions and the login rate limit.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sync"
	"time"

	"github.com/meckpomboy/wp-plattform/internal/crypto"
	"github.com/meckpomboy/wp-plattform/internal/store"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"golang.org/x/crypto/bcrypt"
)

const (
	// SessionMaxAge is the absolute lifetime of a session.
	SessionMaxAge = 12 * time.Hour
	idleTimeout   = time.Hour
	pendingMaxAge = 5 * time.Minute // between password and TOTP code

	maxFailures   = 5
	failureWindow = 15 * time.Minute
	blockTime     = 15 * time.Minute

	totpPeriod = 30
	// MinPasswordLen and maxPasswordLen (bcrypt limit) bound new passwords.
	MinPasswordLen = 12
	maxPasswordLen = 72
	bcryptCost     = 12
)

var (
	// ErrInvalid is returned for wrong credentials, without saying which part was wrong.
	ErrInvalid = errors.New("invalid credentials")
	// ErrBlocked is returned while an IP address is locked out.
	ErrBlocked = errors.New("too many failed attempts")
	// ErrNoSession is returned for unknown or expired sessions.
	ErrNoSession = errors.New("no session")

	usernameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)
	codeRe     = regexp.MustCompile(`^[0-9]{6}$`)

	// dummyHash keeps the response time equal for unknown users.
	dummyHash, _ = bcrypt.GenerateFromPassword([]byte("dummy password"), bcryptCost)
)

// Session is a validated session of a request.
type Session struct {
	IDHash   string
	UserID   int64
	Username string
	CSRF     string
	MFADone  bool
}

// Service is the authentication service. Now and Sleep are replaceable in tests.
type Service struct {
	db    *sql.DB
	box   *crypto.Box
	Now   func() time.Time
	Sleep func(context.Context, time.Duration)

	limitMu  sync.Mutex // makes check-and-record of attempts atomic
	failMu   sync.Mutex
	accounts map[string]int // consecutive failures per account
}

// New creates the service.
func New(s *store.Store, box *crypto.Box) *Service {
	return &Service{db: s.DB, box: box, Now: time.Now, accounts: map[string]int{},
		Sleep: func(ctx context.Context, d time.Duration) {
			select {
			case <-time.After(d):
			case <-ctx.Done():
			}
		}}
}

// CreateUser stores a new admin and returns the TOTP key to show once.
func (s *Service) CreateUser(ctx context.Context, username, password string) (*otp.Key, error) {
	if !usernameRe.MatchString(username) {
		return nil, errors.New("username: 1-32 characters a-z, 0-9, '.', '_' or '-'")
	}
	if len(password) < MinPasswordLen || len(password) > maxPasswordLen {
		return nil, fmt.Errorf("password must have %d to %d bytes", MinPasswordLen, maxPasswordLen)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)
	if err != nil {
		return nil, err
	}
	key, err := totp.Generate(totp.GenerateOpts{Issuer: "WP-Plattform", AccountName: username})
	if err != nil {
		return nil, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		"INSERT INTO users (username, pw_hash, totp_secret_enc, created_at) VALUES (?, ?, x'', ?)",
		username, hash, s.Now().Unix())
	if err != nil {
		return nil, fmt.Errorf("create user (does the name already exist?): %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	sealed := s.box.Seal([]byte(key.Secret()), crypto.AAD("users", "totp_secret_enc", id))
	if _, err := tx.ExecContext(ctx, "UPDATE users SET totp_secret_enc = ? WHERE id = ?", sealed, id); err != nil {
		return nil, err
	}
	return key, tx.Commit()
}

// reserve records an attempt before it is verified, so parallel requests cannot pass the limit.
func (s *Service) reserve(ctx context.Context, ip string) (int64, error) {
	s.limitMu.Lock()
	defer s.limitMu.Unlock()

	now := s.Now()
	if _, err := s.db.ExecContext(ctx, "DELETE FROM login_attempts WHERE ts < ?",
		now.Add(-failureWindow-blockTime).Unix()); err != nil {
		return 0, err
	}
	// Blocked if the newest failure completed a run of maxFailures and is younger than blockTime.
	var newest, oldest sql.NullInt64
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT max(ts), min(ts), count(*) FROM
		 (SELECT ts FROM login_attempts WHERE ip = ? ORDER BY ts DESC LIMIT ?)`,
		ip, maxFailures).Scan(&newest, &oldest, &n)
	if err != nil {
		return 0, err
	}
	if n >= maxFailures &&
		newest.Int64-oldest.Int64 <= int64(failureWindow.Seconds()) &&
		now.Unix()-newest.Int64 < int64(blockTime.Seconds()) {
		return 0, ErrBlocked
	}
	res, err := s.db.ExecContext(ctx, "INSERT INTO login_attempts (ip, ts) VALUES (?, ?)", ip, now.Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Service) release(ctx context.Context, attempt int64) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM login_attempts WHERE id = ?", attempt)
	return err
}

// delay slows down repeated failures against one account: 250 ms doubling up to 5 s.
func (s *Service) delay(ctx context.Context, account string) {
	s.failMu.Lock()
	n := s.accounts[account]
	s.failMu.Unlock()
	if n > 0 {
		s.Sleep(ctx, min(250*time.Millisecond<<min(n-1, 5), 5*time.Second))
	}
}

func (s *Service) countFailure(account string, failed bool) {
	s.failMu.Lock()
	defer s.failMu.Unlock()
	if !failed {
		delete(s.accounts, account)
		return
	}
	if len(s.accounts) > 1000 { // bound memory against random user names
		clear(s.accounts)
	}
	s.accounts[account]++
}

// Password checks the first factor and returns the token of a pending session.
func (s *Service) Password(ctx context.Context, ip, username, password string) (string, error) {
	attempt, err := s.reserve(ctx, ip)
	if err != nil {
		return "", err
	}
	s.delay(ctx, username)

	var id int64
	hash := dummyHash
	err = s.db.QueryRowContext(ctx, "SELECT id, pw_hash FROM users WHERE username = ?", username).Scan(&id, &hash)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if bcrypt.CompareHashAndPassword(hash, []byte(password)) != nil || id == 0 {
		s.countFailure(username, true)
		s.audit(ctx, 0, "login.failed", "password", ip)
		return "", ErrInvalid
	}
	if err := s.release(ctx, attempt); err != nil {
		return "", err
	}
	return s.newSession(ctx, id, false, ip)
}

// SecondFactor checks the TOTP code of a pending session and replaces it with a full session.
func (s *Service) SecondFactor(ctx context.Context, ip string, pending Session, code string) (string, error) {
	attempt, err := s.reserve(ctx, ip)
	if err != nil {
		return "", err
	}
	s.delay(ctx, pending.Username)

	if err := s.VerifyTOTP(ctx, pending.UserID, code); err != nil {
		if errors.Is(err, ErrInvalid) {
			s.countFailure(pending.Username, true)
			s.audit(ctx, pending.UserID, "login.failed", "totp", ip)
		}
		return "", err
	}
	s.countFailure(pending.Username, false)
	if err := s.release(ctx, attempt); err != nil {
		return "", err
	}
	if err := s.Logout(ctx, pending); err != nil {
		return "", err
	}
	s.audit(ctx, pending.UserID, "login.ok", pending.Username, ip)
	return s.newSession(ctx, pending.UserID, true, ip)
}

// Confirm asks for a fresh TOTP code before a sensitive action and records it.
// It shares the rate limit with the login.
func (s *Service) Confirm(ctx context.Context, ip string, sess Session, code, action, target string) error {
	attempt, err := s.reserve(ctx, ip)
	if err != nil {
		return err
	}
	s.delay(ctx, sess.Username)
	if err := s.VerifyTOTP(ctx, sess.UserID, code); err != nil {
		if errors.Is(err, ErrInvalid) {
			s.countFailure(sess.Username, true)
		}
		return err
	}
	s.countFailure(sess.Username, false)
	if err := s.release(ctx, attempt); err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, "INSERT INTO audit_log (user_id, action, target, ip, ts) VALUES (?, ?, ?, ?, ?)",
		sess.UserID, action, target, ip, s.Now().Unix())
	return err
}

// VerifyTOTP accepts a code for the previous, current or next time step, each step only once.
func (s *Service) VerifyTOTP(ctx context.Context, userID int64, code string) error {
	if !codeRe.MatchString(code) {
		return ErrInvalid
	}
	var sealed []byte
	if err := s.db.QueryRowContext(ctx, "SELECT totp_secret_enc FROM users WHERE id = ?", userID).Scan(&sealed); err != nil {
		return err
	}
	secret, err := s.box.Open(sealed, crypto.AAD("users", "totp_secret_enc", userID))
	if err != nil {
		return errors.New("cannot decrypt TOTP secret")
	}
	current := s.Now().Unix() / totpPeriod
	for step := current - 1; step <= current+1; step++ {
		want, err := totp.GenerateCode(string(secret), time.Unix(step*totpPeriod, 0))
		if err != nil {
			return err
		}
		if subtle.ConstantTimeCompare([]byte(want), []byte(code)) != 1 {
			continue
		}
		res, err := s.db.ExecContext(ctx,
			"UPDATE users SET totp_last_step = ? WHERE id = ? AND totp_last_step < ?", step, userID, step)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 1 {
			return err
		}
	}
	return ErrInvalid
}

func (s *Service) newSession(ctx context.Context, userID int64, mfaDone bool, ip string) (string, error) {
	now := s.Now()
	if _, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE created_at < ?", now.Add(-SessionMaxAge).Unix()); err != nil {
		return "", err
	}
	token := randomToken()
	_, err := s.db.ExecContext(ctx,
		"INSERT INTO sessions (id_hash, user_id, csrf, mfa_done, created_at, last_seen, ip) VALUES (?, ?, ?, ?, ?, ?, ?)",
		hashToken(token), userID, randomToken(), mfaDone, now.Unix(), now.Unix(), ip)
	return token, err
}

// Session looks up the cookie value, enforces the lifetimes and refreshes the idle timer.
func (s *Service) Session(ctx context.Context, token string) (Session, error) {
	sess := Session{IDHash: hashToken(token)}
	var created, seen int64
	err := s.db.QueryRowContext(ctx,
		`SELECT s.user_id, u.username, s.csrf, s.mfa_done, s.created_at, s.last_seen
		 FROM sessions s JOIN users u ON u.id = s.user_id WHERE s.id_hash = ?`, sess.IDHash).
		Scan(&sess.UserID, &sess.Username, &sess.CSRF, &sess.MFADone, &created, &seen)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrNoSession
	}
	if err != nil {
		return Session{}, err
	}
	now := s.Now()
	maxAge := SessionMaxAge
	if !sess.MFADone {
		maxAge = pendingMaxAge
	}
	if now.Sub(time.Unix(created, 0)) >= maxAge || now.Sub(time.Unix(seen, 0)) >= idleTimeout {
		if err := s.Logout(ctx, sess); err != nil {
			return Session{}, err
		}
		return Session{}, ErrNoSession
	}
	_, err = s.db.ExecContext(ctx, "UPDATE sessions SET last_seen = ? WHERE id_hash = ?", now.Unix(), sess.IDHash)
	return sess, err
}

// Alive reports whether a full session still exists and is not too old.
func (s *Service) Alive(ctx context.Context, idHash string) bool {
	var created int64
	err := s.db.QueryRowContext(ctx, "SELECT created_at FROM sessions WHERE id_hash = ? AND mfa_done = 1", idHash).Scan(&created)
	return err == nil && s.Now().Sub(time.Unix(created, 0)) < SessionMaxAge
}

// Logout deletes the session.
func (s *Service) Logout(ctx context.Context, sess Session) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE id_hash = ?", sess.IDHash)
	return err
}

// Prune removes expired sessions and old login attempts.
func (s *Service) Prune(ctx context.Context) error {
	now := s.Now()
	if _, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE created_at < ? OR last_seen < ?",
		now.Add(-SessionMaxAge).Unix(), now.Add(-idleTimeout).Unix()); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, "DELETE FROM login_attempts WHERE ts < ?", now.Add(-failureWindow-blockTime).Unix())
	return err
}

// audit is best effort: a failed log entry must not change the login result.
func (s *Service) audit(ctx context.Context, userID int64, action, target, ip string) {
	_, _ = s.db.ExecContext(ctx, "INSERT INTO audit_log (user_id, action, target, ip, ts) VALUES (?, ?, ?, ?, ?)",
		sql.NullInt64{Int64: userID, Valid: userID != 0}, action, target, ip, s.Now().Unix())
}

func randomToken() string {
	b := make([]byte, 32)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
