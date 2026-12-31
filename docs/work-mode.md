# MewHub Work Mode / 远端工作模式部署与使用指南

> [中文指南](#中文指南) · [English Guide](#english-guide)

---

## 中文指南

**MewHub 远端工作模式（Work Mode）** 允许你在手机（Android / iOS）或桌面端（Windows / Linux / macOS）随时指挥部署在自己服务器（VPS、家用 NAS、Linux 主机、macOS 或 Docker 容器）上的 AI 编程代理（内置支持 **OpenAI Codex CLI**、**Anthropic Claude Code** 与 **OpenCode** 三种独立实例），实现代码检索、多文件重构、终端执行、L0–L3 风险审批与 `full_bypass` 完全放行、`Ultra` 多智能体协作、云端消息队列与全引擎通用纠偏、Agents/Skills 管理、按节点自适应斜杠命令面板、Git/GitHub PR 闭环、Diff 审阅、Shadow Git 一键回滚、端口反代预览、节点系统监控、存储与缓存清理、带重复更新保护（`already_up_to_date`）的版本管理以及零密钥泄漏的多入站协议桥接。

- **你的代码与算力留在你自己的服务器**；
- **你的 API Key 与 GitHub Token 通过端到端加密（X25519 + HKDF-SHA256 + AES-256-GCM + Ed25519）同步到远端零泄漏金库**，沙箱内的 Agent 与工具子进程只能持有短期会话伪令牌（`mht_v1.*`），永远接触不到真实上游 Key；
- **安装与实时热更新使用同一份 GitHub Release 统一拓展包（`MewHub-WorkPack`）**，支持 A/B 原子切换与两阶段试用期自动回滚。

---

### 1. 系统要求与单实例单智能体隔离架构

| 维度 | 最低要求 | 推荐配置 |
|---|---|---|
| **操作系统与架构** | Linux `x86_64` / `arm64`，macOS `arm64` / `x86_64`（其他架构自动源码编译） | Ubuntu 22.04 / 24.04 LTS、Debian 12、macOS 14+ |
| **内存** | 1 GB RAM（低于 2 GB 自动进入低内存模式） | 2 GB+ RAM |
| **磁盘** | 2 GB 可用空间 | 10 GB+ 可用空间 |
| **网络** | 开放一个 TCP 端口（Codex CLI 默认 `8443`，Claude Code 默认 `8445`，OpenCode 默认 `8447`）或配合 Tailscale / Cloudflare Tunnel | 公网 IP / 域名 / Tailscale |

> **自动依赖补全**：一键安装脚本会自动检测 `apt-get` / `dnf` / `yum` / `apk` / `pacman` / `brew`，补齐 `curl`、`tar`、`gzip`、`ca-certificates`、`git`、`tmux`、`bubblewrap`，并在 Ubuntu 24.04+ 自动配置 `bwrap` 的 AppArmor 策略。对于 **Claude Code** 实例，`install-work.sh` 会自动检测 Node.js `>= 18`（缺失或版本过低时自动安装 Node.js LTS `22.14.0`），并安装 `@anthropic-ai/claude-code@latest`（失败或传入 `--mirror` 时自动回退 `https://registry.npmmirror.com`），软链到 `$MEWHUB_HOME/bin/claude`；对于 **OpenCode** 实例，会确保 Node.js 就绪并优先安装 `@opencode/cli@latest`（失败时回退 `opencode-ai@latest` 及 npmmirror），软链到 `$MEWHUB_HOME/bin/opencode`；**Codex CLI** 实例不会安装上述 npm CLI。

#### 隔离实例对照表

每个 `mewhubd` 实例严格绑定**单一编程智能体**（`--agent codex`、`--agent claude` 或 `--agent opencode`），端口、目录、系统服务与配对卡片完全隔离。各实例的 `mewhub-watchdog` 均默认占用 `listenPort + 1` 的本机回环地址，因此三者依次使用 `8443/8444`、`8445/8446`、`8447/8448`，互不冲突。

| 隔离维度 | Codex CLI（`--agent codex`，默认） | Claude Code（`--agent claude`） | OpenCode（`--agent opencode`） |
|---|---|---|---|
| **公网 HTTPS/WSS 端口** | `8443` | `8445` | `8447` |
| **Watchdog 本机端口** | `127.0.0.1:8444` | `127.0.0.1:8446` | `127.0.0.1:8448` |
| **默认 `$MEWHUB_HOME`（Linux root）** | `/opt/mewhub`（DataDir：`/var/lib/mewhub`） | `/opt/mewhub-claude`（DataDir：`/opt/mewhub-claude/data`） | `/opt/mewhub-opencode`（DataDir：`/opt/mewhub-opencode/data`） |
| **默认 `$MEWHUB_HOME`（非 root / macOS）** | `~/.local/share/mewhub` | `~/.local/share/mewhub-claude` | `~/.local/share/mewhub-opencode` |
| **systemd 单元** | `mewhub-watchdog.service` | `mewhub-watchdog-claude.service` | `mewhub-watchdog-opencode.service` |
| **launchd plist** | `com.mizaawa.mewhubd.plist` | `com.mizaawa.mewhubd.claude.plist` | `com.mizaawa.mewhubd.opencode.plist` |
| **Docker 容器名** | `mewhub-work` | `mewhub-work-claude` | `mewhub-work-opencode` |
| **运维命令** | `mewhubctl`（或 `mewhubctl --agent codex`） | `mewhubctl-claude`（或 `mewhubctl --agent claude`） | `mewhubctl-opencode`（或 `mewhubctl --agent opencode`） |
| **默认引擎 ID** | `codex-appserver` | `claude-code` | `opencode` |

---

### 2. 部署服务端（`/work/deploy`）与连接节点（`/work/pair`）

MewHub 将服务器部署与节点配对拆分为两个职责清晰的独立页面（v2.5.0 起支持三智能体紧凑胶囊选择器）：

- **服务端部署中心（`/work/deploy`）**：Step 1 提供紧凑三智能体胶囊选择器（**Codex CLI** / **Claude Code** / **OpenCode**）及默认折叠、点击展开的详情说明面板；下方分为两个标签页：
  - **SSH 自动部署（推荐）**：填写服务器 IP / 域名、SSH 端口（默认 `22`）、用户名（默认 `root`）及认证方式（**密码** 或 **SSH 私钥 PEM**，支持文件导入与密码短语），选择目标智能体与监听端口（`8443` / `8445` / `8447`）、域名、GitHub 镜像前缀、Docker 隔离与工具链。内置 **自动写入节点** 开关（默认开启，支持 `hostOverride` / `portOverride` 与一键写入节点提示）；重部署已有节点时通过 `hasExistingSecret` 正确保留或轮换本地密钥。内置 `WorkSshDeployer`（`dartssh2`）自动执行：连接探测 → 依赖安装（Claude Code / OpenCode 含 Node.js 与对应 CLI）→ 下载 `MewHub-WorkPack`（直连失败自动回退镜像）→ 运行 `install-work.sh --agent <codex|claude|opencode> --port <port>` → 调用对应实例的 `mewhubctl --agent <codex|claude|opencode> pair` → **自动完成 HTTPS 配对并写入节点**（若外部防火墙拦截端口则自动回退保存未绑定节点配置）。部署完成卡片提供一键续装其余两个智能体的快捷按钮。
  - **手动脚本部署**：按所选智能体实时生成一键 `curl` 安装命令、离线 `--bundle` 命令与对应实例的 `mewhubctl` 速查表。
- **连接节点页（`/work/pair`）**：专注于连接**已部署好**的远端节点（扫终端二维码、粘贴 `mewhub://pair/v1` 配对链接或极简三项手动填表，含 TLS SPKI TOFU 指纹核对与首次 E2EE 同步白名单），顶部提供跳转 `/work/deploy` 的入口。

在节点详情页可使用 **「SSH 远程维护」**，按节点所属实例自动定向执行 `status`、`doctor`、`journalctl -u <unit> -n 60 --no-pager` 与重启对应服务。

#### 2.1 在同一台服务器上并行运行 Codex CLI、Claude Code 与 OpenCode

只需针对三种智能体**分别执行一次部署**即可并存，端口、数据目录、系统服务、配对卡片与默认节点名互不冲突：

```bash
# 1. 部署 Codex CLI（默认 :8443，watchdog :8444，/opt/mewhub）
curl -fsSL https://github.com/mizaawa/mewhub/releases/latest/download/install-work.sh \
  | bash -s -- --agent codex --port 8443

# 2. 部署 Claude Code（默认 :8445，watchdog :8446，/opt/mewhub-claude）
curl -fsSL https://github.com/mizaawa/mewhub/releases/latest/download/install-work.sh \
  | bash -s -- --agent claude --port 8445

# 3. 部署 OpenCode（默认 :8447，watchdog :8448，/opt/mewhub-opencode）
curl -fsSL https://github.com/mizaawa/mewhub/releases/latest/download/install-work.sh \
  | bash -s -- --agent opencode --port 8447
```

使用 **SSH 自动部署** 时同样只需在 `/work/deploy` 依次以 **Codex CLI**（`8443`）、**Claude Code**（`8445`）与 **OpenCode**（`8447`）各部署一次（完成卡片提供一键续装其余两个智能体），App 会以独立 `nodeId` 同时管理三台逻辑节点。

#### 2.2 手动 CLI 镜像与常用参数

国内网络镜像加速安装（示例以 OpenCode 为例，Codex CLI 改为 `--agent codex --port 8443`，Claude Code 改为 `--agent claude --port 8445`）：

```bash
curl -fsSL https://ghproxy.net/https://github.com/mizaawa/mewhub/releases/latest/download/install-work.sh \
  | bash -s -- --agent opencode --port 8447 --mirror https://ghproxy.net/
```

常用可选参数：

| 参数 | 说明 |
|---|---|
| `--agent <codex\|claude\|opencode>` | 选择部署的编程智能体实例（默认 `codex`；兼容 `codex-cli`、`claude-code`、`open-code`、`open_code`、`opencode-ai`） |
| `--port <端口>` | 指定 HTTPS/WSS 监听端口（`codex` 默认 `8443`，`claude` 默认 `8445`，`opencode` 默认 `8447`） |
| `--domain <域名>` | 绑定域名以启用域名 TLS 证书（不填则自动生成包含公网 IPv4/IPv6 SAN 的自签证书并输出 SPKI 指纹） |
| `--mirror <前缀>` | GitHub 下载镜像前缀（如 `https://ghproxy.net/`；Claude Code / OpenCode 的 npm 安装会自动回退 `registry.npmmirror.com`） |
| `--with-docker` | 自动安装并启用 Docker 容器级强隔离（`Tier-S`） |
| `--with-dev-tools` | 一并安装常用开发工具链（`python3`、`nodejs`/`npm`、`ripgrep`、`gcc`） |
| `--skip-toolchains` | 跳过默认 Go / Node.js 自动安装（Claude Code / OpenCode 需要 Node.js 时仍会确保就绪） |
| `--go-version` / `--node-version` | 自定义自动安装的 Go（默认 `1.24.3`）/ Node.js LTS（默认 `22.14.0`）版本 |
| `--bundle <tar.gz>` | 离线安装已提前下载的 `MewHub-WorkPack-*.tar.gz` |
| `--home <路径>` | 自定义 `$MEWHUB_HOME`（未指定时按智能体使用 `/opt/mewhub`、`/opt/mewhub-claude` 或 `/opt/mewhub-opencode`） |
| `--non-interactive` | 非交互静默模式，适合自动化脚本与 CI |

安装完成后，`mewhubctl` 会自动启动对应的 watchdog 与 `mewhubd` 系统服务，并在终端打印**连接卡片与配对二维码**（含服务器地址、验证密钥 `mew_live_*` 以及 TLS 证书 SPKI 短指纹 `XXXX-XXXX-XXXX-XXXX`）。

---

### 3. 单活动云电脑节点、项目与 `_none` 临时模式

- **严格单活动节点模型**：App 仅保持并同步当前选中的一台活动云电脑（`activeNodeId`）。切换节点（例如在 `:8443` Codex CLI 与 `:8445` Claude Code 之间切换）会自动断开其他连接，自动同步目标节点的默认引擎、CLI 版本徽章与斜杠命令面板，并拉取项目、Skills 与完整会话历史（无 20 条上限，服务端与本地 SQLite 均按 `pinned DESC, updated_at DESC` 排序）。
- **快捷节点切换**：
  - 聊天顶栏 `>_` 区域保留进入工作模式按钮，并新增快捷节点切换箭头（长按同样可唤出悬浮切换器）；
  - 工作模式下，主侧边栏隐藏「今日 Token」统计卡，替换为 `SidebarQuickNodeSwitcher`；
  - 工作侧边栏仅展示当前活动节点的项目与历史会话，支持搜索、筛选与下拉刷新。
- **工作区项目与 `_none` 无项目模式**：
  - `POST /api/v1/workspaces` 支持三种模式：`clone`（从 GitHub 仓库拉取，可选分支）、`create`（新建目录并可选 `git_init`）与 `existing`（绑定服务器已有路径）；`DELETE /api/v1/workspaces/{wid}` 移除项目登记。
  - **`_none` 临时工作区**：保留虚拟工作区 ID（映射服务端 `$DATA_DIR/scratch`），无需绑定 Git 仓库即可随时发起临时任务；`_none` 不可删除。
- **GitHub 凭据与 E2EE 同步**：在 **「设置 → 云电脑与远端开发 → GitHub 集成」**（`/work/github`）配置 PAT 后，密钥仅写入本地 `mewhub.work.secrets.v1`，启用同步时经 E2EE Secret Plane（`github_auth:default`）推送至节点金库。执行克隆、拉取、推送与创建 PR 时，服务端使用临时 `0700` `GIT_ASKPASS` 脚本注入令牌并在完成后立即销毁。

---

### 4. 安全架构、Claude Code 零泄漏桥接、审批策略与 `full_bypass` 警告

#### 4.1 零泄漏金库（Zero-Leak Vault）与预算熔断

- **两种金库模式**：`machine_sealed`（默认，本地 `0600` 32 字节 VMK 加密 `secrets.vault.enc`）与 `ram_only`（纯内存零落盘）。
- **短期会话伪令牌与脱敏**：沙箱会话仅获得 `mht_v1.<sid>.<hex>` 伪令牌；真实 API Key 与 GitHub Token 均被纳入滑动尾缓冲脱敏器（覆盖原文、Base64、URL 编码、JSON `\/` 转义）。
- **预算熔断**：超额返回 HTTP `402 (mewhub_budget_exceeded)`，可通过 `POST /api/v1/sessions/{sid}/budget/topup` 一键追加单轮额度。

#### 4.2 内置 Claude Code 零泄漏金库桥接与跨供应商路由（v2.4.0）

- **回环桥接认证与去遥测**：`mewhubd` 启动 `claude` 子进程时自动注入 `ANTHROPIC_BASE_URL=http://<ProxyAddr>/p/<ProviderID>`（自动去除尾部 `/v1`）与 `ANTHROPIC_API_KEY=<SessionToken>`（`mht_v1.*`），清除残留 `ANTHROPIC_AUTH_TOKEN` 与所有真实上游 API Key，避免触发交互式 OAuth 登录；同时设置 `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1`、`DISABLE_TELEMETRY=1`、`DISABLE_ERROR_REPORTING=1`、`DISABLE_AUTOUPDATER=1` 与 `NO_PROXY=127.0.0.1,localhost,::1`。
- **跨供应商模型路由**：将 `ANTHROPIC_MODEL`、`ANTHROPIC_SMALL_FAST_MODEL`、`ANTHROPIC_DEFAULT_HAIKU_MODEL`、`ANTHROPIC_DEFAULT_SONNET_MODEL` 与 `ANTHROPIC_DEFAULT_OPUS_MODEL` 全部固定为当前选定模型 ID，确保子智能体与后台调用可经金库桥接层无缝路由至 Anthropic、OpenAI Responses、OpenAI Chat 与 Google Gemini 等上游供应商。
- **会话级配置隔离**：在 `<sessionDir>/claude_home`（`CLAUDE_CONFIG_DIR`）下生成 `0600` 权限的 `.claude.json`、`settings.json`、`mcp.json`（含内置 `mewhub_web`），写入托管版 `CLAUDE.md`（不覆盖工作区自带的 `CLAUDE.md`），并将 `.md` 技能同步到 `commands/` 目录。
- **内置 OpenCode 零泄漏金库桥接（v2.5.0）**：优先采用 `acp-v1`（`opencode acp` stdio JSON-RPC），并保留 `run-json-v2`（`opencode run --format json`）回退模式；通过 `opencode_home` 下的独立 `XDG_CONFIG_HOME` / `XDG_DATA_HOME` / `XDG_STATE_HOME` 实现会话级隔离，写入 `0600` 权限的 `config/opencode/opencode.json`（`package: "@opencode/ai/providers/openai-compatible"`、`baseURL: "http://<ProxyAddr>/p/<ProviderID>/v1"`、`apiKey: "{env:MEWHUB_SESSION_TOKEN}"`、`update: "disable"`，含 `mewhub_web` MCP）、`AGENTS.md` 与 `commands/` 技能目录，同时剥离全部真实上游 API Key 并设置 `NO_PROXY=127.0.0.1,localhost,::1,*.mewhub.internal`。

#### 4.3 L0–L3 风险审批、`IS_SANDBOX=1` 与 `full_bypass` 模式

| 级别 | 触发场景示例 | `plan` / `ask` / `sandbox_auto` 行为 |
|---|---|---|
| **L0** | 工作区内只读探查（`ls`、`rg`、`cat`、`git status`、`git diff`） | 自动静默执行并聚合进「探查卡」 |
| **L1** | 沙箱内代码编辑、单测运行 | `ask` 点击浮卡确认；`sandbox_auto` 自动放行 |
| **L2** | 安装依赖、外网请求（`npm`/`pip`/`go get`/`curl`/`git push`） | 强制人工确认（支持本会话放行） |
| **L3** | 越界删除、提权、强推、访问敏感路径（`rm -rf`、`sudo`、`~/.ssh`、`git push --force`） | 红色警示抽屉 + 滑动确认，严禁自动放行 |

三引擎策略映射（v2.5.0 托管版 `AGENTS.md` / `CLAUDE.md` 按策略生成且不覆盖仓库已有文件；在线 `PATCH approval_policy` 会同步活跃 worker 与 `session_queue`）：

- `plan`：Codex `approval_policy = "on-request"`、`sandbox_mode = "read-only"`（`approvals_reviewer = "user"`，预授权 L0 只读 shell 命令）；Claude Code `--permission-mode plan`；OpenCode 只读规则集（阻断写操作与 L3）。
- `ask`：Codex `on-request` + `read-only` 升级审批沙箱（显式 `approvals_reviewer = "user"`，不附加 `collaborationMode: plan`）；Claude Code `--input-format stream-json --permission-prompt-tool stdio --permission-mode default`；OpenCode 通过真实 L0–L3 `sandbox.ClassifyCommand` 触发交互审批（支持 `allow_session` / `allow_rule`）。
- `sandbox_auto`：Codex `on-request` + `workspace-write`（热切换时同步 `SandboxMode`）；Claude Code `acceptEdits` + 交互式权限控制；OpenCode 放行工作区读写与 L0–L1 并对 L2–L3 请求确认。
- **`full_bypass`**（兼容 `never`、`full_access`、`yolo`、`danger_full_access`）：Codex `never` + `danger-full-access`；Claude Code `--permission-mode bypassPermissions --dangerously-skip-permissions`，并自动注入 **`IS_SANDBOX=1`**（官方 Claude Code 在 Linux `root` VPS 上缺少 `IS_SANDBOX=1` 时会拒绝跳过权限检查）；OpenCode 全放行权限规则。保持网络开启，**自动放行 L0–L3 全部操作**。

> **安全警告（`full_bypass`）**：开启 `full_bypass` 后，编程代理可在**无任何人工审批、无文件系统隔离且可访问网络**的情况下直接执行高危命令（包括删除文件、提权或修改系统配置）。App 在切换至 `full_bypass` 时会强制弹出二次确认提示；**仅建议在一次性容器、隔离测试机或完全受控环境中使用**。

#### 4.4 节点隔离等级（Security Tier）

- **`Tier-S`（强隔离）**：Docker 独立容器或双 OS UID + 沙箱活体探针通过；
- **`Tier-B`（内核挂载隔离）**：单用户 `bwrap` MountNS 探针通过；
- **`Tier-C`（降级提示）**：宿主机不支持 userns / 容器隔离，App 明确警示并强制禁用 `sandbox_auto` 与磁盘落盘金库。

---

### 5. `Ultra` 多智能体模式与思考强度（Reasoning Effort）

#### 5.1 `Ultra` 多智能体协作档位

- `standard`（默认）：单主智能体执行。
- `ultra`：启用多智能体协作编排（Codex 写入 `[features] multi_agent = true`），实时广播 `agent.spawned` / `agent.updated` / `agent.output` / `agent.completed` / `agent.failed` 事件并更新会话 `active_agent_count`。
- 支持在 App 的 Agents 检视抽屉中随时查看、派发自定义协作子智能体或取消运行中智能体。

#### 5.2 Reasoning Effort 跨协议映射

客户端提供 6 档快捷选项（`none` 关闭 / `minimal` 极低 / `low` 低 / `medium` 中 / `high` 高 / `xhigh` 超高，兼容解析 `max`）；服务端引擎与协议桥接层完整支持以下 7 档映射：

| 档位 | Codex (`config.toml`) | Claude Code (`MAX_THINKING_TOKENS`) | OpenAI Responses | OpenAI Chat | Anthropic Messages (`thinking.budget_tokens`) | Google Gemini |
|---|---|---|---|---|---|---|
| `none` | 省略 `model_reasoning_effort` | 省略 | 剥离推理参数 | 剥离 `reasoning_effort` | `0`（关闭） | 省略思考配置 |
| `minimal` | `minimal` | 省略 | `summary: "auto"` | `reasoning_effort: "minimal"` | `1024` | `gemini-3`: `MINIMAL`；其他: `thinkingBudget` |
| `low` | `low` | `4096` | `summary: "auto"` | `reasoning_effort: "low"` | `2048` | `gemini-3`: `LOW`；其他: `thinkingBudget` |
| `medium` | `medium` | `10000` | `summary: "auto"` | `reasoning_effort: "medium"` | `6144` | `gemini-3`: `MEDIUM`；其他: `thinkingBudget` |
| `high` | `high` | `20000` | `summary: "auto"` | `reasoning_effort: "high"` | `16384` | `gemini-3`: `HIGH`；其他: `thinkingBudget` |
| `xhigh` | `xhigh` | `31999` | `summary: "auto"` | `reasoning_effort: "xhigh"` | `28672` | `gemini-3`: `HIGH`；其他: `thinkingBudget` |
| `max` | `max` | `31999` | `summary: "auto"` | `reasoning_effort: "max"` | `32768` | `gemini-3`: `HIGH`；其他: `thinkingBudget` |

> Anthropic 启用思考时若 `max_tokens <= budget_tokens`，桥接层会自动抬升为 `budget_tokens + 4096` 并移除 `temperature`。Claude Code 的 `ultra` 档位同样映射 `MAX_THINKING_TOKENS=31999`。

---

### 6. 服务端 API 与协议桥接端点（v2.1.0–v2.5.0）

#### 6.1 Agents、Skills、能力协商、云端消息队列、会话增强、Git 与 GitHub 端点

| 分类 | 方法与路径 / RPC | 说明 |
|---|---|---|
| **能力与配对** | `GET /api/v1/node/capabilities` | 暴露 `agent_kind`（`codex` / `claude` / `opencode`）、`default_engine_id`（`codex-appserver` / `claude-code` / `opencode`）、`codex_version`、`claude_version`、`opencode_version`（仅 OpenCode 实例独立上报，不回退 `codex_version`）、`agent_cli_version`；对应实例在 `features` 中包含 `claude_code_v1` / `opencode_v1`。配对载荷（`mewhub://pair/v1`）支持可选 `agent_kind` 与 `engine_id` |
| **云端消息队列 REST** | `GET /api/v1/sessions/{sid}/queue` | 按 FIFO 顺序返回当前会话 `session_queue` 持久化队列项 |
| **云端消息队列 REST** | `POST /api/v1/sessions/{sid}/queue` | 入队新消息（基于 `(session_id, client_msg_id)` 幂等去重）；运行中提交 `turn.start` / `POST .../turns` 也会自动入队并返回 `{"queued": true, "queue_item": ..., "items": ...}` |
| **云端消息队列 REST** | `PATCH /api/v1/sessions/{sid}/queue/{qid}` | 编辑已排队消息内容或参数 |
| **云端消息队列 REST** | `POST /api/v1/sessions/{sid}/queue/{qid}/pop` | 原子移除并弹出 `qid` 供输入框重新编辑 |
| **云端消息队列 REST** | `DELETE /api/v1/sessions/{sid}/queue/{qid}` | 删除指定排队消息并广播剩余队列 |
| **云端消息队列 REST** | `POST /api/v1/sessions/{sid}/queue/{qid}/steer` | 立即取出并执行三引擎通用纠偏（原生支持 `MidTurnSteer` 的 Codex CLI 调用 `SteerTurn`；Claude Code 与 OpenCode 经服务端协调执行 Interrupt-and-Resume 纠偏，保留 `ThreadID` 并广播 `turn.steered`；空闲会话直接启动回合） |
| **云端消息队列 RPC / 事件** | `queue.list` / `queue.enqueue` / `queue.edit` / `queue.pop` / `queue.delete` / `queue.steer` | 经 `POST /api/v1/rpc` 或 WebSocket 调用；状态变更广播 `queue.updated`（`action`: `enqueued` / `edited` / `popped` / `deleted` / `steered` / `dispatched`），重连快照 `session.snapshot_reset` 携带 `queued_messages`；回合完成后自动 FIFO 出队派发，手动停止或失败时保留队列不误触发 |
| **Agents REST** | `GET /api/v1/agents` | 列出节点下所有智能体 |
| **Agents REST** | `GET /api/v1/sessions/{sid}/agents` / `GET .../{aid}` | 列出会话智能体 / 查看单个详情 |
| **Agents REST** | `POST /api/v1/sessions/{sid}/agents` | 派发协作子智能体 |
| **Agents REST** | `POST /api/v1/sessions/{sid}/agents/{aid}/cancel` | 取消指定智能体 |
| **Agents RPC** | `agent.list`、`agent.spawn`、`agent.cancel` | 通过 `POST /api/v1/rpc` 调用 |
| **Skills REST** | `GET /api/v1/skills`（可选 `?workspace_id=...`） | 扫描 `custom`/`vault`、工作区（`.agents/skills`、`.codex/skills`、`skills`）与 `~/.codex/skills` 的 `SKILL.md`；Claude Code 会话同步至 `<claudeConfigDir>/commands/`，OpenCode 会话同步至 `config/opencode/commands/` |
| **Skills REST** | `POST /api/v1/skills` | 新建自定义 Skill（slug 校验 `^[a-zA-Z0-9_-]+$`） |
| **Skills REST** | `PUT /api/v1/skills/{slug}` / `DELETE /api/v1/skills/{slug}` | 更新内容或启停状态（`.disabled.json`）/ 删除自定义 Skill |
| **会话增强** | `PATCH /api/v1/sessions/{sid}` / `session.update` | 同步标题、审批策略、`reasoning_effort`、`execution_tier`、`pinned` |
| **会话增强** | `POST /api/v1/sessions/{sid}/fork` / `session.fork` | 分叉会话 |
| **会话增强** | `POST /api/v1/sessions/{sid}/budget/topup` | 追加单轮预算额度 |
| **会话批量** | `POST /api/v1/sessions/bulk-delete` | body `{session_ids, hard_delete}`，停止活跃进程后批量归档或硬删除并发布 `session.archived`，返回 `{deleted_count, freed_events}` |
| **工作区** | `POST /api/v1/workspaces` / `DELETE /api/v1/workspaces/{wid}` | 创建（`clone` / `create` / `existing`）或移除工作区；`DELETE` 支持可选 `?delete_files=1` 安全删除磁盘目录（严格拒绝空路径、`/`、`$HOME`、`$MEWHUB_HOME`、`$DATA_DIR`、临时目录根、受保护目录祖先及符号链接），返回 `{deleted, workspace_id, files_deleted}` |
| **Git** | `GET /api/v1/workspaces/{wid}/git/status` / `git/log` | 仓库状态与提交日志 |
| **Git** | `GET /api/v1/workspaces/{wid}/git/diff` | 含未跟踪非忽略文件（≤200 KB/文件）及 `files_changed`、`total_additions`、`total_deletions` |
| **Git** | `POST .../git/stage`、`commit`、`push`、`pull`、`checkout`、`sync` | 暂存、提交、推送、拉取、切换/新建分支、一键提交并推送 |
| **Git** | `GET /api/v1/workspaces/{wid}/git/branches` | 列出本地与远程分支 |
| **GitHub PR** | `POST /api/v1/workspaces/{wid}/github/pr` | 使用金库 GitHub Token 创建 Pull Request（走配置的 `UpstreamProxy`） |

#### 6.2 系统监控、存储管理、按节点斜杠命令与更新端点

所有端点均需认证（Bearer + `X-MewHub-DPoP`），并在 `GET /api/v1/node/capabilities` 的 `features` 中通过 `node_metrics_v1`、`storage_mgmt_v1`、`codex_slash_v1`（仅 Codex CLI 实例）、`claude_code_v1`（仅 Claude Code 实例）、`opencode_v1`（仅 OpenCode 实例）、`auto_update_v1` 声明能力：

| 分类 | 方法与路径 / RPC | 说明 |
|---|---|---|
| **系统监控** | `GET /api/v1/node/metrics` / RPC `node.metrics` | 返回 `NodeMetricsSnapshot`（`hostname`、`os`、`arch`、`kernel`、`uptime_sec`、`go_version`、`pack_version`、`codex_version`、`active_sessions`、`running_turns`、`process_rss_bytes`、`goroutines`、`cpu`、`memory`、`disk` 与 60 点 `history` 环形缓冲，每 5s 采样） |
| **存储总览** | `GET /api/v1/storage/overview` | 汇总 `data_dir_bytes`、`db_bytes`、`blobs_bytes`、`blobs_count`、`runtimes_bytes`、`releases_bytes`、`staging_bytes`、`scratch_dir` / `scratch_bytes` / `scratch_file_count`、`workspaces_total_bytes`、`disk_total_bytes` / `disk_free_bytes`，以及 `workspaces`、`scratch_files`、`sessions` 明细 |
| **临时缓存** | `GET /api/v1/storage/scratch` | 列出 `$DATA_DIR/scratch`（`_none` 工作区）文件与子目录（最多 500 项，跳过符号链接） |
| **临时缓存** | `GET /api/v1/storage/scratch/file?path=<rel>` | 预览最多 128 KiB 文本内容（返回 `{path, content, size_bytes, truncated, is_binary}`）；严格拦截 `..`、绝对路径与符号链接逃逸（403） |
| **临时缓存** | `DELETE /api/v1/storage/scratch`（`?path=<rel>` 或 `?all=1`） | 删除单个临时文件/子目录或清空目录内容（永不删除 `scratch` 根目录本身），返回 `{ok, freed_bytes, removed_count}` |
| **项目清理** | `POST /api/v1/storage/workspaces/{wid}/clean` | body `{categories?: [...]}`，仅清理已登记项目的可再生缓存目录：`node_modules`、`build`、`dart_tool`（`.dart_tool`）、`target`、`pycache`（`__pycache__`）、`dist`、`gradle`（`.gradle`），返回 `{freed_bytes, removed_paths}` |
| **存储维护** | `POST /api/v1/storage/prune` | body `{blobs, staging, archived_sessions, scratch, vacuum_db}`（按先清归档会话再清无引用 Blobs 顺序执行），返回 `{freed_bytes, purged_sessions, removed_blobs, vacuumed}` |
| **斜杠命令** | `POST /api/v1/sessions/{sid}/compact` / RPC `session.compact` | Codex CLI 优先调用 `thread/compact` 并支持结构化压缩回退；Claude Code / OpenCode 执行上下文压缩回合 |
| **斜杠命令** | `POST /api/v1/sessions/{sid}/review` / RPC `session.review` | body `{instructions?, base_branch?}`；Codex CLI 优先调用 `review/start`（inline），Claude Code / OpenCode 以只读模式审查 `git diff` / 分支 / Commit |
| **自动更新** | `GET /api/v1/admin/update-policy` | 返回当前持久化更新策略 `{policy, pack_status}` |
| **自动更新** | `PUT /api/v1/admin/update-policy` | 局部更新 `{auto_check_enabled, auto_apply_enabled, check_interval_hours, channel, mirror_prefix}`（间隔自动钳制到 `[6, 720]` 小时，默认 `24`）并写入配置 |
| **更新检查** | `POST /api/v1/admin/upgrade/check` | body `{force?, mirror?}`，通过 CDN + `ETag` 检查最新版本（支持冷却与退避复用缓存），返回最新 `PackStatus` |
| **热更新** | `POST /api/v1/admin/upgrade` | body `{channel?, mirror?, force?, target_version?}`，`force` 默认 `false`；支持升级到最新或指定 `target_version`（并发返回 `409 Conflict`）。当 `!force && target_version == ""` 且 `manifest.PackVersion <= currentVersion` 时直接返回 HTTP `200` `{"ok": true, "already_up_to_date": true, "restarting": false, "pack_status": ...}`，避免重复下载与重启 |

> **Work 输入框按节点自适应斜杠命令面板（`Actions`）**：内置悬浮圆角命令卡（模糊搜索、`↑↓ / Enter / Tab / Esc`），按当前活动节点引擎自动切换（`workSlashCommandsForEngine`）：
> - **Codex CLI**：`/compact`、`/review`、`/plan`、`/init`（生成 `AGENTS.md`）、`/status`、`/new`（别名 `clear`）、`/fork`、`/checkpoint`、`/rollback`、`/mcp`、`/metrics`、`/storage`、`/export`、`/stop`、`/undo`、`/shell`、`/ps`（Codex 后台终端）。
> - **Claude Code**：`/clear`（别名 `new`、`reset`）、`/compact`、`/review`、`/plan`、`/init`（生成 `CLAUDE.md`）、`/doctor`、`/cost`、`/status`、`/mcp`、`/fork`、`/checkpoint`、`/rollback`、`/metrics`、`/storage`、`/export`、`/stop`、`/undo`、`/shell`（不展示 Codex 专属的 `/ps`）。
> - **OpenCode**：`/new`（别名 `clear`）、`/compact`、`/review`、`/plan`、`/init`（生成 `AGENTS.md`）、`/doctor`、`/cost`、`/status`、`/mcp`、`/fork`、`/checkpoint`、`/rollback`、`/metrics`、`/storage`、`/export`、`/stop`、`/undo`、`/shell`（共 18 条；`/ps` 仅限 Codex CLI，非 Codex 节点调用终端接口返回 `501`）。
> - 已有可视化按钮的命令（如 `/model`、`/effort`、`/approvals`、`/ultra`、`/agents`、`/skills`、`/diff`）不会重复出现在面板中，但手动输入时仍兼容识别并跳转。

#### 6.3 多入站协议桥接与代理协议

所有桥接路由均支持 `Authorization: Bearer <token>`、`x-api-key` 或 `x-goog-api-key`，共享 `AllowedProviders` 校验、预算熔断与响应脱敏：

- `GET /p/{provider_id}/v1/models`（OpenAI 模型列表格式）
- `POST /p/{provider_id}/v1/responses`
- `POST /p/{provider_id}/v1/responses/compact`
- `POST /p/{provider_id}/v1/chat/completions`
- `POST /p/{provider_id}/v1/messages`（Anthropic Messages，支持流式 SSE 与非流式、`thinking`、图片、`tool_use` 与 `tool_result`）
- `POST /p/{provider_id}/v1/messages/count_tokens`（返回 `{"input_tokens": N}` 供 Claude Code 上下文估算）
- `POST /p/{provider_id}/api/event_logging/batch`（本地直接返回 `200 {}`，避免 Claude Code 日志中出现 404 噪声且不产生外发请求）
- `POST /p/{provider_id}/v1beta/models/{model_action}`（Google Gemini `:generateContent` / `:streamGenerateContent`）

**代理协议支持**：
- **服务端桥接与 Git 出站（`SetDefaultUpstreamProxy`）**：`http://`、`https://`、`socks5://`、`socks5h://`（含 `user:pass` 认证）；
- **Flutter 客户端（`ProxyConfig` / `Net`）**：`http://`、`https://`（TLS-to-proxy `CONNECT`，保留目标节点 SPKI 固定校验）、`socks5://`、`socks5h://`、`socks4://`、`socks4a://`（含 IPv6 `[host]:port` 与 `user:pass@`）。

---

### 7. 传统服务端版本管理、重复更新保护与自动回滚

MewHub 服务端（`mewhubd`、`mewhubctl`、`mewhub-watchdog`）与固定版本 `codex` CLI 打包为统一的 **`MewHub-WorkPack`** 发布在 GitHub Releases：

- **重复更新保护（`already_up_to_date`）**：客户端与 `POST /api/v1/admin/upgrade` 默认均传 `force: false`。若服务端当前版本已等于或高于云端清单版本（`manifest.PackVersion <= currentVersion`），服务端直接返回 HTTP `200` `{"ok": true, "already_up_to_date": true, "restarting": false, "pack_status": ...}`，不覆盖 `current` 软链、不重启进程；客户端立即同步缓存状态并跳过重连轮询。仅在明确需要同版本重装时才使用 `force: true`。
- **智能自动检查与空闲应用**：支持按 `[6h–720h]`（默认 `24h`，附 5%–15% 随机抖动）定期检查，发现新版本广播 `pack.update_available` 事件并在客户端展示版本兼容横幅；开启 `auto_apply_enabled` 后仅在无活跃回合时自动应用（若节点忙碌则每 5 分钟复检空闲状态，不重复请求 GitHub）。
- **抗 GitHub 限流设计**：默认直连 GitHub Release CDN 静态资产 `workpack-manifest.json`（不消耗 `api.github.com` 60 次/小时配额），配合 `ETag` / `If-None-Match`（`304 Not Modified` 复用本地缓存）、5 分钟检查冷却以及 `403` / `429` / 低配额时的 `Retry-After` 与 `X-RateLimit-Reset` 持久化退避。
- **一键在线热更新与指定版本回装**：服务端按 `下载 → SHA-256 / Ed25519 验签 → 解压 → 排空活跃会话 → 原子切换 current/previous 软链` 完成无损升级，支持 `target_version` 指定版本；
- **手机离线中转升级**：服务器无法直连 GitHub 时，可由手机通过分片上传接口中转推送并自动验签安装；
- **两阶段试用期（`TENTATIVE`）自动回滚**：试用期内连续崩溃 2 次自动切回 `previous` 并拉黑故障版本（`bad-versions.json`）。

---

### 8. 常用运维命令（`mewhubctl` / `mewhubctl-claude` / `mewhubctl-opencode`）

```bash
# 默认 Codex CLI 实例（:8443 / /opt/mewhub）
mewhubctl status                 # 查看服务状态、当前 WorkPack 与 Codex 版本、隔离等级
mewhubctl doctor                 # 一键自检 git / bwrap / AppArmor / 磁盘 / 内存与端口
mewhubctl pair                   # 重新打印连接卡片与配对二维码
mewhubctl key show               # 查看验证密钥摘要
mewhubctl key rotate             # 轮换服务器验证密钥
mewhubctl devices list           # 列出已绑定设备
mewhubctl devices revoke <id>    # 吊销丢失手机的访问权限
mewhubctl upgrade                # 检查并应用最新 WorkPack 更新
mewhubctl rollback               # 立即回滚到上一可用 WorkPack 版本

# 独立 Claude Code 实例（:8445 / /opt/mewhub-claude）
mewhubctl-claude status          # 等价于：mewhubctl --agent claude status
mewhubctl-claude doctor          # 额外自检 Node.js >= 18 与 claude --version
mewhubctl-claude pair            # 重新打印 :8445 Claude Code 实例的配对二维码与卡片

# 独立 OpenCode 实例（:8447 / /opt/mewhub-opencode）
mewhubctl-opencode status        # 等价于：mewhubctl --agent opencode status
mewhubctl-opencode doctor        # 额外自检 Node.js 与 opencode --version
mewhubctl-opencode pair          # 重新打印 :8447 OpenCode 实例的配对二维码与卡片
```

---

### 9. 常见问题排查

- **Ubuntu 24.04 提示 `bwrap: setting up uid map: Permission denied`**：执行 `mewhubctl doctor` 检查 `/etc/apparmor.d/mewhub-bwrap` 是否已加载，或以 `sudo` 重跑安装脚本自动配置 AppArmor 规则；
- **手机连接超时**：确认云服务商安全组 / 防火墙（`ufw` / `firewalld`）已放行对应端口（Codex CLI 默认 `8443/tcp`，Claude Code 默认 `8445/tcp`，OpenCode 默认 `8447/tcp`）；若 SSH 自动部署时外部防火墙暂未放行端口，App 会自动回退为保存未绑定节点配置，待放行后重连即可；无公网 IP 建议搭配 Tailscale 或 Cloudflare Tunnel；
- **国内服务器拉取 GitHub 或 npm 慢**：SSH 自动部署时选择镜像前缀（直连失败也会自动回退），或手动安装加 `--mirror https://ghproxy.net/`（Claude Code / OpenCode 的 npm 安装会自动回退 `https://registry.npmmirror.com`），亦可使用手机中转推送拓展包；
- **root VPS 上使用 Claude Code 的 `full_bypass`**：`mewhubd` 会自动注入 `IS_SANDBOX=1`；如手动以 `root` 运行 `claude --dangerously-skip-permissions`，需显式携带 `IS_SANDBOX=1`。

---

## English Guide

**MewHub Remote Work Mode** lets you drive AI coding agents—**OpenAI Codex CLI**, **Anthropic Claude Code**, and **OpenCode**—on your own Linux/macOS server, VPS, NAS, or Docker host right from MewHub on Android, iOS, Windows, Linux, and macOS. It includes a standalone **Server Deployment Center** (`/work/deploy`) with SSH auto-write & firewall fallback, focused **Connect Node** pairing (`/work/pair`), a strict single-active-node model, compact `MissionPlanPill`, server-backed **Cloud Message Queue** with universal 3-engine steer, L0–L3 approvals plus `full_bypass`, `Ultra` multi-agent orchestration, Agents/Skills managers, engine-aware native slash commands (`Actions`), Git/GitHub PR workflows, diff stats, Shadow Git checkpoints, loopback previews, live node telemetry, storage & cache management, rate-limit-proof updates with duplicate-update protection (`already_up_to_date`), and a zero-leak multi-inbound vault proxy.

### 1. Single-Agent-Per-Instance Isolated Architecture

Each `mewhubd` instance binds strictly to **one coding agent** (`--agent codex`, `--agent claude`, or `--agent opencode`) with fully isolated ports, directories, system services, and pairing cards. Each instance's `mewhub-watchdog` binds `127.0.0.1:<listenPort + 1>`, so the three agents cleanly occupy `8443/8444`, `8445/8446`, and `8447/8448` without colliding.

| Dimension | Codex CLI (`--agent codex`, default) | Claude Code (`--agent claude`) | OpenCode (`--agent opencode`) |
|---|---|---|---|
| **Public HTTPS/WSS Port** | `8443` | `8445` | `8447` |
| **Watchdog Local Port** | `127.0.0.1:8444` | `127.0.0.1:8446` | `127.0.0.1:8448` |
| **Default `$MEWHUB_HOME` (Linux root)** | `/opt/mewhub` (DataDir: `/var/lib/mewhub`) | `/opt/mewhub-claude` (DataDir: `/opt/mewhub-claude/data`) | `/opt/mewhub-opencode` (DataDir: `/opt/mewhub-opencode/data`) |
| **Default `$MEWHUB_HOME` (non-root / macOS)** | `~/.local/share/mewhub` | `~/.local/share/mewhub-claude` | `~/.local/share/mewhub-opencode` |
| **systemd Unit** | `mewhub-watchdog.service` | `mewhub-watchdog-claude.service` | `mewhub-watchdog-opencode.service` |
| **launchd Plist** | `com.mizaawa.mewhubd.plist` | `com.mizaawa.mewhubd.claude.plist` | `com.mizaawa.mewhubd.opencode.plist` |
| **Docker Container** | `mewhub-work` | `mewhub-work-claude` | `mewhub-work-opencode` |
| **CLI Wrapper** | `mewhubctl` (or `mewhubctl --agent codex`) | `mewhubctl-claude` (or `mewhubctl --agent claude`) | `mewhubctl-opencode` (or `mewhubctl --agent opencode`) |
| **Default Engine ID** | `codex-appserver` | `claude-code` | `opencode` |

> **CLI dependencies**: Codex CLI ships pinned inside `MewHub-WorkPack` and does **not** install npm CLIs. When `--agent claude` is selected, `install-work.sh` checks for Node.js `>= 18` (auto-installing Node.js LTS `22.14.0` if missing or outdated), installs `@anthropic-ai/claude-code@latest` via `npm` (falling back to `https://registry.npmmirror.com` when `--mirror` is set or direct install fails), and links the binary into `$MEWHUB_HOME/bin/claude`. When `--agent opencode` is selected, it ensures Node.js is ready, installs `@opencode/cli@latest` (falling back to `opencode-ai@latest` and npmmirror if needed), and links it into `$MEWHUB_HOME/bin/opencode`.

### 2. Server Deployment (`/work/deploy`) & Connecting Nodes (`/work/pair`)

MewHub separates server provisioning from node pairing into two dedicated pages (redesigned in v2.5.0 for three agents):

- **Server Deployment Center (`/work/deploy`)**: Step 1 features a compact 3-agent pill selector (**Codex CLI** / **Claude Code** / **OpenCode**) with a collapsed-by-default, click-to-expand details panel, followed by two tabs:
  - **SSH Auto-Deploy**: Connects via `WorkSshDeployer` (`dartssh2`), probes the host, installs prerequisites (including Node.js + agent CLI for Claude Code / OpenCode), downloads `MewHub-WorkPack` (falling back to the mirror if direct download fails), runs `install-work.sh --agent <codex|claude|opencode> --port <port>`, streams live terminal logs with cancel support, and runs the instance-scoped `mewhubctl --agent <codex|claude|opencode> pair`. Includes a default-ON **Auto-write node** toggle and one-click write node prompt supporting `hostOverride` / `portOverride` (falling back to saving an unbound node config when an external firewall blocks the HTTPS port), fixes `hasExistingSecret` credential rotation on redeploy, and shows one-tap continuation buttons for both remaining agents.
  - **Manual Script Deploy**: Customizes and copies the one-line `curl` command, offline `--bundle` command, and instance-specific `mewhubctl` cheat sheet for the chosen agent.
- **Connect Node (`/work/pair`)**: Focused strictly on binding an already-running node via QR scan, pasted `mewhub://pair/v1` URI, or a 3-field manual form with TLS SPKI TOFU verification and initial E2EE sync allowlist (links directly to `/work/deploy` if you still need to deploy).

#### 2.1 Running Codex CLI, Claude Code, and OpenCode Side-by-Side on One Server

Simply run deployment once per agent. Ports, directories, service units, pairing cards, and default node names never collide:

```bash
# 1. Deploy Codex CLI (default :8443, watchdog :8444, /opt/mewhub)
curl -fsSL https://github.com/mizaawa/mewhub/releases/latest/download/install-work.sh \
  | bash -s -- --agent codex --port 8443

# 2. Deploy Claude Code (:8445, watchdog :8446, /opt/mewhub-claude)
curl -fsSL https://github.com/mizaawa/mewhub/releases/latest/download/install-work.sh \
  | bash -s -- --agent claude --port 8445

# 3. Deploy OpenCode (:8447, watchdog :8448, /opt/mewhub-opencode)
curl -fsSL https://github.com/mizaawa/mewhub/releases/latest/download/install-work.sh \
  | bash -s -- --agent opencode --port 8447
```

- In the **SSH Auto-Deploy** flow, run the Server Deployment Center once per agent (`8443`, `8445`, `8447`); the completion card provides one-tap continuation buttons for both remaining agents. All three nodes coexist independently in MewHub under distinct `nodeId`s.
- Use **SSH Remote Maintenance** from Node Details to run instance-scoped `status`, `doctor`, `journalctl -u <unit> -n 60 --no-pager`, and `systemctl restart <unit>`.

#### 2.2 Manual CLI Install Flags

Optional flags for `install-work.sh`: `--agent <codex|claude|opencode>` (aliases: `codex-cli`, `claude-code`, `open-code`, `open_code`, `opencode-ai`), `--port <PORT>` (defaults to `8443` for `codex`, `8445` for `claude`, `8447` for `opencode`), `--domain <DOMAIN>`, `--mirror <PREFIX>`, `--with-docker`, `--with-dev-tools`, `--skip-toolchains`, `--go-version <VER>`, `--node-version <VER>`, `--bundle <FILE>`, `--home <DIR>`, and `--non-interactive`. The installer installs missing OS prerequisites (including the Ubuntu 24.04 AppArmor `bwrap` profile), verifies SHA-256 (and Ed25519 `.sig` when pinned), configures `systemd`/`launchd`, and prints a pairing QR code + connection card.

### 3. Single-Active-Node Model, Projects & `_none` Scratch Workspace

- **Strict single active node**: The app tracks and connects only `activeNodeId`, disconnecting other nodes when switching. Switching between `:8443` Codex CLI, `:8445` Claude Code, and `:8447` OpenCode nodes automatically updates the active engine, CLI version badge, and slash command palette. Full session histories sync without a 20-item cap and persist `pinned`, `reasoning_effort`, `execution_tier`, diff stats, tokens, and `last_preview` across devices (`pinned DESC, updated_at DESC`).
- **Quick switchers**: The Chat header adds a node picker chevron next to `>_`, the main sidebar swaps out the Today Token card for `SidebarQuickNodeSwitcher` in Work Mode, and the Work drawer shows only the active node's workspaces and sessions.
- **Projects & `_none` scratch mode**: Create workspaces with `POST /api/v1/workspaces` (`mode`: `clone`, `create` with optional `git_init`, or `existing`) and delete with `DELETE /api/v1/workspaces/{wid}`. The reserved `_none` virtual workspace maps to `$DATA_DIR/scratch` for quick, repo-less tasks (cannot be deleted).
- **Encrypted GitHub PAT**: Configured at `/work/github`, stored solely in `mewhub.work.secrets.v1`, and synced via the E2EE Secret Plane (`github_auth:default`). Git/GitHub operations use ephemeral `0700` `GIT_ASKPASS` scripts removed immediately via `defer` with scrubbed error output.

### 4. Security, Built-In Vault Bridges (Claude Code & OpenCode), `full_bypass` & Security Tiers

- **Zero-Leak Vault & Budget Breaker**: `machine_sealed` (default) or `ram_only`; sessions receive short-lived `mht_v1.*` capability tokens while upstream keys and GitHub tokens are scrubbed by the sliding tail-buffer scrubber. Exceeded budgets return HTTP `402 (mewhub_budget_exceeded)` and can be topped up via `POST /api/v1/sessions/{sid}/budget/topup`.
- **Built-in Claude Code Zero-Leak Vault Bridge (v2.4.0)**:
  - Runs strictly against MewHub's loopback bridge with `ANTHROPIC_BASE_URL=http://<ProxyAddr>/p/<ProviderID>` (trailing `/v1` stripped) and `ANTHROPIC_API_KEY=<SessionToken>` (`mht_v1.*`), stripping any stale `ANTHROPIC_AUTH_TOKEN` and real upstream keys so interactive OAuth login is never triggered.
  - Disables non-essential outbound traffic & telemetry (`CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1`, `DISABLE_TELEMETRY=1`, `DISABLE_ERROR_REPORTING=1`, `DISABLE_AUTOUPDATER=1`, `NO_PROXY=127.0.0.1,localhost,::1`).
  - **Cross-provider model routing**: Exports `ANTHROPIC_MODEL`, `ANTHROPIC_SMALL_FAST_MODEL`, `ANTHROPIC_DEFAULT_HAIKU_MODEL`, `ANTHROPIC_DEFAULT_SONNET_MODEL`, and `ANTHROPIC_DEFAULT_OPUS_MODEL` all pinned to the selected model ID so subagents and background calls seamlessly route across vaulted Anthropic, OpenAI Responses, OpenAI Chat, and Gemini providers.
  - **Per-session isolation**: Writes `0600` `.claude.json`, `settings.json`, `mcp.json` (including built-in `mewhub_web`), managed `CLAUDE.md` (without overwriting workspace `CLAUDE.md`), and synced `.md` skills under `CLAUDE_CONFIG_DIR=<sessionDir>/claude_home`.
- **Built-in OpenCode Zero-Leak Vault Bridge (v2.5.0)**:
  - Prefers `acp-v1` (`opencode acp` stdio JSON-RPC) with `run-json-v2` (`opencode run --format json`) fallback.
  - Isolates per-session state via `XDG_CONFIG_HOME`, `XDG_DATA_HOME`, and `XDG_STATE_HOME` inside `opencode_home`, writing `0600` `config/opencode/opencode.json` configured with `package: "@opencode/ai/providers/openai-compatible"`, `baseURL: "http://<ProxyAddr>/p/<ProviderID>/v1"`, `apiKey: "{env:MEWHUB_SESSION_TOKEN}"`, `update: "disable"`, MCP servers (including `mewhub_web`), `AGENTS.md`, and synced `.md` skills under `config/opencode/commands/`.
  - Scrubs all real upstream API keys from the child environment and keeps `NO_PROXY=127.0.0.1,localhost,::1,*.mewhub.internal`.
- **Approval Policies & Root VPS `IS_SANDBOX=1` Handling** (v2.5.0 managed `AGENTS.md` / `CLAUDE.md` are policy-aware without overwriting user files, and live `PATCH approval_policy` syncs active workers and `session_queue`):
  - `plan`: Codex `on-request` + `read-only` (`approvals_reviewer = "user"`, pre-authorizes L0 read-only shell commands) / Claude `--permission-mode plan` / OpenCode read-only rules (strictly blocks writes and L3).
  - `ask`: Codex `on-request` + `read-only` escalation sandbox (explicit `approvals_reviewer = "user"`, without `collaborationMode: plan`) / Claude `--input-format stream-json --permission-prompt-tool stdio --permission-mode default` / OpenCode real L0–L3 `sandbox.ClassifyCommand` interactive prompts (supports `allow_session` / `allow_rule`).
  - `sandbox_auto`: Codex `on-request` + `workspace-write` (syncs `SandboxMode` on warm workers) / Claude `acceptEdits` with interactive permission control / OpenCode allows workspace reads/writes and L0–L1 while prompting on L2–L3.
  - **`full_bypass`** (aliases: `never`, `full_access`, `yolo`, `danger_full_access`): Codex `never` + `danger-full-access` / Claude `--permission-mode bypassPermissions --dangerously-skip-permissions` with **`IS_SANDBOX=1`** exported automatically (required by official Claude Code CLI to run bypass mode as `root` on VPS hosts) / OpenCode full-allow permission rules.
- **Warning (`full_bypass`)**: `full_bypass` disables all confirmation prompts and filesystem sandboxing while leaving network access on. The app requires explicit confirmation before enabling it; use it only on disposable containers or fully isolated hosts.
- **Security Tiers**: `Tier-S` (Docker or dual OS UID), `Tier-B` (single-user `bwrap` MountNS), `Tier-C` (degraded; disables `sandbox_auto` and disk-sealed vault).

### 5. `Ultra` Multi-Agent Mode & Reasoning Effort Mapping

- **`Ultra` execution tier**: Enables multi-agent orchestration (writes `[features] multi_agent = true` for Codex CLI) and emits `agent.spawned` / `agent.updated` / `agent.output` / `agent.completed` / `agent.failed` events while updating `active_agent_count`.
- **Reasoning effort**: The client offers 6 UI levels (`none`, `minimal`, `low`, `medium`, `high`, `xhigh`; also parses `max`). The Go engine and bridge support all 7:
  - `none`: omitted from Codex `config.toml`; stripped on OpenAI Responses/Chat; Anthropic budget `0`; omitted on Gemini.
  - `minimal` / `low` / `medium` / `high` / `xhigh` / `max`:
    - OpenAI Responses: `summary: "auto"`
    - OpenAI Chat: `reasoning_effort`
    - Anthropic Messages: `budget_tokens` = `1024` / `2048` / `6144` / `16384` / `28672` / `32768` (bumps `max_tokens = budget + 4096` if `<= budget`, deletes `temperature`)
    - Claude Code CLI (`MAX_THINKING_TOKENS`): `low` → `4096`, `medium` → `10000`, `high` → `20000`, `xhigh` / `max` / `ultra` → `31999`
    - Google Gemini: `gemini-3` maps to `thinkingLevel` (`MINIMAL` / `LOW` / `MEDIUM` / `HIGH`, with `xhigh`/`max` → `HIGH`); other models map to `thinkingBudget`.

### 6. REST, RPC & Multi-Inbound Bridge Endpoints (v2.1.0–v2.5.0)

- **Capabilities & Pairing (`v2.4.0–v2.5.0`)**: `GET /api/v1/node/capabilities` exposes `agent_kind` (`"codex"` / `"claude"` / `"opencode"`), `default_engine_id` (`"codex-appserver"` / `"claude-code"` / `"opencode"`), `codex_version`, `claude_version`, `opencode_version` (isolated on OpenCode instances, never falling back to `codex_version`), `agent_cli_version`, and gates `"codex_slash_v1"` / `"claude_code_v1"` / `"opencode_v1"` in `features` strictly to matching instances. Pairing payloads (`mewhub://pair/v1`) carry optional `agent_kind` and `engine_id`.
- **Cloud Message Queue & Universal 3-Engine Steer (`v2.5.0`)**:
  - Backed by SQLite `session_queue` (`idx_session_queue_order`, deduplicated on `(session_id, client_msg_id)`), preserved across restarts and synced in `session.snapshot_reset` via `queued_messages`.
  - **REST**: `GET /api/v1/sessions/{sid}/queue`, `POST /api/v1/sessions/{sid}/queue` (enqueue), `PATCH /api/v1/sessions/{sid}/queue/{qid}` (edit), `POST /api/v1/sessions/{sid}/queue/{qid}/pop` (atomic pop for re-edit), `DELETE /api/v1/sessions/{sid}/queue/{qid}` (delete), and `POST /api/v1/sessions/{sid}/queue/{qid}/steer` (steer now). Calling `turn.start` / `POST /api/v1/sessions/{sid}/turns` while a turn is active automatically enqueues into `session_queue` and returns `{"queued": true, "queue_item": ..., "items": ...}`.
  - **RPC & Events**: `queue.list`, `queue.enqueue`, `queue.edit`, `queue.pop`, `queue.delete`, and `queue.steer`; mutations broadcast `queue.updated` (`action`: `enqueued` / `edited` / `popped` / `deleted` / `steered` / `dispatched`).
  - **Auto-drain & pause safety**: On `turn.completed`, the FIFO head is atomically popped and dispatched. Manual Stop (`interrupt` / `hardKill`) and `turn.failed` keep remaining queued items safely parked.
  - **Universal 3-engine steer**: Engines with native `MidTurnSteer` (Codex CLI) invoke `SteerTurn`; engines without native steer (Claude Code, OpenCode) perform server-coordinated **Interrupt-and-Resume** steer (preserving `ThreadID` and emitting `turn.steered` with `mode: "interrupt_resume"`). Idle sessions start a turn directly.
- **Agents**: `GET /api/v1/agents`, `GET /api/v1/sessions/{sid}/agents`, `GET /api/v1/sessions/{sid}/agents/{aid}`, `POST /api/v1/sessions/{sid}/agents`, `POST /api/v1/sessions/{sid}/agents/{aid}/cancel`; RPC: `agent.list`, `agent.spawn`, `agent.cancel`.
- **Skills**: `GET /api/v1/skills` (`?workspace_id=...`), `POST /api/v1/skills`, `PUT /api/v1/skills/{slug}`, `DELETE /api/v1/skills/{slug}` (scans custom/vault, workspace `.agents/skills`, `.codex/skills`, `skills`, and `~/.codex/skills` for `SKILL.md`; disabled state saved in `.disabled.json`). `.md` skills sync into `<claudeConfigDir>/commands/` for Claude Code and `config/opencode/commands/` for OpenCode.
- **Sessions & Workspaces**: `PATCH /api/v1/sessions/{sid}` (`session.update`), `POST /api/v1/sessions/{sid}/fork` (`session.fork`), `POST /api/v1/sessions/{sid}/budget/topup`, `POST /api/v1/sessions/bulk-delete` (`{session_ids, hard_delete}` → `{deleted_count, freed_events}`), `POST /api/v1/workspaces`, `DELETE /api/v1/workspaces/{wid}` (optional `?delete_files=1` safely refuses empty paths, `/`, `$HOME`, `$MEWHUB_HOME`, `$DATA_DIR`, temp roots, protected ancestors, and symlinks; returns `{deleted, workspace_id, files_deleted}`).
- **Node Telemetry (`node_metrics_v1`)**: `GET /api/v1/node/metrics` (RPC `node.metrics`) returning `NodeMetricsSnapshot` (`hostname`, `os`, `arch`, `kernel`, `uptime_sec`, `go_version`, `pack_version`, `codex_version`, `active_sessions`, `running_turns`, `process_rss_bytes`, `goroutines`, `cpu`, `memory`, `disk`, and 60-point `history` ring buffer sampled every 5s).
- **Storage & Scratch Cache (`storage_mgmt_v1`)**:
  - `GET /api/v1/storage/overview` (returns DB, Blobs, Runtimes, Releases, Staging, Scratch, Disk, `workspaces`, `scratch_files`, and `sessions` sizes).
  - `GET /api/v1/storage/scratch` (lists `$DATA_DIR/scratch`, max 500 entries, skips symlinks).
  - `GET /api/v1/storage/scratch/file?path=<rel>` (previews up to 128 KiB text with binary detection; strictly rejects path traversal and symlink escape with `403`).
  - `DELETE /api/v1/storage/scratch` (`?path=<rel>` or `?all=1`; preserves the scratch root directory itself).
  - `POST /api/v1/storage/workspaces/{wid}/clean` (`{categories?: ["node_modules","build","dart_tool","target","pycache","dist","gradle"]}` → `{freed_bytes, removed_paths}`).
  - `POST /api/v1/storage/prune` (`{blobs, staging, archived_sessions, scratch, vacuum_db}` → `{freed_bytes, purged_sessions, removed_blobs, vacuumed}`).
- **Per-Node Engine Slash Commands (`Actions` · `codex_slash_v1` [Codex only] / `claude_code_v1` / `opencode_v1`)**:
  - `POST /api/v1/sessions/{sid}/compact` (RPC `session.compact`) and `POST /api/v1/sessions/{sid}/review` (RPC `session.review`, body `{instructions?, base_branch?}`). On Codex CLI, tries native `thread/compact` / `review/start` (inline) with structured-turn fallback; on Claude Code and OpenCode, runs compaction or read-only review against `git diff` / `base_branch` / `commit_sha`.
  - The Work Composer **Actions** palette adapts automatically per node (`workSlashCommandsForEngine`):
    - **Codex CLI**: `/compact`, `/review`, `/plan`, `/init` (`AGENTS.md`), `/status`, `/new` (alias `clear`), `/fork`, `/checkpoint`, `/rollback`, `/mcp`, `/metrics`, `/storage`, `/export`, `/stop`, `/undo`, `/shell`, `/ps` (Codex background terminals).
    - **Claude Code**: `/clear` (aliases `new`, `reset`), `/compact`, `/review`, `/plan`, `/init` (`CLAUDE.md`), `/doctor`, `/cost`, `/status`, `/mcp`, `/fork`, `/checkpoint`, `/rollback`, `/metrics`, `/storage`, `/export`, `/stop`, `/undo`, `/shell` (omits Codex-only `/ps`).
    - **OpenCode**: `/new` (alias `clear`), `/compact`, `/review`, `/plan`, `/init` (`AGENTS.md`), `/doctor`, `/cost`, `/status`, `/mcp`, `/fork`, `/checkpoint`, `/rollback`, `/metrics`, `/storage`, `/export`, `/stop`, `/undo`, `/shell` (18 commands; `/ps` remains Codex-only and returns `501` on non-Codex nodes).
    - Controls with dedicated UI buttons (`/model`, `/effort`, `/approvals`, `/ultra`, `/agents`, `/skills`, `/diff`) remain omitted from the palette while staying compatible when typed manually.
- **Smart Auto-Update Policy, Version Checks & Duplicate-Update Protection (`auto_update_v1`)**:
  - `GET /api/v1/admin/update-policy` → `{policy, pack_status}`.
  - `PUT /api/v1/admin/update-policy` (partial `{auto_check_enabled, auto_apply_enabled, check_interval_hours, channel, mirror_prefix}`; clamps interval to `[6, 720]` hours, default `24`).
  - `POST /api/v1/admin/upgrade/check` (`{force?, mirror?}`) → CDN + `ETag` check returning updated `PackStatus`.
  - `POST /api/v1/admin/upgrade` (`{channel?, mirror?, force?, target_version?}`, `force` defaults to `false`) → upgrades to latest or validated `target_version` (`409 Conflict` if already upgrading). When `!force && target_version == ""` and `manifest.PackVersion <= currentVersion`, returns HTTP `200` `{"ok": true, "already_up_to_date": true, "restarting": false, "pack_status": ...}` without overwriting `current` or restarting.
- **Git & GitHub**: `GET .../git/status`, `GET .../git/diff` (includes untracked non-ignored files up to 200 KB/file + `files_changed` / `total_additions` / `total_deletions`), `GET .../git/log`, `GET .../git/branches`, `POST .../git/stage`, `commit`, `push`, `pull`, `checkout`, `sync`, and `POST /api/v1/workspaces/{wid}/github/pr`.
- **Multi-Inbound Protocol Bridge** (accepts `Authorization: Bearer <token>`, `x-api-key`, or `x-goog-api-key`):
  - `GET /p/{provider_id}/v1/models`
  - `POST /p/{provider_id}/v1/responses` & `/v1/responses/compact`
  - `POST /p/{provider_id}/v1/chat/completions`
  - `POST /p/{provider_id}/v1/messages` (Anthropic Messages, streaming SSE & non-streaming with `thinking`, images, `tool_use`, `tool_result`)
  - `POST /p/{provider_id}/v1/messages/count_tokens` (returns `{"input_tokens": N}` for Claude Code context estimation)
  - `POST /p/{provider_id}/api/event_logging/batch` (returns `200 {}` locally without outbound calls, silencing Claude Code telemetry logs)
  - `POST /p/{provider_id}/v1beta/models/{model_action}` (`:generateContent` / `:streamGenerateContent`)
- **Proxy Protocols**: Server bridge (`SetDefaultUpstreamProxy`) supports `http://`, `https://`, `socks5://`, and `socks5h://` (with auth). Flutter client (`ProxyConfig` / `Net`) supports `http://`, `https://` (TLS-to-proxy `CONNECT` keeping pinned SPKI for target TLS), `socks5://`, `socks5h://`, `socks4://`, and `socks4a://`.

### 7. Traditional Server Version Management, Duplicate-Update Guard & `mewhubctl`

Both initial install and OTA updates use **`MewHub-WorkPack`** with atomic `current`/`previous` symlink swaps, mobile-relayed chunked upload for firewalled hosts, and two-stage **`TENTATIVE`** trial rollback (`bad-versions.json`).

- **Duplicate-update protection (`already_up_to_date`)**: Both the client and `POST /api/v1/admin/upgrade` default to `force: false`. If the remote node is already on the latest version (`manifest.PackVersion <= currentVersion`), the server returns `already_up_to_date: true` with `restarting: false` and the current `pack_status`, avoiding needless downloads, restarts, or reconnect polling. Pass `force: true` only when intentionally reinstalling the same version.
- **Rate-limit-proof CDN checks**: Fetches static `workpack-manifest.json` instead of the 60 req/hr REST API, sends `If-None-Match` for `304 Not Modified` reuse, enforces a 5-minute cooldown and 5%–15% jitter, backs off persistently on `403`/`429` or low remaining quota using `Retry-After`/`X-RateLimit-Reset`, supports **idle-only auto-apply**, emits `pack.update_available`, and accepts `target_version`.

```bash
# Default Codex CLI instance (:8443 / /opt/mewhub)
mewhubctl status                 # Service health, WorkPack/Codex version, security tier
mewhubctl doctor                 # Check git, bubblewrap, AppArmor, disk, memory
mewhubctl pair                   # Reprint pairing QR code & connection card
mewhubctl key rotate             # Rotate the node access secret
mewhubctl devices list           # List paired mobile devices
mewhubctl devices revoke <id>    # Revoke a lost device
mewhubctl upgrade                # Check & apply the latest WorkPack
mewhubctl rollback               # Roll back to the previous WorkPack slot

# Dedicated Claude Code instance (:8445 / /opt/mewhub-claude)
mewhubctl-claude status          # Equivalent to: mewhubctl --agent claude status
mewhubctl-claude doctor          # Checks node >= 18 and claude --version
mewhubctl-claude pair            # Reprint the :8445 Claude Code pairing QR card

# Dedicated OpenCode instance (:8447 / /opt/mewhub-opencode)
mewhubctl-opencode status        # Equivalent to: mewhubctl --agent opencode status
mewhubctl-opencode doctor        # Checks node and opencode --version
mewhubctl-opencode pair          # Reprint the :8447 OpenCode pairing QR card
```

### 8. Troubleshooting

- **Ubuntu 24.04 `bwrap: setting up uid map: Permission denied`**: Run `mewhubctl doctor` to verify `/etc/apparmor.d/mewhub-bwrap`, or re-run `install-work.sh` with `sudo`.
- **Connection timeout**: Ensure firewall / security group allows the instance's public port (`8443/tcp` for Codex CLI, `8445/tcp` for Claude Code, `8447/tcp` for OpenCode), or pair with Tailscale / Cloudflare Tunnel. If SSH auto-deploy encounters a blocked HTTPS port, MewHub falls back to saving the unbound node config so you can connect once the port is opened.
- **Slow GitHub or npm downloads in restricted regions**: Choose a mirror prefix in SSH Auto-Deploy, or pass `--mirror https://ghproxy.net/` to `install-work.sh` (Claude Code and OpenCode npm installs also fall back to `https://registry.npmmirror.com`), or upload WorkPack chunks from the app.
- **Claude Code running as `root` with `full_bypass`**: `mewhubd` automatically injects `IS_SANDBOX=1` when `full_bypass` is active; avoid running `claude --dangerously-skip-permissions` manually as `root` without `IS_SANDBOX=1`.

