package packages

import (
	"archive/zip"
	"bytes"
	"io/fs"
	"testing"
)

func build(t *testing.T, files map[string]string, link string) *bytes.Reader {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, body := range files {
		h := &zip.FileHeader{Name: name}
		if name == link {
			h.SetMode(fs.ModeSymlink | 0o777)
		}
		f, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte(body))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(buf.Bytes())
}

func TestInspect(t *testing.T) {
	plugin := "<?php\n/**\n * Plugin Name: Shop Extras\n * Version: 1.4.2\n */\n"
	theme := "/*\nTheme Name: Child\nVersion: 2.0\n*/\n"
	for name, c := range map[string]struct {
		files map[string]string
		link  string
		want  Info
	}{
		"plugin": {map[string]string{"shop-extras/shop-extras.php": plugin}, "", Info{Plugin, "shop-extras", "Shop Extras", "1.4.2"}},
		"theme":  {map[string]string{"child/style.css": theme, "child/functions.php": "<?php"}, "", Info{Theme, "child", "Child", "2.0"}},

		"traversal":    {map[string]string{"a/../../x.php": plugin}, "", Info{}},
		"absolute":     {map[string]string{"/a/x.php": plugin}, "", Info{}},
		"backslash":    {map[string]string{`a\x.php`: plugin}, "", Info{}},
		"two roots":    {map[string]string{"a/a.php": plugin, "b/b.php": plugin}, "", Info{}},
		"loose file":   {map[string]string{"a.php": plugin}, "", Info{}},
		"symlink":      {map[string]string{"a/a.php": plugin, "a/link": "/etc/passwd"}, "a/link", Info{}},
		"no header":    {map[string]string{"a/a.php": "<?php"}, "", Info{}},
		"bad version":  {map[string]string{"a/a.php": "<?php\n// Plugin Name: A\n// Version: ../1\n"}, "", Info{}},
		"bad dir name": {map[string]string{"--force/a.php": plugin}, "", Info{}},
	} {
		r := build(t, c.files, c.link)
		got, err := Inspect(r, r.Size())
		if c.want.Kind == "" {
			if err == nil {
				t.Errorf("%s: accepted %+v", name, got)
			}
		} else if err != nil || got != c.want {
			t.Errorf("%s: got %+v %v", name, got, err)
		}
	}
}
