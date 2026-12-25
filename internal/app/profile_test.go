package app

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func getPage(t *testing.T, a *App, path string) (int, string) {
	t.Helper()
	w := httptest.NewRecorder()
	a.route(w, httptest.NewRequest(http.MethodGet, path, nil))
	return w.Code, w.Body.String()
}

// Someone who writes every day has more words than fit on one page.
func TestEveryWordOfALongProfileIsReachable(t *testing.T) {
	a := testApp(t)
	user, err := a.db.CreateUser("daily", "daily@example.com")
	if err != nil {
		t.Fatal(err)
	}
	first := time.Date(2025, 12, 30, 12, 0, 0, 0, time.UTC)
	for i := range 250 {
		post, err := a.db.CreatePost(user.ID, "word"+strconv.Itoa(i), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.db.Exec(`update posts set created_at = ? where id = ?`, first.AddDate(0, 0, i), post.ID); err != nil {
			t.Fatal(err)
		}
	}

	tile := regexp.MustCompile(`<span>(word\d+)</span>`)
	older := regexp.MustCompile(`class="pager" href="([^"]+)"`)
	walk := func(path string) (words []string, pages int) {
		t.Helper()
		for path != "" {
			status, body := getPage(t, a, path)
			if status != http.StatusOK || pages > 5 {
				t.Fatalf("%s: status %d after %d pages", path, status, pages)
			}
			pages++
			for _, match := range tile.FindAllStringSubmatch(body, -1) {
				words = append(words, match[1])
			}
			path = ""
			if next := older.FindStringSubmatch(body); next != nil {
				path = next[1]
			}
		}
		return words, pages
	}

	words, pages := walk("/@daily")
	slices.Sort(words)
	if len(slices.Compact(words)) != 250 || pages != 3 {
		t.Fatalf("found %d words on %d pages, want 250 on 3", len(words), pages)
	}
	for path, want := range map[string]int{
		"/@daily/2025":       2,
		"/@daily/2025/12":    2,
		"/@daily/2025/12/31": 1,
		"/@daily/2026":       248,
		"/@daily/2026/02":    28,
		"/@daily/2024":       0,
	} {
		if words, _ := walk(path); len(words) != want {
			t.Errorf("%s: %d words, want %d", path, len(words), want)
		}
	}
	for _, path := range []string{"/@daily/2026/13", "/@daily/2026/2", "/@daily/2026/02/32", "/@daily/2026/02/01/03", "/@daily/2026/1x"} {
		if status, _ := getPage(t, a, path); status != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", path, status)
		}
	}
	if _, body := getPage(t, a, "/@daily"); !strings.Contains(body, `<a href="/@daily/2025/12">2025.12</a>`) {
		t.Error("the oldest month is missing from the archive links")
	}
}
