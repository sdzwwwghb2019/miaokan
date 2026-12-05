# 构建说明

喵看（开发代号 LiteV）是一个 Go 单文件程序：后端与窗口壳合一，
前端资源（含 hls.js）全部用 `go:embed` 打进 exe，运行时不访问任何 CDN。

## 环境

- Go 1.23+
- 目标平台：Windows amd64（交叉编译即可，不必在 Windows 上构建）
- 图标资源工具（可选）：`rsrc`（`go install github.com/akavel/rsrc@latest`）

## 构建

Windows 上一键构建：双击或在命令行运行 `build.bat`。

手动构建（PowerShell）：

```powershell
# 图标资源（可选，猫爪图标由 assets/make_icon.py 生成；图标没变可跳过）：
rsrc -arch amd64 -ico assets/icon.ico -o rsrc_windows_amd64.syso
$env:GOOS="windows"; $env:GOARCH="amd64"; $env:CGO_ENABLED="0"
go build -ldflags "-H windowsgui -s -w" -o LiteV.exe .
```

产物 `LiteV.exe` 即成品（发布时改名为 `喵看.exe`）。

## 本地自测

- 无头模式（仅非 Windows 平台）：直接 `go run .`，访问终端打印的本机地址。
- 单元测试：`go test ./...`
- 真实源联调测试（会真的请求各源接口）：`LITV_LIVE=1 go test ./internal/app/ -run TestLive -v`

## 说明

- 配置、收藏与设置在运行时存于 `%APPDATA%\LiteV\config.json`，
  首页自定义图片存于同目录的 `homepics\` 下——这些都是用户数据，不进仓库。
- 更完整的架构与开发记录见 `docs/DEVELOPMENT.md`。
