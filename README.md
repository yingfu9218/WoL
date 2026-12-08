# WoL · 唤醒工作台

独立 Go Wake-on-LAN Web 程序，支持自行注册、个人设备管理与管理员账号管理。HTML、CSS、JavaScript 通过 `go:embed` 编入单个二进制；账号、设备和唤醒记录存储在本地 SQLite，无需安装数据库服务、Go、Node.js 或网页 CDN。

## 使用方式

- 访客在登录页点击“注册账号”，注册后管理自己的设备。
- 每个账号可以添加、编辑、删除和唤醒自己的设备，最多 32 台；记录保留最近 100 条。
- 管理员通过“账号管理”创建账号、修改用户名/角色、停用账号、重置密码、删除账号，并查看和管理对应账号的设备。
- 删除账号同时删除该账号的设备和记录；删除单台设备保留历史记录。
- 顶部账号按钮用于修改自己的密码，需提供当前密码。修改密码、重置密码、修改角色或停用账号会使该账号已有会话失效。
- 不允许删除或停用当前账号，必须保留至少一个启用的管理员。
- 用户名为 1–32 位 ASCII 字母、数字、点、下划线或短横线，统一转为小写；密码非空即可，最多 1024 字节，不要求复杂度。密码以随机盐和 PBKDF2-SHA256 哈希保存。

## 页面使用截图

以下截图展示已登录的后台，MAC 地址保留前三组、IP 地址保留前两段，其余部分已使用不透明遮罩打码。浏览器地址栏未包含在截图中。

### 设备工作台

登录或注册后进入“我的设备”，查看设备列表和检测状态，点击“唤醒电脑”发送魔术包。截图中的“服务可达”表示配置的 TCP 服务可以连接；发送成功后仍需等待电脑上线。

![设备工作台：设备状态、唤醒按钮与编辑入口，MAC 和 IP 已脱敏](docs/images/device-dashboard.jpg)

### 添加与编辑设备

点击“添加设备”或设备卡片中的“编辑设备”，填写名称、MAC 和广播地址。唤醒端口通常保留 UDP `9`；电脑 IP 与检测端口用于观察上线，可按实际开放的服务填写，例如 SSH 的 TCP `22`。保存后无需重启程序。

![设备编辑表单：MAC、广播地址、允许网段及电脑 IP 已脱敏](docs/images/device-editor.jpg)

### 管理员账号管理

管理员登录后可进入“账号管理”，创建账号、查看各账号的设备，并通过“编辑”调整角色、停用账号或重置密码。普通用户只会看到自己的设备管理入口。

![管理员账号管理：账号角色、启用状态、设备数量及管理操作](docs/images/account-management.jpg)

## 部署条件

程序运行在另一台常开的 Linux amd64 设备、NAS 或虚拟机中，与目标电脑处于同一广播域，或已正确配置广播转发。目标电脑 BIOS 和网卡须启用 WoL，关机后保持待机供电。Linux Docker 使用 host 网络，虚拟机使用桥接网络。

本文配置和命令中的 IP、网段和部署路径均为示例，使用时请替换为实际环境；页面截图中的网络地址已脱敏。例如，服务器地址为 `192.168.50.10/24` 时，对应网段为 `192.168.50.0/24`，广播地址为 `192.168.50.255`；目标电脑应位于可接收此广播的局域网。网页中的用户归属用于隔离平台数据，不会验证局域网中某个 MAC 的实际物理所有权。

浏览器本身不能直接向局域网广播，部署设备负责发送。外网使用可通过 VPN 访问服务；普通公网主机通常不能唤醒家中电脑。

## 单二进制启动与初始化

```bash
chmod +x ./wolweb-linux-amd64
./wolweb-linux-amd64 -listen 0.0.0.0:8080 -db ./data/wolweb.db
```

浏览器打开 `http://部署设备IP:8080`。数据库为空且没有初始化环境变量时，网页显示“创建平台管理员”，由首次访问者设置管理员用户名和密码；没有固定账号或默认密码。应在可信网络内完成首次初始化。

无需复制 `web/`。二进制可单独分发，但运行时会创建 SQLite 数据文件，必须保留并备份 `data/`。默认仅监听 `127.0.0.1:8080`，上例显式开放局域网监听。

SQLite 数据库会在首次运行时自动创建，默认路径为 `data/wolweb.db`，也可通过 `-db` 或 `WOL_DB` 指定。父目录不存在时程序会自动创建，但运行用户必须有相应写入权限。数据库保存账号、设备和唤醒记录，已由 `.gitignore` 排除，不随源码提交到 GitHub；重新部署时应继续使用原数据目录，避免丢失已有数据。

自动化部署或从旧版升级，可在首次启动前设置 `WOL_USERNAME` 与 `WOL_PASSWORD`，也可用 `WOL_PASSWORD_FILE` 代替后者。两个密码来源互斥，密码文件只去除末尾 CR/LF。

**数据库已有账号后，初始化环境变量与密码文件不再决定登录密码，也不会覆盖网页修改。以后通过网页修改密码，管理员可以重置其他账号密码，无需重启。** 重启会清除登录会话，账号、设备、最近发送时间与操作记录继续保留。

