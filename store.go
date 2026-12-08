package main

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

var (
	errConflict   = errors.New("用户名已存在或数据已被修改")
	errNotFound   = errors.New("记录不存在")
	errLastAdmin  = errors.New("必须保留至少一个启用的管理员")
	errSelfDelete = errors.New("不能停用或删除当前登录账号")
)

type User struct {
	ID           string `json:"id"`
	Username     string `json:"username"`
	Role         string `json:"role"`
	Disabled     bool   `json:"disabled"`
	CreatedAt    string `json:"created_at"`
	DeviceCount  int    `json:"device_count"`
	PasswordHash string `json:"-"`
	AuthVersion  int    `json:"-"`
}

type store struct{ db *sql.DB }

func openStore(path string) (*store, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(abs, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	file.Close()
	if err := os.Chmod(abs, 0600); err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: abs}
	q := url.Values{}
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "busy_timeout(5000)")
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	fail := func(err error) (*store, error) { db.Close(); return nil, err }
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return fail(err)
	}
	if version > 1 {
		return fail(fmt.Errorf("数据库版本过新，拒绝降级打开"))
	}
	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		return fail(err)
	}
	tx, err := db.Begin()
	if err != nil {
		return fail(err)
	}
	defer tx.Rollback()
	_, err = tx.Exec(`
CREATE TABLE IF NOT EXISTS users (
 id TEXT PRIMARY KEY, username TEXT NOT NULL COLLATE NOCASE UNIQUE,
 password_hash TEXT NOT NULL, role TEXT NOT NULL CHECK(role IN ('admin','user')),
 disabled INTEGER NOT NULL DEFAULT 0, auth_version INTEGER NOT NULL DEFAULT 1,
 created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS devices (
 id TEXT PRIMARY KEY, owner_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 data TEXT NOT NULL, last_wake TEXT
);
CREATE INDEX IF NOT EXISTS devices_owner ON devices(owner_id);
CREATE TABLE IF NOT EXISTS events (
 id INTEGER PRIMARY KEY AUTOINCREMENT, owner_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 device_id TEXT REFERENCES devices(id) ON DELETE SET NULL,
 name TEXT NOT NULL, result TEXT NOT NULL, created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS events_owner ON events(owner_id,id);
PRAGMA user_version=1;
`)
	if err != nil {
		return fail(err)
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	return &store{db: db}, nil
}

func validateCredentials(username, password string) (string, error) {
	username = strings.ToLower(strings.TrimSpace(username))
	if !regexp.MustCompile(`^[a-z0-9_.-]{1,32}$`).MatchString(username) {
		return "", fmt.Errorf("用户名需为 1–32 位字母、数字、点、下划线或短横线")
	}
	if len(password) == 0 || len(password) > 1024 {
		return "", fmt.Errorf("密码不能为空，且不能超过 1024 字节")
	}
	return username, nil
}

func hashPassword(password string) (string, error) {
	if len(password) == 0 || len(password) > 1024 {
		return "", fmt.Errorf("密码不能为空，且不能超过 1024 字节")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, 210000, 32)
	if err != nil {
		return "", err
	}
	return "pbkdf2-sha256$210000$" + hex.EncodeToString(salt) + "$" + hex.EncodeToString(key), nil
}

func verifyPassword(encoded, password string) bool {
	if len(password) > 1024 {
		return false
	}
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return false
	}
	iterations, err := strconv.Atoi(parts[1])
	if err != nil || iterations < 10000 || iterations > 1000000 {
		return false
	}
	salt, err := hex.DecodeString(parts[2])
	if err != nil || len(salt) != 16 {
		return false
	}
	want, err := hex.DecodeString(parts[3])
	if err != nil || len(want) != 32 {
		return false
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, iterations, 32)
	return err == nil && subtle.ConstantTimeCompare(key, want) == 1
}

func dbError(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return errNotFound
	}
	if err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return errConflict
	}
	return err
}

func (s *store) userCount() (int, error) {
	var n int
	err := s.db.QueryRow("SELECT count(*) FROM users").Scan(&n)
	return n, err
}

const userColumns = `id,username,role,disabled,created_at,password_hash,auth_version`

func scanUser(row interface{ Scan(...any) error }) (User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Username, &u.Role, &u.Disabled, &u.CreatedAt, &u.PasswordHash, &u.AuthVersion)
	return u, dbError(err)
}

func (s *store) user(id string) (User, error) {
	return scanUser(s.db.QueryRow("SELECT "+userColumns+" FROM users WHERE id=?", id))
}
func (s *store) userByName(name string) (User, error) {
	return scanUser(s.db.QueryRow("SELECT "+userColumns+" FROM users WHERE username=?", strings.ToLower(strings.TrimSpace(name))))
}

