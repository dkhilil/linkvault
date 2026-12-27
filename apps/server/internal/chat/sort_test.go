package chat

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestSortCollection(t *testing.T) {
	e := newEnv(t)
	lib := e.library("sort")
	unsorted := e.collection(lib.user, "Unsorted")
	e.collection(lib.user, "Travel")
	lasagna := e.link(unsorted, "Weeknight lasagna", "Lasagna: layer pasta sheets with tomato sauce, garlic and basil.")
	// The model is sure of Travel, but none of the nearest links is there.
	carbonara := e.link(unsorted, "Pasta carbonara", "Carbonara: boil the pasta, toss with eggs, pecorino and guanciale.")
	mystery := e.link(unsorted, "Mystery page", "Nothing here matches anything.")

	pickLasagna := pickByName("Weeknight lasagna", "Cooking", "recipes", "golang")
	pickCarbonara := pickByName("Pasta carbonara", "Travel")
	e.fake.pick = func(prompt string) string {
		for _, m := range listed.FindAllStringSubmatch(prompt, -1) {
			if m[2] == "Unsorted" {
				t.Errorf("the collection being sorted was offered: %q", m[0])
			}
		}
		// Filed links become examples in later prompts; only the bookmark
		// asked about counts.
		bookmark := prompt[strings.LastIndex(prompt, "Bookmark:"):]
		switch {
		case strings.Contains(bookmark, "Weeknight lasagna"):
			return pickLasagna(prompt)
		case strings.Contains(bookmark, "Pasta carbonara"):
			return pickCarbonara(prompt)
		}
		return `{"collection": 0}`
	}
	e.indexAll()
	sort := func(dryRun bool) (SortSummary, string) {
		t.Helper()
		var log, report strings.Builder
		s, err := e.filer().Sort(context.Background(), SortOptions{Collection: unsorted, DryRun: dryRun, Concurrency: 2, Log: &log, Report: &report})
		if err != nil {
			t.Fatalf("%v\n%s", err, log.String())
		}
		return s, report.String()
	}

	summary, report := sort(true)
	if summary != (SortSummary{Links: 3, Filed: 1, Unclear: 2, DryRun: true}) {
		t.Errorf("dry run: %+v", summary)
	}
	if !strings.Contains(report, "## Clear, would be filed (1)\n\n### Cooking (1)\n\n- [Weeknight lasagna]") {
		t.Errorf("dry run report:\n%s", report)
	}
	for _, link := range []int{lasagna, carbonara, mystery} {
		if c, _ := e.where(link); c != unsorted || e.status(link) != "" {
			t.Errorf("dry run changed link %d: collection %d, suggestion %q", link, c, e.status(link))
		}
	}

	summary, report = sort(false)
	if summary != (SortSummary{Links: 3, Filed: 1, Unclear: 2}) {
		t.Errorf("summary %+v", summary)
	}
	collection, tags := e.where(lasagna)
	if collection != lib.cooking || !slices.Equal(tags, []int{lib.recipes}) {
		t.Fatalf("lasagna: collection %d, tags %v; want Cooking %d with recipes %d", collection, tags, lib.cooking, lib.recipes)
	}
	for _, link := range []int{carbonara, mystery} {
		if c, _ := e.where(link); c != unsorted || e.status(link) != "" {
			t.Errorf("unclear link %d: collection %d, suggestion %q", link, c, e.status(link))
		}
	}
	for _, want := range []string{
		"## Filed (1)\n\n### Cooking (1)\n\n- [Weeknight lasagna]",
		"· tags added: recipes · #" + fmt.Sprint(lasagna),
		"### Travel (1)\n\n- [Pasta carbonara]",
		"the nearest links are elsewhere · #" + fmt.Sprint(carbonara),
		"the model found no fitting collection · #" + fmt.Sprint(mystery),
	} {
		if !strings.Contains(report, want) {
			t.Errorf("report lacks %q:\n%s", want, report)
		}
	}

	// The link's details can undo the filing; the list under Unorganized
	// only has links filed out of Unorganized.
	r := e.Request("GET", fmt.Sprintf("/api/v1/links/%d/suggestion", lasagna), nil, lib.token)
	if got := r.Response().(map[string]any); got["status"] != "filed" || got["filedFrom"].(map[string]any)["id"] != float64(unsorted) {
		t.Fatalf("suggestion %s", r.Body)
	}
	if r := e.Request("GET", "/api/v1/autofile/recent", nil, lib.token); len(r.Response().([]any)) != 0 {
		t.Errorf("recent lists a sorted link: %s", r.Body)
	}
	if r := e.Request("POST", fmt.Sprintf("/api/v1/links/%d/suggestion/undo", lasagna), nil, lib.token); r.Code != http.StatusOK {
		t.Fatalf("undo: %d %s", r.Code, r.Body)
	}
	if collection, tags := e.where(lasagna); collection != unsorted || len(tags) != 0 {
		t.Errorf("after undo: collection %d, tags %v", collection, tags)
	}

	// An undone filing isn't redone.
	summary, report = sort(false)
	if summary != (SortSummary{Links: 3, Unclear: 3}) {
		t.Errorf("after undo: %+v", summary)
	}
	if c, _ := e.where(lasagna); c != unsorted {
		t.Errorf("filed again into %d", c)
	}
	if !strings.Contains(report, "an earlier automatic filing was undone · #"+fmt.Sprint(lasagna)) {
		t.Errorf("report after undo:\n%s", report)
	}
}
