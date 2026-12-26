# CLAUDE.md

本文件给在此仓库工作的 Claude Code / 自动化助手提供指引，重点是敏感信息与本地配置管理。

## 项目速览

- Go 微内核聊天机器人：入口 `cmd/icarosu`，默认本地直接循环（stdin/stdout），`-onebot` 才接入 OneBot v11。
- 插件位于 `internal/plugins/...`，由 `bundles/standard` 和 `cmd/icarosu` 显式装配；内核在 `internal/kernel`，契约在 `internal/sdk`。
- 常用验证：`gofmt -l .`、`go build ./...`、`go vet ./...`、`go test -count=1 ./...`。

## 敏感信息规则（必须遵守）

仓库是公开仓库（`origin` 指向 GitHub），任何提交都可能被永久检索。

1. **禁止提交真实密钥/凭据**
   - 包括但不限于 `api_key`、`access_token`、`token`、`password`、`secret`、私钥、`.env`、Cookie、数据库/日志/会话数据。
   - 已跟踪的模板文件（`configs/llm.yaml`、`configs/config.example.yaml`）中的敏感字段必须保持空字符串或占位符，例如 `api_key: ""`、`access_token: "{{ONEBOT_TOKEN}}"`。
   - 真实 LLM provider 配置只写在 `configs/llm.local.yaml`（已被 `.gitignore` / `.dockerignore` 忽略）；主配置只写在 `configs/config.yaml`。不要使用 `git add -f` 添加它们。
2. **禁止提交个人/内网隐私**
   - 不要写真实内网 IP（`192.168.x.x`、`10.x.x.x`、`172.16-31.x.x`）、内网主机名、本机绝对路径（如 `/home/<user>/...`）。
   - 不要写真实 QQ 号/用户 ID/群号、邮箱、手机号等个人信息；示例统一使用 `127.0.0.1`、`localhost`、`example.com`、`123456789` 这类占位值。
   - 文档中的配置示例同样适用；`docs/ARCHITECTURE.md` 里的 `{{ONEBOT_TOKEN}}` 是合法占位符。
3. **提交前检查**
   - `git status --short` 确认没有 `configs/config.yaml`、`configs/llm.local.yaml`、`data/` 等本地文件被跟踪。
   - 运行 `go test ./internal/linttest`：`TestNoHardcodedSecrets` 会扫描 `sk-` 形式的 key、形如 `api_key/token/secret/password: "..."` 的赋值，以及私有 IPv4 地址。
   - 可用以下命令辅助扫描（输出只用于定位，不要把命中的真实值粘贴到对话、文档或提交信息里）：

     ```bash
     git grep -nE '(sk-[A-Za-z0-9_-]{16,}|(api[_-]?key|access[_-]?token|token|secret|password|passwd)[[:space:]]*[:=][[:space:]]*"[^"]{6,}"|192\.168\.|10\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}|172\.(1[6-9]|2[0-9]|3[01])\.[0-9]{1,3}\.[0-9]{1,3})'
     ```

   - 如果怀疑泄露：先不要 `git add`；立即在真实环境轮换该密钥，再从工作区和历史中移除。需要改写历史或强制推送时，先征得用户明确同意。
4. **日志与对话**
   - 不要在回复、测试输出、日志、Trace 或截图中打印完整密钥、token、真实内网地址或个人信息；需要说明时只报告"已设置/为空"或文件路径。
   - 不要把 `configs/config.yaml`、`configs/llm.local.yaml` 的内容复制进 issue、PR、文档或提交信息。
5. **本地配置约定**
   - 主配置模板：`configs/config.example.yaml`；复制为 `configs/config.yaml` 后修改。
   - Provider 模板：`configs/llm.yaml`；复制为 `configs/llm.local.yaml` 后填入真实 `base_url` / `api_key` / 模型。
   - `configs/config.example.yaml` 的 `llm_config_file` 指向 `llm.local.yaml`，确保真实密钥文件不会被误加载或误提交。
