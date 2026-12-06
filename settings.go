package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Settings: every tunable from .env can also be changed in the app. The value
// in effect is, in order: changed in the app (data/settings.json) → .env →
// built-in default. Changes apply immediately, no restart.

type settingKind string

const (
	kText     settingKind = "text"
	kSecret   settingKind = "secret"
	kTime     settingKind = "time"
	kInt      settingKind = "int"
	kDuration settingKind = "duration"
	kZone     settingKind = "zone"
	kURL      settingKind = "url"   // empty allowed (= off)
	kMoney    settingKind = "money" // euros, 0 = off
)

type settingSpec struct {
	Key     string      `json:"key"`
	Label   string      `json:"label"`
	Group   string      `json:"group"`
	Kind    settingKind `json:"kind"`
	Default string      `json:"default"`
	Help    string      `json:"help"`
	Min     string      `json:"min,omitempty"` // for int / duration
	Max     string      `json:"max,omitempty"`
	Unit    string      `json:"unit,omitempty"`
}

var settingSpecs = []settingSpec{
	{Key: "LAUNDRY_EMAIL", Label: "Email", Group: "Laundry account", Kind: kText,
		Help: "The DUWO laundry account the bot books for."},
	{Key: "LAUNDRY_PASSWORD", Label: "Password", Group: "Laundry account", Kind: kSecret,
		Help: "Password of that account. Never shown again once saved."},

	{Key: "OPEN_TIME", Label: "Opens at", Group: "Booking window", Kind: kTime, Default: "00:00:00",
		Help: "Time of day a new day becomes bookable on the site. The bot races at exactly this moment."},
	{Key: "DAYS_AHEAD", Label: "Days ahead", Group: "Booking window", Kind: kInt, Default: "2", Min: "0", Max: "14", Unit: "days",
		Help: "How far ahead the site lets you book (the site says 2)."},
	{Key: "TZ_SITE", Label: "Time zone", Group: "Booking window", Kind: kZone, Default: "Europe/Amsterdam",
		Help: "Time zone of the laundry site."},

	{Key: "PREWARM", Label: "Log in early", Group: "Bot timing", Kind: kDuration, Default: "60s", Min: "10s", Max: "10m",
		Help: "Log in and get ready this long before booking opens."},
	{Key: "SNIPE_LEAD", Label: "Start early", Group: "Bot timing", Kind: kDuration, Default: "2s", Min: "0s", Max: "60s",
		Help: "Start trying this long before the opening time, in case the site's clock runs fast."},
	{Key: "SNIPE_WINDOW", Label: "Keep trying for", Group: "Bot timing", Kind: kDuration, Default: "90s", Min: "10s", Max: "10m",
		Help: "How long after opening the bot keeps retrying."},
	{Key: "SNIPE_POLL", Label: "Pause between tries", Group: "Bot timing", Kind: kDuration, Default: "150ms", Min: "100ms", Max: "10s",
		Help: "Wait between attempts while racing. Kept at 100 ms or more so the site isn't hammered."},
	{Key: "WATCH_EVERY", Label: "Check for cancellations", Group: "Bot timing", Kind: kDuration, Default: "10m", Min: "2m", Max: "24h",
		Help: "How often to look for slots others cancelled, while a rule is still waiting. Each check logs your phone out of the laundry site. 0 turns it off."},

	{Key: "NTFY_URL", Label: "ntfy topic", Group: "Notifications", Kind: kURL,
		Help: "Full topic URL, e.g. https://ntfy.sh/laundry-<something random>. Subscribe to it in the ntfy app. Anyone who knows a public topic name can read it, so make it hard to guess. Empty = off."},
	{Key: "NTFY_TOKEN", Label: "Access token", Group: "Notifications", Kind: kSecret,
		Help: "Only for protected topics or your own ntfy server (tk_…). Leave empty for public ntfy.sh topics."},

	{Key: "REMIND_BEFORE", Label: "Remind before a booking", Group: "Notifications", Kind: kDuration, Default: "15m", Min: "0s", Max: "3h",
		Help: "Push this long before a booked slot starts, for bookings the bot made or saw on this page. 0 turns it off."},
	{Key: "LOW_BALANCE", Label: "Warn when balance below", Group: "Notifications", Kind: kMoney, Default: "4.00", Unit: "€",
		Help: "Push once when the credit drops under this, so a booking doesn't fail at the machine. Checked whenever the bot sees the balance. 0 turns it off."},

	{Key: "UI_PASSWORD", Label: "Page password", Group: "This page", Kind: kSecret,
		Help: "Password for this page. Changing it logs out every other device."},
	{Key: "WIN_NOTES", Label: "Win notes", Group: "This page", Kind: kText, Default: "ты моя любимая рыбка)",
		Help: "Shown with hearts when you win the hidden fish game (tap the washer icon at the top left). Several? Separate them with | and one is picked at random. Empty = none."},
}

