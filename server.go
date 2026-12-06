package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"math/rand/v2"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

//go:embed web
var webFS embed.FS

type Server struct {
	st       *Store
	sched    *Scheduler
	client   *Client
	auth     *auth
	settings *Settings
	notify   *Notifier
	demo     bool
}

var errLoggedOut = errors.New("logged out")

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		s.st.Count(side(r) + ":visit")
		serveFile(w, "web/index.html")
	})
	mux.HandleFunc("POST /api/fish/{event}", s.fishEvent)
	mux.HandleFunc("GET /api/visits", s.visits)
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.login)
	mux.HandleFunc("POST /logout", s.logout)
	mux.HandleFunc("POST /api/device-link", s.deviceLink)
	mux.HandleFunc("GET /api/status", s.status)
	mux.HandleFunc("GET /api/slots", s.slots)
	mux.HandleFunc("POST /api/book", s.book)
	mux.HandleFunc("GET /api/account", s.account)
	mux.HandleFunc("POST /api/cancel", s.cancel)
	mux.HandleFunc("GET /api/wishes", s.wishes)
	mux.HandleFunc("POST /api/wishes", s.addWish)
	mux.HandleFunc("POST /api/wishes/{id}/toggle", s.toggleWish)
	mux.HandleFunc("DELETE /api/wishes/{id}", s.deleteWish)
	mux.HandleFunc("GET /api/win-note", s.winNote)
	mux.HandleFunc("GET /api/access", s.access)
	mux.HandleFunc("POST /api/access/refresh", s.access)
	mux.HandleFunc("GET /api/log", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, s.st.LogEntries()) })
	mux.HandleFunc("GET /api/settings", s.getSettings)
	mux.HandleFunc("PUT /api/settings", s.putSettings)
	mux.HandleFunc("POST /api/settings/test-login", s.testLogin)
	mux.HandleFunc("POST /api/settings/test-ntfy", s.testNtfy)
	mime.AddExtensionType(".webmanifest", "application/manifest+json")
	icons, _ := fs.Sub(webFS, "web")
	mux.Handle("GET /icons/", cacheFor(24*time.Hour, http.FileServerFS(icons)))
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/icons/favicon-32.png", http.StatusMovedPermanently)
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	return s.requireLogin(mux)
}

