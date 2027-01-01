# GG Gateway · Windows / Linux

Windows 桌面版使用内置管理面板，Linux 和服务器版使用浏览器。两种入口共用一套界面，支持浅色、深色和跟随系统。Windows 和 Linux 桌面可在本机网页登录。远程访问和服务器模式通过导入 Cookie 添加账号。

| 用途 | 默认地址 | 凭据 |
| --- | --- | --- |
| Web 控制台 | `http://127.0.0.1:18080` | 管理密码 |
| OpenAI Chat Completions、Responses | `http://127.0.0.1:18080/v1` | API Key |
| Gemini GenerateContent | `http://127.0.0.1:18080/v1beta` | API Key |
| Gemini Interactions | `http://127.0.0.1:18080/v1` 或 `/v1beta` | API Key |

Windows 桌面版默认关闭 Web 管理。启用后，管理页与 API 默认共用 `18080`，管理密码和 API Key 各自独立。停止 API 后仍可打开管理页。Linux、`serve` 和 Docker 默认开启 Web 管理。

健康检查使用 API 端口上的 `GET /health`，无需 API Key。服务运行时返回 HTTP 200 和 `{"ok":true}`，不检查账号或上游连接。停服后，如果 Web 管理与 API 共用端口，健康检查返回 HTTP 503。其他情况下会关闭 API 端口。

## 在电脑上使用

在 [GitHub Releases](../../../releases) 中选择 Go 版，Windows x64 下载 `GGGateway-Windows-amd64-v<版本>.exe`，双击打开内置管理面板。再次双击会唤起已有实例。面板无需监听端口，服务端口被占用时，可直接进入「设置 → 服务与接入」修改。点击最小化按钮左侧的图钉可以置顶或取消置顶。关闭窗口会释放面板并取消置顶，程序仍在系统托盘中运行。右键托盘图标可以启停服务、复制 Base URL、API Key 和管理密码，或退出程序。开启局域网访问或隧道后，还能复制局域网地址或公网地址。若有多个公网域名，托盘使用概览页显示的第一个非通配域名。

需要用浏览器或手机管理时，在「设置 → 服务与接入 → Web 管理」打开「允许浏览器访问」并保存。局域网访问管理页需单独开启。管理页可与 API 共用端口，也可单独设置管理端口。

Windows 桌面版可在「设置 → 服务与接入」开启「开机自动启动」并保存。下次登录 Windows 时，GG Gateway 会在托盘中运行并启动 API 服务，不会自动打开面板。

Linux 桌面下载对应架构的 `GGGateway-Linux-amd64-v<版本>` 或 `GGGateway-Linux-arm64-v<版本>`，重命名为 `gggateway`，执行 `chmod +x gggateway` 后运行 `./gggateway`，程序会尝试用默认浏览器打开控制台。保持进程运行即可。Linux 版没有托盘菜单。

默认自动生成管理密码。登录后可在「设置 → 服务与接入 → 管理密码」修改，支持 12 到 256 位。新密码立即生效，当前页面保持登录，其他页面需要重新登录。修改管理密码不影响 API Key。

1. 在本机控制台选择「添加账号 → 网页登录 → 打开登录窗口」。在独立窗口里登录 Google，进入 AI Studio 后点击「完成并保存」。也可以直接选择「导入 Cookie」。
2. 在概览页点击启动。网关先加载账号等级和模型目录，目录加载失败时使用内置列表兜底。可以在「模型目录」复制模型 ID。
3. 点击概览中的 Base URL 和 API Key 复制到客户端。OpenAI 客户端需要以 `/v1` 结尾时，在复制的地址后加上 `/v1`。需要为不同客户端分配 API Key 时，打开「设置 → API Key 管理」，添加后点击「保存」。

### 网页登录与 Cookie 导入

网页登录保存或导入 Cookie 后，网关会在后台同步已启用账号的邮箱和等级。API 未启动时也能在账号池中手动刷新，模型目录在启动 API 后加载。页面暂时未提供邮箱时，账号显示「邮箱待同步」，不影响正常调用。地区限制暂停期间不访问上游。

