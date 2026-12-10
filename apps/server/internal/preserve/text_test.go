package preserve

import (
	"math"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestShortenText(t *testing.T) {
	for _, c := range []struct {
		text string
		n    int
		want string
	}{
		{"abcdef", 3, "abc"}, {"abc", 3, "abc"}, {"ab", 3, "ab"}, {"", 3, ""}, {"abc", 0, ""},
		// An emoji is two UTF-16 units: one the cut would split is left out.
		{"ab😀cd", 3, "ab"}, {"😀😀😀", 3, "😀"}, {"😀", 1, ""},
		{"ab😀cd", 4, "ab😀"}, {"😀😀😀", 4, "😀😀"},
	} {
		if got := shortenText(c.text, c.n); got != c.want {
			t.Errorf("shortenText(%q, %d) = %q, want %q", c.text, c.n, got, c.want)
		}
	}
	text := "a😀b🎉👍🏽c✨d"
	for n := 0; n <= jsLength(text)+1; n++ {
		got := shortenText(text, n)
		if jsLength(got) > n || jsLength(got) < n-1 || !strings.HasPrefix(text, got) || !utf8.ValidString(got) {
			t.Errorf("shortenText(%q, %d) = %q", text, n, got)
		}
	}
}

func TestCleanText(t *testing.T) {
	for in, want := range map[string]string{
		"a    b":             "a b",
		"a\nb\r\nc\rd":       "a b c d",
		"a  \n  b":           "a   b",
		"\u00a0\u00a0 tab\t": "\u00a0\u00a0 tab\t",
	} {
		if got := cleanText(in); got != want {
			t.Errorf("cleanText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLoadSettings(t *testing.T) {
	defaults := LoadSettings(func(string) string { return "" })
	if defaults.TakeCount != 5 || defaults.Interval.Seconds() != 10 || defaults.BrowserTimeout.Minutes() != 5 ||
		defaults.AutoscrollTimeout.Seconds() != 30 || defaults.TextContentLimit != 0 || defaults.Disabled ||
		defaults.PDFMarginTop != "15px" || defaults.PDFMarginBottom != "15px" || strings.Join(defaults.MonolithOptions, " ") != "-j -F -q" ||
		defaults.ScreenshotMaxMB != 100 || defaults.PDFMaxMB != 100 || defaults.ReadabilityMaxMB != 100 || defaults.MonolithMaxMB != 100 {
		t.Errorf("defaults %+v", defaults)
	}

	// TEXT_CONTENT_LIMIT that isn't a positive number keeps all of the text,
	// as Number(...) || Infinity did.
	for value, want := range map[string]int{"": 0, "0": 0, "lots": 0, "-3": 0, "1000": 1000, " 1001 ": 1001, "2.5": 2} {
		if got := LoadSettings(func(k string) string {
			return map[string]string{"TEXT_CONTENT_LIMIT": value}[k]
		}).TextContentLimit; got != want {
			t.Errorf("TEXT_CONTENT_LIMIT %q: %d, want %d", value, got, want)
		}
	}

	// DISABLE_BROWSER, when set, is the one that counts.
	for _, c := range []struct {
		browser, preservation string
		want                  bool
	}{{"true", "", true}, {"", "true", true}, {"false", "true", false}, {"", "", false}} {
		if got := LoadSettings(func(k string) string {
			return map[string]string{"DISABLE_BROWSER": c.browser, "DISABLE_PRESERVATION": c.preservation}[k]
		}).Disabled; got != c.want {
			t.Errorf("DISABLE_BROWSER %q, DISABLE_PRESERVATION %q: %v", c.browser, c.preservation, got)
		}
	}

	s := LoadSettings(func(k string) string {
		return map[string]string{"ARCHIVE_TAKE_COUNT": "abc", "BROWSER_TIMEOUT": "0.5", "MONOLITH_CUSTOM_OPTIONS": "-j  -e",
			"PDF_MAX_BUFFER": "lots", "SCREENSHOT_MAX_BUFFER": "2"}[k]
	})
	if s.TakeCount != 5 || s.BrowserTimeout.Seconds() != 30 || strings.Join(s.MonolithOptions, ",") != "-j,-e" ||
		!math.IsNaN(s.PDFMaxMB) || s.ScreenshotMaxMB != 2 {
		t.Errorf("settings %+v", s)
	}
}
