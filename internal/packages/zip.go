// Package packages keeps the plugin and theme library.
package packages

import (
	"archive/zip"
	"bufio"
	"io"
	"io/fs"
	"path"
	"regexp"
	"strings"
	"unicode"
)

// Upload limits.
const (
	MaxUpload    = 100 << 20
	maxUnpacked  = 500 << 20
	maxEntries   = 20_000
	headerLength = 8 << 10
)

// Package kinds.
const (
	Plugin = "plugin"
	Theme  = "theme"
)

var (
	slugRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,99}$`)
	versionRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._+-]{0,31}$`)
)

// InputError is a message for the user about a rejected upload or form value.
type InputError string

func (e InputError) Error() string { return string(e) }

// Info is what a package says about itself.
type Info struct {
	Kind, Slug, Name, Version string
}

// Inspect checks a ZIP without unpacking it and reads the plugin or theme header.
func Inspect(r io.ReaderAt, size int64) (Info, error) {
	z, err := zip.NewReader(r, size)
	if err != nil {
		return Info{}, InputError("Die Datei ist kein lesbares ZIP.")
	}
	if len(z.File) == 0 || len(z.File) > maxEntries {
		return Info{}, InputError("Das ZIP ist leer oder enthält zu viele Dateien.")
	}
	root, seen, total := "", map[string]bool{}, uint64(0)
	var phpFiles []*zip.File
	var style *zip.File
	for _, f := range z.File {
		name := strings.TrimSuffix(f.Name, "/")
		if name == "" || path.IsAbs(name) || path.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../") ||
			strings.Contains(name, `\`) || strings.ContainsFunc(name, unicode.IsControl) || seen[name] {
			return Info{}, InputError("Das ZIP enthält unzulässige oder doppelte Pfade.")
		}
		seen[name] = true
		if t := f.Mode().Type(); t != 0 && t != fs.ModeDir {
			return Info{}, InputError("Das ZIP enthält Verknüpfungen oder Spezialdateien.")
		}
		if f.UncompressedSize64 > maxUnpacked || total+f.UncompressedSize64 > maxUnpacked {
			return Info{}, InputError("Entpackt ist das ZIP größer als 500 MB.")
		}
		total += f.UncompressedSize64
		first, rest, nested := strings.Cut(name, "/")
		if !nested && !f.Mode().IsDir() || root != "" && first != root {
			return Info{}, InputError("Das ZIP braucht genau einen Ordner auf oberster Ebene.")
		}
		root = first
		if nested && !strings.Contains(rest, "/") && !f.Mode().IsDir() {
			switch {
			case rest == "style.css":
				style = f
			case strings.HasSuffix(rest, ".php"):
				phpFiles = append(phpFiles, f)
			}
		}
	}
	if !slugRe.MatchString(root) {
		return Info{}, InputError("Der Ordnername im ZIP darf nur a-z, 0-9 und Bindestriche enthalten.")
	}

	info := Info{Slug: root}
	if style != nil {
		h, err := header(style)
		if err != nil {
			return Info{}, err
		}
		if h["Theme Name"] != "" {
			info.Kind, info.Name, info.Version = Theme, h["Theme Name"], h["Version"]
		}
	}
	for _, f := range phpFiles {
		if info.Kind != "" {
			break
		}
		h, err := header(f)
		if err != nil {
			return Info{}, err
		}
		if h["Plugin Name"] != "" {
			info.Kind, info.Name, info.Version = Plugin, h["Plugin Name"], h["Version"]
		}
	}
	if info.Kind == "" {
		return Info{}, InputError("Weder ein Plugin-Header noch eine style.css mit Theme-Name gefunden.")
	}
	if !versionRe.MatchString(info.Version) || strings.Contains(info.Version, "..") {
		return Info{}, InputError("Die Versionsangabe im Header fehlt oder ist ungültig.")
	}
	if len(info.Name) > 200 || strings.ContainsFunc(info.Name, unicode.IsControl) {
		return Info{}, InputError("Der Name im Header ist ungültig.")
	}
	return info, nil
}

// header reads "Key: value" lines from the comment block at the start of a file.
func header(f *zip.File) (map[string]string, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, InputError("Das ZIP lässt sich nicht lesen.")
	}
	defer rc.Close()
	values := map[string]string{}
	sc := bufio.NewScanner(io.LimitReader(rc, headerLength))
	sc.Buffer(make([]byte, headerLength), headerLength)
	for sc.Scan() {
		key, value, ok := strings.Cut(strings.TrimLeft(sc.Text(), " \t/*#@"), ":")
		if ok && (key == "Plugin Name" || key == "Theme Name" || key == "Version") && values[key] == "" {
			values[key] = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(value), "*/"))
		}
	}
	return values, nil
}
