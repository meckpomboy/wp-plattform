package adminer

import (
	"bytes"
	"io"
	"mime"
	"mime/multipart"
	"net/url"
	"strings"
)

// isLoginField reports whether PHP would read the name as part of $_POST["auth"].
// PHP ignores leading spaces.
func isLoginField(name string) bool {
	name = strings.TrimLeft(name, " ")
	return name == "auth" || strings.HasPrefix(name, "auth[")
}

// hasLoginFields rejects bodies that would log in again. Unreadable bodies and
// unknown content types count as such.
func hasLoginFields(contentType string, body []byte) bool {
	kind, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return len(body) > 0
	}
	switch kind {
	case "application/x-www-form-urlencoded":
		for _, pair := range strings.Split(string(body), "&") {
			name, _, _ := strings.Cut(pair, "=")
			decoded, err := url.QueryUnescape(name)
			if err != nil || isLoginField(decoded) {
				return true
			}
		}
		return false
	case "multipart/form-data":
		reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		for {
			part, err := reader.NextPart()
			if err == io.EOF {
				return false
			}
			if err != nil || isLoginField(part.FormName()) {
				return true
			}
		}
	}
	return len(body) > 0
}
