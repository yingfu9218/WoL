package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testApp(t *testing.T) *app {
	t.Helper()
	cfg, err := loadConfig("")
	if err != nil {
		t.Fatal(err)
	}
	web, _ := fs.Sub(assets, "web")
	cfg.Devices = []Device{{ID: "yingfu-pc", Name: "测试电脑", MAC: "00:E0:70:B7:28:7A", Broadcast: "192.168.7.255", Port: 9, IP: "192.168.4.66", ProbePort: 22}}
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	db, err := openStore(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.db.Close() })
	if _, err := db.initialAdmin("admin", "test-password-long", cfg.Devices); err != nil {
		t.Fatal(err)
	}
	a := newApp(cfg, db, false, web)
	a.probe = func(context.Context, Device) string { return "unreachable" }
	a.send = func(context.Context, Device) error { return nil }
	return a
}

func request(a *app, method, path, body string, cookie *http.Cookie, csrf string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://wol.test"+path, strings.NewReader(body))
	if cookie != nil {
		r.AddCookie(cookie)
	}
	if csrf != "" {
		r.Header.Set("X-CSRF-Token", csrf)
	}
	w := httptest.NewRecorder()
	a.handler().ServeHTTP(w, r)
	return w
}

func signIn(t *testing.T, a *app) (*http.Cookie, string) {
	t.Helper()
	w := request(a, "POST", "/api/login", `{"username":"admin","password":"test-password-long"}`, nil, "")
	if w.Code != 200 {
		t.Fatalf("login: %d %s", w.Code, w.Body.String())
	}
	var data struct{ CSRF string }
	json.Unmarshal(w.Body.Bytes(), &data)
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode || len(data.CSRF) != 32 {
		t.Fatal("incorrect session protections")
	}
	return cookies[0], data.CSRF
}

func TestAuthenticationAndWakeFlow(t *testing.T) {
	a := testApp(t)
	var sends atomic.Int32
	a.send = func(context.Context, Device) error { sends.Add(1); return nil }
	for _, path := range []string{"/api/devices", "/api/events"} {
		if w := request(a, "GET", path, "", nil, ""); w.Code != 401 {
			t.Fatalf("unprotected %s", path)
		}
	}
	if w := request(a, "POST", "/api/devices/yingfu-pc/wake", "", nil, ""); w.Code != 401 {
		t.Fatal("unauthenticated wake allowed")
	}
	cookie, csrf := signIn(t, a)
	if w := request(a, "POST", "/api/devices/yingfu-pc/wake", "", cookie, "wrong"); w.Code != 403 {
		t.Fatal("invalid CSRF accepted")
	}
	if sends.Load() != 0 {
		t.Fatal("rejected request sent a packet")
	}
	if w := request(a, "POST", "/api/devices/missing/wake", "", cookie, csrf); w.Code != 404 {
		t.Fatal("unknown device accepted")
	}
	if w := request(a, "POST", "/api/devices/yingfu-pc/wake", "", cookie, csrf); w.Code != 202 {
		t.Fatalf("wake: %s", w.Body.String())
	}
	if w := request(a, "POST", "/api/devices/yingfu-pc/wake", "", cookie, csrf); w.Code != 429 || sends.Load() != 1 {
		t.Fatal("duplicate wake was not throttled")
	}
	w := request(a, "GET", "/api/devices", "", cookie, "")
	var devices struct{ Devices []DeviceStatus }
	if err := json.Unmarshal(w.Body.Bytes(), &devices); err != nil || len(devices.Devices) != 1 || devices.Devices[0].LastWake == nil || devices.Devices[0].Status != "unreachable" {
		t.Fatalf("incorrect status: %s", w.Body.String())
	}
	w = request(a, "GET", "/api/events", "", cookie, "")
	var events struct{ Events []Event }
	json.Unmarshal(w.Body.Bytes(), &events)
	if len(events.Events) != 1 || events.Events[0].Result != "sent" {
		t.Fatalf("incorrect history: %s", w.Body.String())
	}
	if w := request(a, "POST", "/api/logout", "", cookie, csrf); w.Code != 200 {
		t.Fatal("logout failed")
	}
	if w := request(a, "GET", "/api/devices", "", cookie, ""); w.Code != 401 {
		t.Fatal("logged-out session still works")
	}
}

