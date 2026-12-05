package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Notifier sends push notifications through ntfy (https://ntfy.sh or a
// self-hosted server). With no topic URL configured it does nothing.
type Notifier struct {
	mu         sync.Mutex
	url, token string
	hc         *http.Client
}

func NewNotifier() *Notifier { return &Notifier{hc: &http.Client{Timeout: 10 * time.Second}} }

func (n *Notifier) Configure(url, token string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.url, n.token = url, token
}

func (n *Notifier) Enabled() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.url != ""
}

// Send fires a notification in the background; failures are only logged.
func (n *Notifier) Send(title, msg, priority, tags string) {
	if n == nil || !n.Enabled() {
		return
	}
	go func() {
		if err := n.SendNow(context.Background(), title, msg, priority, tags); err != nil {
			log.Printf("ntfy: %v", err)
		}
	}()
}

// SendNow sends and waits, for the "send a test" button.
func (n *Notifier) SendNow(ctx context.Context, title, msg, priority, tags string) error {
	n.mu.Lock()
	url, token := n.url, n.token
	n.mu.Unlock()
	if url == "" {
		return fmt.Errorf("no ntfy topic set")
	}
	req, err := http.NewRequestWithContext(ctx, "POST", url, strings.NewReader(msg))
	if err != nil {
		return err
	}
	req.Header.Set("Title", title)
	if priority != "" {
		req.Header.Set("Priority", priority)
	}
	if tags != "" {
		req.Header.Set("Tags", tags)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := n.hc.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("ntfy answered HTTP %d", resp.StatusCode)
	}
	return nil
}