// System values that can only be set in .env / docker-compose (shown read-only).
var systemKeys = []struct{ Key, Default, Help string }{
	{"LISTEN", ":8080", "Address the page listens on."},
	{"DATA_DIR", "./data", "Where rules, the log and these settings are stored."},
	{"LAUNDRY_URL", "https://duwo.multiposs.nl", "The laundry site."},
	{"DEMO", "", "1 = use a fake laundry site."},
}

func specFor(key string) (settingSpec, bool) {
	for _, s := range settingSpecs {
		if s.Key == key {
			return s, true
		}
	}
	return settingSpec{}, false
}

// validate returns the normalised value or a message for the user.
func (sp settingSpec) validate(v string) (string, error) {
	v = strings.TrimSpace(v)
	switch sp.Kind {
	case kText:
		if v == "" && sp.Key != "WIN_NOTES" {
			return "", fmt.Errorf("can't be empty")
		}
		if len([]rune(v)) > 1000 {
			return "", fmt.Errorf("keep it under 1000 characters")
		}
	case kSecret:
		if v == "" && sp.Key != "NTFY_TOKEN" {
			return "", fmt.Errorf("can't be empty")
		}
		if strings.ContainsAny(v, `"'`+"`,/\\") && sp.Key == "LAUNDRY_PASSWORD" {
			return "", fmt.Errorf(`the laundry site strips " ' ` + "`" + ` , / \ from passwords, so it can't contain them`)
		}
	case kMoney:
		f, err := strconv.ParseFloat(strings.Replace(strings.TrimPrefix(v, "€"), ",", ".", 1), 64)
		if err != nil || f < 0 || f > 1000 {
			return "", fmt.Errorf("use an amount in euros, e.g. 4 or 4.50; 0 turns it off")
		}
		return strconv.FormatFloat(f, 'f', 2, 64), nil
	case kTime:
		layouts := []string{"15:04:05", "15:04"}
		for _, l := range layouts {
			if t, err := time.Parse(l, v); err == nil {
				return t.Format("15:04:05"), nil
			}
		}
		return "", fmt.Errorf("use HH:MM or HH:MM:SS, e.g. 00:00")
	case kInt:
		n, err := strconv.Atoi(v)
		if err != nil {
			return "", fmt.Errorf("must be a whole number")
		}
		lo, _ := strconv.Atoi(sp.Min)
		hi, _ := strconv.Atoi(sp.Max)
		if n < lo || n > hi {
			return "", fmt.Errorf("must be between %d and %d", lo, hi)
		}
		return strconv.Itoa(n), nil
	case kDuration:
		if v == "0" && sp.Key == "WATCH_EVERY" {
			return "0", nil
		}
		d, err := time.ParseDuration(v)
		if err != nil {
			return "", fmt.Errorf("use a duration like 150ms, 2s, 10m or 1h")
		}
		lo, _ := time.ParseDuration(sp.Min)
		hi, _ := time.ParseDuration(sp.Max)
		if d < lo || d > hi {
			return "", fmt.Errorf("must be between %s and %s", sp.Min, sp.Max)
		}
		return d.String(), nil
	case kURL:
		if v == "" {
			return "", nil
		}
		if u, err := url.Parse(v); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || len(strings.Trim(u.Path, "/")) == 0 {
			return "", fmt.Errorf("use a full topic URL like https://ntfy.sh/my-topic")
		}
	case kZone:
		if _, err := time.LoadLocation(v); err != nil || v == "" {
			return "", fmt.Errorf("unknown time zone (e.g. Europe/Amsterdam)")
		}
	}
	return v, nil
}

type Settings struct {
	mu       sync.Mutex
	path     string
	override map[string]string
}

