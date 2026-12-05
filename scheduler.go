package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

type SchedulerConfig struct {
	OpenTime     time.Duration // time of day new booking days open (e.g. 0 = midnight)
	DaysAhead    int           // how many days ahead the site allows booking
	Lead         time.Duration // start hammering this long before OpenTime
	Window       time.Duration // keep trying this long after OpenTime
	Poll         time.Duration // pause between attempts during the window
	WatchEvery   time.Duration // background check for freed-up slots
	PrewarmAhead time.Duration // log in this long before OpenTime
	RemindBefore time.Duration // push this long before a booking starts (0 = off)
	LowBalance   int           // push when the balance drops under this many cents (0 = off)
}

type Scheduler struct {
	accountDue atomic.Bool // a booking was made; re-read balance when done
	st         *Store
	client     *Client
	notify     *Notifier
	sniping    atomic.Bool

	mu      sync.Mutex
	cfg     SchedulerConfig
	changed chan struct{} // closed (and replaced) whenever the config changes
}

func NewScheduler(st *Store, client *Client, n *Notifier) *Scheduler {
	return &Scheduler{st: st, client: client, notify: n, changed: make(chan struct{})}
}

func (s *Scheduler) Config() SchedulerConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// SetConfig swaps the timing in and wakes the loops so they re-plan.
func (s *Scheduler) SetConfig(c SchedulerConfig) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg = c
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *Scheduler) changes() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}

// waitUntil sleeps until t; it returns early (false) on shutdown or when the
// settings change, so the caller re-plans.
func (s *Scheduler) waitUntil(ctx context.Context, t time.Time) bool {
	ch := s.changes()
	for {
		d := time.Until(t)
		if d <= 0 {
			return ctx.Err() == nil
		}
		tm := time.NewTimer(min(d, 30*time.Second)) // re-check the wall clock (laptop sleep, clock jumps)
		select {
		case <-ctx.Done():
			tm.Stop()
			return false
		case <-ch:
			tm.Stop()
			return false
		case <-tm.C:
		}
	}
}

func day(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, siteLoc())
}

// NextOpen returns the next moment a new booking day opens, and that day.
func (s *Scheduler) NextOpen(now time.Time) (time.Time, time.Time) {
	c := s.Config()
	open := day(now).Add(c.OpenTime)
	if !now.Before(open.Add(c.Window)) {
		open = day(now).AddDate(0, 0, 1).Add(c.OpenTime)
	}
	return open, day(open).AddDate(0, 0, c.DaysAhead)
}

func (s *Scheduler) Run(ctx context.Context) {
	go s.watchLoop(ctx)
	go s.reminderLoop(ctx)
	for ctx.Err() == nil {
		c := s.Config()
		open, target := s.NextOpen(time.Now().In(siteLoc()))
		if !s.waitUntil(ctx, open.Add(-c.PrewarmAhead)) {
			continue // settings changed (or shutting down): plan again
		}
		wishes := s.pending(target)
		if len(wishes) == 0 {
			s.waitUntil(ctx, open.Add(c.Window))
			continue
		}
		s.sniping.Store(true)
		s.st.Logf("⏱ %d wish(es) for %s — getting ready, booking opens %s", len(wishes), target.Format("Mon 02 Jan"), open.Format("15:04:05"))
		for _, m := range machinesOf(wishes) {
			if err := s.client.Warm(ctx, Machines[m], target); err != nil {
				s.st.Logf("⚠️ warm-up %s: %v", m, err)
				s.notify.Send("Laundry bot can't get ready", fmt.Sprintf("Getting ready for %s failed: %v", target.Format("Mon 2 Jan"), err), "high", "warning")
			}
		}
		sleepUntil(ctx, open.Add(-c.Lead)) // committed now: don't re-plan mid-race
		var wg sync.WaitGroup
		for _, w := range wishes {
			wg.Add(1)
			go func() { defer wg.Done(); s.snipe(ctx, w, target, open.Add(c.Window), c.Poll) }()
		}
		wg.Wait()
		s.sniping.Store(false)
		s.afterBooking(ctx)
		sleepUntil(ctx, open.Add(c.Window))
	}
}

