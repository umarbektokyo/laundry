package main

import (
	"net/http"
	"testing"
	"time"
)

func TestParseAccessCode(t *testing.T) {
	page := `<div id="QR_container" data-qrtext="&lt;A=1&gt;B&amp;C"> </div>
<script>$('#QR_container').qrcode({ "quiet": 2, "text": "<A=1>B&C" });</script>`
	if got := parseAccessCode(page); got != "<A=1>B&C" {
		t.Errorf("from attribute: %q", got)
	}
	if got := parseAccessCode(`<script>x.qrcode({"size": 116, "text": "ABC=12"})</script>`); got != "ABC=12" {
		t.Errorf("from script: %q", got)
	}
	if got := parseAccessCode(`NO ACCESS`); got != "" {
		t.Errorf("no code: %q", got)
	}
}

func TestDueReminders(t *testing.T) {
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	loc := time.UTC
	st.SetBookings([]Booking{
		{ID: "1", Date: "2026-12-06", Start: "10:00", End: "10:59"},
		{ID: "2", Date: "2026-12-06", Start: "12:00", End: "12:59"},
		{ID: "3", Date: "2026-12-05", Start: "08:00", End: "08:59"}, // already over
	})
	at := func(s string) time.Time { t, _ := time.ParseInLocation("2006-01-02 15:04", s, loc); return t }

	if d := st.DueReminders(at("2026-12-06 09:40"), 15*time.Minute); len(d) != 0 {
		t.Errorf("too early: %v", d)
	}
	if d := st.DueReminders(at("2026-12-06 09:46"), 15*time.Minute); len(d) != 1 || d[0].ID != "1" {
		t.Errorf("due: %v", d)
	}
	if d := st.DueReminders(at("2026-12-06 09:50"), 15*time.Minute); len(d) != 0 {
		t.Errorf("reminded twice: %v", d)
	}
	if d := st.DueReminders(at("2026-12-06 11:50"), 0); len(d) != 0 {
		t.Errorf("0 should turn reminders off: %v", d)
	}
	st.mu.Lock()
	n := len(st.s.Bookings)
	st.mu.Unlock()
	if n != 1 { // 1 and 3 are over by 11:50
		t.Errorf("finished bookings not forgotten: %d left", n)
	}
}

func TestLowBalanceOncePerDip(t *testing.T) {
	st, _ := OpenStore(t.TempDir())
	steps := []struct {
		cents int
		want  bool
	}{{1300, false}, {350, true}, {150, false}, {1000, false}, {200, true}}
	for i, s := range steps {
		if got := st.LowBalance(s.cents, 400); got != s.want {
			t.Errorf("step %d (%d cents): got %v", i, s.cents, got)
		}
	}
	if st.LowBalance(0, 0) {
		t.Error("threshold 0 must never alert")
	}
}

func TestMoneySetting(t *testing.T) {
	sp, _ := specFor("LOW_BALANCE")
	for in, want := range map[string]string{"4": "4.00", "4,5": "4.50", "€3.25": "3.25", "0": "0.00"} {
		if got, err := sp.validate(in); err != nil || got != want {
			t.Errorf("%q → %q, %v", in, got, err)
		}
	}
	if _, err := sp.validate("-1"); err == nil {
		t.Error("negative accepted")
	}
}

func TestWinNotes(t *testing.T) {
	if _, ok := specFor("WIN_NOTES"); ok {
		t.Error("WIN_NOTES must not be in Preferences (it's a surprise)")
	}
	got := splitNotes("  ты моя любимая рыбка) | second |  ")
	if len(got) != 2 || got[0] != "ты моя любимая рыбка)" || got[1] != "second" {
		t.Errorf("split: %q", got)
	}
	if len(splitNotes("")) != 0 {
		t.Error("empty should give no notes")
	}
}

func TestSide(t *testing.T) {
	cases := map[string]string{
		"Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 Chrome/131 Mobile Safari/537.36":                   "her",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/131 Safari/537.36":                         "her",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 Version/18.1 Mobile/15E148 Safari": "you",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 Version/18.1 Safari/605.1.15":             "you",
		"curl/8.7.1": "other",
	}
	for ua, want := range cases {
		r, _ := http.NewRequest("GET", "/", nil)
		r.Header.Set("User-Agent", ua)
		if got := side(r); got != want {
			t.Errorf("%.30s…: %s, want %s", ua, got, want)
		}
	}
}
