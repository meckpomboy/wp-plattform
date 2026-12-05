package packages

import (
	"strings"
	"testing"
)

func TestParseHits(t *testing.T) {
	hits, err := parseHits(strings.NewReader(`{"info":{},"plugins":[
		{"slug":"contact-form-7","name":"Contact Form 7 &#8211; Forms","version":"6.1","active_installs":10000000},
		{"slug":"--force","name":"x"}]}`))
	if err != nil || len(hits) != 1 || hits[0].Name != "Contact Form 7 – Forms" || hits[0].Installs != 10000000 {
		t.Fatal(hits, err)
	}
}