// snipe retries one wish as fast as allowed until it is booked, its hours are
// all gone, or the deadline passes.
func (s *Scheduler) snipe(ctx context.Context, w Wish, date, deadline time.Time, poll time.Duration) {
	tries := 0
	for time.Now().Before(deadline) && ctx.Err() == nil {
		tries++
		h, res, err := s.client.BookFirst(ctx, Machines[w.Machine], date, w.Hours)
		switch {
		case err == nil:
			s.record(w, date, h, res, fmt.Sprintf("after %d tries", tries))
			return
		case errors.Is(err, ErrNotOpen):
			// not open yet: spin again
		case errors.Is(err, ErrTaken):
			s.st.Logf("😕 %s %s: all wanted hours %v already gone (will keep watching for cancellations)", Machines[w.Machine].Name, date.Format("Mon 02 Jan"), w.Hours)
			s.notify.Send("Laundry: no luck", fmt.Sprintf("All wanted %s hours on %s were taken. I'll keep watching for cancellations.", Machines[w.Machine].Name, date.Format("Mon 2 Jan")), "high", "x")
			return
		default:
			s.st.Logf("⚠️ %s %s attempt %d: %v", Machines[w.Machine].Name, date.Format("02 Jan"), tries, err)
			sleepCtx(ctx, time.Second)
		}
		sleepCtx(ctx, poll)
	}
	s.st.Logf("⌛ %s %s: gave up after %d tries", Machines[w.Machine].Name, date.Format("Mon 02 Jan"), tries)
	s.notify.Send("Laundry: gave up", fmt.Sprintf("Couldn't book %s on %s after %d tries.", Machines[w.Machine].Name, date.Format("Mon 2 Jan"), tries), "high", "warning")
}

func (s *Scheduler) record(w Wish, date time.Time, hour int, resNr, how string) {
	s.st.MarkDone(w.ID, date, fmt.Sprintf("%02d:00 #%s", hour, resNr))
	s.NoteBooking(w.Machine, date, hour, resNr)
	s.st.Logf("✅ Booked %s on %s at %02d:00 (#%s) %s", Machines[w.Machine].Name, date.Format("Mon 02 Jan"), hour, resNr, how)
	s.notify.Send("Laundry booked", fmt.Sprintf("%s · %s · %02d:00–%02d:59 %s", Machines[w.Machine].Name, date.Format("Mon 2 Jan"), hour, hour, how), "default", "white_check_mark")
	if w.Date != "" {
		s.st.UpdateWish(w.ID, func(w *Wish) { w.Enabled = false }) // one-off wish fulfilled
	}
}

// watchLoop periodically retries unfulfilled wishes on days that are already
// open, to pick up slots other people cancel.
func (s *Scheduler) watchLoop(ctx context.Context) {
	for {
		every, ch := s.Config().WatchEvery, s.changes()
		if every > 0 && !s.sniping.Load() {
			s.CheckOpenDays(ctx)
			s.afterBooking(ctx)
		}
		var tick <-chan time.Time
		var t *time.Timer
		if every > 0 {
			t = time.NewTimer(every)
			tick = t.C
		}
		select {
		case <-ctx.Done():
		case <-ch: // settings changed: pick up the new interval
		case <-tick:
		}
		if t != nil {
			t.Stop()
		}
		if ctx.Err() != nil {
			return
		}
	}
}

func (s *Scheduler) CheckOpenDays(ctx context.Context) {
	now := time.Now().In(siteLoc())
	for i := 0; i <= s.Config().DaysAhead; i++ {
		d := day(now).AddDate(0, 0, i)
		for _, w := range s.pending(d) {
			hours := w.Hours
			if i == 0 {
				hours = slices.DeleteFunc(slices.Clone(hours), func(h int) bool { return h <= now.Hour() })
			}
			if len(hours) == 0 {
				continue
			}
			h, res, err := s.client.BookFirst(ctx, Machines[w.Machine], d, hours)
			switch {
			case err == nil:
				s.record(w, d, h, res, "(freed-up slot)")
			case errors.Is(err, ErrNotOpen), errors.Is(err, ErrTaken):
			default:
				s.st.Logf("⚠️ check %s %s: %v", Machines[w.Machine].Name, d.Format("02 Jan"), err)
			}
		}
	}
}

