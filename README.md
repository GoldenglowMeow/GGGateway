<p align="center">
  <img src=".github/assets/AppIconRounded.png" alt="GG Gateway" width="96" />
</p>

<h1 align="center">GG Gateway</h1>

<p align="center">
  支持 iOS、Android、Windows 和 Linux 的 Google AI Studio 本地 API 网关
</p>

<p align="center">
  <strong>iOS 17.0+</strong> · <strong>Android 8.0+</strong> · <strong>Windows x64</strong> · <strong>Linux x64 / ARM64</strong> · <a href="LICENSE">GNU AGPL-3.0</a>
</p>

GG Gateway 将 Google AI Studio 网页登录态转换为标准的 **OpenAI / Gemini** 接口，支持本机、同局域网以及通过内置 Cloudflare Tunnel 的公网 HTTPS 调用。

---

## 下载与安装

前往 [GitHub Releases](../../releases)，在对应平台版本的 **Assets** 中下载安装包：

- **iOS**（需 iOS 17.0 及以上）：下载未签名 `.ipa`，使用 SideStore、Sideloadly、AltStore 或其他自签工具安装。
- **Android**（Android 8.0 / API 26 及以上）可直接安装已签名的 `.apk`。启动网关还需要支持[网页消息监听](#android-webview-兼容说明)的系统 WebView。
- **Windows x64**：在 Go 版发布页下载 `GGGateway-Windows-amd64-v<版本>.exe`，双击打开内置管理面板，关闭窗口后仍可通过系统托盘管理。需要浏览器访问时，在「设置 → 服务与接入」中开启 Web 管理。
- **Linux x64 / ARM64** 可在 Go 版发布页下载对应架构的可执行文件。服务器可用 [ggg 一键安装](Go/README.md#使用-ggg-一键安装)或下载 `compose.yaml` 自行部署。[NAS 图形界面部署](Go/README.md#在-nas-图形界面中部署)只需导入 `compose.nas.yaml`。

Windows 和 Linux 共用 Go 版，按 `go-v*` 标签独立发布。浏览器要求、网页登录、Docker 部署与反向代理配置见 [Windows / Linux 使用指南](Go/README.md)。

---

## 快速上手

1. **添加账号**：打开「账号 → 添加账号」，通过「网页登录」完成 Google 登录，或使用「导入 Cookie」粘贴已导出的登录态。Go 版在「账号池」中添加账号，服务器模式和远程访问时使用 Cookie。
2. **启动服务**：在「概览」页点击启动按钮，等待服务进入「运行中」状态。
3. **复制地址与密钥**：
   - **同机调用**：在「概览」页直接复制 `Base URL`（默认 `http://127.0.0.1:18080`）与 `API Key`。
   - **局域网设备调用**：先在「设置 → 服务与接入」开启「允许局域网访问」，再回到「概览」页复制「局域网地址」与 `API Key`。如需在 IP 变化后沿用同一地址，可再开启「局域网域名（mDNS）」，复制形如 `http://gg-a7k2.local:18080` 的地址。客户端无法解析 `.local` 时仍可使用 IP。
   - **公网访问**：在 Cloudflare 后台创建 Tunnel 并将公网域名指向 `http://127.0.0.1:18080`，在「设置 → 服务与接入 → Cloudflare Tunnel」粘贴 Token 或完整 `cloudflared` 安装命令并开启隧道，连接成功后在「概览」页复制「公网地址」与 `API Key`。
4. **配置客户端**：参照下表在客户端填入对应格式的 Base URL 与 API Key，拉取模型列表即可调用。

### 本地接口速查

默认端口为 `18080`（可在「设置」中自定义），鉴权支持 `Authorization: Bearer <API Key>`、`x-api-key: <API Key>`、`x-goog-api-key: <API Key>` 或查询参数 `?key=<API Key>`。

| 协议 | 模型列表 | 对话 / 生成接口 | 常见客户端 Base URL 填法 |
| --- | --- | --- | --- |
| **OpenAI Chat Completions** | `GET /v1/models` | `POST /v1/chat/completions` | `http://<地址>:<端口>/v1` |
| **OpenAI Responses** | `GET /v1/models` | `POST /v1/responses` | `http://<地址>:<端口>/v1` |
| **Gemini GenerateContent** | `GET /v1beta/models` | `POST /v1beta/models/{model}:generateContent`<br>`POST /v1beta/models/{model}:streamGenerateContent` | `http://<地址>:<端口>` |
| **Gemini Interactions** | `GET /v1beta/models` | `POST /v1/interactions`<br>`POST /v1beta/interactions` | `http://<地址>:<端口>` |

模型 ID 以 `pg-` 开头。可在 ID 末尾追加 `-search`，让模型按需使用 Google 搜索，也可追加模型支持的思考档位 `-minimal` / `-low` / `-medium` / `-high` / `-xhigh`。两种后缀可任意排序，例如 `pg-gemini-4-neon-high-search` 和 `pg-gemini-4-neon-search-high` 等效，调用记录统一显示后者。

默认仅列出基础模型。在「设置 → 服务与接入 → 模型列表」中可分别开启思考档位和 Google 搜索后缀，两项都开启后还可选择列出组合后缀。关闭这些选项仍可手动使用后缀。

### Responses 和 Interactions

两个接口都由客户端管理对话历史。下面的请求体适用于这两个接口。将 `model` 换成模型目录里可用的 ID，加入 `"stream": true` 即可接收 SSE 事件。

```json
{"model":"pg-gemini-3.8-flash","input":"你好","store":false}
```

- **多轮对话**时，把之前的输入和模型输出按顺序放进下一次请求的 `input` 数组。Responses 追加 `output` 条目，Interactions 追加 `steps`。流式调用 Interactions 时，请从步骤事件组装历史。
- **工具调用**时，保留模型返回的完整调用条目，再追加对应的 `function_call_output` 或 `function_result`，用 `call_id` 关联原调用。
- `store` 可省略或设为 `false`。传入 `store: true`、`background: true`、`previous_response_id`、`previous_interaction_id` 或仅引用已存条目会返回 HTTP 400。网关不提供按 ID 读取、续接、取消或删除会话的接口。默认情况下，断开请求会中断当前生成。
- 可用模型以网关目录为准。Interactions 使用 `steps` 格式，不提供托管 Agent 或后台任务。调用记录和「请求与响应」仍由本地设置控制，`store` 不改变它们的保存策略。

### 回放响应

在「设置 → 请求与响应」开启保存后，点开「最近调用」「调用记录」或「请求与响应」中的一条记录，选择「回放响应」。确认后，5 分钟内第一条使用**同一 API Key、模型、协议和返回方式**的有效生成请求会直接收到原回答。响应仅回放一次，网关不再请求上游。模型后缀按统一顺序匹配，非流式、SSE、JSON 流分别匹配。

- **不比较请求内容。** 如果多个客户端共用同一个 API Key，其他客户端也可能先收到这条回答。工具调用可能被客户端再次执行。
- 地区限制暂停上游调用时，仍可回放本地保存的响应。未匹配的生成请求仍返回地区暂停提示。
- 一次只能等待一条响应，可在概览或记录页取消。服务停止、原记录清除或过期、原 Key 停用、删除或更换都会取消等待。
- 仅支持新版保存的完整响应。旧记录、截断或生成失败的响应、本机免密请求和回放产生的调用均不能作为回放来源。
- 「客户端断开后继续接收」默认关闭。开启后，客户端断开时，网关只尝试收完已发出完整请求的这一轮，仍可能消耗额度。排队或上传中的请求会取消，断线后不会重试、切号或发起续写。客户端主动停止也可能触发。每条最多接收 10 分钟，同时最多 4 条，可在调用详情停止。断开的调用仍记为 499，显示「响应已保存」后可以回放。

---

## 核心特性

- **四种生成接口**
  - OpenAI Chat Completions、Responses 与 Gemini GenerateContent、Interactions 共用本地端口、鉴权和账号调度。
  - 支持流式 / 非流式响应、函数工具调用、图片多模态输入、模型内置 Google 搜索、思考等级控制以及长输出自动续写。
- **签名模式**
  - **轻量 WAA 桥接（默认）**：仅在极简空壳 WebView 中运行官方 WAA 签名脚本，免加载完整 AI Studio 网页，启动快、内存占用低。
  - **完整网页兼容**（移动端）：在后台加载完整 AI Studio 网页并挂钩签名，轻量模式出现异常时可在设置中切回兜底。
  - **Go 版**使用独立的 Chromium 浏览器运行轻量 WAA 桥接，支持空闲休眠。桌面和手机浏览器均可使用 Web 控制台。
- **多账号池与自动调度**
  - 支持网页登录与 Cookie 导入（浏览器导出的 JSON 数组、键值对 JSON、原始 HTTP Cookie 请求头，Android 和 Go 版另支持 Netscape 文件）。
  - 支持粘性调度 / 轮询调度、拖拽调整顺位、模型级与账号级冷却、失败自动重试与自动切号，以及按账号等级自动合并可调度模型目录。
- **每日额度追踪**
  - 按太平洋时间零点周期统计各模型在单账号与全池的调用次数、Token 消耗及剩余次数，支持自定义或通过 JSON 导入导出配额上限。
- **移动端后台保活**
  - **iOS**：支持无声音频、画中画与定位服务三种后台保活方式，默认使用无声音频。
  - **Android**：默认仅基于前台服务维持后台运行，建议在「设置 → 后台运行」配置忽略电池优化与悬浮窗保活。
- **内置 Cloudflare Tunnel 公网隧道**
  - 原生内置 Cloudflare Named Tunnel 客户端，支持直接粘贴 Token 或完整安装命令，可配置 1–4 条连接，支持切网自动重连与流式心跳保活。
  - 默认关闭，开启时强制要求配置 API Key。
- **本地观测与排障**
  - 可记录运行日志、调用记录，以及可选的原始请求与响应报文。

---

## Android WebView 兼容说明

启动网关需要系统启用支持 `WEB_MESSAGE_LISTENER` 的 WebView。部分 Android 8 和 9 设备预装的 WebView 版本较旧，可能需要先更新。应用会根据可用能力自动选择兼容模式。

- **支持 `MULTI_PROFILE` 的较新系统 WebView**：各账号使用完全独立的 WebView 存储，支持全部功能（完整网页模式另需 `DOCUMENT_START_SCRIPT`）。
- **缺少 `MULTI_PROFILE` 但支持 `GET_COOKIE_INFO` 的旧版 WebView**：自动使用轻量 WAA 桥接，支持逐个网页登录或导入 Cookie，登录态按账号独立加密保存并支持多账号调度。
- **仅提供普通 `CookieManager` 的更老 WebView**：自动使用轻量 WAA 桥接，支持逐个网页登录（登录完成后从内置浏览器提取 Cookie 存入独立账号存储并清理默认浏览器）或导入 Cookie 参与多账号调度。
- **不支持 `WEB_MESSAGE_LISTENER`**：请先更新系统 WebView；可通过 `adb shell dumpsys webviewupdate` 查看当前生效的 WebView 包名与版本。

---

## 项目结构

```text
.
├── iOS/                 # SwiftUI 原生 iOS 工程（XcodeGen + XCTest）
├── Android/             # Kotlin + Jetpack Compose 原生 Android 工程（gateway + app）
├── Go/                  # Windows 与 Linux 网关、Web 控制台和容器部署
├── shared/              # 共享资源（应用图标、完整网页挂钩脚本、默认站点 Key）
├── .github/workflows/   # 自动化测试与独立发布（ios-v* / android-v* / go-v*）
└── LICENSE              # GNU AGPL-3.0 协议
```

---

## 本地构建

### Windows / Linux

使用 Go 1.27.4 及以上版本，在仓库根目录执行 `python3 Go/tools/release.py` 即可生成 Windows x64、Linux x64 和 ARM64 可执行文件及校验单。单独构建某个平台和容器的步骤见 [Go 版构建说明](Go/README.md#从源码构建)。

### iOS

环境要求：macOS、Xcode 16+ 与 [XcodeGen](https://github.com/yonaskolb/XcodeGen)。

```sh
cd iOS
xcodegen generate --spec project.yml
```

生成 `GGGateway.xcodeproj` 后即可在 Xcode 中打开运行，或使用命令行构建并打包未签名 `.ipa`：

```sh
xcodebuild \
  -project GGGateway.xcodeproj \
  -scheme GGGateway \
  -configuration Release \
  -sdk iphoneos \
  -destination "generic/platform=iOS" \
  -derivedDataPath build/DerivedData \
  CODE_SIGNING_ALLOWED=NO \
  CODE_SIGNING_REQUIRED=NO \
  CODE_SIGN_IDENTITY="" \
  DEVELOPMENT_TEAM="" \
  build

rm -rf build/Payload build/GGGateway-iOS.ipa
mkdir -p build/Payload
cp -R build/DerivedData/Build/Products/Release-iphoneos/GGGateway.app build/Payload/
(cd build && zip -qry GGGateway-iOS.ipa Payload)
```

- 产物路径：`iOS/build/GGGateway-iOS.ipa`。
- `Debug` 配置使用 `com.gggateway.app.dev`，显示名为 `GG Gateway Dev`，可与正式版 `com.gggateway.app`（`GG Gateway`）同机共存。

### Android

环境要求：JDK 17、Android SDK 36、Build Tools 35.0.0。

```sh
cd Android
./gradlew :gateway:test :app:assembleDebug
```

- `Debug` 产物位于 `Android/app/build/outputs/apk/debug/app-debug.apk`，包名为 `com.gggateway.app.dev`，显示名为 `GG Gateway Dev`，可与正式版 `com.gggateway.app`（`GG Gateway`）同机共存、数据完全隔离。
- 构建正式签名包时，配置 `ANDROID_KEYSTORE_PATH`、`ANDROID_KEYSTORE_PASSWORD`、`ANDROID_KEY_ALIAS`、`ANDROID_KEY_PASSWORD` 四个环境变量后执行 `./gradlew :app:assembleRelease`。

---

## 隐私、安全与声明

- **默认本机运行**：原生程序默认仅监听本机回环地址，Docker Compose 默认也只向本机发布端口。可选开启局域网访问或自建 Cloudflare Tunnel。检查更新时会访问 GitHub。
- **本地安全存储**：移动端使用系统级安全存储，Go 版按记录加密保存数据。日志与请求头会自动隐去密钥和 Cookie，原始报文保存默认关闭。
- **免责声明**：本项目为独立开源工具，与 Google 无任何关联。本项目仅供个人学习、研究与本地开发测试使用，使用前请确保遵守 Google AI Studio 相关服务条款及所在地区的法律法规。

## 开源协议

本项目采用 [GNU Affero General Public License v3.0 (AGPL-3.0)](LICENSE) 开源协议。
