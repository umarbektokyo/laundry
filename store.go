package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// Wish is a standing request: "book a <machine> on <days/date> at one of <hours>".
type Wish struct {
	ID      string `json:"id"`
	Machine string `json:"machine"`        // washer | dryer
	Days    []int  `json:"days,omitempty"` // weekly: 0=Sun … 6=Sat
	Date    string `json:"date,omitempty"` // or one-off: YYYY-MM-DD
	Hours   []int  `json:"hours"`          // start hours, in order of preference
	Enabled bool   `json:"enabled"`
}

func (w Wish) Matches(d time.Time) bool {
	if w.Date != "" {
		return w.Date == d.Format("2006-01-02")
	}
	return slices.Contains(w.Days, int(d.Weekday()))
}

type LogEntry struct {
	Time time.Time `json:"time"`
	Msg  string    `json:"msg"`
}

type state struct {
	Wishes []Wish            `json:"wishes"`
	Done   map[string]string `json:"done"` // wishID|date -> "HH:00 #resNr"
	Log    []LogEntry        `json:"log"`

	Access     AccessCode      `json:"access"`             // machine access code, as the site shows it as a QR code
	Bookings   []Booking       `json:"bookings"`           // last known upcoming bookings (for reminders)
	Reminded   map[string]bool `json:"reminded,omitempty"` // booking IDs already reminded about
	LowAlerted bool            `json:"lowAlerted"`         // low-balance push sent; reset when it rises again

	Seen map[string]Seen `json:"seen,omitempty"` // "her:visit", "you:fish-open", … → how often and when
}

// Seen counts something: how many times, first and last time.
type Seen struct {
	Count int       `json:"count"`
	First time.Time `json:"first"`
	Last  time.Time `json:"last"`
}

type AccessCode struct {
	Text    string    `json:"text"`
	Fetched time.Time `json:"fetched"`
}

// Store is a tiny JSON-file database; the data is a handful of records.
type Store struct {
	mu   sync.Mutex
	path string
	s    state
}

func OpenStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	st := &Store{path: filepath.Join(dir, "state.json"), s: state{Done: map[string]string{}, Reminded: map[string]bool{}}}
	b, err := os.ReadFile(st.path)
	if err == nil {
		if err := json.Unmarshal(b, &st.s); err != nil {
			return nil, fmt.Errorf("%s: %w", st.path, err)
		}
		if st.s.Done == nil {
			st.s.Done = map[string]string{}
		}
		if st.s.Reminded == nil {
			st.s.Reminded = map[string]bool{}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	return st, nil
}

func (st *Store) save() {
	b, _ := json.MarshalIndent(st.s, "", "  ")
	tmp := st.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		log.Printf("save: %v", err)
		return
	}
	if err := os.Rename(tmp, st.path); err != nil {
		log.Printf("save: %v", err)
	}
}

func (st *Store) Logf(format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	log.Print(msg)
	st.mu.Lock()
	defer st.mu.Unlock()
	st.s.Log = append(st.s.Log, LogEntry{time.Now(), msg})
	if n := len(st.s.Log); n > 300 {
		st.s.Log = st.s.Log[n-300:]
	}
	st.save()
}

func (st *Store) LogEntries() []LogEntry {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := append([]LogEntry{}, st.s.Log...)
	slices.Reverse(out)
	return out
}

func (st *Store) Wishes() []Wish {
	st.mu.Lock()
	defer st.mu.Unlock()
	return slices.Clone(st.s.Wishes)
}

func (st *Store) AddWish(w Wish) Wish {
	b := make([]byte, 4)
	rand.Read(b)
	w.ID = hex.EncodeToString(b)
	st.mu.Lock()
	defer st.mu.Unlock()
	st.s.Wishes = append(st.s.Wishes, w)
	st.save()
	return w
}

func (st *Store) UpdateWish(id string, fn func(*Wish)) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	for i := range st.s.Wishes {
		if st.s.Wishes[i].ID == id {
			fn(&st.s.Wishes[i])
			st.save()
			return true
		}
	}
	return false
}

