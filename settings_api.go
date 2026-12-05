package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"time"
)

type settingView struct {
	settingSpec
	Value  string `json:"value"`  // empty for secrets
	IsSet  bool   `json:"isSet"`  // secrets: whether a value exists
	Source string `json:"source"` // app | env | default
	EnvSet bool   `json:"envSet"` // .env has a value to reset to
}

func (s *Server) settingsView() map[string]any {
	var list []settingView
	for _, sp := range settingSpecs {
		v, src := s.settings.Get(sp.Key)
		sv := settingView{settingSpec: sp, Source: src, EnvSet: os.Getenv(sp.Key) != ""}
		if sp.Kind == kSecret {
			sv.IsSet = v != ""
		} else {
			sv.Value = v
		}
		list = append(list, sv)
	}
	var sys []map[string]string
	for _, k := range systemKeys {
		sys = append(sys, map[string]string{"key": k.Key, "value": env(k.Key, k.Default), "help": k.Help})
	}
	return map[string]any{"settings": list, "system": sys, "demo": s.demo}
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) { writeJSON(w, s.settingsView()) }

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Set             map[string]string `json:"set"`
		Reset           []string          `json:"reset"`
		CurrentPassword string            `json:"currentPassword"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	// Changing a secret needs the current page password (if there is one), so
	// an unlocked laptop can't be used to quietly swap the account.
	touchesSecret := false
	for _, sp := range settingSpecs {
		if sp.Kind != kSecret {
			continue
		}
		_, set := req.Set[sp.Key]
		for _, k := range req.Reset {
			set = set || k == sp.Key
		}
		touchesSecret = touchesSecret || set
	}
	if pw, _ := s.auth.current(); touchesSecret && pw != "" {
		if ok, wait := s.auth.check(req.CurrentPassword); !ok {
			time.Sleep(400 * time.Millisecond)
			msg := "current page password is wrong"
			if wait > 0 {
				msg = "too many wrong tries; wait a bit"
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			json.NewEncoder(w).Encode(map[string]any{"error": msg, "fields": map[string]string{"currentPassword": msg}})
			return
		}
	}
	oldPw, _ := s.auth.current()
	fields, err := s.settings.Update(req.Set, req.Reset)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]any{"error": "Some values need fixing", "fields": fields})
		return
	}
	s.settings.Apply(s.sched, s.client, s.auth, s.notify, s.demo)
	if newPw, _ := s.auth.current(); newPw != oldPw && newPw != "" {
		// keep this browser logged in with the new password
		http.SetCookie(w, &http.Cookie{
			Name: sessionCookie, Value: s.auth.token(), Path: "/", MaxAge: int(sessionTTL.Seconds()),
			HttpOnly: true, Secure: isHTTPS(r), SameSite: http.SameSiteLaxMode,
		})
	}
	var changed []string
	for k := range req.Set {
		changed = append(changed, k)
	}
	changed = append(changed, req.Reset...)
	s.st.Logf("⚙️ Settings changed: %v", changed)
	writeJSON(w, s.settingsView())
}

// testLogin checks laundry credentials. Empty fields mean "the saved value".
func (s *Server) testLogin(w http.ResponseWriter, r *http.Request) {
	var req struct{ Email, Password string }
	json.NewDecoder(r.Body).Decode(&req)
	if req.Email == "" {
		req.Email = s.settings.value("LAUNDRY_EMAIL")
	}
	if req.Password == "" {
		req.Password = s.settings.value("LAUNDRY_PASSWORD")
	}
	if s.demo {
		writeJSON(w, map[string]any{"ok": true, "note": "demo mode: the fake site accepts anything"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := s.client.TestLogin(ctx, req.Email, req.Password); err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

// testNtfy sends a test message; URL/token in the body are used if given
// (so the user can test before saving), else the saved ones.
func (s *Server) testNtfy(w http.ResponseWriter, r *http.Request) {
	var req struct{ URL, Token string }
	json.NewDecoder(r.Body).Decode(&req)
	n := s.notify
	if req.URL != "" {
		sp, _ := specFor("NTFY_URL")
		u, err := sp.validate(req.URL)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		n = NewNotifier()
		tok := req.Token
		if tok == "" {
			tok = s.settings.value("NTFY_TOKEN")
		}
		n.Configure(u, tok)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := n.SendNow(ctx, "Laundry bot", "Test notification. If you can read this on your phone, notifications work.", "default", "bell"); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			err = errors.New("ntfy didn't answer in time")
		}
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}