## 平台配置

```bash
cp config.example.json config.json
./wolweb-linux-amd64 -listen 0.0.0.0:8080 -config config.json -db ./data/wolweb.db
```

例如，允许唤醒上述示例局域网中的设备：

```json
{
  "title": "唤醒工作台",
  "registration_enabled": true,
  "allowed_networks": ["192.168.50.0/24"]
}
```

| 字段 | 含义 |
| --- | --- |
| `title` | 页面标题 |
| `registration_enabled` | 是否开放自行注册，默认 `true`；关闭后管理员仍能创建账号 |
| `allowed_networks` | 允许设备广播、探测及发送源 IP 所在的 IPv4 CIDR；默认 RFC1918 私网，建议缩小到实际局域网 |
| `devices` | 兼容旧版的初始化设备列表，仅在首次创建管理员时导入；此后以 SQLite 为准 |

修改平台配置后重启程序。设备配置直接在网页保存，不必改 JSON 或重启。收紧允许网段后，旧设备中越界的地址不会继续发包或探测。

设备表单支持名称、MAC、广播地址、UDP 端口（默认9）、可选探测 IP、TCP 端口（默认22）与可选服务器发送源 IP。MAC 大小写不影响唤醒。没有 SSH 服务时，探测端口可选电脑实际开放的 RDP `3389` 等；不配置探测 IP 仍可唤醒。

每次唤醒发送 3 个标准 102 字节魔术包，间隔 100 毫秒，成功发送后每台设备冷却 5 秒。页面每 5 秒刷新状态，发送后最多观察 2 分钟。**“已发送”仅表示发包完成，“服务可达”表示指定 TCP 端口能连接，“未检测到服务”不能证明电脑关机。**

### 命令行和环境变量

| 项目 | 默认值 / 作用 |
| --- | --- |
| `-listen` / `WOL_LISTEN` | `127.0.0.1:8080`，命令行优先 |
| `-db` / `WOL_DB` | `data/wolweb.db`，命令行优先 |
| `-config` | 可选平台 JSON；省略时无初始设备 |
| `WOL_USERNAME` | 仅首次初始化用，无默认用户名 |
| `WOL_PASSWORD` / `WOL_PASSWORD_FILE` | 仅首次初始化用，二选一 |
| `WOL_COOKIE_SECURE` | 直接 HTTPS 默认true，HTTP默认false；HTTPS反向代理设true |
| `-tls-cert` / `-tls-key` | 同时提供以启用直接 HTTPS |
| `-version` | 显示版本 |

会话保存在内存，12 小时过期，使用 HttpOnly、SameSite=Strict Cookie。写操作检查 CSRF 和来源；认证操作按实际连接来源及类别限制每分钟8次，哈希认证最多2路并发。不信任 `X-Forwarded-For`，同一反向代理后的访客共用对应限额。HTTPS反向代理须保留原始 `Host`。可信局域网或 VPN 可以使用 HTTP，公网入口应配置 HTTPS。

## Supervisor 部署示例

假设部署设备的局域网 IP 为 `192.168.50.10`，VPN IP 为 `10.8.0.1`，HTTP 端口为 `8090`，则访问地址分别为：

