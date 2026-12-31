<!--
NOTE FOR AI AGENTS & MAINTAINERS:
Do NOT append changelogs, release notes, or per-version history to README.md / README.zh-CN.md / README.ja.md.
Put release notes exclusively in docs/releases/vX.Y.Z.md and GitHub Releases.
Only make lightweight updates here if architecture, supported platforms, or deployment methods change, and keep EN / ZH / JA in sync.
See AGENTS.md for full documentation rules.
-->

<p align="center">
  <a href="README.md">English</a> &nbsp;·&nbsp; <strong>🌐 简体中文</strong> &nbsp;·&nbsp; <a href="README.ja.md">日本語</a>
</p>

<a href="https://newapi.zhaohua.fun/"><img width="100%" src="docs/assets/zhaohua-banner-zh.png" alt="朝花 AI" /></a>

**[朝花官网](https://newapi.zhaohua.fun/)** · **[模型广场与价格](https://newapi.zhaohua.fun/pricing)** · **[创建 API 密钥](https://newapi.zhaohua.fun/keys)**

用一把朝花密钥，在 GPT、Claude、Gemini 和 DeepSeek 之间切换。写文案、读文档、改代码，都能在同一个工作区完成。具体可用模型和费用请查看令牌所属分组。

> 本项目是基于 [MewHub](https://github.com/mizaawa/mewhub) 的独立定制版，由朝花于 2026-12-31 修改，按 [AGPL-3.0](LICENSE) 发布，不提供担保。上游发行包不是朝花版。

---

<div align="center">
  <img src="assets/images/icon.png" width="108" alt="朝花 AI" />
  <h1>朝花 AI</h1>
  <p>
    <strong>全平台 AI 对话与云端编程工作台</strong><br />
    <em>将灵动思考与远端工程，凝练于一处温润奶白的静谧空间。</em>
  </p>
  <p>
    <img src="https://img.shields.io/badge/%E5%B9%B3%E5%8F%B0-Android%20%7C%20iOS%20%7C%20Windows%20%7C%20Linux%20%7C%20macOS-6E5A4F?style=flat-square" alt="支持平台" />
    <img src="https://img.shields.io/badge/%E6%8A%80%E6%9C%AF%E6%A0%88-Flutter%20%26%20Go-02569B?style=flat-square" alt="Flutter and Go" />
    <a href="LICENSE"><img src="https://img.shields.io/badge/%E8%AE%B8%E5%8F%AF%E8%AF%81-AGPL--3.0-4A7C59?style=flat-square" alt="AGPL-3.0" /></a>
  </p>
  <p>
    <a href="#核心优势"><strong>核心优势</strong></a> ·
    <a href="#系统架构"><strong>系统架构</strong></a> ·
    <a href="#功能一览"><strong>功能一览</strong></a> ·
    <a href="#远端工作模式"><strong>工作模式</strong></a> ·
    <a href="#安全与隐私"><strong>安全隐私</strong></a> ·
    <a href="#快速上手与安装"><strong>快速安装</strong></a> ·
    <a href="#开发与构建"><strong>开发指南</strong></a>
  </p>
</div>

---

## 核心优势

<table>
  <tr>
    <td width="50%" valign="top">
      <h3>🎨 五端一体的温润原生体验</h3>
      功能参考 <a href="https://github.com/rikkahub/rikkahub">RikkaHub</a>，以 Flutter 独立重写并同时覆盖 <strong>Android、iOS、Windows、Linux 与 macOS</strong>。奶白色系搭配六种主题色与贯穿全程的细腻动画，兼顾手机手势、平板双栏与桌面可折叠三栏布局。
    </td>
    <td width="50%" valign="top">
      <h3>💻 一键切换对话与云端编程工作台</h3>
      按下 <kbd>Ctrl/Cmd</kbd>+<kbd>Shift</kbd>+<kbd>W</kbd> 即可切入<strong>远端工作模式</strong>，随时随地指挥部署在自己 VPS、NAS 或 Docker 上的 <strong>Codex CLI</strong>、<strong>Claude Code</strong> 与 <strong>OpenCode</strong> 独立实例，支持 SSH 一键部署、实时 Diff 审阅与 Shadow Git 回滚。
    </td>
  </tr>
  <tr>
    <td width="50%" valign="top">
      <h3>🔐 零泄漏加密金库与本地隐私主权</h3>
      本地密钥存于系统钥匙串 / Android Keystore，零统计零广告。远端工作模式通过 <strong>X25519 + HKDF-SHA256 + AES-256-GCM + Ed25519</strong> 端到端同步凭据；沙箱内 Agent 仅持有短期伪令牌（<code>mht_v1.*</code>），永远接触不到真实上游 Key。
    </td>
    <td width="50%" valign="top">
      <h3>🧠 四大原生协议与精细深度思考控制</h3>
      原生流式实现 <strong>OpenAI Chat</strong>、<strong>OpenAI Responses</strong>、<strong>Anthropic Messages</strong> 与 <strong>Google Gemini</strong>。支持逐模型思考强度（<code>Auto</code> → <code>Max</code> 及 GPT 专属 <code>Persistent</code>），按厂商精准转换参数并在多轮工具调用中保留签名与加密推理内容。
    </td>
  </tr>
  <tr>
    <td width="50%" valign="top">
      <h3>🧩 深度扩展生态与本地 2D/3D 绘图</h3>
      内置 Agent 工具循环（含免 Key Bing 等 11+ 联网搜索、网页读取与长期记忆）、支持 <strong>Streamable HTTP 与 SSE 的远程 MCP</strong> 实时开关抽屉、设备本地<strong>交互式二维/三维坐标系绘图</strong>，以及 SillyTavern V1–V3 角色卡与世界书导入。
    </td>
    <td width="50%" valign="top">
      <h3>⚡ 专为阅读与高频使用打磨的性能</h3>
      约 42fps 逐字流式落屏、左滑直达可搜索的<strong>全屏对话地图</strong>、原地选字与 Markdown / PNG 导出、后台多会话并发生成、SQLite WAL + O(1) 增量事件归约，并支持选择性 WebDAV 备份与多帧二维码配置迁移。
    </td>
  </tr>
</table>

---

## 系统架构

```mermaid
flowchart LR
    Client["朝花 AI 客户端 (Android / iOS / 桌面端)"]

    subgraph Chat["对话模式"]
        Proto["四大原生协议 (OpenAI / Responses / Claude / Gemini)"]
        Tools["本地工具循环与 2D/3D 坐标系绘图"]
        MCP["远程 MCP (Streamable HTTP / SSE)"]
    end

    subgraph Work["远端工作模式 (自有服务器)"]
        Daemon["mewhubd 零泄漏金库与协议桥接"]
        Codex["Codex CLI (:8443)"]
        Claude["Claude Code (:8445)"]
        OpenCode["OpenCode (:8447)"]
    end

    Client --> Proto
    Client --> Tools
    Client --> MCP
    Client -- "X25519 + AES-256-GCM 端到端加密" --> Daemon
    Daemon -- "mht_v1.* 伪令牌" --> Codex
    Daemon -- "mht_v1.* 伪令牌" --> Claude
    Daemon -- "mht_v1.* 伪令牌" --> OpenCode
```

---

## 功能一览

### 💬 多协议对话与自适应深度思考
- **四种协议原生流式**：OpenAI Chat Completions、OpenAI Responses、Anthropic Messages、Google Gemini。
- **任意第三方 API**：自定义 Base URL、请求路径、请求头与请求体，支持多 Key 轮询与余额查询；内置 **12 家供应商预设**（朝花 AI、OpenAI、Anthropic、Gemini、DeepSeek、OpenRouter、硅基流动、月之暗面、阿里云百炼、火山引擎、智谱、xAI），并支持本地 Ollama 与自定义网关。
- **精细思考强度**：六档滑动条（`Auto` / `Low` / `Medium` / `High` / `XHigh` / `Max`）与 GPT 专属 `Persistent` 档位，模型不支持时自动降级。自动适配 Claude adaptive thinking、OpenAI `reasoning.effort` / `experimental.persistent`、Gemini `thinkingConfig` 以及 DeepSeek / Qwen / GLM / Kimi 思考开关，折叠展示并完整回传加密推理与签名。
- **模型原生能力**：OpenAI / Claude / Gemini 内置联网搜索、Gemini URL 上下文与文生图模型调用。

### 🧰 工具调用、MCP、2D/3D 绘图与多模态
- **Agent 工具循环**：可开启运行前确认；支持 **11+ 联网搜索**（免 Key Bing、Tavily、Exa、Brave、Serper、Jina、智谱、博查、Perplexity、SearXNG、LinkUp）、网页读取、长期记忆、计算器、时间、剪贴板与设备信息。
- **远程 MCP**：兼容 Streamable HTTP 与 SSE，支持按工具粒度的开关控制；聊天输入框「+」内置实时连接状态抽屉，会话过期自动重连。
- **设备本地二维/三维坐标系绘图**：无需外部生图服务，本地投影渲染函数、圆与圆锥曲线、渐近线、线段、三维曲面与坐标点，预览及全屏均支持单指旋转、双指平移、捏合缩放与参数编辑。
- **多模态与文档解析**：支持图片、拍照及 PDF / Word / PPT / Excel / EPUB / 代码文档本地文本提取；配备交互式图片裁剪器（自由 / 原图 / 1:1 / 4:3 / 3:4 / 16:9 / 9:16 比例、双指缩放与旋转）。

### 📖 阅读体验、助手生态、备份与桌面端
- **沉浸阅读与流式书写**：消息延伸至输入区底部并附带悬浮追问建议；点击副标题快速切换模型；逐字落屏（中途停止保留已生成内容并可一键继续）；支持多会话后台并发生成（Android 后台持续流式与完成通知）。原地长按自由选字（「复制」可见文本 /「复制全部」保留 Markdown /「全选」），左滑打开可搜索的**全屏对话地图**，支持导出 Markdown / PNG（思考过程默认不导出）。
- **对话与存储管理**：置顶、侧滑删除与撤销、按助手筛选的高亮搜索、分支、分叉、收藏、上下文压缩、本对话用量面板，以及完整存储管理套件（批量清理会话、孤立附件清理、导出目录清理、缓存重置与 SQLite `VACUUM`）。
- **助手与 SillyTavern 兼容**：支持系统提示词变量、开场白、预设消息、消息模板、正则替换、世界书、模式注入、独立参数与背景图、聊天内快捷短语抽屉，以及 **SillyTavern V1–V3 角色卡（PNG / JSON）与世界书导入**。
- **备份与扫码迁移**：选择性 **WebDAV 备份中心**（全量 / 轻量预设、Isolate ZIP 压缩、分片流式上传与瞬态重试）与多帧 `MEWCFG1` 二维码循环传输（兼容 RikkaHub `ai-provider:v1:` 分享码，桌面端支持文本粘贴与 JSON 导入）。
- **桌面端三栏布局与快捷键**：Windows / Linux / macOS 采用可折叠 PC 三栏布局、居中可读列宽、原生滚动条、右键菜单及 IME 安全的 `Enter` 发送 / `Shift+Enter` 换行。

| 快捷键 | 功能 |
| :--- | :--- |
| <kbd>Ctrl/Cmd</kbd> + <kbd>Shift</kbd> + <kbd>W</kbd> | 切换对话模式 / 远端工作模式 |
| <kbd>Ctrl/Cmd</kbd> + <kbd>N</kbd> | 新建对话或工作任务 |
| <kbd>Ctrl/Cmd</kbd> + <kbd>,</kbd> | 打开设置 |
| <kbd>Enter</kbd> / <kbd>Shift</kbd> + <kbd>Enter</kbd> | 发送消息 / 换行（IME 安全） |

---

## 远端工作模式

在手机或桌面端随时指挥运行于**自有 Linux / macOS 服务器、VPS、家用 NAS 或 Docker 容器**上的 AI 编程智能体——代码、算力与运行环境完全留在你自己手中。

| 智能体实例 | 默认 HTTPS/WSS 端口 | Watchdog 本机端口 | 默认目录（Linux root） | 运维命令 | 多智能体协作 |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **OpenAI Codex CLI**（`--agent codex`） | `:8443` | `127.0.0.1:8444` | `/opt/mewhub` | `mewhubctl` | `✦ Ultra` 与 `Persistent` 档位 |
| **Anthropic Claude Code**（`--agent claude`） | `:8445` | `127.0.0.1:8446` | `/opt/mewhub-claude` | `mewhubctl-claude` | 独立 `UltraCode` 开关 |
| **OpenCode**（`--agent opencode`） | `:8447` | `127.0.0.1:8448` | `/opt/mewhub-opencode` | `mewhubctl-opencode` | 独立 `UltraCode` 开关 |

三个单智能体实例在端口、数据目录、systemd / launchd 服务与配对卡片上完全隔离，可在同一台服务器并行运行。

- **SSH 一键自动部署（`/work/deploy`）**：三智能体胶囊选择器、自动补齐依赖与 CLI、防火墙拦截自动回退保存，以及 `MewHub-WorkPack` 的 A/B 原子切换与回滚保护热更新。
- **零泄漏加密金库与协议桥接**：经 `X25519 + AES-256-GCM + Ed25519` 一键同步供应商、逐模型思考强度/能力指纹、MCP、Skills 与 GitHub Token；沙箱子进程永不接触真实密钥。
- **完整工程闭环**：项目 / 分支选择器、`_none` 临时工作区、L0–L3 风险审批（及可选 `full_bypass`）、服务端 SQLite FIFO 消息队列与三引擎通用纠偏、内联实时状态指示、汇总式**项目变更** Diff、Shadow Git 一键回滚、端口反代预览、节点 CPU / 内存实时监控、按节点自适应斜杠命令面板及三引擎通用 AI 会话标题生成。

📘 完整部署、架构与运维指南：[**docs/work-mode.md**](docs/work-mode.md#中文指南)  
📋 版本更新记录请前往 [**GitHub Releases**](https://github.com/mizaawa/mewhub/releases) 或 [**docs/releases/**](docs/releases/) 查看。

---

## 安全与隐私

- **系统级凭据保护**：API Key、WebDAV 密码与 MCP 请求头保存于系统钥匙串 / Android Keystore，不写入普通文件。
- **本地沙盒与零遥测**：所有数据仅保存在 App 沙盒内，无统计、无广告，只会请求你明确配置的地址。
- **严格传输安全与 E2EE**：默认仅允许 HTTPS（明文 HTTP 仅限本机回环地址用于本地模型）；自签远端工作节点支持 TLS SPKI TOFU 指纹校验与端到端加密同步。
- **权限按需申请**：相机、相册与通知仅在你使用对应功能时请求授权。

---

## 快速上手与安装

1. 按下方开发说明从源码构建朝花版。首次引导或「设置 → 供应商 → 朝花 AI」中，填入自己的朝花 API 密钥。
2. OpenAI Base URL: `https://newapi.zhaohua.fun/v1`
3. **立即开始**：直接开启多模型对话，或按下 <kbd>Ctrl/Cmd</kbd>+<kbd>Shift</kbd>+<kbd>W</kbd> 进入**远端工作模式**通过 SSH 一键部署编程智能体。

| 平台 | 发布包命名规则 | 安装说明 |
| :--- | :--- | :--- |
| **Android** | `ZhaoHuaAI-<version>-android-arm64-v8a.apk` | 大多数手机首选；不确定可下载 `*-universal.apk`（同步提供 `.aab`） |
| **iOS** | `ZhaoHuaAI-<version>-ios-unsigned.ipa` | 未签名包，可使用 AltStore / SideStore / Sideloadly / TrollStore 自签安装 |
| **Windows x64** | `ZhaoHuaAI-<version>-windows-x64.zip` | 便携版 ZIP，解压后直接运行 |
| **Linux x64** | `ZhaoHuaAI-<version>-linux-x64.tar.gz` | 内含 `bundle/`、`mewhub` launcher, `install.sh`, `mewhub.desktop` 与应用图标 icon |
| **macOS** | `ZhaoHuaAI-<version>-macos.zip` | 未签名 `ZhaoHuaAI.app`；首次打开请右键 → **打开（Open）**，或在终端执行 `xattr -cr ZhaoHuaAI.app` |

**远端工作模式服务端（Linux / macOS）：** 推荐在 App 内使用 **SSH 一键自动部署**，也可直接在服务器执行一键安装脚本：

```bash
# 部署 Codex CLI（:8443）；也支持 --agent claude --port 8445 或 --agent opencode --port 8447
curl -fsSL https://github.com/mizaawa/mewhub/releases/latest/download/install-work.sh | bash -s -- --agent codex --port 8443
```

---

## 开发与构建

**环境要求：** Flutter `3.47+`、Dart `3.13+`、Go `1.24+`（`server/`）。支持 Android 7.0+（API 24）、iOS 15.0+、Windows x64、Linux x64 与 macOS（Windows / Linux 本地数据库使用 `sqflite_common_ffi`）。

```bash
# Flutter 客户端
flutter pub get
flutter analyze
flutter test
flutter run

# Go 远端工作模式服务端
cd server && go test -race ./...
```

<details>
<summary><strong>📦 维护者发布流程与签名 Secrets</strong></summary>

> [!NOTE]
> **文档规范：** 更新日志与单版本包体清单请仅写入 `docs/releases/vX.Y.Z.md` 与 GitHub Releases，**不要**把更新日志追加到 README 中；仅当架构、支持平台或部署方式发生变化时再轻量更新（详见 [AGENTS.md](AGENTS.md)）。

1. 修改 `pubspec.yaml` 中的 `version`。
2. 打标签并推送：`git tag vX.Y.Z && git push origin vX.Y.Z`。
3. `Release` 工作流等待 Android、iOS、Windows、Linux、macOS 与四架构 `MewHub-WorkPack`（Linux / macOS）全部构建通过后，将全部产物与合并后的 `SHA256SUMS.txt` 上传到草稿并逐一核验服务端 Digest，通过后才公开版本。如需单独发布服务端拓展包热修，可推送 `work-vX.Y.Z.N`（自动以 `--latest=false` 发布，不影响 App 更新检查）。

若单端任务失败，在 Actions 中重跑失败任务即可；不要提前在 Releases 页面公开草稿。已公开版本的附件不会被工作流覆盖。

首次发布前，请在仓库 **Settings → Secrets and variables → Actions** 配置以下 Secrets（CI 主分支 APK 与 Release APK / AAB 共用同一份 JKS；缺少任意必填项会导致构建失败，避免发布无法覆盖升级的临时签名包）：

| Secret | 说明 |
| :--- | :--- |
| `ANDROID_KEYSTORE_BASE64` | JKS 文件的单行 Base64；PowerShell：`[Convert]::ToBase64String([IO.File]::ReadAllBytes((Resolve-Path .\release.jks)))` |
| `ANDROID_KEYSTORE_PASSWORD` | keystore 密码 |
| `ANDROID_KEY_ALIAS` | key 别名 |
| `ANDROID_KEY_PASSWORD` | key 密码 |
| `WORKPACK_ED25519_PRIVATE_KEY` | *（可选）* WorkPack 清单 Ed25519 签名私钥（Base64 或 Hex）；未配置时自动跳过 `.sig` 生成，仍保留严格 SHA-256 校验 |

请妥善备份原始 JKS 与密码并在后续版本持续沿用。此前使用临时 debug 签名安装的 APK 切换到固定签名时需卸载一次；此后同签名且 `versionCode` 不低于已安装版本即可覆盖升级。PR 仅检查 debug 签名构建，不上传可安装 APK。

如需首次生成 JKS：

```bash
keytool -genkeypair -keystore release.jks -storetype JKS -alias mewhub -keyalg RSA -keysize 4096 -validity 10000
```

CI 与 Release 使用独立构建号；跨渠道安装时请确认新 APK 的 `versionCode` 更高。

</details>

---

## 开源许可与致谢

本项目采用 **[AGPL-3.0](LICENSE)** 许可证。

朝花 AI 的功能设计参考自 **[RikkaHub](https://github.com/rikkahub/rikkahub)**（AGPL-3.0）；本仓库为独立的跨平台 Flutter 与 Go 实现。
