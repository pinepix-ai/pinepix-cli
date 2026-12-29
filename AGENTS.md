# pinepix-cli

PinePix 官方 Go CLI 与开放标准 Agent Skill 仓库。

## 开发与校验

```bash
make test
make lint
make cross-check
```

## 工程约束

- **静态编译红线**：必须保持 `CGO_ENABLED=0` 下 macOS / Linux / Windows（`amd64` / `arm64`）全部编译通过，不得引入需要 CGO 的依赖。
- **stdout / stderr 严格分离**：`--output json` 模式下 `stdout` 只允许输出合法 JSON（或 `--jq` 过滤结果）；任何人类可读提示、进度、授权链接、警告、错误一律写 `stderr`。
- **凭据安全红线**：Token、Refresh Token、API Key 仅允许存入系统钥匙串（`auth.CredentialStore`）或经由环境变量/stdin 读取；禁止写入配置文件、工作区、日志或错误原文。
- **语义退出码契约**：`0` 成功、`1` 通用失败（含等待的任务以失败或取消结束）、`2` 参数错误、`10` 需人工确认、`11` 需登录、`13` 策略/余额阻断、`20` 异步等待超时；修改前须同步更新 `skills/pinepix/` 与 `pinepix-server` 协议。
- **确定性非偶发测试**：时间推进与轮询退避一律注入 `Clock` / `Sleeper`（禁止真实 `time.Sleep`）；单测必须使用 `auth.MemoryStore` 与 `httptest.NewServer`，严禁触碰宿主机真实 Keychain 或真实外网。
