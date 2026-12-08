package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"strings"
	"time"
)

type Config struct {
	Title               string   `json:"title"`
	Devices             []Device `json:"devices,omitempty"`
	AllowedNetworks     []string `json:"allowed_networks,omitempty"`
	RegistrationEnabled *bool    `json:"registration_enabled,omitempty"`
}

type Device struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	MAC       string     `json:"mac"`
	Broadcast string     `json:"broadcast"`
	Port      int        `json:"port"`
	IP        string     `json:"ip"`
	ProbePort int        `json:"probe_port"`
	SourceIP  string     `json:"source_ip,omitempty"`
	OwnerID   string     `json:"owner_id,omitempty"`
	LastWake  *time.Time `json:"last_wake,omitempty"`
}

func loadConfig(path string) (Config, error) {
	cfg := Config{Title: "唤醒工作台"}
	if path != "" {
		f, err := os.Open(path)
		if err != nil {
			return Config{}, err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return Config{}, err
		}
		if info.Size() > 1<<20 {
			return Config{}, fmt.Errorf("配置文件不得大于 1 MiB")
		}
		decoder := json.NewDecoder(io.LimitReader(f, 1<<20))
		decoder.DisallowUnknownFields()
		cfg = Config{}
		if err := decoder.Decode(&cfg); err != nil {
			return Config{}, fmt.Errorf("读取配置失败: %w", err)
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			return Config{}, fmt.Errorf("配置只能包含一个 JSON 对象")
		}
	}
	if err := cfg.validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (cfg *Config) validate() error {
	if cfg.Title == "" {
		cfg.Title = "唤醒工作台"
	}
	if len(cfg.Title) > 120 || len(cfg.Devices) > 32 {
		return fmt.Errorf("标题最多 120 字节，初始设备最多 32 台")
	}
	if len(cfg.AllowedNetworks) == 0 {
		cfg.AllowedNetworks = []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"}
	}
	for _, cidr := range cfg.AllowedNetworks {
		ip, _, err := net.ParseCIDR(cidr)
		if err != nil || ip.To4() == nil {
			return fmt.Errorf("无效的允许网段: %s", cidr)
		}
	}
	ids := make(map[string]bool)
	validID := regexp.MustCompile(`^[a-zA-Z0-9_-]{1,48}$`)
	for i := range cfg.Devices {
		d := &cfg.Devices[i]
		if !validID.MatchString(d.ID) || ids[d.ID] {
			return fmt.Errorf("设备 ID 无效或重复: %q", d.ID)
		}
		ids[d.ID] = true
		if strings.TrimSpace(d.Name) == "" || len(d.Name) > 120 {
			return fmt.Errorf("设备 %s 缺少有效名称", d.ID)
		}
		mac, err := net.ParseMAC(d.MAC)
		if err != nil || len(mac) != 6 || mac[0]&1 != 0 || string(mac) == string(make([]byte, 6)) {
			return fmt.Errorf("设备 %s 必须使用有效的 6 字节单播 MAC 地址", d.ID)
		}
		d.MAC = strings.ToUpper(mac.String())
		if ip := net.ParseIP(d.Broadcast); ip == nil || ip.To4() == nil || ip.IsUnspecified() || ip.IsMulticast() {
			return fmt.Errorf("设备 %s 的 broadcast 必须是有效 IPv4 广播地址", d.ID)
		}
		for label, value := range map[string]string{"ip": d.IP, "source_ip": d.SourceIP} {
			if value != "" {
				ip := net.ParseIP(value)
				if ip == nil || ip.To4() == nil || ip.IsUnspecified() || ip.IsMulticast() || ip.Equal(net.IPv4bcast) {
					return fmt.Errorf("设备 %s 的 %s 必须是有效 IPv4 单播地址", d.ID, label)
				}
			}
		}
		if d.Port == 0 {
			d.Port = 9
		}
		if d.ProbePort == 0 {
			d.ProbePort = 22
		}
		if d.Port < 1 || d.Port > 65535 || d.ProbePort < 1 || d.ProbePort > 65535 {
			return fmt.Errorf("设备 %s 的端口必须在 1–65535 之间", d.ID)
		}
		if err := cfg.checkNetwork(*d); err != nil {
			return err
		}
	}
	return nil
}

func (cfg Config) registrationOpen() bool {
	return cfg.RegistrationEnabled == nil || *cfg.RegistrationEnabled
}

func (cfg Config) checkNetwork(d Device) error {
	for _, value := range []string{d.Broadcast, d.IP, d.SourceIP} {
		if value == "" {
			continue
		}
		allowed := false
		for _, cidr := range cfg.AllowedNetworks {
			_, network, err := net.ParseCIDR(cidr)
			if err == nil && network.Contains(net.ParseIP(value)) {
				allowed = true
				break
			}
		}
		if !allowed {
			return fmt.Errorf("地址 %s 不在平台允许的网段内", value)
		}
	}
	return nil
}

func (cfg Config) validateDevice(d *Device) error {
	copy := cfg
	copy.Devices = []Device{*d}
	if err := copy.validate(); err != nil {
		return err
	}
	*d = copy.Devices[0]
	return nil
}
