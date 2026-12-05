package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Login for the web page: a small form that sets a signed session cookie.
// The signing key is derived from UI_PASSWORD, so sessions survive restarts
// and changing the password logs everyone out.
//
// Sessions slide: any visit more than a day after the cookie was issued gets a
// fresh one, so a device only has to log in again after sessionTTL of not
// opening the page. A new device can skip typing the password with a one-time
// link made on an already logged-in device (Preferences › This page).

const (
	sessionCookie = "laundry_session"
	sessionTTL    = 90 * 24 * time.Hour
	renewAfter    = 24 * time.Hour
	linkTTL       = 10 * time.Minute
)

type auth struct {
	mu       sync.Mutex
	password string
	key      []byte
	failures int
	lockTill time.Time
	links    map[string]time.Time // one-time login tokens → expiry
}

func newAuth(password string) *auth {
	a := &auth{}
	a.SetPassword(password)
	return a
}

// SetPassword changes the page password; old sessions stop being valid.
func (a *auth) SetPassword(pw string) {
	k := sha256.Sum256([]byte("laundry-session-v1|" + pw))
	a.mu.Lock()
	defer a.mu.Unlock()
	a.password, a.key = pw, k[:]
	a.links = nil // links made under the old password must not work
}

func (a *auth) current() (string, []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.password, a.key
}

func (a *auth) sign(exp int64) string {
	_, key := a.current()
	m := hmac.New(sha256.New, key)
	m.Write([]byte(strconv.FormatInt(exp, 10)))
	return hex.EncodeToString(m.Sum(nil))
}

func (a *auth) token() string {
	exp := time.Now().Add(sessionTTL).Unix()
	return strconv.FormatInt(exp, 10) + "." + a.sign(exp)
}

// cookieExp returns the expiry of a valid session cookie.
func (a *auth) cookieExp(r *http.Request) (time.Time, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return time.Time{}, false
	}
	expS, sig, _ := strings.Cut(c.Value, ".")
	exp, err := strconv.ParseInt(expS, 10, 64)
	if err != nil || time.Now().Unix() >= exp || !hmac.Equal([]byte(sig), []byte(a.sign(exp))) {
		return time.Time{}, false
	}
	return time.Unix(exp, 0), true
}

func (a *auth) valid(r *http.Request) bool {
	pw, _ := a.current()
	if pw == "" {
		return true
	}
	if _, ok := a.cookieExp(r); ok {
		return true
	}
	// scripts may still use basic auth (curl -u x:password)
	if _, p, ok := r.BasicAuth(); ok && subtle.ConstantTimeCompare([]byte(p), []byte(pw)) == 1 {
		return true
	}
	return false
}

func (a *auth) setCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: a.token(), Path: "/", MaxAge: int(sessionTTL.Seconds()),
		HttpOnly: true, Secure: isHTTPS(r), SameSite: http.SameSiteLaxMode,
	})
}

// newLink makes a one-time login token for another device.
func (a *auth) newLink() string {
	b := make([]byte, 18)
	rand.Read(b)
	t := base64.RawURLEncoding.EncodeToString(b)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.links == nil {
		a.links = map[string]time.Time{}
	}
	for k, exp := range a.links {
		if time.Now().After(exp) {
			delete(a.links, k)
		}
	}
	a.links[t] = time.Now().Add(linkTTL)
	return t
}

// useLink consumes a one-time token; it works once and only before it expires.
func (a *auth) useLink(t string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	exp, ok := a.links[t]
	delete(a.links, t)
	return ok && time.Now().Before(exp)
}

// check tests a password, slowing down after repeated failures.
func (a *auth) check(pw string) (ok bool, wait time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if d := time.Until(a.lockTill); d > 0 {
		return false, d
	}
	if subtle.ConstantTimeCompare([]byte(pw), []byte(a.password)) == 1 && a.password != "" {
		a.failures = 0
		return true, 0
	}
	a.failures++
	if a.failures >= 5 {
		a.lockTill = time.Now().Add(time.Duration(a.failures-4) * 30 * time.Second)
	}
	return false, 0
}

func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	if t := r.URL.Query().Get("t"); t != "" {
		if !s.auth.useLink(t) {
			http.Redirect(w, r, "/login?e=link", http.StatusSeeOther)
			return
		}
		s.auth.setCookie(w, r)
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if s.auth.valid(r) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	serveFile(w, "web/login.html")
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	ok, wait := s.auth.check(r.FormValue("password"))
	if !ok {
		time.Sleep(400 * time.Millisecond)
		msg := "wrong"
		if wait > 0 {
			msg = "locked&wait=" + strconv.Itoa(int(wait.Seconds())+1)
		}
		http.Redirect(w, r, "/login?e="+msg, http.StatusSeeOther)
		return
	}
	s.auth.setCookie(w, r)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// deviceLink answers with a one-time login URL for another device.
func (s *Server) deviceLink(w http.ResponseWriter, r *http.Request) {
	if pw, _ := s.auth.current(); pw == "" {
		writeErr(w, http.StatusBadRequest, errors.New("set a page password first; without one every device is already let in"))
		return
	}
	scheme := "http"
	if isHTTPS(r) {
		scheme = "https"
	}
	writeJSON(w, map[string]any{
		"url":     scheme + "://" + r.Host + "/login?t=" + s.auth.newLink(),
		"minutes": int(linkTTL.Minutes()),
	})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// requireLogin lets the login page, its form and the health check through;
// everything else needs a session. Pages redirect to /login, the API answers 401.
func (s *Server) requireLogin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login", "/logout", "/healthz", "/favicon.ico":
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/icons/") { // the login page and home-screen icons need them
			next.ServeHTTP(w, r)
			return
		}
		if exp, ok := s.auth.cookieExp(r); ok && time.Until(exp) < sessionTTL-renewAfter {
			s.auth.setCookie(w, r) // sliding session: using the page keeps you logged in
		}
		if !s.auth.valid(r) {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				writeErr(w, http.StatusUnauthorized, errLoggedOut)
				return
			}
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func serveFile(w http.ResponseWriter, name string) {
	b, err := webFS.ReadFile(name)
	if err != nil {
		http.NotFound(w, nil)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}
