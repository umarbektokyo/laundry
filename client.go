package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Machine types as the site numbers them.
type MachineType struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	ID   string `json:"id"`
}

var Machines = map[string]MachineType{
	"washer": {Key: "washer", Name: "Washing machine", ID: "45"},
	"dryer":  {Key: "dryer", Name: "Dryer", ID: "46"},
}

// Client is the bot's one logged-in session on the laundry site.
//
// The site allows a single session per account: every login ends the previous
// one (including the owner's own browser). So there is exactly one Client, it
// only logs in when it has work to do, and every multi-step operation holds mu
// because the server keeps the selected machine type and booking in the session.
type Client struct {
	base, email, password string
	hc                    *http.Client
	mu                    sync.Mutex
	loggedIn              bool
	gen                   int // bumped on every login, to notice a session change mid-operation
	lastLogin             time.Time
	lastErr               string
}

func NewClient(base, email, password string) *Client {
	jar, _ := cookiejar.New(nil)
	return &Client{
		base: strings.TrimRight(base, "/"), email: email, password: password,
		hc: &http.Client{
			Jar:     jar,
			Timeout: 15 * time.Second,
			Transport: &http.Transport{
				MaxIdleConnsPerHost: 4,
				IdleConnTimeout:     5 * time.Minute,
				ForceAttemptHTTP2:   true,
			},
		},
	}
}

// SetCredentials swaps the login; the next request logs in with it.
func (c *Client) SetCredentials(email, password string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if email != c.email || password != c.password {
		c.email, c.password, c.loggedIn, c.lastErr = email, password, false, ""
	}
}

// TestLogin tries credentials on a throwaway session. Note that it still ends
// whatever other session the account had (the bot's own, or a phone's).
func (c *Client) TestLogin(ctx context.Context, email, password string) error {
	t := NewClient(c.base, email, password)
	return t.login(ctx)
}

func (c *Client) do(ctx context.Context, method, path string, form url.Values) (string, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return "", err
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; laundry-helper)")
	resp, err := c.hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("%s %s: HTTP %d", method, path, resp.StatusCode)
	}
	return string(b), nil
}

// get fetches a page and transparently logs in again if the session expired.
func (c *Client) get(ctx context.Context, path string) (string, error) {
	if !c.loggedIn {
		if err := c.login(ctx); err != nil {
			return "", err
		}
	}
	html, err := c.do(ctx, "GET", path, nil)
	if err != nil {
		return "", err
	}
	if isLoginPage(html) {
		c.loggedIn = false
		if err := c.login(ctx); err != nil {
			return "", err
		}
		return c.do(ctx, "GET", path, nil)
	}
	return html, nil
}

// AccountState is what the page shows about the bot's laundry login.
type AccountState struct {
	Email     string    `json:"email"`
	HasLogin  bool      `json:"hasLogin"`  // email and password are both set
	LoggedIn  bool      `json:"loggedIn"`  // the bot holds a session right now
	LastLogin time.Time `json:"lastLogin"` // zero if it never logged in
	Error     string    `json:"error"`     // why the last login failed
}

// State reports the login state without waiting on a running operation.
func (c *Client) State() AccountState {
	if !c.mu.TryLock() { // busy booking or loading: it is logged in or about to be
		return AccountState{Email: c.email, HasLogin: true, LoggedIn: true}
	}
	defer c.mu.Unlock()
	return AccountState{Email: c.email, HasLogin: c.email != "" && c.password != "",
		LoggedIn: c.loggedIn, LastLogin: c.lastLogin, Error: c.lastErr}
}

func (c *Client) login(ctx context.Context) error {
	err := c.doLogin(ctx)
	if err != nil {
		c.lastErr = err.Error()
	} else {
		c.lastErr, c.lastLogin = "", time.Now()
	}
	return err
}

