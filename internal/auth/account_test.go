package auth

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"

	"github.com/meckpomboy/wp-plattform/internal/crypto"
	"github.com/meckpomboy/wp-plattform/internal/store"
)

func TestAccountChanges(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := crypto.CreateKey(filepath.Join(dir, "key")); err != nil {
		t.Fatal(err)
	}
	box, err := crypto.LoadKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := New(st, box)
	now := time.Unix(1_800_000_000, 0)
	s.Now = func() time.Time { return now }
	s.Sleep = func(context.Context, time.Duration) {}

	old, err := s.CreateUser(ctx, "admin", "old password 123456")
	if err != nil {
		t.Fatal(err)
	}
	code := func(secret string) string {
		now = now.Add(time.Minute) // every code is usable only once
		c, _ := totp.GenerateCode(secret, now)
		return c
	}
	sess := Session{IDHash: "current", UserID: 1, Username: "admin"}

	if err := s.ChangePassword(ctx, "ip", sess, "wrong", "new password 123456", code(old.Secret())); !errors.Is(err, ErrInvalid) {
		t.Fatal("wrong password accepted:", err)
	}
	if err := s.ChangePassword(ctx, "ip", sess, "old password 123456", "short", code(old.Secret())); !errors.Is(err, ErrPasswordRule) {
		t.Fatal(err)
	}
	if err := s.ChangePassword(ctx, "ip", sess, "old password 123456", "new password 123456", code(old.Secret())); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Password(ctx, "ip", "admin", "old password 123456"); !errors.Is(err, ErrInvalid) {
		t.Fatal("old password still works:", err)
	}
	if _, err := s.Password(ctx, "ip", "admin", "new password 123456"); err != nil {
		t.Fatal(err)
	}

	next, err := s.NewTOTP(ctx, "ip", sess, code(old.Secret()))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetTOTP(ctx, sess, next.Secret(), code(old.Secret())); !errors.Is(err, ErrInvalid) {
		t.Fatal("code of the old secret accepted:", err)
	}
	if err := s.VerifyTOTP(ctx, 1, code(old.Secret())); err != nil {
		t.Fatal("old secret must stay until confirmed:", err)
	}
	if err := s.SetTOTP(ctx, sess, next.Secret(), code(next.Secret())); err != nil {
		t.Fatal(err)
	}
	if err := s.VerifyTOTP(ctx, 1, code(old.Secret())); !errors.Is(err, ErrInvalid) {
		t.Fatal("old secret still works:", err)
	}

	// user management
	admin := code
	mine := next.Secret()
	if _, err := s.AddUser(ctx, "ip", sess, "000000", "second", "second password 1234"); !errors.Is(err, ErrInvalid) {
		t.Fatal("created without code:", err)
	}
	if _, err := s.AddUser(ctx, "ip", sess, admin(mine), "second", "second password 1234"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteUser(ctx, "ip", sess, admin(mine), 1); !errors.Is(err, ErrOwnAccount) {
		t.Fatal("own account deleted:", err)
	}
	if err := s.ResetPassword(ctx, "ip", sess, admin(mine), 2, "another password 123"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResetTOTP(ctx, "ip", sess, admin(mine), 2); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteUser(ctx, "ip", sess, admin(mine), 2); err != nil {
		t.Fatal(err)
	}
	if users, err := s.Users(ctx); err != nil || len(users) != 1 {
		t.Fatal(users, err)
	}
}
