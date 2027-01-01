# pinepix-cli

Pine Pix 官方 **Agent-First CLI** 与开放标准 **Agent Skills** 仓库。

## 通过 AI Agent 一行安装

将下方提示词发给任意 AI Agent（Claude Code、Codex、Cursor、Trae、GitHub Copilot、Windsurf、WorkBuddy 等），即可自动完成安装、Skills 链接与设备授权：

```text
帮我安装 Pine Pix CLI: https://www.pinepixai.com/cli/install-guide.md
```

（English prompt: `Help me install Pine Pix CLI: https://www.pinepixai.com/cli/install-guide.en.md`）

也可以访问 Web 引导页：[https://www.pinepixai.com/cli](https://www.pinepixai.com/cli)，或查阅本地指南 [docs/install-guide.md](docs/install-guide.md)。

## 定位与核心特性

- **零依赖单文件 Go 二进制**：`CGO_ENABLED=0` 静态编译，覆盖 macOS / Linux / Windows（`amd64` / `arm64`），无需 Node.js 或 Python 运行时。
- **Agent-First 通信协议**：
  - `--output json`（默认）严格分离通道：`stdout` 仅输出单行合法 JSON Envelope（`schemaVersion: "1"`），提示、链接与错误均输出至 `stderr`；
  - 内置 `--jq`（`itchyny/gojq`）过滤大 JSON，保护 Agent 上下文窗口；
  - 支持 `--dry-run`（不落库不扣费）、`--idempotency-key`（安全重试）、`--credit-ceiling`（服务端强消费上限门禁）、全局 `--task` / `PINEPIX_TASK`（跨 job 账单归集，事后用 `task list` / `task billing` 对账）、`--task-credit-budget` / `PINEPIX_TASK_CREDIT_BUDGET`（同一 `--task` 下所有任务的积分总上限，由服务端强制）。
- **语义化退出码**：
  - `0` 成功
  - `1` 通用/未知失败，或等待的任务以 `FAILED` / `CANCELLED` 结束（写操作禁止盲目重放，应先按 `idempotencyKey` / `jobId` 查远端状态）
  - `2` 参数或 Schema 校验失败（可查 `pinepix schema <subcmd>`）
  - `10` 需要人工确认（如 `CREDIT_APPROVAL_REQUIRED` 或破坏性操作）
  - `11` 需要登录或凭证失效
  - `13` 策略、权限、会员档位或余额不足阻断（不重试）
  - `20` 异步轮询超时（保留 `jobId` / `deviceCode` 续查，禁止重提）
- **安全凭据治理**：
  - 主通道采用 **OAuth 2.0 Device Flow（RFC 8628）**（`auth login` + `auth wait --device-code`），凭据仅存于系统钥匙串（`go-keyring`）；
  - 兜底支持 **Scoped API Key**（`PINEPIX_API_KEY` 或 `pinepix auth set-key` 通过 stdin 读入），绝不写入工作区或日志。
- **版本管理与安全自更新**：每 24 小时最多检查一次最新版本（同时感知服务端 `X-Pinepix-Cli-Latest` 响应头），有新版时在 `stderr` 提示、写入 `briefing` 的 `upgradeHint` 并在任意命令的 JSON Envelope `.meta.update` 中结构化透出；支持 `pinepix version --check` / `pinepix upgrade --check` 实时检查，与 `pinepix upgrade --yes`（经 SHA-256 校验原子升级二进制并同步刷新官方 Skills，不传 `--yes` 时以退出码 `10` 要求先征得用户同意）。设置 `PINEPIX_NO_UPDATE_CHECK=1` 可关闭后台检查，CI 环境（`CI` 变量非空）默认不检查。
- **多宿主 Skill 分发**：内置 `skills/pinepix/`、`skills/pinepix-commerce/`、`skills/pinepix-drama/` 开放标准 Skill，安装脚本自动探测并软链至 `~/.agents/skills/` 以及已安装的宿主目录（Claude Code、Codex、Cursor、Trae、Windsurf、GitHub Copilot、WorkBuddy、OpenCode、Gemini CLI 等），支持 `--no-skills`。

## 快速开发

```bash
make test         # 运行全量单测（含 -race）
make lint         # go vet + gofmt + shellcheck
make build        # 构建 ./bin/pinepix
make cross-check  # 校验 6 端 CGO_ENABLED=0 静态交叉编译
```

## 命令树总览

```text
pinepix
├── version [--check] / upgrade (update) / briefing / schema [command...]
├── auth      login | wait | status | set-key | list | use | rename | logout | account
├── credits   summary | ledger
├── model     list | skill
├── media     stage | list | get | promote | delete
├── estimate
├── image     run | edit | outpaint | remove-bg
├── video     run | erase | enhance | trim | reframe
├── voice     list | dub | tts | tts-quote | tts-catalog | preflight | condense | replace-voices | replace
├── job       list | get | watch | cancel | download
├── ai-task   get | watch
├── task      list | billing
├── product   list | get | create | selling-points | build-facts | confirm-facts
├── character list | get | create | voices
├── remake    quote | list | status | stop | export-jianying | step (options | people | create | list | get | settings | quote | erase | analyze | script | prompts | edit | storyboard | video | select-version | deliver)
├── translate languages | quote | run | status | download | multi (create | list | confirm | reopen | cancel | resume)
├── pdp       list | get | plan | generate
├── canvas    list | create | get | clone | sync | draft
├── drama     init | create | list | get | source-register | diff | push | shots | episode (add | delete) | quote | generate | shot | compose | export-jianying
└── space     info | folders | assets
```

## 接口契约校验

`internal/cli/testdata/api-contract.json` 只收录 CLI 实际用到的接口和字段。`TestAPIContract` 会执行 `schema` 中每条命令的示例，核对路径、必填幂等键、查询参数和请求字段。后端接口变更后，用最新的 OpenAPI 文档刷新并检查差异：

```bash
PINEPIX_OPENAPI=/path/to/openapi-browser.json go test -count=1 ./internal/cli -run TestAPIContract
```

## License

MIT License — see [LICENSE](LICENSE).
