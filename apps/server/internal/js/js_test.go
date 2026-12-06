package js

import (
	"encoding/json"
	"math"
	"testing"
	"time"
)

func TestNumber(t *testing.T) {
	cases := map[string]float64{
		"": 0, "  ": 0, "12": 12, " 12 ": 12, "-1.5": -1.5, ".5": 0.5, "5.": 5, "1e3": 1000,
		"0x1F": 31, "0b101": 5, "0o17": 15, "Infinity": math.Inf(1), "-Infinity": math.Inf(-1),
	}
	for in, want := range cases {
		if got := Number(in); got != want {
			t.Errorf("Number(%q) = %v, want %v", in, got, want)
		}
	}
	for _, in := range []string{"abc", "1_000", "inf", "NaN", "nan", "0x", "0xZ", "1,5", "12px", "-0x10"} {
		if got := Number(in); !math.IsNaN(got) {
			t.Errorf("Number(%q) = %v, want NaN", in, got)
		}
	}
}

func TestTimeJSON(t *testing.T) {
	at := Time{time.Date(2026, 12, 6, 14, 17, 38, 123456789, time.FixedZone("x", 3600))}
	b, err := json.Marshal(struct {
		At  Time  `json:"at"`
		Nil *Time `json:"nil"`
	}{At: at})
	if err != nil || string(b) != `{"at":"2026-12-06T13:17:38.123Z","nil":null}` {
		t.Fatalf("%s %v", b, err)
	}
	var back Time
	if err := json.Unmarshal([]byte(`"2026-12-06T13:17:38.123Z"`), &back); err != nil || !back.Equal(at.Truncate(time.Millisecond)) {
		t.Fatalf("%v %v", back, err)
	}
}