func (c *Client) doLogin(ctx context.Context) error {
	if c.email == "" || c.password == "" {
		return errors.New("LAUNDRY_EMAIL / LAUNDRY_PASSWORD not set")
	}
	html, err := c.do(ctx, "POST", "/login/submit.php", url.Values{"UserInput": {c.email}, "PwdInput": {c.password}})
	if err != nil {
		return fmt.Errorf("login: %w", err)
	}
	// A good login answers with a JS redirect (../StartSite.php?ID=…) that
	// finishes setting up the session, so follow it like a browser would.
	if m := reJSRedirect.FindStringSubmatch(html); m != nil {
		next, err := url.Parse(c.base + "/login/")
		if err == nil {
			if ref, err := url.Parse(m[1]); err == nil {
				next = next.ResolveReference(ref)
				if _, err := c.do(ctx, "GET", next.RequestURI(), nil); err != nil {
					return fmt.Errorf("login: %w", err)
				}
			}
		}
	}
	main, err := c.do(ctx, "GET", "/main.php", nil)
	if err != nil {
		return fmt.Errorf("login: %w", err)
	}
	if isLoginPage(main) || !strings.Contains(main, "BtnLogout") {
		if msg := loginError(html); msg != "" {
			return fmt.Errorf("login failed: %s", msg)
		}
		return errors.New("login failed (check email/password)")
	}
	// "Book a machine" first shows the machine-type page; it puts the location
	// (LocNR) in the session, which CreateBooking.php needs.
	if _, err := c.do(ctx, "GET", "/findmachinetypes.php", nil); err != nil {
		return fmt.Errorf("login: %w", err)
	}
	c.loggedIn = true
	c.gen++
	return nil
}

// Warm logs in (if needed) and selects the machine type in the session.
func (c *Client) Warm(ctx context.Context, mt MachineType, date time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, err := c.slots(ctx, mt, date)
	if errors.Is(err, ErrNotOpen) {
		err = nil
	}
	return err
}

func (c *Client) slots(ctx context.Context, mt MachineType, date time.Time) ([]Slot, error) {
	html, err := c.get(ctx, "/FindAvailableFromMachineType.php?ObjectMachineTypeID="+mt.ID+"&Start_Date="+date.Format("02-01-2006"))
	if err != nil {
		return nil, err
	}
	return parseSlots(html)
}

func (c *Client) Slots(ctx context.Context, mt MachineType, date time.Time) ([]Slot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.slots(ctx, mt, date)
}

// Book tries to reserve one hour and verifies the result against the calendar.
// Returns the reservation number on success.
func (c *Client) Book(ctx context.Context, mt MachineType, date time.Time, hour int) (string, error) {
	_, res, err := c.BookFirst(ctx, mt, date, []int{hour})
	return res, err
}

// BookFirst books the first free hour from hours (in preference order) on
// date. If one of those hours is already booked by us, that counts as success.
// Returns ErrNotOpen if the date can't be booked yet and ErrTaken if none of
// the hours is free.
func (c *Client) BookFirst(ctx context.Context, mt MachineType, date time.Time, hours []int) (int, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	slots, err := c.slots(ctx, mt, date) // also selects the machine type in the session
	if err != nil {
		return 0, "", err
	}
	for _, h := range hours {
		if s := findHour(slots, h); s != nil && s.State == SlotMine {
			return h, s.ResNr, nil
		}
	}
	var lastErr error = ErrTaken
	for _, h := range hours {
		s := findHour(slots, h)
		if s == nil || s.State != SlotFree {
			continue
		}
		// Same three steps as the site's own buttons: the booking dialog, "Confirm
		// booking" (which only returns a script) and the CreateBooking.php call
		// that script makes.
		v := url.QueryEscape(s.Value)
		resp, err := c.inSession(ctx, mt, date, "/AnnouncmentBooking.php?value="+v, "/ConfirmCreateBooking.php?value="+v)
		if err == nil {
			resp, err = c.get(ctx, "/CreateBooking.php?value="+v)
		}
		if err != nil {
			return 0, "", err
		}
		if slots, err = c.slots(ctx, mt, date); err != nil {
			return 0, "", err
		}
		if s := findHour(slots, h); s != nil && s.State == SlotMine {
			return h, s.ResNr, nil
		}
		lastErr = fmt.Errorf("%02d:00 not confirmed: %s", h, summarize(resp))
	}
	return 0, "", lastErr
}

