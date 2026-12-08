package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSetupAndClosedRegistration(t *testing.T) {
	cfg, err := loadConfig("")
	if err != nil {
		t.Fatal(err)
	}
	s, err := openStore(filepath.Join(t.TempDir(), "setup.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	web, _ := fs.Sub(assets, "web")
	a := newApp(cfg, s, false, web)
	if w := request(a, "GET", "/api/session", "", nil, ""); !strings.Contains(w.Body.String(), `"setup_required":true`) {
		t.Fatal("empty platform did not offer setup")
	}
	if w := request(a, "POST", "/api/register", `{"username":"early","password":"x"}`, nil, ""); w.Code != 409 {
		t.Fatal("registration preceded administrator setup")
	}
	admin, csrf, user := authAs(t, a, "/api/setup", "owner", "x")
	if user.Role != "admin" {
		t.Fatal("setup did not create administrator")
	}
	if w := request(a, "POST", "/api/setup", `{"username":"intruder","password":"x"}`, nil, ""); w.Code != 409 {
		t.Fatal("setup could overwrite initialized platform")
	}
	closed := false
	a.cfg.RegistrationEnabled = &closed
	if w := request(a, "POST", "/api/register", `{"username":"closed","password":"x"}`, nil, ""); w.Code != 403 {
		t.Fatal("closed registration accepted user")
	}
	if w := request(a, "POST", "/api/admin/users", `{"username":"managed","password":"x"}`, admin, csrf); w.Code != 201 {
		t.Fatal("closed registration blocked administrator creation")
	}
}

func TestAccountDeletionCascadeAndConcurrentAdminProtection(t *testing.T) {
	a := testApp(t)
	admin, _ := a.db.userByName("admin")
	other, err := a.db.createUser("other", "x", "admin")
	if err != nil {
		t.Fatal(err)
	}
	role := "user"
	results := make(chan error, 2)
	for _, u := range []User{admin, other} {
		go func(u User) { _, err := a.db.updateUser(u.ID, u.ID, userUpdate{Role: &role}); results <- err }(u)
	}
	first, second := <-results, <-results
	if !((first == nil && errors.Is(second, errLastAdmin)) || (second == nil && errors.Is(first, errLastAdmin))) {
		t.Fatalf("concurrent demotions lost final administrator: %v %v", first, second)
	}
	user, err := a.db.createUser("temporary", "x", "user")
	if err != nil {
		t.Fatal(err)
	}
	d := Device{ID: "cascade", Name: "temporary", OwnerID: user.ID}
	if err := a.db.saveDevice(d, true); err != nil {
		t.Fatal(err)
	}
	if err := a.db.recordWake(d, "sent", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := a.db.deleteUser(admin.ID, user.ID); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"devices", "events"} {
		var count int
		if err := a.db.db.QueryRow("SELECT count(*) FROM "+table+" WHERE owner_id=?", user.ID).Scan(&count); err != nil || count != 0 {
			t.Fatalf("account deletion left %s: %d %v", table, count, err)
		}
	}
}

func authAs(t *testing.T, a *app, path, name, password string) (*http.Cookie, string, User) {
	t.Helper()
	body, _ := json.Marshal(credentials{Username: name, Password: password})
	w := request(a, "POST", path, string(body), nil, "")
	if w.Code != 200 && w.Code != 201 {
		t.Fatalf("auth %s: %d %s", path, w.Code, w.Body.String())
	}
	var data struct {
		CSRF string `json:"csrf"`
		User User   `json:"user"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(w.Body.String(), "password_hash") {
		t.Fatal("password hash leaked")
	}
	return w.Result().Cookies()[0], data.CSRF, data.User
}

func TestRegistrationAndDeviceIsolation(t *testing.T) {
	a := testApp(t)
	alice, ac, au := authAs(t, a, "/api/register", "Alice", "a")
	bob, bc, bu := authAs(t, a, "/api/register", "bob", "b")
	if au.Role != "user" || au.Username != "alice" || bu.ID == au.ID {
		t.Fatal("bad registration")
	}
	if w := request(a, "POST", "/api/register", `{"username":"alice","password":"x"}`, nil, ""); w.Code != 409 {
		t.Fatal("duplicate name accepted")
	}
	if w := request(a, "POST", "/api/register", `{"username":"evil","password":"x","role":"admin"}`, nil, ""); w.Code != 400 {
		t.Fatal("registration allowed role injection")
	}
	body := `{"name":"Alice PC","mac":"00:e0:70:b7:28:7a","broadcast":"192.168.7.255","ip":"192.168.4.66","probe_port":22}`
	w := request(a, "POST", "/api/devices", body, alice, ac)
	if w.Code != 201 {
		t.Fatalf("create device: %s", w.Body.String())
	}
	var data struct {
		Device Device `json:"device"`
	}
	json.Unmarshal(w.Body.Bytes(), &data)
	if data.Device.OwnerID != au.ID {
		t.Fatal("incorrect ownership")
	}
	for _, attempt := range []struct {
		method, path, body string
		code               int
	}{
		{"GET", "/api/devices?owner=" + au.ID, "", 403},
		{"GET", "/api/events?owner=" + au.ID, "", 403},
		{"POST", "/api/devices?owner=" + au.ID, body, 403},
		{"PUT", "/api/devices/" + data.Device.ID, body, 404},
		{"DELETE", "/api/devices/" + data.Device.ID, "", 404},
		{"POST", "/api/devices/" + data.Device.ID + "/wake", "", 404},
		{"GET", "/api/admin/users", "", 403},
	} {
		if got := request(a, attempt.method, attempt.path, attempt.body, bob, bc); got.Code != attempt.code {
			t.Fatalf("isolation %s %s: %d %s", attempt.method, attempt.path, got.Code, got.Body.String())
		}
	}
	w = request(a, "GET", "/api/devices", "", bob, "")
	if strings.Contains(w.Body.String(), "Alice PC") {
		t.Fatal("other user's device leaked")
	}
	if w := request(a, "POST", "/api/devices", `{"name":"bad","mac":"00:e0:70:b7:28:7a","broadcast":"127.0.0.1"}`, alice, ac); w.Code != 400 {
		t.Fatal("loopback target accepted outside allowed networks")
	}
	if w := request(a, "POST", "/api/devices", `{"name":"bad","mac":"00:e0:70:b7:28:7a","broadcast":"192.168.7.255","ip":"169.254.169.254"}`, alice, ac); w.Code != 400 {
		t.Fatal("metadata probe accepted")
	}
	if w := request(a, "POST", "/api/devices/"+data.Device.ID+"/wake", "", alice, ac); w.Code != 202 {
		t.Fatal("owner cannot wake")
	}
	if w := request(a, "GET", "/api/events", "", bob, ""); strings.Contains(w.Body.String(), "Alice PC") {
		t.Fatal("other user's events leaked")
	}
	admin, adminCSRF := signIn(t, a)
	if w := request(a, "GET", "/api/devices?owner="+au.ID, "", admin, ""); w.Code != 200 || !strings.Contains(w.Body.String(), "Alice PC") {
		t.Fatal("admin cannot inspect user's devices")
	}
	if w := request(a, "DELETE", "/api/devices/"+data.Device.ID, "", admin, adminCSRF); w.Code != 200 {
		t.Fatal("admin cannot delete device")
	}
	events, err := a.db.events(au.ID)
	if err != nil || len(events) != 1 || events[0].DeviceID != "" {
		t.Fatal("device deletion corrupted history")
	}
}

func TestAdminAccountsAndSessionRevocation(t *testing.T) {
	a := testApp(t)
	admin, csrf := signIn(t, a)
	_, _, target := authAs(t, a, "/api/register", "target", "p")
	userCookie, _, _ := authAs(t, a, "/api/login", "target", "p")
	url := "/api/admin/users/" + target.ID
	if w := request(a, "PATCH", url, `{"disabled":true}`, admin, csrf); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if w := request(a, "GET", "/api/devices", "", userCookie, ""); w.Code != 401 {
		t.Fatal("disabled user's session survived")
	}
	if w := request(a, "PATCH", url, `{"disabled":false,"password":"q"}`, admin, csrf); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if w := request(a, "POST", "/api/login", `{"username":"target","password":"p"}`, nil, ""); w.Code != 401 {
		t.Fatal("old password accepted")
	}
	userCookie, userCSRF, _ := authAs(t, a, "/api/login", "target", "q")
	if w := request(a, "POST", "/api/account/password", `{"current_password":"wrong","password":"r"}`, userCookie, userCSRF); w.Code != 400 {
		t.Fatal("password changed without current password")
	}
	if w := request(a, "POST", "/api/account/password", `{"current_password":"q","password":"r"}`, userCookie, userCSRF); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if w := request(a, "GET", "/api/devices", "", userCookie, ""); w.Code != 401 {
		t.Fatal("password change failed to revoke sessions")
	}
	_, _, _ = authAs(t, a, "/api/login", "target", "r")
	self, _ := a.db.userByName("admin")
	if w := request(a, "PATCH", "/api/admin/users/"+self.ID, `{"role":"user"}`, admin, csrf); w.Code != 400 {
		t.Fatal("last admin demoted")
	}
	if w := request(a, "DELETE", "/api/admin/users/"+self.ID, "", admin, csrf); w.Code != 400 {
		t.Fatal("self deletion accepted")
	}
	if w := request(a, "PATCH", url, `{"role":"admin"}`, admin, csrf); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if w := request(a, "DELETE", url, "", admin, csrf); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
}

func TestSQLitePersistenceAndBootstrap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "wolweb.db")
	s, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := s.initialAdmin("owner", "short", nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(admin.PasswordHash, "short") || !verifyPassword(admin.PasswordHash, "short") {
		t.Fatal("password not salted and hashed")
	}
	d := Device{ID: "pc", Name: "persist", MAC: "00:E0:70:B7:28:7A", Broadcast: "192.168.7.255", OwnerID: admin.ID}
	if err := s.saveDevice(d, true); err != nil {
		t.Fatal(err)
	}
	if err := s.recordWake(d, "sent", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.changePassword(admin.ID, "short", "new"); err != nil {
		t.Fatal(err)
	}
	s.db.Close()
	s, err = openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	u, err := s.userByName("OWNER")
	if err != nil || !verifyPassword(u.PasswordHash, "new") {
		t.Fatal("account not persisted")
	}
	devices, err := s.devices(u.ID)
	if err != nil || len(devices) != 1 || devices[0].LastWake == nil {
		t.Fatal("device or wake time not persisted")
	}
	events, err := s.events(u.ID)
	if err != nil || len(events) != 1 {
		t.Fatal("events not persisted")
	}
	if _, err := s.initialAdmin("other", "x", nil); !errors.Is(err, errConflict) {
		t.Fatal("reinitialization accepted")
	}
	if err := s.deleteDevice("pc", u.ID); err != nil {
		t.Fatal(err)
	}
	if ds, _ := s.devices(u.ID); len(ds) != 0 {
		t.Fatal("deleted device resurrected")
	}
}

func TestConcurrentDuplicateRegistration(t *testing.T) {
	a := testApp(t)
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); _, err := a.db.createUser("duplicate", "x", "user"); results <- err }()
	}
	wg.Wait()
	close(results)
	success, conflict := 0, 0
	for err := range results {
		if err == nil {
			success++
		} else if errors.Is(err, errConflict) {
			conflict++
		} else {
			t.Fatal(err)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatal("duplicate registration not atomic")
	}
}
