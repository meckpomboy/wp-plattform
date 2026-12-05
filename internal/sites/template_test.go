package sites

import (
	"slices"
	"testing"
)

func TestParseCommands(t *testing.T) {
	got, err := parseCommands("option update blogname \"Mein Laden\"\n\nrewrite flush\n")
	if err != nil || len(got) != 2 || !slices.Equal(got[0], []string{"option", "update", "blogname", "Mein Laden"}) {
		t.Fatal(got, err)
	}
	for _, bad := range []string{"wp rewrite flush", "--info", "eval x --allow-root", "plugin list --ssh=host", "option get \"x"} {
		if _, err := parseCommands(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	// shell syntax stays ordinary text
	got, _ = parseCommands("option update x $HOME;rm")
	if !slices.Equal(got[0], []string{"option", "update", "x", "$HOME;rm"}) {
		t.Fatal(got)
	}
}