Windows 的内置面板和网页登录使用 Microsoft Edge WebView2 Runtime。如果尚未安装，点击「前往微软下载 WebView2」，安装[微软官方常青版运行时](https://developer.microsoft.com/microsoft-edge/webview2/#download)后点击「重试」。其他面板启动错误可展开查看详细信息。

也可以选择「临时使用浏览器」管理网关。临时控制台仅允许本机访问，退出程序时关闭临时端口。此模式可导入 Cookie，不提供网页登录。已配置的账号可继续使用系统里安装的 Edge、Chrome 或 Chromium 调用模型。

使用常规 Web 控制台登录 Google 账号时，请从本机的 `127.0.0.1` 或 `localhost` 打开桌面版控制台。Linux 需要本地图形桌面、系统 Python 3、PyGObject、GTK 3 和 WebKitGTK 4.1。在 Ubuntu 24.04 可安装 `python3-gi gir1.2-gtk-3.0 gir1.2-webkit2-4.1`。登录窗口使用独立的临时浏览数据，关闭或取消不会更改原账号。

完成 Google 登录后，如果仍停留在中间页面，点击窗口上方的「前往 AI Studio」，进入 AI Studio 后再点击「完成并保存」。遇到跳转失败时，可在「运行日志」按来源筛选「网页登录」，查看请求的域名、跳转顺序和浏览器返回的错误码。

通过 SSH 转发、反向代理或其他设备访问时，只需导入已登录 Google AI Studio 的 Cookie。支持 Cookie 请求头、JSON、Playwright storageState 和 Netscape 文件。批量导入时每个文件对应一个账号，文件名用作账号名。本机缺少组件、浏览器无法确认本机访问，或 Google 不允许在登录窗口中登录时，也可使用此方式。

`serve` 和 Docker 不启动网页登录组件。浏览器控制台的本机验证使用一个额外的随机回环端口，无需开放或转发该端口。Windows 内置面板可以直接打开登录窗口。

原生程序需要可用的 Edge、Chrome、Chromium 或 Chromium Headless Shell。浏览器按需启动，使用独立的临时目录。Windows 和 Linux 上首选浏览器启动失败时，程序会自动尝试其他已安装的浏览器。设置 `GG_BROWSER` 后只使用指定的可执行文件。在「设置 → 诊断与关于 → 运行诊断」点击「检查」，可以查看实际使用的浏览器和启动失败的原因。

## 在 Linux 服务器上使用

### 使用 ggg 一键安装

Linux x64 和 ARM64 上，安装和日常管理共用一个 `ggg` 脚本。需要管理员权限、`/bin/sh`、`awk`、`flock`、`sha256sum`、`timeout` 等常用工具，在线安装还需 `curl`。无需安装 Python 或 jq。已有 Docker Compose 的服务器推荐使用 Docker，宿主机无需安装浏览器。选择 Docker 后会检查引擎和 Compose 插件。Ubuntu 未安装 Docker 时可选择安装系统软件源中的 Docker 和 Compose。

在 Go 正式版发布后，从对应的 [GitHub Release](../../../releases) 下载 `ggg`，或在服务器上执行下列命令。使用 root 登录时可省去 `sudo`。

```sh
curl -fsSL https://raw.githubusercontent.com/GoldenglowMeow/GGGateway/main/Go/ggg | sudo sh
```

1. 在主菜单选择「安装 GG Gateway」，再选择 Docker Compose 或原生 systemd。也可以先选「检查安装环境」，查看系统架构、部署工具和默认端口是否可用。在线安装只选择 Go 正式版，并核对下载文件的 SHA-256。原生模式会用独立的服务账号和临时目录实际启动浏览器，检查通过后再初始化网关。
2. 选择输入时是否显示密码。自定义管理密码需输入两次，长度为 12 到 256 位。第一次直接回车则由网关自动生成。两种方式都可在登录后修改。重新安装时保留原密码。
3. 安装完成后按终端提示打开控制台。默认只在服务器本机开放 `18080`，远程访问可使用 [SSH 转发](#从个人电脑连接)。用 `ggg admin` 查看管理地址和密码。
4. 登录后添加账号，点击「启动服务」。在「连接客户端」选择 OpenAI 或 Gemini，复制对应的 Base URL、API Key 和模型 ID。首次成功调用后引导自动收起，也可随时关闭。清空记录不会重置引导。

下载脚本后执行 `sudo ./ggg` 打开主菜单。如果文件没有执行权限，可用 `sudo sh ./ggg`。使用 `sudo sh ./ggg install docker` 或 `sudo sh ./ggg install native` 可直接指定部署方式。端口冲突可追加 `--port 28080`。无人值守安装使用 `--auto-password` 或 `--password-file /路径/密码文件`，后者只在初始化时读取一行密码。不要将密码写进命令参数。

原生模式优先复用可启动的浏览器。检查失败时，Ubuntu x64 可选择安装 Google Chrome 稳定版及官方更新源，Debian 可安装 Chromium Headless Shell，Fedora 和 Arch 可安装 Chromium。无人值守安装需显式添加 `--install-browser` 才会安装浏览器。也可在其他终端手动安装后选择「重新检测」。仅安装控制台时，需先补齐浏览器再调用模型。

Ubuntu 的 `chromium-browser` 包使用 Snap。默认 systemd 服务账号缺少 Snap 所需的用户会话，且临时目录相互隔离，`ggg` 托管的原生服务会跳过此类自动发现的浏览器。Ubuntu ARM64 缺少可用的原生浏览器时，建议使用 Docker。

安装完成后会自动返回主菜单。以后运行 `ggg` 可随时查看网关和 API 状态、选择管理操作。安装方式菜单输入 `0` 返回，主菜单输入 `0` 退出，查看实时日志时按 `Ctrl+C` 返回。下面的快捷命令执行一次后直接退出。非 root 用户需要有 sudo 权限。

| 命令 | 用途 |
| --- | --- |
| `ggg status` | 查看版本、部署方式、网关和 API 状态 |
| `ggg start`、`ggg stop`、`ggg restart` | 启停或重启整个网关，保留上次 API 开关状态 |
| `ggg api start`、`ggg api stop` | 仅启停 API，保留控制台 |
| `ggg admin` | 在终端显示管理地址与密码 |
| `ggg logs`、`ggg doctor` | 查看服务日志、运行诊断 |
| `ggg config` | 修改服务端口。原生双端口模式可单独改管理端口，Docker 可指定宿主机绑定地址 |
| `ggg update` | 检查并确认升级，保留配置、数据和网关启停状态 |
| `ggg uninstall` | 停止并移除托管程序、服务和管理命令，保留数据及配置 |

原生版的共用端口或 API 端口被占用时，可执行 `ggg config --port 28080`。双端口模式下若只有管理端口被占用，执行 `ggg config --admin-port 28081` 即可保留原 API 端口。修改前正在运行的网关会自动重启，原先已停止的网关仍需执行 `ggg start`。

Docker 首次安装中断后，重新执行安装命令会先检查当前挂载的数据卷，已有管理密码时沿用原值。此时请去掉 `--password-file`，安装后可用 `ggg admin` 查看管理密码。

`ggg` 仅管理由此脚本安装的单个实例，不接管已有容器或同名命令。管理命令安装在 `/usr/local/bin/ggg`，部署配置在 `/etc/gggateway/`。原生服务为 `gggateway.service`，数据目录为 `/var/lib/gggateway`。托管的 Docker 项目名为 `ggg-managed`，默认数据卷为 `ggg-managed_gateway-data`。卸载后用原部署方式重装即可继续使用。切换部署方式不会自动迁移数据。

从本地安装时，把同一版本的 `ggg`、`SHA256SUMS` 和部署文件放在一起，执行 `sudo ./ggg`，选择「安装 GG Gateway」。脚本会从自身所在目录识别本地包，安装前核对校验清单。也可以直接执行以下命令。

- Docker 部署还需放入 `compose.yaml`，执行 `sudo sh ./ggg install docker`。缺少网关或渲染器镜像时，如果包中提供了列在校验清单里的 `images.tar`，交互安装会在确认后校验并导入。其他情况下请预先加载两个镜像。
- 原生部署还需放入对应架构的 Linux 二进制，执行 `sudo sh ./ggg install native`。

安装包另存于其他目录时，可追加 `--from-dir /路径/发布目录`。本地更新使用 `ggg update --from-dir .`。脚本从校验清单识别版本，仅含 Docker 部署文件时也可从校验过的 Compose 文件读取版本。首次公开发布前可在仓库根目录执行 `python3 Go/tools/release.py` 生成 `Go/dist/`，或者直接用下方的 Compose 源码构建方式。

### 手动使用 Docker Compose

从同一 Go 正式版 Release 下载 `compose.yaml`，在文件所在目录执行一条命令即可部署。Docker 会根据主机架构选择 Linux x64 或 ARM64 镜像。

```sh
docker compose up -d
```

默认只发布 `127.0.0.1:18080`，使用 Docker 数据卷，自动生成管理密码。使用 `docker compose exec gggateway gggateway admin` 查看密码，使用 `docker compose logs gggateway` 查看首次启动指引。访问地址以宿主机发布的端口为准。首次部署只启动控制台，在网页里添加账号并启动 API。

如需自定义，可在第一次启动前将同版本的 `env.example` 重命名为 `.env`，放在 Compose 文件旁。服务器建议显式设置 `GG_ADMIN_KEY`，至少 12 位。通过环境变量或 `GG_ADMIN_KEY_FILE` 指定的密码只能在部署配置中修改。

需要双端口时，额外下载同版本的 `compose.dual.yaml`。默认 API 端口为 `18080`，控制台单独发布到 `127.0.0.1:18081`。管理地址和端口可通过 `GG_ADMIN_BIND`、`GG_ADMIN_PORT` 独立配置。

```sh
docker compose -f compose.yaml -f compose.dual.yaml up -d
```

升级时保留原目录、项目名、数据卷和 `.env`，用新版本的 Compose 文件替换旧文件，重新执行启动命令。若在 `.env` 中固定了 `GG_VERSION`，请一并更改。

从源码构建时，在仓库根目录执行 `docker compose -f Go/compose.yaml -f Go/compose.build.yaml up -d --build`。需要双端口时再追加 `-f Go/compose.dual.yaml` 到 `up` 之前。构建使用 BuildKit 缓存 Go 编译结果。

Compose 包含网关和独立的 `renderer` 容器，无需在宿主机安装浏览器。Chromium 在该容器内关闭自身沙箱，容器使用非 root 用户、只读根文件系统和独立的临时目录，禁用网络，不挂载账号数据库。两个容器只共享用于通信的 Unix 套接字。不要给 `renderer` 添加网络或挂载网关数据。

### 在 NAS 图形界面中部署

1. 在 Go 版 Release 下载 `compose.nas.yaml`，在 NAS 容器管理器中新建 Compose 项目，直接导入这一个文件。
2. 在项目的环境变量中填写下表的前两项。也可以在项目目录中创建 `.env`，每行填写一个 `变量名=值`。密码包含 `$` 时，建议在 `.env` 里用单引号包裹整个值。
3. 启动项目，等两个容器都运行后，用管理密码登录控制台。使用示例地址和下表的可选端口时，访问 `http://192.168.31.20:28080`。控制台与 API 共用端口，请只在可信局域网使用。

| 变量 | 填写内容 |
| --- | --- |
| `GG_BIND` | NAS 的局域网 IPv4 地址，例如 `192.168.31.20` |
| `GG_ADMIN_KEY` | 自行设置至少 12 位管理密码，日后在项目环境变量中修改 |
| `GG_PORT` | 可选，默认为 `18080`，已被占用时可改用 `28080` |
| `GG_DATA_DIR` | 可选，留空使用 Docker 命名卷。指定目录如 `/volume1/docker/gggateway/data` 时先创建目录，并确保 UID 10001 具有读写权限 |

升级时使用原项目替换模板，保留项目名、环境变量和数据卷。更改数据路径不会自动搬迁数据。

### 直接运行（无需安装脚本）

在已安装浏览器的 Linux 主机上使用普通用户运行，保留 Chromium 沙箱。无需桌面环境。

```sh
./gggateway serve
```

在同一用户的另一个终端执行 `./gggateway admin` 查看管理密码。使用自定义数据目录时，两个命令都要传相同的 `--data` 参数。首次部署默认只开放控制台。之后 `serve` 会恢复上次保存的 API 启停状态，也可以用 `serve --start` 显式开启。

直接运行的 Linux 版可以在进程退出后执行 `./gggateway init --port 28080` 修改服务端口。已开启双端口时，可单独执行 `./gggateway init --admin-port 28081` 修改管理端口。使用自定义数据目录时仍需指定同一个 `--data`。如果端口是用 `--admin` 或 `GG_ADMIN_ADDR` 指定的，请直接修改该启动参数或环境变量。

### Cloudflare Tunnel 公网访问

Windows、Linux 和 Docker 版都内置了远程管理的 Named Tunnel 连接器。无需安装 `cloudflared`，无需额外开放入站端口，也不用开启局域网访问。

1. 在 [Cloudflare 后台](https://one.dash.cloudflare.com/) 为 GG Gateway 创建一条独立的 Cloudflared 隧道，给它添加已发布应用路由。选择自己的域名，服务类型选 HTTP，目标填 `127.0.0.1:18080`。改过端口时填当前 API 端口，Docker 中使用容器内端口。
2. 打开「设置 → 服务与接入 → Cloudflare Tunnel」，启用隧道，粘贴 Tunnel Token 或完整安装命令，应用到草稿后保存。程序只提取 Token，凭据随配置加密保存。
3. 启动服务，等隧道注册且公网域名生效后，在概览页复制公网地址。OpenAI 客户端使用 `https://你的域名/v1`，Gemini 客户端使用 `https://你的域名/v1beta`，均使用网关的 API Key。多个域名可在隧道设置中分别复制。

默认仅开放 API。Windows 内置面板要先开启 Web 管理。选择「API 与管理控制台」后，可用管理密码从公网域名访问控制台，即使本地使用双端口也只需配置一条路由。远程控制台不提供本机网页登录。停止服务会断开隧道，需要从本机或其他管理入口重新启动。

默认建立两条出站连接，可选 1–4 条。「连接协议」默认为自动，每条连接优先使用 QUIC（UDP 7844），网络连接或注册超时会回退到 HTTP/2（TCP 7844）。已连通的线路会继续使用当前协议，断线重连时再优先尝试 QUIC。也可以固定使用任一协议。如果代理不支持 UDP，直接选 HTTP/2 可省去等待时间。切换协议保存后隧道会重连。

「连接诊断」并行检查两种协议，验证边缘证书、QUIC 握手和 HTTP/2 控制流，再显示当前注册与路由状态。检测本身不发送 Tunnel Token。若 TCP 已连接而 TLS 或控制流失败，或 UDP 握手超时，请检查代理是否支持相应协议、是否改写了连接目标。HTTP/2 和 QUIC 的 TLS 服务器名分别为 `h2.cftunnel.com` 和 `quic.cftunnel.com`。

连接器只将匹配的 HTTP 回环路由交给本进程处理，支持域名、通配子域、路径规则、固定状态码和 Hello World。不会转发到其他服务。使用其他源站、私有网络、强制由连接器校验 Access 或自定义源站覆盖设置的隧道请单独运行官方连接器。

### 回放响应

开启「设置 → 请求与响应 → 保存请求与响应」后，在最近调用、调用记录或请求与响应中点开一条记录，点击「回放响应」。确认后 5 分钟内，下一条 API Key、模型、协议和返回方式相同的有效生成请求将收到保存的完整回答。**不匹配正文和对话历史**，同一个 Key 的其他客户端也可能先收到回答。工具调用可能被再次执行。

回放一次后自动取消，概览与记录页也可以手动取消。回放使用原记录的存储期限，不重复计算上游用量。旧版记录、截断或生成失败的响应不支持回放。地区限制暂停上游调用时，仍可回放本地保存的响应。未匹配的生成请求仍返回地区暂停提示。

「客户端断开后继续接收」默认关闭。开启后，网关发现连接断开时，只尝试收完已发出完整请求的这一轮，仍可能消耗额度。排队或上传中的请求会取消，断线后不会重试、切号或发起续写。最多同时接收 4 条，每条最多 10 分钟。可在调用详情停止接收。原调用保留 499 状态，显示「响应已保存」后可回放。

### 流式心跳

在「设置 → 服务与接入 → 流式响应」中，可以分别控制首包前后的心跳。SSE 使用注释保活，Gemini JSON 数组流使用空文本分片。非流式请求不发送心跳。

- 「首包前保活」默认仅用于内置 Cloudflare Tunnel。使用外部反向代理时可选择「所有流式请求」，本机和局域网请求也会生效。选择「关闭」则保留首包前的原始 HTTP 错误状态码。
- 等待首个数据帧满 100 秒时，网关发送第一条心跳，之后每 25 秒发送一次，直到发出首个数据帧。第一条心跳会提交 HTTP 200，之后的错误在流中返回。
- 「流式空闲心跳」独立控制首包之后的行为。开启时，每空闲 25 秒发送一次心跳。

### 反向代理与双端口

默认只需把域名的根路径 `/` 反向代理到 `http://127.0.0.1:18080`，保留原始路径。使用 HTTPS 访问时，例如 `https://gg.example.com/` 是控制台，`https://gg.example.com/v1` 可填入 OpenAI 客户端。流式调用需要关闭反代的响应缓冲，并为长请求留足读取超时时间。

控制台通过 `POST /admin/events` 接收实时更新，沿用管理密码鉴权。反代请保留 `Authorization` 请求头，并为这个路径关闭响应缓冲。连接每 25 秒发送一次心跳。切到后台会暂停推送，返回时自动补齐变化。如果代理不支持流式响应，控制台会暂时改用轮询。

Windows 桌面版可在「Web 管理」开启「单独设置管理端口」，其他原生版可在「设置 → 服务与接入」开启「双端口模式」。默认 API 端口为 `18080`，控制台端口为 `18081`，可分别修改。保存后立即生效。控制台换端口后需使用原管理密码重新登录，反向代理和 SSH 转发也需更新目标端口。

- Windows 桌面版的 API 与 Web 管理各有独立的局域网访问开关。
- Linux 和 `serve` 使用单端口时，开启「允许局域网访问」后，其他设备可以访问 API，也可以用管理密码登录控制台。
- Linux 和 `serve` 使用双端口时，开启此选项只开放 API，控制台默认仅在本机监听。需要单独代理控制台时，将对应域名指向控制台端口。

### 局域网域名（mDNS）

在 Windows 或 Linux 原生版的「设置 → 服务与接入」中先开启「允许局域网访问」，再开启「局域网域名（mDNS）」并保存。启动服务后，在概览页的「局域网地址」选择「域名」并复制，例如 `http://gg-a7k2.local:18080`。使用 OpenAI 兼容接口时在末尾加上 `/v1`。Windows 托盘也能分别复制域名地址和 IP 地址。

默认名称在首次使用时生成，换网或 IP 变化后保持不变。若提示重名，请在同一设置页编辑前缀。停止服务会撤回域名。客户端和网关需要在能互通组播的同一局域网内，无法解析时可切回 IP 地址。默认 Docker 部署不提供此开关。

### 从个人电脑连接

也可以只用 SSH 转发共用端口。将 `user@server` 换成实际的 SSH 登录地址。

```sh
ssh -N -L 18080:127.0.0.1:18080 user@server
```

保持 SSH 连接，在本机打开 [控制台](http://127.0.0.1:18080)，输入管理密码。双端口模式下可以追加 `-L 18081:127.0.0.1:18081`，通过 `18081` 打开控制台。

## 命令与配置

| 命令 | 用途 |
| --- | --- |
| `gggateway serve` | 运行服务器，不自动打开网页 |
| `gggateway admin` | 在本地终端打印管理地址与密码 |
| `gggateway status` | 查看运行状态 |
| `gggateway start`、`gggateway stop` | 启停 API 服务，保留控制台 |
| `gggateway doctor` | 检查运行中的控制台、存储和浏览器 |
| `gggateway version` | 显示版本 |

| 参数或环境变量 | 用途 |
| --- | --- |
| `--data` 或 `GG_DATA_DIR` | 数据目录。Windows 默认在 `%AppData%\GGGateway`，Linux 默认在 `$XDG_CONFIG_HOME/GGGateway` 或 `~/.config/GGGateway` |
| `--admin` 或 `GG_ADMIN_ADDR` | 开启 Web 管理并固定监听地址，优先于界面设置。与 API 端口相同则共用，不同则分开。Linux 使用命令行管理时也需传入相同的地址，Windows 命令行按当前用户和数据目录连接本机实例 |
| `--no-open` | 桌面模式启动时不打开面板或网页 |
| `--start` | 启动程序的同时开启 API |
| `GG_BROWSER` | 浏览器可执行文件路径 |
| `GG_ADMIN_KEY_FILE` 或 `GG_ADMIN_KEY` | 指定至少 12 位的管理密码，文件优先。未指定时自动生成并保存到数据目录的 `admin.key`，可在控制台修改 |
| `GG_MASTER_KEY` | 可选的存储主密钥，使用 32 个随机字节的标准 Base64 编码。已有数据库必须沿用原密钥 |

上游代理可在「设置 → 服务与接入」选择留空跟随环境变量、输入 `direct` 直连，或填写 HTTP、HTTPS、SOCKS5 代理地址。各账号的登录 Cookie 由 Go 分开保存，不传入签名浏览器。每个活跃账号使用独立的顶层标签页，各标签页共用浏览器进程和同源网页存储。最多保留三个空闲签名页，默认空闲 10 分钟后退出浏览器。

有可用账号时，启动服务会先读取签名浏览器的 User-Agent，保留实际系统和版本号，将 `HeadlessChrome/` 统一为 `Chrome/`。签名页、模型目录和后续上游请求使用同一个 User-Agent。若 AI Studio 明确返回当前账号有待确认的使用条款，网关会和移动端一样自动确认。

## 数据和功能范围

- 提供 OpenAI `/v1/chat/completions`、`/v1/responses` 和 Gemini `generateContent`、`streamGenerateContent`、`/v1/interactions`、`/v1beta/interactions`。支持模型列表、流式与非流式输出、工具、联网搜索和长输出续写。Chat Completions 流式响应默认包含用量，可设置 `stream_options.include_usage` 为 `false` 关闭。
- Responses 和 Interactions 仅支持无状态调用，`store` 可省略或设为 `false`。多轮请求须在 `input` 中按顺序携带历史输入、模型输出和工具结果。使用会话 ID 续接、后台执行或要求保存会话时返回 HTTP 400。详见[多轮调用说明](../README.md#responses-和-interactions)。
- 可在模型 ID 后追加 `-search` 让模型按需使用 Google 搜索，支持与思考档位组合。`pg-gemini-4-neon-high-search` 和 `pg-gemini-4-neon-search-high` 等效。默认不在客户端模型列表中展开后缀，可在「设置 → 服务与接入 → 模型列表」中开启。
- 账号支持粘性调度、轮询、失败切号、临时限流重试和模型冷却。配额按太平洋时间零点刷新，控制台换算成本机时间。自定义配额用于估算用量，不主动拦截请求。
- 账号池可以查看全池和单账号的本周期、上一周期额度。点模型可查看各账号消耗和锁定额度，再进入对应的调用记录。「设置 → 模型配额」支持分等级编辑、导入预览和复制 JSON。
- 调用记录按完整筛选范围统计，支持查看时间线、Token 构成和关联的请求与响应。桌面浏览器可双击「请求与响应」中的一行，左右对照查看请求和响应。
- 桌面端从侧栏进入「运行日志」，手机端从「记录」进入。日志页的清空按钮只清除所选启动批次。「设置 → 数据与存储」可清空全部批次。停止保存调用记录或运行日志后，新数据仅在当次进程中临时保留，每类最多 5,000 条或 8 MiB，配置的上限更小时按较小值保留。
- 调用记录和运行日志默认分别保留 30 天，上限各 100 MB。「请求与响应」默认关闭，开启后保留 7 天，上限 200 MB，单条记录在存储上限内时保留完整客户端请求与各轮脱敏上游请求。大请求在控制台只显示预览，可导出完整内容。上游响应和返回客户端的响应分别最多保存 2 MiB。导出文件可能包含完整对话。
- `gateway.db` 中的配置、账号、密钥、调用内容和日志按记录使用 AES-GCM 加密。数据库索引保留记录类别、记录 ID 与时间戳。用量从记录汇总，清空调用记录时也会清空相应的本地统计。备份时先退出程序，备份整个数据目录，并单独保留外部指定的主密钥。Windows 默认使用当前用户的 DPAPI 保护主密钥，Linux 默认保存在权限为 0600 的 `master.key`。
- 「设置 → 诊断与关于」中的「软件更新」默认每天检查一次 GitHub 上的 Go 版正式发布，也可手动检查或关闭。新版提示只包含匹配当前系统和架构的版本，点击后打开发布页。请退出旧程序后替换可执行文件，保留原数据目录。
- 对话和模型列表始终要求有效的 API Key，本机访问也一样。健康检查只返回服务运行状态。

## 从源码构建

在仓库根目录进入 `Go/`，使用 Go 1.27.4 或更高版本。Web 控制台和字体均嵌入可执行文件，不需要 Node.js 构建步骤。隧道使用 [cloudflared](https://github.com/cloudflare/cloudflared) 的证书配置和生成的 RPC 协议定义。

```sh
cd Go
go test ./...
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o gggateway ./cmd/gggateway
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="-s -w -H windowsgui" -o GGGateway.exe ./cmd/gggateway
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o gggateway-arm64 ./cmd/gggateway
```

在仓库根目录执行 `python3 Go/tools/release.py`，会在 `Go/dist/` 生成三个独立程序、`ggg` 管理脚本、Compose 部署文件、环境变量示例和 `SHA256SUMS`。只构建一种架构时添加 `--target windows-amd64`、`--target linux-amd64` 或 `--target linux-arm64`。通过 `--repo 所有者/仓库名` 可修改更新检查的来源和镜像地址。

发布脚本和 Docker 构建会预先用 gzip 压缩控制台的文本资源。支持 gzip 的浏览器直接接收压缩内容，程序启动时无需解压。上面的 `go build` 命令直接嵌入源文件，方便本地开发。

Windows x64 的图标和显示缩放清单已打包在 `cmd/gggateway/resources_windows_amd64.syso` 中。修改共享图标或清单后，在 `Go/` 目录使用 ImageMagick 和 LLVM 运行 `sh tools/windows/resources.sh` 即可重新生成。常规构建不依赖这两个工具。

Web 字体使用 [Inter](https://github.com/google/fonts/tree/main/ofl/inter) 与 [Noto Sans SC](https://github.com/google/fonts/tree/main/ofl/notosanssc) 的字符子集，授权文本在 `web/fonts/`。
