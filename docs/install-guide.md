# Pine Pix CLI 安装指南

以下步骤面向 AI Agent，部分步骤需要用户在浏览器中配合完成授权。

## 环境要求

`pinepix` 是零依赖单文件 Go 二进制（无需 Node.js 或 Python），仅需：

- **macOS / Linux**：`curl` + `bash`
- **Windows**：PowerShell

## 第 1 步 安装 CLI 与 Agent Skills

先检查本机是否已安装 `pinepix`（`pinepix version --check`）。若已安装但非最新版，征得用户同意后可直接运行 `pinepix upgrade --yes --output json` 自动完成校验升级并刷新 Skills；若尚未安装（或旧版本不支持 `upgrade` 命令），按当前操作系统执行对应命令（安装脚本会自动安装 `pinepix` 二进制并链接官方 Agent Skills）：

### macOS / Linux

```shell
curl -fsSL https://www.pinepixai.com/cli/install.sh | bash
```

> 默认安装到 `~/.local/bin/pinepix`。若当前 shell 未包含该目录，请先执行 `export PATH="$HOME/.local/bin:$PATH"`。

### Windows (PowerShell)

```powershell
irm https://www.pinepixai.com/cli/install.ps1 | iex
```

> 默认安装到 `%LOCALAPPDATA%\Programs\pinepix\bin\pinepix.exe`。若当前会话 `PATH` 未包含该目录，请先加入当前会话 `PATH`。

## 第 2 步 登录授权

先检查登录状态：

```shell
pinepix auth status --output json
```

若返回未登录（或退出码 `11`），Agent 启动设备授权流程，将返回的 **授权链接** 和 **授权码** 发给用户，请用户在浏览器中完成确认：

```shell
pinepix auth login --output json
```

发送链接给用户后，立即等待用户确认完成：

```shell
pinepix auth wait --device-code <deviceCode> --timeout 5m --output json
```

> 如果用户明确提供了 API Key（如 CI / 无头环境），也可使用 `PINEPIX_API_KEY` 环境变量或通过 stdin 执行 `pinepix auth set-key` 完成认证，切勿将密钥写入代码库或日志。

## 第 3 步 验证

授权完成后，运行以下命令验证账号信息与可用积分：

```shell
pinepix auth account --output json
pinepix credits summary --output json
```

验证通过后，向用户汇报已就绪，并提示：**配置完成后，重启你的 AI Agent 即可自动加载 Pine Pix Skills 开始使用。**

## 更多参考

- Web 指南：https://www.pinepixai.com/cli
- 开源地址：https://github.com/pinepix-ai/pinepix-cli
- 更新日志：https://github.com/pinepix-ai/pinepix-cli/releases
- 命令说明：运行 `pinepix briefing --output json` 或 `pinepix schema <subcmd> --output json`