func (st *Store) DeleteWish(id string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.s.Wishes = slices.DeleteFunc(st.s.Wishes, func(w Wish) bool { return w.ID == id })
	st.save()
}

func doneKey(wishID string, d time.Time) string { return wishID + "|" + d.Format("2006-01-02") }

func (st *Store) IsDone(wishID string, d time.Time) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	_, ok := st.s.Done[doneKey(wishID, d)]
	return ok
}

func (st *Store) MarkDone(wishID string, d time.Time, what string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.s.Done[doneKey(wishID, d)] = what
	// forget entries older than two weeks
	cutoff := time.Now().AddDate(0, 0, -14).Format("2006-01-02")
	for k := range st.s.Done {
		if len(k) >= 10 && k[len(k)-10:] < cutoff {
			delete(st.s.Done, k)
		}
	}
	st.save()
}

// DoneFor returns the done-markers for a wish keyed by date.
func (st *Store) DoneFor(wishID string) map[string]string {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := map[string]string{}
	for k, v := range st.s.Done {
		if len(k) > 11 && k[:len(k)-11] == wishID {
			out[k[len(k)-10:]] = v
		}
	}
	return out
}

func (st *Store) Access() AccessCode {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.s.Access
}

func (st *Store) SetAccess(text string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.s.Access = AccessCode{Text: text, Fetched: time.Now()}
	st.save()
}

// SetBookings replaces the known bookings with what the site just showed.
func (st *Store) SetBookings(bs []Booking) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.s.Bookings = append([]Booking(nil), bs...)
	st.save()
}

// AddBooking remembers a booking the bot just made, until the next full list.
func (st *Store) AddBooking(b Booking) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.s.Bookings = slices.DeleteFunc(st.s.Bookings, func(x Booking) bool { return x.ID == b.ID })
	st.s.Bookings = append(st.s.Bookings, b)
	st.save()
}

func (st *Store) RemoveBooking(id string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.s.Bookings = slices.DeleteFunc(st.s.Bookings, func(x Booking) bool { return x.ID == id })
	st.save()
}

// DueReminders returns bookings starting within lead from now that haven't
// been reminded about, and marks them. It also forgets bookings that ended.
func (st *Store) DueReminders(now time.Time, lead time.Duration) []Booking {
	st.mu.Lock()
	defer st.mu.Unlock()
	var due []Booking
	changed := false
	keep := st.s.Bookings[:0]
	for _, b := range st.s.Bookings {
		start, err := time.ParseInLocation("2006-01-02 15:04", b.Date+" "+b.Start, now.Location())
		if err != nil {
			continue
		}
		if now.After(start.Add(time.Hour)) { // over: forget it and its reminder
			delete(st.s.Reminded, b.ID)
			changed = true
			continue
		}
		keep = append(keep, b)
		if lead > 0 && !st.s.Reminded[b.ID] && !now.Before(start.Add(-lead)) && now.Before(start) {
			st.s.Reminded[b.ID] = true
			due = append(due, b)
			changed = true
		}
	}
	st.s.Bookings = keep
	if changed {
		st.save()
	}
	return due
}

// LowBalance reports whether a low-balance push should go out now: once per
// dip under the threshold.
func (st *Store) LowBalance(cents, threshold int) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	low := threshold > 0 && cents < threshold
	if low == st.s.LowAlerted {
		return false
	}
	st.s.LowAlerted = low
	st.save()
	return low
}

// Count records one more of key ("her:visit", "her:fish-win", …).
func (st *Store) Count(key string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.s.Seen == nil {
		st.s.Seen = map[string]Seen{}
	}
	now := time.Now()
	c := st.s.Seen[key]
	if c.Count == 0 {
		c.First = now
	}
	c.Count++
	c.Last = now
	st.s.Seen[key] = c
	st.save()
}

func (st *Store) SeenAll() map[string]Seen {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := map[string]Seen{}
	for k, v := range st.s.Seen {
		out[k] = v
	}
	return out
}