- 局域网示例：[http://192.168.50.10:8090](http://192.168.50.10:8090)
- VPN 示例：[http://10.8.0.1:8090](http://10.8.0.1:8090)

模板使用 `-listen 0.0.0.0:8090`，同时接收局域网和VPN接口请求。部署时需配置防火墙限制访问来源，客户端需有到对应地址的网络路由。网页访问来源与 `allowed_networks` 的用途不同：后者限制设备的广播、探测和发送源 IP，无需仅为了通过VPN访问网页而添加VPN网段。服务以普通系统用户 `wolweb` 运行，不需要原始套接字或额外 capabilities。

| 项目 | 示例路径 |
| --- | --- |
| 程序 | `/data/server/WoL/wolweb` |
| 平台配置 | `/data/server/WoL/config.json` |
| SQLite | `/data/server/WoL/data/wolweb.db` |
| Supervisor 配置 | `/etc/supervisor/conf.d/wolweb.conf` |
| 日志 | `/data/server/WoL/logs/wolweb.log` |
| 旧初始化密码文件 | `/data/server/WoL/secrets/password`，升级后不再控制登录密码 |

从0.1.1升级时，保留原有初始化环境变量和旧`devices`列表，新建属主`wolweb`、权限0700的`data`目录，使用`-db`指定数据库。首次启动将原登录账号及原密码、设备导入 SQLite，原账号成为管理员；之后不会重复导入，也不会恢复已删除的设备。程序和配置升级前须备份，旧版不能直接使用新版数据库。

模板位于 `deploy/wolweb.supervisor.conf`。部署时需调整监听地址和路径，并按实际访问来源设置防火墙；初始管理员也可通过网页创建。Supervisor 配置 `autostart=true`、`autorestart=true`，还需确保宿主机上的Supervisor自身已启用开机启动。

```bash
supervisorctl status wolweb
supervisorctl restart wolweb
supervisorctl stop wolweb
supervisorctl start wolweb
tail -f /data/server/WoL/logs/wolweb.log
```

改Supervisor配置后使用 `supervisorctl reread` 与 `supervisorctl update wolweb`，只更新本程序。替换二进制先上传临时文件、校验SHA-256，再通过同文件系统rename替换并重启。启动失败先查日志和数据库目录权限。

### SQLite 备份

SQLite使用WAL，运行时可能存在`-wal`、`-shm`文件，**不要在运行中仅复制主 `.db` 文件作为备份**。可用SQLite在线backup命令（需另装sqlite3工具），或停止服务后备份整个data目录：

```bash
supervisorctl stop wolweb
umask 077
tar -C /data/server/WoL -czf /安全备份目录/wolweb-data.tar.gz data
supervisorctl start wolweb
```

替换为实际备份路径。恢复也需停服务，恢复整个目录并设属主`wolweb`、目录0700、数据库0600。数据库包含账号哈希和设备信息，不应公开下载。

## systemd 部署

程序放 `/opt/wolweb/wolweb`，平台配置放 `/etc/wolweb/config.json`。创建 `/etc/wolweb/wolweb.env`（可为空，以网页初始化），权限0600；如用环境自动初始化，在其中填写实际账号和密码，不提交源码。

```bash
sudo cp deploy/wolweb.service /etc/systemd/system/wolweb.service
sudo systemctl daemon-reload
sudo systemctl enable --now wolweb
sudo journalctl -u wolweb -f
```

模板使用`DynamicUser`与`StateDirectory=wolweb`，数据库位于`/var/lib/wolweb/wolweb.db`。该目录由systemd管理，服务重启后保留。

## Docker 部署

```bash
mkdir -p data
sudo chown 65532:65532 data
sudo chmod 700 data
docker build -t wolweb:local .
docker run -d --name wolweb --restart unless-stopped \
  --network host --read-only --cap-drop ALL \
  -v "$PWD/data:/data" \
  -v "$PWD/config.example.json:/config.json:ro" \
  wolweb:local -listen 0.0.0.0:8080 -config /config.json
```

最终镜像为`scratch`，以UID/GID65532运行。必须挂载可写持久目录`/data`，配置文件须可读。Linux host网络用于发送局域网广播，不能只靠`-p`替代。Docker和systemd模板需按部署环境自行验证。

## 构建与验证

Go1.26+，使用纯Go SQLite驱动`modernc.org/sqlite`，`CGO_ENABLED=0`发布，无需目标机安装glibc或SQLite服务。

```bash
make test
make check
make build
```

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
  -trimpath -ldflags='-s -w -X main.version=0.2.0' \
  -o dist/wolweb-linux-amd64 .
```

`-race`测试需构建机支持CGO/C编译器。测试覆盖真实UDP包和TCP探测、会话/CSRF、注册和初始化、跨用户权限、管理员保护、并发、密码变更、账号删除级联和SQLite重启持久化。

`scripts/browser-check.cjs`需要Node.js20+、Playwright和Chrome；构建后运行`node scripts/browser-check.cjs`，可用`WOL_BROWSER_EXECUTABLE`指定Chrome。它在临时目录与回环模拟设备中验收注册、设备管理、管理员管理、唤醒/等待上线、移动布局和重启持久化，不向真实电脑发包。这些工具不是部署依赖。实际关机唤醒需用户准备好后验收，不自动让电脑关机、睡眠或重启。

## HTTP接口

| 方法与路径 | 用途 |
| --- | --- |
| `GET /healthz` | 服务/数据库健康检查 |
| `GET /api/session` | 初始化需求、注册开关、当前用户与CSRF |
| `POST /api/setup` | 空平台创建管理员 |
| `POST /api/register` | 自行注册普通用户 |
| `POST /api/login` / `POST /api/logout` | 登录/注销 |
| `POST /api/account/password` | 使用当前密码设置新密码 |
| `GET /api/devices` / `POST /api/devices` | 列出/添加自己的设备 |
| `PUT /api/devices/{id}` / `DELETE /api/devices/{id}` | 编辑/删除设备 |
| `POST /api/devices/{id}/wake` | 发包，成功202，返回recorded表示记录是否保存 |
| `GET /api/events` | 当前用户最近100条记录 |
| `GET /api/admin/users` / `POST /api/admin/users` | 管理员列出/创建账号 |
| `PATCH /api/admin/users/{id}` / `DELETE /api/admin/users/{id}` | 管理员编辑/删除账号 |

初始化、注册和登录使用`username`、`password`。设备输入为`name`、`mac`、`broadcast`、`port`、`ip`、`probe_port`、`source_ip`；ID和归属由后端分配。管理员可对设备列表、添加设备和历史接口附加`?owner=用户ID`以管理对应账号；普通用户不能访问他人数据。除公开接口外均需会话，写操作另需`X-CSRF-Token`。探测状态为`online`、`unreachable`或`unknown`。
