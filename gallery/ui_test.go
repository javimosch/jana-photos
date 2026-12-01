package gallery

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// No page may load anything from another site, and the libraries are the checked ones.
func TestUILoadsNothingFromOutside(t *testing.T) {
	outside := regexp.MustCompile(`(?i)(<(script|link|img|iframe)\b[^>]*\b(src|href)\s*=\s*["']?\s*(https?:)?//|@import\s|url\(\s*["']?(https?:)?//|\bimport\s*\(\s*["'](https?:)?//|fetch\(\s*["'](https?:)?//)`)
	pages := map[string]string{"login.html": string(loginPage), "portal.html": string(portalPage)}
	err := fs.WalkDir(uiFiles, "ui", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasPrefix(p, "ui/vendor/") {
			return err
		}
		b, err := uiFiles.ReadFile(p)
		pages[p] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range pages {
		if found := outside.FindString(body); found != "" {
			t.Errorf("%s loads from outside: %q", name, found)
		}
	}
	sums, err := uiFiles.ReadFile("ui/vendor/SHA256SUMS")
	if err != nil {
		t.Fatal(err)
	}
	used := 0
	for _, line := range strings.Split(strings.TrimSpace(string(sums)), "\n") {
		want, name, _ := strings.Cut(line, "  ")
		b, err := uiFiles.ReadFile("ui/vendor/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if got := sha256.Sum256(b); hex.EncodeToString(got[:]) != want {
			t.Errorf("%s is not the file that was checked", name)
		}
		if strings.Contains(pages["ui/index.html"], `src="/vendor/`+name+`"`) {
			used++
		}
	}
	if used != 3 || strings.Count(pages["ui/index.html"], `src="/vendor/`) != 3 {
		t.Errorf("index.html should load the three checked libraries, found %d", used)
	}
}
