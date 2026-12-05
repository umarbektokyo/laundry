package main

import (
	"testing"
	"time"
)

func TestSettingValidation(t *testing.T) {
	cases := []struct {
		key, in, want string
		ok            bool
	}{
		{"OPEN_TIME", "0:00", "00:00:00", true},
		{"OPEN_TIME", "midnight", "", false},
		{"OPEN_TIME", "00:00", "00:00:00", true},
		{"OPEN_TIME", "23:59:30", "23:59:30", true},
		{"DAYS_AHEAD", "2", "2", true},
		{"DAYS_AHEAD", "99", "", false},
		{"SNIPE_POLL", "150ms", "150ms", true},
		{"SNIPE_POLL", "10ms", "", false}, // too aggressive for the site
		{"SNIPE_WINDOW", "1m30s", "1m30s", true},
		{"WATCH_EVERY", "0", "0", true}, // off
		{"WATCH_EVERY", "30s", "", false},
		{"TZ_SITE", "Europe/Amsterdam", "Europe/Amsterdam", true},
		{"TZ_SITE", "Mars/Olympus", "", false},
		{"NTFY_URL", "", "", true},
		{"NTFY_URL", "https://ntfy.sh/laundry-abc", "https://ntfy.sh/laundry-abc", true},
		{"NTFY_URL", "https://ntfy.sh/", "", false},
		{"NTFY_URL", "ntfy.sh/topic", "", false},
		{"LAUNDRY_PASSWORD", "has,comma", "", false},
		{"LAUNDRY_PASSWORD", "Fine_#1", "Fine_#1", true},
		{"UI_PASSWORD", "", "", false},
	}
	for _, c := range cases {
		sp, _ := specFor(c.key)
		got, err := sp.validate(c.in)
		if (err == nil) != c.ok || (c.ok && got != c.want) {
			t.Errorf("%s=%q: got %q, %v", c.key, c.in, got, err)
		}
	}
}

func TestSettingsUpdate(t *testing.T) {
	t.Setenv("SNIPE_POLL", "200ms")
	s, err := LoadSettings(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if v, src := s.Get("SNIPE_POLL"); v != "200ms" || src != "env" {
		t.Errorf("env: %s %s", v, src)
	}
	if v, src := s.Get("SNIPE_WINDOW"); v != "90s" || src != "default" {
		t.Errorf("default: %s %s", v, src)
	}
	// nothing is saved if one value is bad
	if fields, err := s.Update(map[string]string{"SNIPE_POLL": "300ms", "DAYS_AHEAD": "x"}, nil); err == nil || fields["DAYS_AHEAD"] == "" {
		t.Fatalf("want error for DAYS_AHEAD, got %v %v", fields, err)
	}
	if v, _ := s.Get("SNIPE_POLL"); v != "200ms" {
		t.Errorf("partial save happened: %s", v)
	}
	if _, err := s.Update(map[string]string{"SNIPE_POLL": "300ms"}, nil); err != nil {
		t.Fatal(err)
	}
	if c := s.SchedulerConfig(); c.Poll != 300*time.Millisecond {
		t.Errorf("poll = %v", c.Poll)
	}
	// survives a reload, and reset goes back to .env
	s2, _ := LoadSettings(s.path[:len(s.path)-len("/settings.json")])
	if v, src := s2.Get("SNIPE_POLL"); v != "300ms" || src != "app" {
		t.Errorf("reload: %s %s", v, src)
	}
	s2.Update(nil, []string{"SNIPE_POLL"})
	if v, src := s2.Get("SNIPE_POLL"); v != "200ms" || src != "env" {
		t.Errorf("reset: %s %s", v, src)
	}
	// cross-field: getting ready must come before trying
	if f, err := s2.Update(map[string]string{"PREWARM": "10s", "SNIPE_LEAD": "30s"}, nil); err == nil || f["PREWARM"] == "" {
		t.Errorf("want PREWARM error, got %v", f)
	}
}
