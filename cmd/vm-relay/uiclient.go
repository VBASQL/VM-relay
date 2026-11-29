package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"time"
)

// uiClient talks to the local UI as the tray companion. It logs in with
// UI_PASSWORD to get a session cookie, then drives the control endpoints. It only
// ever talks to the loopback UI address.
type uiClient struct {
	base     string
	password string
	http     *http.Client
}

// trayStatus mirrors the UI's /api/status JSON.
type trayStatus struct {
	Version     string         `json:"version"`
	Mailbox     string         `json:"mailbox"`
	SendEnabled bool           `json:"send_enabled"`
	Paused      bool           `json:"paused"`
	Counts      map[string]int `json:"counts"`
	LastSuccess string         `json:"last_success"`
	AlertCount  int            `json:"alert_count"`
	TopAlert    string         `json:"top_alert"`
}

func newUIClient(listen, password string) *uiClient {
	jar, _ := cookiejar.New(nil)
	host := listen
	// 0.0.0.0 means "all interfaces"; the tray still connects over loopback.
	if strings.HasPrefix(host, "0.0.0.0:") {
		host = "127.0.0.1:" + strings.TrimPrefix(host, "0.0.0.0:")
	}
	return &uiClient{
		base:     "http://" + host,
		password: password,
		http:     &http.Client{Timeout: 10 * time.Second, Jar: jar},
	}
}

func (c *uiClient) login(ctx context.Context) error {
	form := url.Values{"password": {c.password}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/login", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized {
		return fmt.Errorf("UI rejected the password")
	}
	return nil
}

// status fetches the current status, logging in first if needed.
func (c *uiClient) status(ctx context.Context) (trayStatus, error) {
	var st trayStatus
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/api/status", nil)
	resp, err := c.http.Do(req)
	if err != nil {
		return st, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.Request.URL.Path == "/login" || resp.StatusCode == http.StatusUnauthorized {
		if err := c.login(ctx); err != nil {
			return st, err
		}
		return c.status(ctx)
	}
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return st, fmt.Errorf("decode status: %w", err)
	}
	return st, nil
}

// action posts to a control endpoint, logging in first if the session lapsed.
func (c *uiClient) action(ctx context.Context, path string) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, nil)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.Request.URL.Path == "/login" {
		if err := c.login(ctx); err != nil {
			return err
		}
		req2, _ := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, nil)
		resp2, err := c.http.Do(req2)
		if err != nil {
			return err
		}
		_ = resp2.Body.Close()
	}
	return nil
}
