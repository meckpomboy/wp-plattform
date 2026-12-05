package sites

import (
	"strings"
	"testing"
	"time"
)

func TestLastCertError(t *testing.T) {
	log := `not json
{"level":"error","logger":"tls.obtain","identifier":"b.example","error":"other domain"}
{"level":"error","logger":"tls.obtain","identifier":"a.example","error":"old"}
{"level":"error","logger":"tls.obtain","identifier":"a.example","error":"HTTP 400 urn:ietf:params:acme:error:dns\nno record"}
{"level":"info","logger":"tls.obtain","identifier":"a.example","error":"not an error line"}`
	got := lastCertError(log, "a.example")
	if !strings.Contains(got, "acme:error:dns") || strings.Contains(got, "\n") {
		t.Fatal(got)
	}
	if lastCertError(log, "c.example") != "" {
		t.Fatal("found for unknown domain")
	}
}

func TestExpiryWarning(t *testing.T) {
	now := time.Now()
	day := 24 * time.Hour
	for _, c := range []struct {
		custom       bool
		before, left time.Duration
		warn         bool
	}{
		{false, 30 * day, 60 * day, false}, {false, 70 * day, 20 * day, true},
		{true, 300 * day, 31 * day, false}, {true, 300 * day, 29 * day, true},
		{false, 90 * day, -day, true},
	} {
		if got := expiryWarning(c.custom, now.Add(-c.before), now.Add(c.left), now); (got != "") != c.warn {
			t.Errorf("%+v: %q", c, got)
		}
	}
}