// 首次初始化与旧设备导入同一事务执行，重启不会覆盖网页中修改的数据。
func (s *store) initialAdmin(username, password string, devices []Device) (User, error) {
	username, err := validateCredentials(username, password)
	if err != nil {
		return User{}, err
	}
	hash, err := hashPassword(password)
	if err != nil {
		return User{}, err
	}
	id, err := randomToken()
	if err != nil {
		return User{}, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback()
	var count int
	if err = tx.QueryRow("SELECT count(*) FROM users").Scan(&count); err != nil {
		return User{}, err
	}
	if count != 0 {
		return User{}, errConflict
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = tx.Exec("INSERT INTO users(id,username,password_hash,role,created_at) VALUES(?,?,?,'admin',?)", id, username, hash, now)
	if err != nil {
		return User{}, dbError(err)
	}
	for _, d := range devices {
		d.OwnerID = id
		d.LastWake = nil
		data, err := json.Marshal(d)
		if err != nil {
			return User{}, err
		}
		if _, err = tx.Exec("INSERT INTO devices(id,owner_id,data) VALUES(?,?,?)", d.ID, id, string(data)); err != nil {
			return User{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return User{}, err
	}
	return s.user(id)
}

func (s *store) createUser(username, password, role string) (User, error) {
	username, err := validateCredentials(username, password)
	if err != nil {
		return User{}, err
	}
	if role != "user" && role != "admin" {
		return User{}, fmt.Errorf("无效角色")
	}
	hash, err := hashPassword(password)
	if err != nil {
		return User{}, err
	}
	id, err := randomToken()
	if err != nil {
		return User{}, err
	}
	_, err = s.db.Exec("INSERT INTO users(id,username,password_hash,role,created_at) VALUES(?,?,?,?,?)", id, username, hash, role, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return User{}, dbError(err)
	}
	return s.user(id)
}

func (s *store) users() ([]User, error) {
	rows, err := s.db.Query(`SELECT u.id,u.username,u.role,u.disabled,u.created_at,count(d.id)
FROM users u LEFT JOIN devices d ON d.owner_id=u.id GROUP BY u.id ORDER BY u.created_at,u.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []User{}
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Username, &u.Role, &u.Disabled, &u.CreatedAt, &u.DeviceCount); err != nil {
			return nil, err
		}
		result = append(result, u)
	}
	return result, rows.Err()
}

type userUpdate struct {
	Username *string `json:"username,omitempty"`
	Password *string `json:"password,omitempty"`
	Role     *string `json:"role,omitempty"`
	Disabled *bool   `json:"disabled,omitempty"`
}

func (s *store) updateUser(actorID, id string, change userUpdate) (User, error) {
	newHash := ""
	if change.Password != nil {
		var err error
		newHash, err = hashPassword(*change.Password)
		if err != nil {
			return User{}, err
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback()
	u, err := scanUser(tx.QueryRow("SELECT "+userColumns+" FROM users WHERE id=?", id))
	if err != nil {
		return User{}, err
	}
	oldActiveAdmin := u.Role == "admin" && !u.Disabled
	if change.Username != nil {
		username, err := validateCredentials(*change.Username, "x")
		if err != nil {
			return User{}, err
		}
		u.Username = username
	}
	if change.Role != nil {
		if *change.Role != "admin" && *change.Role != "user" {
			return User{}, fmt.Errorf("无效角色")
		}
		u.Role = *change.Role
	}
	if change.Disabled != nil {
		if id == actorID && *change.Disabled {
			return User{}, errSelfDelete
		}
		u.Disabled = *change.Disabled
	}
	if oldActiveAdmin && (u.Role != "admin" || u.Disabled) {
		var n int
		if err := tx.QueryRow("SELECT count(*) FROM users WHERE role='admin' AND disabled=0").Scan(&n); err != nil {
			return User{}, err
		}
		if n <= 1 {
			return User{}, errLastAdmin
		}
	}
	if newHash != "" {
		u.PasswordHash = newHash
	}
	_, err = tx.Exec("UPDATE users SET username=?,password_hash=?,role=?,disabled=?,auth_version=auth_version+1 WHERE id=?", u.Username, u.PasswordHash, u.Role, u.Disabled, id)
	if err != nil {
		return User{}, dbError(err)
	}
	if err = tx.Commit(); err != nil {
		return User{}, err
	}
	return s.user(id)
}

func (s *store) deleteUser(actorID, id string) error {
	if actorID == id {
		return errSelfDelete
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	u, err := scanUser(tx.QueryRow("SELECT "+userColumns+" FROM users WHERE id=?", id))
	if err != nil {
		return err
	}
	if u.Role == "admin" && !u.Disabled {
		var n int
		if err := tx.QueryRow("SELECT count(*) FROM users WHERE role='admin' AND disabled=0").Scan(&n); err != nil {
			return err
		}
		if n <= 1 {
			return errLastAdmin
		}
	}
	if _, err = tx.Exec("DELETE FROM users WHERE id=?", id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *store) changePassword(id, oldPassword, newPassword string) error {
	u, err := s.user(id)
	if err != nil {
		return err
	}
	if !verifyPassword(u.PasswordHash, oldPassword) {
		return fmt.Errorf("当前密码错误")
	}
	hash, err := hashPassword(newPassword)
	if err != nil {
		return err
	}
	result, err := s.db.Exec("UPDATE users SET password_hash=?,auth_version=auth_version+1 WHERE id=? AND password_hash=?", hash, id, u.PasswordHash)
	if err != nil {
		return err
	}
	n, _ := result.RowsAffected()
	if n == 0 {
		return errConflict
	}
	return nil
}

func scanDevice(row interface{ Scan(...any) error }) (Device, error) {
	var data, owner string
	var last sql.NullString
	if err := row.Scan(&data, &owner, &last); err != nil {
		return Device{}, dbError(err)
	}
	var d Device
	if err := json.Unmarshal([]byte(data), &d); err != nil {
		return Device{}, err
	}
	d.OwnerID = owner
	if last.Valid {
		when, err := time.Parse(time.RFC3339Nano, last.String)
		if err != nil {
			return Device{}, err
		}
		d.LastWake = &when
	}
	return d, nil
}

func (s *store) devices(owner string) ([]Device, error) {
	rows, err := s.db.Query("SELECT data,owner_id,last_wake FROM devices WHERE owner_id=? ORDER BY rowid", owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Device{}
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, d)
	}
	return result, rows.Err()
}

func (s *store) device(id string, u User) (Device, error) {
	query := "SELECT data,owner_id,last_wake FROM devices WHERE id=?"
	args := []any{id}
	if u.Role != "admin" {
		query += " AND owner_id=?"
		args = append(args, u.ID)
	}
	return scanDevice(s.db.QueryRow(query, args...))
}

func (s *store) saveDevice(d Device, create bool) error {
	data, err := json.Marshal(d)
	if err != nil {
		return err
	}
	if create {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		var count int
		if err := tx.QueryRow("SELECT count(*) FROM devices WHERE owner_id=?", d.OwnerID).Scan(&count); err != nil {
			return err
		}
		if count >= 32 {
			return fmt.Errorf("每个账号最多管理 32 台设备")
		}
		if _, err := tx.Exec("INSERT INTO devices(id,owner_id,data) VALUES(?,?,?)", d.ID, d.OwnerID, string(data)); err != nil {
			return dbError(err)
		}
		return tx.Commit()
	}
	result, err := s.db.Exec("UPDATE devices SET data=? WHERE id=? AND owner_id=?", string(data), d.ID, d.OwnerID)
	if err != nil {
		return err
	}
	n, _ := result.RowsAffected()
	if n == 0 {
		return errNotFound
	}
	return nil
}

func (s *store) deleteDevice(id, owner string) error {
	result, err := s.db.Exec("DELETE FROM devices WHERE id=? AND owner_id=?", id, owner)
	if err != nil {
		return err
	}
	n, _ := result.RowsAffected()
	if n == 0 {
		return errNotFound
	}
	return nil
}

func (s *store) recordWake(d Device, result string, when time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if result == "sent" {
		if _, err := tx.Exec("UPDATE devices SET last_wake=? WHERE id=?", when.UTC().Format(time.RFC3339Nano), d.ID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("INSERT INTO events(owner_id,device_id,name,result,created_at) VALUES(?,?,?,?,?)", d.OwnerID, d.ID, d.Name, result, when.UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM events WHERE owner_id=? AND id NOT IN (SELECT id FROM events WHERE owner_id=? ORDER BY id DESC LIMIT 100)", d.OwnerID, d.OwnerID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *store) events(owner string) ([]Event, error) {
	rows, err := s.db.Query("SELECT created_at,coalesce(device_id,''),name,result FROM events WHERE owner_id=? ORDER BY id DESC LIMIT 100", owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Event{}
	for rows.Next() {
		var e Event
		var when string
		if err := rows.Scan(&when, &e.DeviceID, &e.Name, &e.Result); err != nil {
			return nil, err
		}
		e.Time, err = time.Parse(time.RFC3339Nano, when)
		if err != nil {
			return nil, err
		}
		result = append(result, e)
	}
	return result, rows.Err()
}
