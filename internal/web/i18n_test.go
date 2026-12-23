package web

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"

	webassets "github.com/csdeTR/tinymr/web"
)

var trKeyPattern = regexp.MustCompile(`[^A-Za-z]tr\('([^']+)'`)

func TestI18nPacksCoverAppKeys(t *testing.T) {
	app, err := fs.ReadFile(webassets.FS, "app.js")
	if err != nil {
		t.Fatal(err)
	}
	i18n, err := fs.ReadFile(webassets.FS, "i18n.js")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, match := range trKeyPattern.FindAllStringSubmatch(string(app), -1) {
		key := match[1]
		if seen[key] {
			continue
		}
		seen[key] = true
		if got := strings.Count(string(i18n), `"`+key+`"`); got < 2 {
			t.Errorf("key %s appears in %d language packs", key, got)
		}
	}
	if len(seen) < 900 {
		t.Fatalf("only %d translation keys found in app.js", len(seen))
	}
}