func cacheFor(d time.Duration, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age="+strconv.Itoa(int(d.Seconds())))
		h.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

func machine(w http.ResponseWriter, key string) (MachineType, bool) {
	m, ok := Machines[key]
	if !ok {
		writeErr(w, http.StatusBadRequest, errors.New("unknown machine type"))
	}
	return m, ok
}

func parseDay(v string) (time.Time, error) {
	if v == "" {
		return day(time.Now().In(siteLoc())), nil
	}
	return time.ParseInLocation("2006-01-02", v, siteLoc())
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	now := time.Now().In(siteLoc())
	open, target := s.sched.NextOpen(now)
	var days []string
	for i := 0; i <= s.sched.Config().DaysAhead; i++ {
		days = append(days, day(now).AddDate(0, 0, i).Format("2006-01-02"))
	}
	ms := []MachineType{Machines["washer"], Machines["dryer"]}
	writeJSON(w, map[string]any{
		"now": now, "nextOpen": open, "nextOpenDay": target.Format("2006-01-02"),
		"days": days, "machines": ms, "sniping": s.sched.sniping.Load(), "demo": s.demo, "ntfy": s.notify.Enabled(),
		"account": s.client.State(),
	})
}

func (s *Server) slots(w http.ResponseWriter, r *http.Request) {
	mt, ok := machine(w, r.URL.Query().Get("machine"))
	if !ok {
		return
	}
	d, err := parseDay(r.URL.Query().Get("date"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	slots, err := s.client.Slots(r.Context(), mt, d)
	if errors.Is(err, ErrNotOpen) {
		writeJSON(w, map[string]any{"open": false, "slots": []Slot{}})
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	if slots == nil {
		slots = []Slot{} // e.g. late in the day, when no hour is left
	}
	writeJSON(w, map[string]any{"open": true, "slots": slots})
}

func (s *Server) book(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Machine string `json:"machine"`
		Date    string `json:"date"`
		Hour    int    `json:"hour"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	mt, ok := machine(w, req.Machine)
	if !ok {
		return
	}
	d, err := parseDay(req.Date)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	res, err := s.client.Book(r.Context(), mt, d, req.Hour)
	if err != nil {
		s.st.Logf("❌ Manual booking %s %s %02d:00 failed: %v", Machines[req.Machine].Name, d.Format("Mon 02 Jan"), req.Hour, err)
		writeErr(w, http.StatusConflict, err)
		return
	}
	s.st.Logf("✅ Manually booked %s on %s at %02d:00 (#%s)", Machines[req.Machine].Name, d.Format("Mon 02 Jan"), req.Hour, res)
	s.sched.NoteBooking(req.Machine, d, req.Hour, res)
	writeJSON(w, map[string]string{"resNr": res})
}

func (s *Server) account(w http.ResponseWriter, r *http.Request) {
	a, err := s.client.Account(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	s.sched.NoteAccount(a)
	today := day(time.Now().In(siteLoc())).Format("2006-01-02")
	b := slices.DeleteFunc(a.Bookings, func(x Booking) bool { return x.Status == "BookingFinished" || x.Date < today })
	slices.SortFunc(b, func(x, y Booking) int { return strings.Compare(x.Date+x.Start, y.Date+y.Start) })
	if b == nil {
		b = []Booking{}
	}
	a.Bookings = b
	writeJSON(w, a)
}

func (s *Server) cancel(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID == "" {
		writeErr(w, http.StatusBadRequest, errors.New("missing id"))
		return
	}
	if err := s.client.Cancel(r.Context(), req.ID); err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	s.st.Logf("🗑 Cancelled booking #%s", req.ID)
	s.st.RemoveBooking(req.ID)
	writeJSON(w, map[string]bool{"ok": true})
}

type wishView struct {
	Wish
	Done map[string]string `json:"done"`
}

func (s *Server) wishes(w http.ResponseWriter, r *http.Request) {
	out := []wishView{}
	for _, x := range s.st.Wishes() {
		out = append(out, wishView{x, s.st.DoneFor(x.ID)})
	}
	writeJSON(w, out)
}

func (s *Server) addWish(w http.ResponseWriter, r *http.Request) {
	var x Wish
	if err := json.NewDecoder(r.Body).Decode(&x); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if _, ok := Machines[x.Machine]; !ok {
		writeErr(w, http.StatusBadRequest, errors.New("unknown machine type"))
		return
	}
	if len(x.Hours) == 0 || (len(x.Days) == 0 && x.Date == "") {
		writeErr(w, http.StatusBadRequest, errors.New("pick at least one hour and a day or date"))
		return
	}
	for _, h := range x.Hours {
		if h < 0 || h > 23 {
			writeErr(w, http.StatusBadRequest, errors.New("hours must be 0–23"))
			return
		}
	}
	if x.Date != "" {
		if _, err := parseDay(x.Date); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		x.Days = nil
	}
	x.Enabled = true
	x = s.st.AddWish(x)
	go s.sched.CheckOpenDays(context.Background()) // grab it right away if the day is already open
	writeJSON(w, x)
}

func (s *Server) toggleWish(w http.ResponseWriter, r *http.Request) {
	if !s.st.UpdateWish(r.PathValue("id"), func(x *Wish) { x.Enabled = !x.Enabled }) {
		writeErr(w, http.StatusNotFound, errors.New("no such wish"))
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) deleteWish(w http.ResponseWriter, r *http.Request) {
	s.st.DeleteWish(r.PathValue("id"))
	writeJSON(w, map[string]bool{"ok": true})
}

// access answers with the machine access code as a QR code. The code is read
// from the site once and kept, so showing it doesn't log anyone out; POST
// reads it again (e.g. after a new code was made on the site).
func (s *Server) access(w http.ResponseWriter, r *http.Request) {
	ac := s.st.Access()
	if ac.Text == "" || r.Method == http.MethodPost {
		t, err := s.client.AccessCode(r.Context())
		if err != nil {
			writeErr(w, http.StatusBadGateway, err)
			return
		}
		s.st.SetAccess(t)
		ac = s.st.Access()
	}
	q, err := EncodeQR(ac.Text)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, map[string]any{"svg": q.SVG(), "fetched": ac.Fetched})
}

// The fish game's win notes live only in .env (WIN_NOTES, several separated
// by "|"): they are a surprise, so they're not in Preferences, and the page
// only gets one when the game is won.
const defaultWinNotes = "ты моя любимая рыбка)"

func splitNotes(v string) []string {
	notes := []string{}
	for _, n := range strings.Split(v, "|") {
		if n = strings.TrimSpace(n); n != "" {
			notes = append(notes, n)
		}
	}
	return notes
}

func (s *Server) winNote(w http.ResponseWriter, r *http.Request) {
	notes := splitNotes(env("WIN_NOTES", defaultWinNotes))
	note := ""
	if len(notes) > 0 {
		note = notes[rand.IntN(len(notes))]
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, map[string]string{"note": note})
}

// side tells the two people apart by device: the owner uses Apple devices,
// she uses Android and Windows. Just a label for counting visits.
func side(r *http.Request) string {
	ua := r.UserAgent()
	switch {
	case strings.Contains(ua, "Android"), strings.Contains(ua, "Windows"):
		return "her"
	case strings.Contains(ua, "iPhone"), strings.Contains(ua, "iPad"), strings.Contains(ua, "Macintosh"):
		return "you"
	}
	return "other"
}

// fishEvent records that the hidden game was opened or won.
func (s *Server) fishEvent(w http.ResponseWriter, r *http.Request) {
	switch ev := r.PathValue("event"); ev {
	case "open", "win":
		s.st.Count(side(r) + ":fish-" + ev)
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

// visits shows the counts, but only on the owner's (Apple) devices; to anyone
// else it doesn't exist.
func (s *Server) visits(w http.ResponseWriter, r *http.Request) {
	if side(r) != "you" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, s.st.SeenAll())
}