var ErrTaken = errors.New("none of the wanted hours is free")

func findHour(slots []Slot, hour int) *Slot {
	for i := range slots {
		if slots[i].Hour == hour {
			return &slots[i]
		}
	}
	return nil
}

// Account is the overview the UI shows: credit balance and bookings.
type Account struct {
	BalanceCents int       `json:"balanceCents"`
	HasBalance   bool      `json:"hasBalance"`
	Bookings     []Booking `json:"bookings"`
}

func (c *Client) Account(ctx context.Context) (Account, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var a Account
	main, err := c.get(ctx, "/main.php?page=home") // plain main.php shows the last-used page
	if err != nil {
		return a, err
	}
	a.BalanceCents, a.HasBalance = parseBalance(main)
	// the bookings table is loaded into the dashboard from a separate page
	html, err := c.get(ctx, "/BookingOverview.php")
	if err != nil {
		return a, err
	}
	a.Bookings = parseBookings(html, time.Now().In(siteLoc()))
	return a, nil
}

// AccessCode reads the code behind the QR code that opens the laundry room
// and starts machines. It never asks the site for a new code (that would make
// printed or saved copies stop working).
func (c *Client) AccessCode(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	page, err := c.get(ctx, "/GenUserQrcode.php")
	if err != nil {
		return "", err
	}
	if t := parseAccessCode(page); t != "" {
		return t, nil
	}
	return "", errors.New("no access code on the QR page")
}

func (c *Client) Cancel(ctx context.Context, resNr string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := c.inSession(ctx, MachineType{}, time.Time{}, "/AnnouncmentBooking.php?ResNr="+url.QueryEscape(resNr), "/DeleteBooking.php"); err != nil {
		return err
	}
	html, err := c.get(ctx, "/BookingOverview.php")
	if err != nil {
		return err
	}
	for _, b := range parseBookings(html, time.Now().In(siteLoc())) {
		if b.ID == resNr {
			return fmt.Errorf("booking #%s is still there after cancelling", resNr)
		}
	}
	return nil
}

// inSession runs a "select, then act" pair of requests that rely on state the
// server keeps in the session. If the session was replaced in between (someone
// logged in elsewhere and we had to log in again), it redoes the pair once,
// re-selecting the machine type first when one is given.
func (c *Client) inSession(ctx context.Context, mt MachineType, date time.Time, prepare, act string) (string, error) {
	for attempt := 0; ; attempt++ {
		gen := c.gen
		if _, err := c.get(ctx, prepare); err != nil {
			return "", err
		}
		resp, err := c.get(ctx, act)
		if err != nil || c.gen == gen || attempt == 1 {
			return resp, err
		}
		if mt.ID != "" {
			if _, err := c.slots(ctx, mt, date); err != nil && !errors.Is(err, ErrNotOpen) {
				return "", err
			}
		}
	}
}

// summarize strips tags from a response so it fits in a log line.
func summarize(html string) string {
	html0 := html
	html = reComment.ReplaceAllString(html, "")
	html = reScript.ReplaceAllString(html, "")
	var b strings.Builder
	in := false
	for _, r := range html {
		switch {
		case r == '<':
			in = true
		case r == '>':
			in = false
			b.WriteByte(' ')
		case !in:
			b.WriteRune(r)
		}
	}
	s := strings.Join(strings.Fields(b.String()), " ")
	if s == "" { // only a script: show it, it's usually a redirect worth knowing about
		s = strings.Join(strings.Fields(reComment.ReplaceAllString(html0, "")), " ")
	}
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	if s == "" {
		s = "(empty response)"
	}
	return s
}
