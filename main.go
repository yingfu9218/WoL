package main

import (
	"context"
	"embed"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

//go:embed web/*
var assets embed.FS

var version = "dev"

func main() {
	if err := run(); err != nil {
		slog.Error("程序退出", "error", err)
		os.Exit(1)
	}
}

func run() error {
	listen := flag.String("listen", envOr("WOL_LISTEN", "127.0.0.1:8080"), "HTTP 监听地址")
	configPath := flag.String("config", "", "平台配置 JSON 文件；旧设备仅在首次初始化时导入")
	dbPath := flag.String("db", envOr("WOL_DB", "data/wolweb.db"), "SQLite 数据库路径")
	cert := flag.String("tls-cert", "", "可选：HTTPS 证书路径")
	key := flag.String("tls-key", "", "可选：HTTPS 私钥路径")
	showVersion := flag.Bool("version", false, "显示版本")
	flag.Parse()
	if *showVersion {
		fmt.Println("wolweb " + version)
		return nil
	}
	if flag.NArg() != 0 {
		return fmt.Errorf("不支持位置参数，请使用 -help 查看用法")
	}
	if (*cert == "") != (*key == "") {
		return fmt.Errorf("tls-cert 和 tls-key 必须同时提供")
	}
	cfg, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	db, err := openStore(*dbPath)
	if err != nil {
		return fmt.Errorf("打开数据库失败: %w", err)
	}
	defer db.db.Close()
	count, err := db.userCount()
	if err != nil {
		return err
	}
	if count == 0 {
		username, password := os.Getenv("WOL_USERNAME"), os.Getenv("WOL_PASSWORD")
		if path := os.Getenv("WOL_PASSWORD_FILE"); path != "" {
			if password != "" {
				return fmt.Errorf("WOL_PASSWORD 和 WOL_PASSWORD_FILE 只能设置一个")
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			password = strings.TrimRight(string(data), "\r\n")
		}
		if username != "" || password != "" {
			if _, err := db.initialAdmin(username, password, cfg.Devices); err != nil {
				return fmt.Errorf("初始化管理员失败: %w", err)
			}
			slog.Info("管理员与初始设备已迁入 SQLite")
		}
	}
	secure := *cert != ""
	if value := os.Getenv("WOL_COOKIE_SECURE"); value != "" {
		secure, err = strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("WOL_COOKIE_SECURE 必须是 true 或 false")
		}
	}
	web, err := fs.Sub(assets, "web")
	if err != nil {
		return err
	}
	app := newApp(cfg, db, secure, web)
	server := &http.Server{
		Addr: *listen, Handler: app.handler(), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second,
		IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errors := make(chan error, 1)
	go func() {
		if *cert != "" {
			errors <- server.ListenAndServeTLS(*cert, *key)
		} else {
			errors <- server.ListenAndServe()
		}
	}()
	slog.Info("唤醒工作台已启动", "version", version, "listen", *listen, "database", *dbPath, "https", *cert != "")
	select {
	case err := <-errors:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return server.Shutdown(shutdown)
	}
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
