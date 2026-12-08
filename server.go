package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const sessionLifetime = 12 * time.Hour

type userContextKey struct{}
type session struct {
	CSRF, UserID string
	AuthVersion  int
	Expires      time.Time
}
type loginWindow struct {
	Count int
	Start time.Time
}
type Event struct {
	Time     time.Time `json:"time"`
	DeviceID string    `json:"device_id"`
	Name     string    `json:"name"`
	Result   string    `json:"result"`
}
type DeviceStatus struct {
	Device
	Status    string    `json:"status"`
	CheckedAt time.Time `json:"checked_at"`
}
type probeCache struct {
	Key, Status string
	CheckedAt   time.Time
}
type app struct {
	cfg        Config
	db         *store
	secure     bool
	assets     fs.FS
	send       func(context.Context, Device) error
	probe      func(context.Context, Device) string
	mu         sync.Mutex
	sessions   map[string]session
	logins     map[string]loginWindow
	lastWake   map[string]time.Time
	busy       map[string]bool
	statusMu   sync.Mutex
	statuses   map[string]probeCache
	probeSlots chan struct{}
	authSlots  chan struct{}
	dummyHash  string
}

func newApp(cfg Config, db *store, secure bool, assets fs.FS) *app {
	hash, _ := hashPassword("timing-placeholder")
	return &app{cfg: cfg, db: db, secure: secure, assets: assets, send: sendWake, probe: probeDevice,
		sessions: map[string]session{}, logins: map[string]loginWindow{}, lastWake: map[string]time.Time{}, busy: map[string]bool{}, statuses: map[string]probeCache{}, probeSlots: make(chan struct{}, 8), authSlots: make(chan struct{}, 2), dummyHash: hash}
}
func (a *app) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := a.db.db.PingContext(r.Context()); err != nil {
			apiError(w, 503, "数据库暂不可用")
			return
		}
		writeJSON(w, 200, map[string]string{"status": "ok", "version": version})
	})
	mux.HandleFunc("GET /api/session", a.sessionInfo)
	mux.HandleFunc("POST /api/login", a.login)
	mux.HandleFunc("POST /api/register", a.register)
	mux.HandleFunc("POST /api/setup", a.setup)
	mux.HandleFunc("POST /api/logout", a.authorize(a.logout))
	mux.HandleFunc("POST /api/account/password", a.authorize(a.changePassword))
	mux.HandleFunc("GET /api/devices", a.authorize(a.devices))
	mux.HandleFunc("POST /api/devices", a.authorize(a.createDevice))
	mux.HandleFunc("PUT /api/devices/{id}", a.authorize(a.updateDevice))
	mux.HandleFunc("DELETE /api/devices/{id}", a.authorize(a.deleteDevice))
	mux.HandleFunc("POST /api/devices/{id}/wake", a.authorize(a.wake))
	mux.HandleFunc("GET /api/events", a.authorize(a.history))
	mux.HandleFunc("GET /api/admin/users", a.admin(a.users))
	mux.HandleFunc("POST /api/admin/users", a.admin(a.createUser))
	mux.HandleFunc("PATCH /api/admin/users/{id}", a.admin(a.updateUser))
	mux.HandleFunc("DELETE /api/admin/users/{id}", a.admin(a.deleteUser))
	for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
		mux.HandleFunc(method+" /api/", func(w http.ResponseWriter, r *http.Request) { apiError(w, 404, "接口不存在") })
	}
	files := http.FileServer(http.FS(a.assets))
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" && r.URL.Path != "/app.js" && r.URL.Path != "/style.css" {
			http.NotFound(w, r)
			return
		}
		files.ServeHTTP(w, r)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		if r.Method != "GET" && r.Method != "HEAD" && !sameOrigin(r) {
			apiError(w, 403, "不允许跨站请求")
			return
		}
		mux.ServeHTTP(w, r)
	})
}
func sameOrigin(r *http.Request) bool {
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host == r.Host && u.User == nil && u.Path == "" && u.RawQuery == "" && u.Fragment == ""
}
func randomToken() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}
func (a *app) getSession(r *http.Request) (session, User, bool) {
	cookie, err := r.Cookie("wol_session")
	if err != nil {
		return session{}, User{}, false
	}
	a.mu.Lock()
	s, ok := a.sessions[cookie.Value]
	a.mu.Unlock()
	if ok && time.Now().Before(s.Expires) {
		u, err := a.db.user(s.UserID)
		if err == nil && !u.Disabled && u.AuthVersion == s.AuthVersion {
			return s, u, true
		}
	}
	a.mu.Lock()
	delete(a.sessions, cookie.Value)
	a.mu.Unlock()
	return session{}, User{}, false
}
func (a *app) sessionInfo(w http.ResponseWriter, r *http.Request) {
	count, err := a.db.userCount()
	if err != nil {
		a.storeError(w, err)
		return
	}
	s, u, ok := a.getSession(r)
	data := map[string]any{"authenticated": ok, "title": a.cfg.Title, "setup_required": count == 0, "registration_enabled": count > 0 && a.cfg.registrationOpen()}
	if ok {
		data["csrf"] = s.CSRF
		data["user"] = u
		data["username"] = u.Username
		data["allowed_networks"] = a.cfg.AllowedNetworks
	}
	writeJSON(w, 200, data)
}
func (a *app) authorize(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s, u, ok := a.getSession(r)
		if !ok {
			apiError(w, 401, "请先登录")
			return
		}
		if r.Method != "GET" && subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(s.CSRF)) != 1 {
			apiError(w, 403, "会话校验失败，请刷新页面")
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), userContextKey{}, u)))
	}
}
func (a *app) admin(next http.HandlerFunc) http.HandlerFunc {
	return a.authorize(func(w http.ResponseWriter, r *http.Request) {
		if currentUser(r).Role != "admin" {
			apiError(w, 403, "需要管理员权限")
			return
		}
		next(w, r)
	})
}
func currentUser(r *http.Request) User { return r.Context().Value(userContextKey{}).(User) }
func (a *app) authAttempt(w http.ResponseWriter, r *http.Request, kind string) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	key := kind + ":" + host
	now := time.Now()
	a.mu.Lock()
	for k, v := range a.logins {
		if now.Sub(v.Start) >= time.Minute {
			delete(a.logins, k)
		}
	}
	v := a.logins[key]
	if v.Count >= 8 || len(a.logins) >= 4096 {
		a.mu.Unlock()
		w.Header().Set("Retry-After", "60")
		apiError(w, 429, "尝试过于频繁，请一分钟后重试")
		return false
	}
	if v.Count == 0 {
		v.Start = now
	}
	v.Count++
	a.logins[key] = v
	a.mu.Unlock()
	select {
	case a.authSlots <- struct{}{}:
		return true
	default:
		apiError(w, 429, "认证繁忙，请稍后重试")
		return false
	}
}
func decodeBody(w http.ResponseWriter, r *http.Request, dest any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dest); err != nil {
		apiError(w, 400, "请求内容格式错误")
		return false
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		apiError(w, 400, "请求内容格式错误")
		return false
	}
	return true
}

type credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (a *app) login(w http.ResponseWriter, r *http.Request) {
	if !a.authAttempt(w, r, "login") {
		return
	}
	defer func() { <-a.authSlots }()
	var body credentials
	if !decodeBody(w, r, &body) {
		return
	}
	u, err := a.db.userByName(body.Username)
	hash := a.dummyHash
	if err == nil {
		hash = u.PasswordHash
	}
	valid := verifyPassword(hash, body.Password)
	if err != nil || !valid || u.Disabled {
		apiError(w, 401, "用户名或密码错误，或账号已停用")
		return
	}
	a.issueSession(w, r, u, 200)
}
func (a *app) issueSession(w http.ResponseWriter, r *http.Request, u User, code int) {
	token, err := randomToken()
	if err != nil {
		a.storeError(w, err)
		return
	}
	csrf, err := randomToken()
	if err != nil {
		a.storeError(w, err)
		return
	}
	now := time.Now()
	s := session{CSRF: csrf, UserID: u.ID, AuthVersion: u.AuthVersion, Expires: now.Add(sessionLifetime)}
	a.mu.Lock()
	for k, v := range a.sessions {
		if !now.Before(v.Expires) {
			delete(a.sessions, k)
		}
	}
	if old, err := r.Cookie("wol_session"); err == nil {
		delete(a.sessions, old.Value)
	}
	// 每个账号独立限制会话数量，避免挤掉其他用户的会话。
	var oldestKey string
	var oldest time.Time
	count := 0
	for k, v := range a.sessions {
		if v.UserID == u.ID {
			count++
			if oldest.IsZero() || v.Expires.Before(oldest) {
				oldestKey, oldest = k, v.Expires
			}
		}
	}
	if count >= 16 {
		delete(a.sessions, oldestKey)
	}
	a.sessions[token] = s
	a.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: "wol_session", Value: token, Path: "/", HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteStrictMode, MaxAge: int(sessionLifetime.Seconds()), Expires: s.Expires})
	writeJSON(w, code, map[string]any{"csrf": csrf, "user": u, "username": u.Username, "allowed_networks": a.cfg.AllowedNetworks})
}
func (a *app) register(w http.ResponseWriter, r *http.Request) {
	if !a.cfg.registrationOpen() {
		apiError(w, 403, "平台暂未开放注册")
		return
	}
	count, err := a.db.userCount()
	if err != nil {
		a.storeError(w, err)
		return
	}
	if count == 0 {
		apiError(w, 409, "请先初始化管理员")
		return
	}
	if !a.authAttempt(w, r, "register") {
		return
	}
	defer func() { <-a.authSlots }()
	var body credentials
	if !decodeBody(w, r, &body) {
		return
	}
	u, err := a.db.createUser(body.Username, body.Password, "user")
	if err != nil {
		a.storeError(w, err)
		return
	}
	a.issueSession(w, r, u, 201)
}
func (a *app) setup(w http.ResponseWriter, r *http.Request) {
	count, err := a.db.userCount()
	if err != nil {
		a.storeError(w, err)
		return
	}
	if count != 0 {
		apiError(w, 409, "平台已初始化")
		return
	}
	if !a.authAttempt(w, r, "setup") {
		return
	}
	defer func() { <-a.authSlots }()
	var body credentials
	if !decodeBody(w, r, &body) {
		return
	}
	u, err := a.db.initialAdmin(body.Username, body.Password, a.cfg.Devices)
	if err != nil {
		a.storeError(w, err)
		return
	}
	a.issueSession(w, r, u, 201)
}
func (a *app) logout(w http.ResponseWriter, r *http.Request) {
	cookie, _ := r.Cookie("wol_session")
	a.mu.Lock()
	delete(a.sessions, cookie.Value)
	a.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: "wol_session", Path: "/", HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	writeJSON(w, 200, map[string]bool{"ok": true})
}
func (a *app) changePassword(w http.ResponseWriter, r *http.Request) {
	if !a.authAttempt(w, r, "password") {
		return
	}
	defer func() { <-a.authSlots }()
	var body struct {
		Current  string `json:"current_password"`
		Password string `json:"password"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if err := a.db.changePassword(currentUser(r).ID, body.Current, body.Password); err != nil {
		a.storeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"reauthenticate": true})
}
func (a *app) owner(r *http.Request) (string, error) {
	u := currentUser(r)
	owner := r.URL.Query().Get("owner")
	if owner == "" || owner == u.ID {
		return u.ID, nil
	}
	if u.Role != "admin" {
		return "", errors.New("permission")
	}
	if _, err := a.db.user(owner); err != nil {
		return "", err
	}
	return owner, nil
}
func (a *app) requestedOwner(w http.ResponseWriter, r *http.Request) (string, bool) {
	owner, err := a.owner(r)
	if err != nil {
		if err.Error() == "permission" {
			apiError(w, 403, "不能访问其他账号的数据")
		} else {
			a.storeError(w, err)
		}
		return "", false
	}
	return owner, true
}
func (a *app) devices(w http.ResponseWriter, r *http.Request) {
	owner, ok := a.requestedOwner(w, r)
	if !ok {
		return
	}
	devices, err := a.db.devices(owner)
	if err != nil {
		a.storeError(w, err)
		return
	}
	result := make([]DeviceStatus, len(devices))
	var wg sync.WaitGroup
	for i, d := range devices {
		wg.Add(1)
		go func(i int, d Device) {
			defer wg.Done()
			status, when := a.deviceStatus(r.Context(), d)
			result[i] = DeviceStatus{Device: d, Status: status, CheckedAt: when}
		}(i, d)
	}
	wg.Wait()
	writeJSON(w, 200, map[string]any{"devices": result, "title": a.cfg.Title, "owner_id": owner})
}
func (a *app) deviceStatus(ctx context.Context, d Device) (string, time.Time) {
	if err := a.cfg.checkNetwork(d); err != nil {
		return "unknown", time.Now()
	}
	key := d.IP + "|" + strconv.Itoa(d.ProbePort)
	a.statusMu.Lock()
	cached, ok := a.statuses[d.ID]
	a.statusMu.Unlock()
	if ok && cached.Key == key && time.Since(cached.CheckedAt) < 2*time.Second {
		return cached.Status, cached.CheckedAt
	}
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	select {
	case a.probeSlots <- struct{}{}:
		defer func() { <-a.probeSlots }()
	case <-ctx.Done():
		return "unknown", time.Now()
	}
	status := a.probe(ctx, d)
	now := time.Now()
	a.statusMu.Lock()
	a.statuses[d.ID] = probeCache{key, status, now}
	a.statusMu.Unlock()
	return status, now
}

type deviceInput struct {
	Name      string `json:"name"`
	MAC       string `json:"mac"`
	Broadcast string `json:"broadcast"`
	Port      int    `json:"port"`
	IP        string `json:"ip"`
	ProbePort int    `json:"probe_port"`
	SourceIP  string `json:"source_ip"`
}

func (a *app) deviceBody(w http.ResponseWriter, r *http.Request, d *Device) bool {
	var body deviceInput
	if !decodeBody(w, r, &body) {
		return false
	}
	d.Name = strings.TrimSpace(body.Name)
	d.MAC = body.MAC
	d.Broadcast = body.Broadcast
	d.Port = body.Port
	d.IP = body.IP
	d.ProbePort = body.ProbePort
	d.SourceIP = body.SourceIP
	if err := a.cfg.validateDevice(d); err != nil {
		apiError(w, 400, err.Error())
		return false
	}
	return true
}
func (a *app) createDevice(w http.ResponseWriter, r *http.Request) {
	owner, ok := a.requestedOwner(w, r)
	if !ok {
		return
	}
	id, err := randomToken()
	if err != nil {
		a.storeError(w, err)
		return
	}
	d := Device{ID: id, OwnerID: owner}
	if !a.deviceBody(w, r, &d) {
		return
	}
	if err := a.db.saveDevice(d, true); err != nil {
		a.storeError(w, err)
		return
	}
	writeJSON(w, 201, map[string]any{"device": d})
}
func (a *app) updateDevice(w http.ResponseWriter, r *http.Request) {
	d, err := a.db.device(r.PathValue("id"), currentUser(r))
	if err != nil {
		a.storeError(w, err)
		return
	}
	if !a.deviceBody(w, r, &d) {
		return
	}
	if err := a.db.saveDevice(d, false); err != nil {
		a.storeError(w, err)
		return
	}
	a.statusMu.Lock()
	delete(a.statuses, d.ID)
	a.statusMu.Unlock()
	writeJSON(w, 200, map[string]any{"device": d})
}
func (a *app) deleteDevice(w http.ResponseWriter, r *http.Request) {
	d, err := a.db.device(r.PathValue("id"), currentUser(r))
	if err != nil {
		a.storeError(w, err)
		return
	}
	if err := a.db.deleteDevice(d.ID, d.OwnerID); err != nil {
		a.storeError(w, err)
		return
	}
	a.statusMu.Lock()
	delete(a.statuses, d.ID)
	a.statusMu.Unlock()
	writeJSON(w, 200, map[string]bool{"ok": true})
}
func (a *app) wake(w http.ResponseWriter, r *http.Request) {
	d, err := a.db.device(r.PathValue("id"), currentUser(r))
	if err != nil {
		a.storeError(w, err)
		return
	}
	if err := a.cfg.checkNetwork(d); err != nil {
		apiError(w, 400, err.Error())
		return
	}
	a.mu.Lock()
	last := a.lastWake[d.ID]
	if d.LastWake != nil && d.LastWake.After(last) {
		last = *d.LastWake
	}
	if a.busy[d.ID] || time.Since(last) < 5*time.Second {
		a.mu.Unlock()
		w.Header().Set("Retry-After", "5")
		apiError(w, 429, "唤醒包刚刚发出，请稍后再试")
		return
	}
	a.busy[d.ID] = true
	a.mu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	err = a.send(ctx, d)
	now := time.Now()
	result := "sent"
	if err != nil {
		result = "failed"
	}
	recordErr := a.db.recordWake(d, result, now)
	a.mu.Lock()
	delete(a.busy, d.ID)
	if err == nil {
		a.lastWake[d.ID] = now
	}
	a.mu.Unlock()
	if recordErr != nil {
		slog.Error("保存唤醒记录失败", "error", recordErr)
	}
	if err != nil {
		slog.Error("发送唤醒包失败", "device", d.ID, "error", err)
		apiError(w, 502, "唤醒包发送失败，请检查服务日志和网络接口")
		return
	}
	slog.Info("唤醒包已发送", "device", d.ID, "user", currentUser(r).Username, "broadcast", d.Broadcast, "packets", 3)
	writeJSON(w, 202, map[string]any{"status": "sent", "sent_at": now, "packets": 3, "recorded": recordErr == nil})
}
func (a *app) history(w http.ResponseWriter, r *http.Request) {
	owner, ok := a.requestedOwner(w, r)
	if !ok {
		return
	}
	events, err := a.db.events(owner)
	if err != nil {
		a.storeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"events": events})
}
func (a *app) users(w http.ResponseWriter, r *http.Request) {
	users, err := a.db.users()
	if err != nil {
		a.storeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"users": users})
}
func (a *app) createUser(w http.ResponseWriter, r *http.Request) {
	if !a.authAttempt(w, r, "admin-create") {
		return
	}
	defer func() { <-a.authSlots }()
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Role     string `json:"role"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if body.Role == "" {
		body.Role = "user"
	}
	u, err := a.db.createUser(body.Username, body.Password, body.Role)
	if err != nil {
		a.storeError(w, err)
		return
	}
	writeJSON(w, 201, map[string]any{"user": u})
}
func (a *app) updateUser(w http.ResponseWriter, r *http.Request) {
	if !a.authAttempt(w, r, "admin-update") {
		return
	}
	defer func() { <-a.authSlots }()
	var body userUpdate
	if !decodeBody(w, r, &body) {
		return
	}
	if body.Username == nil && body.Password == nil && body.Role == nil && body.Disabled == nil {
		apiError(w, 400, "没有需要修改的内容")
		return
	}
	u, err := a.db.updateUser(currentUser(r).ID, r.PathValue("id"), body)
	if err != nil {
		a.storeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"user": u})
}
func (a *app) deleteUser(w http.ResponseWriter, r *http.Request) {
	if err := a.db.deleteUser(currentUser(r).ID, r.PathValue("id")); err != nil {
		a.storeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
func (a *app) storeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errNotFound):
		apiError(w, 404, "记录不存在")
	case errors.Is(err, errConflict):
		apiError(w, 409, err.Error())
	case errors.Is(err, errLastAdmin), errors.Is(err, errSelfDelete):
		apiError(w, 400, err.Error())
	default:
		var databaseError interface{ Code() int }
		if errors.As(err, &databaseError) {
			slog.Error("数据库操作失败", "error", err)
			apiError(w, 500, "数据库操作失败，请查看日志")
		} else {
			apiError(w, 400, err.Error())
		}
	}
}
func writeJSON(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		slog.Debug("响应已断开", "error", err)
	}
}
func apiError(w http.ResponseWriter, code int, message string) {
	writeJSON(w, code, map[string]string{"error": message})
}