func (s *Scheduler) pending(d time.Time) []Wish {
	var out []Wish
	for _, w := range s.st.Wishes() {
		if w.Enabled && len(w.Hours) > 0 && w.Matches(d) && !s.st.IsDone(w.ID, d) && Machines[w.Machine].ID != "" {
			out = append(out, w)
		}
	}
	return out
}

func machinesOf(ws []Wish) []string {
	var out []string
	for _, w := range ws {
		if !slices.Contains(out, w.Machine) {
			out = append(out, w.Machine)
		}
	}
	return out
}

// sleepUntil waits for a wall-clock time, re-checking every 30s so a
// suspended host or clock adjustment doesn't make us late.
func sleepUntil(ctx context.Context, t time.Time) bool {
	for {
		d := time.Until(t)
		if d <= 0 {
			return ctx.Err() == nil
		}
		if !sleepCtx(ctx, min(d, 30*time.Second)) {
			return false
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-tm.C:
		return true
	}
}

// NoteBooking remembers a booking made through the bot (for reminders) and
// asks for the balance to be checked once the current work is done.
func (s *Scheduler) NoteBooking(machine string, date time.Time, hour int, resNr string) {
	s.st.AddBooking(Booking{ID: resNr, Date: date.Format("2006-01-02"),
		Start: fmt.Sprintf("%02d:00", hour), End: fmt.Sprintf("%02d:59", hour), Machine: Machines[machine].Name})
	s.accountDue.Store(true)
}

// NoteAccount takes a fresh look at the account: it replaces the known
// bookings and sends a push when the balance first drops under the threshold.
func (s *Scheduler) NoteAccount(a Account) {
	var upcoming []Booking
	for _, b := range a.Bookings {
		if b.Status != "BookingFinished" {
			upcoming = append(upcoming, b)
		}
	}
	s.st.SetBookings(upcoming)
	if !a.HasBalance {
		return
	}
	if limit := s.Config().LowBalance; s.st.LowBalance(a.BalanceCents, limit) {
		s.st.Logf("💶 Balance is low: € %s", euros(a.BalanceCents))
		s.notify.Send("Laundry balance low", fmt.Sprintf("Only € %s left (warning under € %s). Top up before your next wash.", euros(a.BalanceCents), euros(limit)), "default", "moneybag")
	}
}

func euros(cents int) string { return fmt.Sprintf("%d,%02d", cents/100, abs(cents%100)) }

// afterBooking re-reads the account after the bot booked something, while it
// is still logged in anyway: the balance (for the low-balance push) and the
// access code once a week, in case it was renewed.
func (s *Scheduler) afterBooking(ctx context.Context) {
	if !s.accountDue.Swap(false) {
		return
	}
	if a, err := s.client.Account(ctx); err == nil {
		s.NoteAccount(a)
	}
	if time.Since(s.st.Access().Fetched) > 7*24*time.Hour {
		if t, err := s.client.AccessCode(ctx); err == nil {
			s.st.SetAccess(t)
		}
	}
}

// reminderLoop pushes a reminder shortly before each known booking.
func (s *Scheduler) reminderLoop(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		lead := s.Config().RemindBefore
		for _, b := range s.st.DueReminders(time.Now().In(siteLoc()), lead) {
			if !s.notify.Enabled() {
				continue
			}
			what := b.Machine
			if b.Place != "" {
				what += " · " + b.Place
			}
			s.notify.Send("Laundry at "+b.Start, fmt.Sprintf("%s, %s–%s. Your access code is on the laundry page.", what, b.Start, b.End), "default", "alarm_clock")
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
