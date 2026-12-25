# QSICK 启动器（manager）

QSICK 的桌面启动器，用 [mygo](https://github.com/egoist/mygo) 写：一个 Go 二进制 + 内嵌的
界面，构建产物**只有一个 `QSICK-Manager.exe`**（UI、图标都走 `go:embed`），不需要 node、
不需要旁挂资源文件。

它是主仓库的 git submodule（与 `web/` 同级），源码在 `manager/`，构建产物不进版本库。

## 界面

窗口使用自绘标题栏（无原生边框），标题栏整条可拖拽，右侧是最小化 / 最大化 / 关闭。

```
┌────────────┬──────────────────────────────────┐
│ QSICK 启动器 │  概览：启动/停止/重启 + 内嵌 WebUI    │
│ ◍ 概览      │  控制台：logs\console.log 实时跟随    │
│ >_ 控制台   │  设置：安装位置 / 下载源 / 环境状态    │
│ ⚙ 设置      │                                  │
└────────────┴──────────────────────────────────┘
```

- **WebUI 是内嵌的**：主界面里一个 iframe 指向 `qsick.json` 的 `webui.port`（默认 5754），
  不弹浏览器、也不另开窗口。
- **安装向导是独立小窗**（`/setup`，760×560）：四步结点横轴 + 进度条 + 缺失时的下载源下拉。
  主窗口先隐藏，向导完成后才显示。
- **单实例**：已有启动器在跑时，第二份静默退出并把命令行转交给第一份（不弹提示）。

## 能做什么

| 能力 | 说明 |
|---|---|
| 首次启动选目录 | 记在 `%AppData%\QSICK-Manager\settings.json` |
| 环境探测 | uv、Python ≥3.12（`uv python find` → `py -3` → `python`，跳过 Windows 商店别名）、git（可选）、QSICK、QQ 客户端 |
| 安装 QSICK | 优先 **git clone 源码**（GitHub / gh-proxy 加前缀）→ `uv sync`；没有 git 时下载 GitHub main ZIP 并解压；目录已是仓库时改为 `fetch + reset` 更新 |
| 更新检查 | Git 可用时比对本地 HEAD 与 `origin/main`（`git ls-remote`），向导里给「更新 / 跳过这次」；无 Git 的 ZIP 安装可跳过此步 |
| 拉取 QQ 客户端 | 项目服务器 / gh-proxy / GitHub；GitHub 两条源由管理端下载安装包（断线续传），解包交给 QSICK |
| 安装 uv | 只用官方独立安装器 + gh-proxy；uv 不依赖系统 Python |
| 安装 Python | `uv python install 3.14.6`，由 uv 下载并维护解释器，不要求用户预装 Python |
| 启动/停止/重启 | 源码安装跑 `uv run --no-sync python -m qsick`；旧发布包跑 `QSICK.exe --no-browser`（按二进制能力探测） |
| 启动模式 | 常规模式 / 签名模式二选一，保存在 `settings.json` 的 `startup_mode`；旧配置没有该键时启动先提示，选完立即保存；签名模式启动时追加 `--signature`，并跳过 QQ 客户端检查/下载 |
| gh-proxy 通道 | 作为独立下载源列出：`gh-v4`（v4.gh-proxy.org，默认）/ `gh-v6`（v6.gh-proxy.org）/ `gh-main`（gh-proxy.org 主站）；QSICK 源码、QQ 客户端、更新检查共用同一套源 |
| 进程生命周期 | 启动器拉起的 QSICK 会放进带 `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` 的作业对象：启动器正常退出、崩溃、被强杀，它都跟着结束；外部实例不动 |
| 单文件 + 无控制台 | GUI 子系统（`-H=windowsgui`），子进程 `CREATE_NO_WINDOW`；日志写 `%AppData%\QSICK-Manager\logs\manager.log` |
| 图标 | 取自 `QSICK.exe` 的 `RT_GROUP_ICON`（8 个尺寸），窗口与页面共用 |

## 管理员权限

QSICK 的注入链路需要管理员权限，所以启动器在启动时会主动请求一次 UAC：已提权直接继续，未提权则用 `runas` 重新拉起自己、旧进程退出。用户取消 UAC 时会记一条日志并继续以普通权限运行。

自动化测试/调试要跳过提权，设置环境变量：

```powershell
$env:QSICK_MANAGER_NO_ELEVATE = "1"
```

## 构建

```powershell
.\build.ps1        # 推荐：会先停掉正在运行的启动器，再构建并替换
go test ./...
```

开机自启注册的是登录计划任务（`/SC ONLOGON /RL HIGHEST`），由任务计划程序直接以
最高权限启动，不经过 UAC；旧版本写在 `HKCU\...\Run` 的项会被自动清掉。

`app.manifest` 用 `requireAdministrator` 声明了常驻管理员权限：双击 exe 时 Windows
会直接弹 UAC（图标带盾牌），进程从一开始就是 elevated，QSICK 注入链路不需要再
`ShellExecute runas` 拉起第二个自己。`build.ps1` 会在 `app.manifest` 更新后重新生成
`rsrc.syso`。

EXE 的文件图标来自 `rsrc.syso`（`rsrc -ico assets/qsick.ico` 生成，已入库）。`build.ps1`
在它缺失时会用 `go run github.com/akavel/rsrc@latest` 重新生成，所以别把它当临时文件删掉。

直接 `go build -o build\QSICK-Manager.exe .` 在启动器**还开着**的时候会失败：Windows
不允许覆盖正在运行的 exe，go 会留下一个 `QSICK-Manager.exe~` 并只报一句
`Access is denied`。`build.ps1` 的处理方式是：停进程 → 清掉残留的 `~` → 构建到
临时文件名 → 重试替换 → 打印大小与 PE 子系统（应为 `Subsystem=2 (GUI)`）。

想手动构建就用这条：

```powershell
$env:GOPROXY = "https://goproxy.cn,https://goproxy.io,direct"
go build -trimpath -ldflags "-H=windowsgui -s -w" -o build\QSICK-Manager.exe .
```

`build.ps1` 保持纯 ASCII：Windows PowerShell 5.1 会把没有 BOM 的 `.ps1` 按系统 ANSI
读取，中文注释会直接让脚本语法解析失败。

## 验证工具（`tools/`，需要 QSICK 仓库的 venv）

WebView2 支持 `--remote-debugging-port`，所以这些脚本能像浏览器一样连进真实窗口，
做 IPC 求值与截图——没有人工点击也能验证。

| 脚本 | 用途 |
|---|---|
| `verify_ui.py` | 基础 IPC + 首屏截图 |
| `verify_main.py` | 主窗 / 向导是否按状态出现 |
| `live_install.py` | 实机拉取 QSICK（走真实 IPC） |
| `live_start.py` | 启动、WebUI 端口、控制台、停止 |
| `live_runtime.py` | 实机拉取 QQ 客户端（482 MB → 约 1.1 GB） |

```powershell
# 在 QSICK 仓库根目录
.\.venv\Scripts\python.exe manager\tools\verify_ui.py
```

## 与 QSICK 的配合

- `--no-browser`：管理端自己内嵌 WebUI，QSICK 不能再弹浏览器（见 `packaging/launcher.py`）
- `--signature`：仅在“签名模式”下追加到启动参数末尾；常规模式的启动命令与参数保持原样。
  签名模式不依赖 `headlessClient/Pipe` 的 QQ 客户端，向导里的 QQ 客户端节点会显示为已跳过，
  运行时下载、已有安装包校验和快速接入的 Pipe 会话扫描也会跳过。
- `startup_mode`：启动器自己的设置键（`normal` / `signature`）。配置文件里没有这个键时，
  主窗口创建前、自检流程 `Ready()`/`Check()` 之前就会弹出独立的小窗口要求选择；
  选完立即写盘，之后才按所选模式执行自检（签名模式跳过 QQ/pipe），轮询不会重复提示。
  未选择前自动启动与托盘“启动 QSICK”都不会真正拉起进程。
- WebUI 的 `X-Frame-Options: SAMEORIGIN` 改成了
  `Content-Security-Policy: frame-ancestors 'self' http://127.0.0.1:* http://localhost:*`，
  只放开本机嵌入（见 `src/qsick/webui/app.py`）