func LoadSettings(dir string) (*Settings, error) {
	s := &Settings{path: filepath.Join(dir, "settings.json"), override: map[string]string{}}
	b, err := os.ReadFile(s.path)
	if err == nil {
		if err := json.Unmarshal(b, &s.override); err != nil {
			return nil, fmt.Errorf("%s: %w", s.path, err)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	return s, nil
}

// Get returns the value in effect and where it came from (app, env or default).
func (s *Settings) Get(key string) (value, source string) {
	s.mu.Lock()
	v, ok := s.override[key]
	s.mu.Unlock()
	if ok {
		return v, "app"
	}
	if v := os.Getenv(key); v != "" {
		return v, "env"
	}
	sp, _ := specFor(key)
	return sp.Default, "default"
}

// value returns a valid value for key, falling back to the default (with a
// log line) if what's configured doesn't validate.
func (s *Settings) value(key string) string {
	v, src := s.Get(key)
	sp, _ := specFor(key)
	if v == "" && (sp.Kind == kText || sp.Kind == kSecret || sp.Kind == kURL) {
		return ""
	}
	nv, err := sp.validate(v)
	if err != nil {
		log.Printf("setting %s (%s) = %q: %v; using default %q", key, src, v, err, sp.Default)
		return sp.Default
	}
	return nv
}

func (s *Settings) duration(key string) time.Duration {
	if v := s.value(key); v != "0" {
		d, _ := time.ParseDuration(v)
		return d
	}
	return 0
}

// Update validates every change first and writes nothing unless all are valid.
func (s *Settings) Update(set map[string]string, reset []string) (map[string]string, error) {
	errs := map[string]string{}
	clean := map[string]string{}
	for k, v := range set {
		sp, ok := specFor(k)
		if !ok {
			errs[k] = "unknown setting"
			continue
		}
		nv, err := sp.validate(v)
		if err != nil {
			errs[k] = err.Error()
			continue
		}
		clean[k] = nv
	}
	for _, k := range reset {
		if _, ok := specFor(k); !ok {
			errs[k] = "unknown setting"
		}
	}
	// cross-field rule: get ready before starting to try
	lead, prewarm := s.pick("SNIPE_LEAD", clean, reset), s.pick("PREWARM", clean, reset)
	if dl, err1 := time.ParseDuration(lead); err1 == nil {
		if dp, err2 := time.ParseDuration(prewarm); err2 == nil && dp <= dl {
			errs["PREWARM"] = "must be longer than “Start early”"
		}
	}
	if len(errs) > 0 {
		return errs, fmt.Errorf("invalid settings")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := map[string]string{}
	for k, v := range s.override {
		next[k] = v
	}
	for _, k := range reset {
		delete(next, k)
	}
	for k, v := range clean {
		next[k] = v
	}
	b, _ := json.MarshalIndent(next, "", "  ")
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return nil, err
	}
	s.override = next
	return nil, nil
}

// pick is the value key would have after applying set/reset.
func (s *Settings) pick(key string, set map[string]string, reset []string) string {
	if v, ok := set[key]; ok {
		return v
	}
	for _, k := range reset {
		if k == key { // back to .env, else default
			if v := os.Getenv(key); v != "" {
				return v
			}
			sp, _ := specFor(key)
			return sp.Default
		}
	}
	return s.value(key)
}

// ---- applying settings to the running bot ----

var siteLocation atomic.Pointer[time.Location]

func siteLoc() *time.Location {
	if l := siteLocation.Load(); l != nil {
		return l
	}
	return time.Local
}

func setLoc(l *time.Location) { siteLocation.Store(l) }

// SchedulerConfig builds the scheduler's timing from settings.
func (s *Settings) SchedulerConfig() SchedulerConfig {
	t, _ := time.Parse("15:04:05", s.value("OPEN_TIME"))
	ahead, _ := strconv.Atoi(s.value("DAYS_AHEAD"))
	return SchedulerConfig{
		OpenTime:     time.Duration(t.Hour())*time.Hour + time.Duration(t.Minute())*time.Minute + time.Duration(t.Second())*time.Second,
		DaysAhead:    ahead,
		Lead:         s.duration("SNIPE_LEAD"),
		Window:       s.duration("SNIPE_WINDOW"),
		Poll:         s.duration("SNIPE_POLL"),
		WatchEvery:   s.duration("WATCH_EVERY"),
		PrewarmAhead: s.duration("PREWARM"),
		RemindBefore: s.duration("REMIND_BEFORE"),
		LowBalance:   s.cents("LOW_BALANCE"),
	}
}

func (s *Settings) cents(key string) int {
	f, _ := strconv.ParseFloat(s.value(key), 64)
	return int(f*100 + 0.5)
}

// Apply pushes the settings in effect into the running parts.
func (s *Settings) Apply(sched *Scheduler, client *Client, a *auth, n *Notifier, demo bool) {
	n.Configure(s.value("NTFY_URL"), s.value("NTFY_TOKEN"))
	if l, err := time.LoadLocation(s.value("TZ_SITE")); err == nil {
		setLoc(l)
	}
	sched.SetConfig(s.SchedulerConfig())
	if !demo {
		client.SetCredentials(s.value("LAUNDRY_EMAIL"), s.value("LAUNDRY_PASSWORD"))
	}
	a.SetPassword(s.value("UI_PASSWORD"))
}
