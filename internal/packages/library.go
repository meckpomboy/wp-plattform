package packages

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Sources of a package.
const (
	WPOrg = "wporg"
	Zip   = "zip"
)

// Package is one entry of the library.
type Package struct {
	ID                       int64
	Kind, Source, Slug, Name string
	Version                  string // newest uploaded version, empty for wordpress.org
}

// File is an uploaded ZIP on disk.
type File struct {
	Path, SHA256 string
}

// Library stores packages. Exists asks wordpress.org and is replaceable in tests.
type Library struct {
	DB     *sql.DB
	Dir    string
	Exists func(ctx context.Context, kind, slug string) (bool, error)
	Search func(ctx context.Context, kind, term string) ([]Hit, error)
}

// Version is one uploaded version of a package.
type Version struct {
	Version  string
	Uploaded time.Time
}

// Versions returns the history, newest first.
func (l *Library) Versions(ctx context.Context, id int64) ([]Version, error) {
	rows, err := l.DB.QueryContext(ctx, "SELECT version, uploaded_at FROM package_versions WHERE package_id = ? ORDER BY id DESC", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Version
	for rows.Next() {
		var v Version
		var at int64
		if err := rows.Scan(&v.Version, &at); err != nil {
			return nil, err
		}
		v.Uploaded = time.Unix(at, 0)
		all = append(all, v)
	}
	return all, rows.Err()
}

const columns = `p.id, p.kind, p.source, p.slug, p.name,
	coalesce((SELECT version FROM package_versions v WHERE v.package_id = p.id ORDER BY v.id DESC LIMIT 1), '')`

// List returns all packages ordered by kind and slug.
func (l *Library) List(ctx context.Context) ([]Package, error) {
	rows, err := l.DB.QueryContext(ctx, "SELECT "+columns+" FROM packages p ORDER BY p.kind, p.slug")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Package
	for rows.Next() {
		var p Package
		if err := rows.Scan(&p.ID, &p.Kind, &p.Source, &p.Slug, &p.Name, &p.Version); err != nil {
			return nil, err
		}
		all = append(all, p)
	}
	return all, rows.Err()
}

// Latest returns the newest uploaded file of a package.
func (l *Library) Latest(ctx context.Context, id int64) (File, error) {
	var f File
	err := l.DB.QueryRowContext(ctx, "SELECT path, sha256 FROM package_versions WHERE package_id = ? ORDER BY id DESC LIMIT 1", id).
		Scan(&f.Path, &f.SHA256)
	return f, err
}

// find returns the package of this kind and slug, if there is one.
func (l *Library) find(ctx context.Context, kind, slug string) (id int64, source string, err error) {
	err = l.DB.QueryRowContext(ctx, "SELECT id, source FROM packages WHERE kind = ? AND slug = ?", kind, slug).Scan(&id, &source)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", nil
	}
	return id, source, err
}

// AddWPOrg adds a wordpress.org package after checking that the slug exists.
func (l *Library) AddWPOrg(ctx context.Context, kind, slug string) error {
	if kind != Plugin && kind != Theme || !slugRe.MatchString(slug) {
		return InputError("Bitte einen gültigen Slug von wordpress.org eingeben.")
	}
	id, _, err := l.find(ctx, kind, slug)
	if err != nil {
		return err
	}
	if id != 0 {
		return InputError("Dieses Paket ist schon in der Bibliothek.")
	}
	ok, err := l.Exists(ctx, kind, slug)
	if err != nil {
		return InputError("wordpress.org ist gerade nicht erreichbar.")
	}
	if !ok {
		return InputError("Diesen Slug gibt es bei wordpress.org nicht.")
	}
	_, err = l.DB.ExecContext(ctx, "INSERT INTO packages (kind, source, slug, name) VALUES (?, ?, ?, ?)", kind, WPOrg, slug, slug)
	return err
}