func TestFailedSendAndConcurrentWake(t *testing.T) {
	a := testApp(t)
	cookie, csrf := signIn(t, a)
	a.send = func(context.Context, Device) error { return errors.New("network unavailable") }
	if w := request(a, "POST", "/api/devices/yingfu-pc/wake", "", cookie, csrf); w.Code != 502 {
		t.Fatal("failed send reported as successful")
	}
	u, _ := a.db.userByName("admin")
	events, _ := a.db.events(u.ID)
	if len(a.lastWake) != 0 || len(events) != 1 || events[0].Result != "failed" {
		t.Fatal("failed send recorded as successful")
	}
	entered, release := make(chan struct{}), make(chan struct{})
	a.send = func(context.Context, Device) error { close(entered); <-release; return nil }
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- request(a, "POST", "/api/devices/yingfu-pc/wake", "", cookie, csrf) }()
	<-entered
	w := request(a, "POST", "/api/devices/yingfu-pc/wake", "", cookie, csrf)
	close(release)
	first := <-done
	if w.Code != 429 || first.Code != 202 {
		t.Fatal("concurrent send protection failed")
	}
}

func TestLoginProtectionAndExpiry(t *testing.T) {
	a := testApp(t)
	for range 8 {
		w := request(a, "POST", "/api/login", `{"username":"admin","password":"wrong"}`, nil, "")
		if w.Code != 401 {
			t.Fatalf("expected bad credentials: %d", w.Code)
		}
	}
	if w := request(a, "POST", "/api/login", `{}`, nil, ""); w.Code != 429 {
		t.Fatal("missing login rate limit")
	}
	a = testApp(t)
	a.secure = true
	cookie, csrf := signIn(t, a)
	if !cookie.Secure {
		t.Fatal("secure cookie missing")
	}
	s := a.sessions[cookie.Value]
	s.Expires = time.Now().Add(-time.Minute)
	a.sessions[cookie.Value] = s
	if w := request(a, "POST", "/api/devices/yingfu-pc/wake", "", cookie, csrf); w.Code != 401 {
		t.Fatal("expired session allowed")
	}
}

func TestOriginAndEmbeddedAssets(t *testing.T) {
	a := testApp(t)
	cookie, csrf := signIn(t, a)
	r := httptest.NewRequest("POST", "http://wol.test/api/devices/yingfu-pc/wake", nil)
	r.AddCookie(cookie)
	r.Header.Set("X-CSRF-Token", csrf)
	r.Header.Set("Origin", "http://evil.test")
	w := httptest.NewRecorder()
	a.handler().ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("cross-origin wake allowed")
	}
	for _, path := range []string{"/", "/app.js", "/style.css", "/healthz"} {
		w := request(a, "GET", path, "", nil, "")
		if w.Code != 200 || w.Body.Len() == 0 || w.Header().Get("Content-Security-Policy") == "" {
			t.Fatalf("missing embedded resource or security headers: %s", path)
		}
	}
	for _, path := range []string{"/config.example.json", "/go.mod", "/web/", "/api/missing"} {
		if w := request(a, "GET", path, "", nil, ""); w.Code != 404 {
			t.Fatalf("unexpected exposed path %s: %d", path, w.Code)
		}
	}
}

func TestConfigValidation(t *testing.T) {
	cases := []struct{ name, value string }{
		{"bad_mac", `{"devices":[{"id":"pc","name":"PC","mac":"invalid","broadcast":"192.168.7.255"}]}`},
		{"multicast_mac", `{"devices":[{"id":"pc","name":"PC","mac":"FF:FF:FF:FF:FF:FF","broadcast":"192.168.7.255"}]}`},
		{"hostname", `{"devices":[{"id":"pc","name":"PC","mac":"00:e0:70:b7:28:7a","broadcast":"example.org"}]}`},
		{"unknown_field", `{"devices":[],"password":"secret"}`},
		{"trailing_json", `{} {}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(tc.value), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := loadConfig(path); err == nil {
				t.Fatal("invalid config accepted")
			}
		})
	}
	cfg, err := loadConfig("")
	if err != nil || len(cfg.Devices) != 0 {
		t.Fatalf("invalid defaults: %v", err)
	}
	d := Device{ID: "duplicate", Name: "PC", MAC: "00:E0:70:B7:28:7A", Broadcast: "192.168.7.255"}
	cfg.Devices = []Device{d, d}
	if err := cfg.validate(); err == nil {
		t.Fatal("duplicate device ID accepted")
	}
}
