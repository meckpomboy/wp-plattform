package security

import (
	"slices"
	"strings"
	"testing"
)

func TestCompare(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"1.10", "1.9", 1}, {"1.0", "1.0.0", -1}, {"2.0-beta1", "2.0", -1}, {"2.0-rc1", "2.0-beta2", 1},
		{"1.0pl1", "1.0", 1}, {"1.02", "1.2", 0}, {"6.8.1", "6.8.1", 0},
	} {
		if got := Compare(c.a, c.b); got != c.want {
			t.Errorf("Compare(%s, %s) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

const feed = `{
 "a": {"title":"SQL Injection","software":[{"type":"plugin","slug":"shop","affected_versions":{
   "* - 2.0":{"from_version":"*","from_inclusive":true,"to_version":"2.0","to_inclusive":true}},"patched_versions":["2.2","2.0.1"]}],
   "references":["https://example.com/a","javascript:x"],"cvss":{"score":"9.8","rating":"Critical"},
   "copyrights":{"message":"x","defiant":{"notice":"Copyright D"},"mitre":{"notice":"Copyright M"}}},
 "b": {"title":"Info","informational":true,"software":[{"type":"plugin","slug":"shop","affected_versions":{
   "x":{"from_version":"*","to_version":"*"}}}]}
}`

func TestMatch(t *testing.T) {
	shop := Package{"plugin", "shop"}
	got, err := Match(strings.NewReader(feed), map[Package][]string{shop: {"2.0", "2.1"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []Finding{{Package: shop, Version: "2.0", FixedIn: "2.0.1", Title: "SQL Injection", Rating: "Critical", Score: 9.8,
		URL: "https://example.com/a", Notice: "Copyright D Copyright M"}}
	if !slices.Equal(got, want) {
		t.Fatalf("%+v", got)
	}
	for _, bad := range []string{`[]`, `{}`, `{"a":{"title":"x","affects":[]}}`} {
		if _, err := Match(strings.NewReader(bad), nil); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestParseBanned(t *testing.T) {
	out := "Status for the jail: sshd\n   |- Currently banned: 2\n   `- Banned IP list:\t203.0.113.4 2001:db8::1 junk\n"
	if got := parseBanned(out); !slices.Equal(got, []string{"203.0.113.4", "2001:db8::1"}) {
		t.Fatal(got)
	}
}