// Upload checks a ZIP and stores it as a new version.
func (l *Library) Upload(ctx context.Context, r interface {
	io.ReaderAt
	io.ReadSeeker
}, size int64) (Info, error) {
	if size > MaxUpload {
		return Info{}, InputError("Höchstens 100 MB.")
	}
	info, err := Inspect(r, size)
	if err != nil {
		return info, err
	}
	id, source, err := l.find(ctx, info.Kind, info.Slug)
	if err != nil {
		return info, err
	}
	if source == WPOrg {
		return info, InputError("Dieser Slug ist schon als wordpress.org-Paket eingetragen.")
	}
	var n int
	if err := l.DB.QueryRowContext(ctx, "SELECT count(*) FROM package_versions WHERE package_id = ? AND version = ?", id, info.Version).Scan(&n); err != nil {
		return info, err
	}
	if n > 0 {
		return info, InputError("Version " + info.Version + " ist schon vorhanden. Bitte die Versionsnummer erhöhen.")
	}

	dir := filepath.Join(l.Dir, info.Kind+"-"+info.Slug)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return info, err
	}
	target := filepath.Join(dir, info.Version+".zip")
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return info, err
	}
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return info, err
	}
	hash := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, hash), io.LimitReader(r, size))
	if err := errors.Join(err, f.Close()); err != nil {
		return info, err
	}

	tx, err := l.DB.BeginTx(ctx, nil)
	if err != nil {
		return info, err
	}
	defer tx.Rollback()
	if id == 0 {
		res, err := tx.ExecContext(ctx, "INSERT INTO packages (kind, source, slug, name) VALUES (?, ?, ?, ?)", info.Kind, Zip, info.Slug, info.Name)
		if err != nil {
			return info, err
		}
		if id, err = res.LastInsertId(); err != nil {
			return info, err
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO package_versions (package_id, version, path, sha256, uploaded_at) VALUES (?, ?, ?, ?, ?)",
		id, info.Version, target, hex.EncodeToString(hash.Sum(nil)), time.Now().Unix()); err != nil {
		return info, err
	}
	return info, tx.Commit()
}

// Delete removes a package and its uploaded files from the library. Packages that
// a template still contains stay, so no template silently loses a package.
// Plugins and themes already installed on sites are not touched.
func (l *Library) Delete(ctx context.Context, id int64) error {
	var kind, source, slug string
	err := l.DB.QueryRowContext(ctx, "SELECT kind, source, slug FROM packages WHERE id = ?", id).Scan(&kind, &source, &slug)
	if errors.Is(err, sql.ErrNoRows) {
		return InputError("Dieses Paket gibt es nicht mehr.")
	}
	if err != nil {
		return err
	}
	rows, err := l.DB.QueryContext(ctx, "SELECT t.name FROM template_packages tp JOIN templates t ON t.id = tp.template_id WHERE tp.package_id = ? ORDER BY t.name", id)
	if err != nil {
		return err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(names) > 0 {
		return InputError("Das Paket steckt noch in den Vorlagen: " + strings.Join(names, ", ") + ". Bitte zuerst dort entfernen.")
	}
	tx, err := l.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, statement := range []string{"DELETE FROM package_versions WHERE package_id = ?", "DELETE FROM packages WHERE id = ?"} {
		if _, err := tx.ExecContext(ctx, statement, id); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if source == Zip && slugRe.MatchString(slug) && (kind == Plugin || kind == Theme) {
		return os.RemoveAll(filepath.Join(l.Dir, kind+"-"+slug))
	}
	return nil
}

// Open returns the file after verifying its checksum.
func Open(f File) (*os.File, error) {
	file, err := os.Open(f.Path)
	if err != nil {
		return nil, err
	}
	hash := sha256.New()
	_, err = io.Copy(hash, file)
	if err == nil && hex.EncodeToString(hash.Sum(nil)) != f.SHA256 {
		err = fmt.Errorf("checksum of %s does not match", filepath.Base(f.Path))
	}
	if err == nil {
		_, err = file.Seek(0, io.SeekStart)
	}
	if err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

// ExistsAtWPOrg asks the wordpress.org API for the slug.
func ExistsAtWPOrg(ctx context.Context, kind, slug string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	address := "https://api.wordpress.org/" + kind + "s/info/1.2/?action=" + kind + "_information&request%5Bslug%5D=" + url.QueryEscape(slug)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return false, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if res.StatusCode != http.StatusOK {
		return false, fmt.Errorf("wordpress.org answered %d", res.StatusCode)
	}
	var answer struct {
		Slug string `json:"slug"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&answer); err != nil {
		return false, err
	}
	return answer.Slug == slug, nil
}
