package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNotifier(t *testing.T) {
	var got *http.Request
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		b, _ := io.ReadAll(r.Body)
		body = string(b)
	}))
	defer srv.Close()

	n := NewNotifier()
	if n.Enabled() {
		t.Fatal("enabled without a topic")
	}
	n.Send("x", "y", "", "") // must be a no-op, not a panic
	n.Configure(srv.URL+"/laundry-test", "tk_secret")
	if err := n.SendNow(context.Background(), "Laundry booked", "Washer · Tue 8 Dec", "high", "white_check_mark"); err != nil {
		t.Fatal(err)
	}
	if got.Method != "POST" || got.URL.Path != "/laundry-test" || body != "Washer · Tue 8 Dec" {
		t.Errorf("request: %s %s %q", got.Method, got.URL.Path, body)
	}
	for h, want := range map[string]string{"Title": "Laundry booked", "Priority": "high", "Tags": "white_check_mark", "Authorization": "Bearer tk_secret"} {
		if got.Header.Get(h) != want {
			t.Errorf("%s = %q, want %q", h, got.Header.Get(h), want)
		}
	}
}
