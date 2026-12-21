<h1 align="center">MobileWork2API Panel</h1>

> **mobilework2api-panel：基于 workbuddy2api-panel 裁剪改造的 MobileWork 网关**

将 MobileWork（中国移动云犀）账号包装为 **OpenAI 兼容** 与 **Anthropic Messages 兼容** API 的自托管多账号网关：多账号池轮转、冷却/熔断/降权、会话粘性、用量统计、请求日志、余额查询与内嵌 Web 管理面板。

本项目 fork 自 [Sliverkiss/workbuddy2api](https://github.com/Sliverkiss/workbuddy2api)（后续分支 [linguo2625469/workbuddy2api-panel](https://github.com/linguo2625469/workbuddy2api-panel)）；原项目版权与 MIT 许可见 [LICENSE](LICENSE)。

## 功能概览

- **双协议接口**：OpenAI `/v1/chat/completions` 与 Anthropic `/v1/messages`（流式 SSE / 非流式），共用账号池与错误处置
- **认证登录**：SIM 授权推送、短信验证码、账号密码、access_token 导入；滑块（tianai-captcha）自动破解
- **Token 续期**：PKCE 链式续期（`/gm/oauth/code` → `/mw/auth/oauth2/token`），后台每 12h 主动续期，失败指数退避
- **账号池**：加权随机 / 轮询 / 顺序耗尽、轮转换号退避、401 续期重放、429 冷却、5xx 熔断、超时/传输降权
- **会话粘性**：按 conversation_id / prompt_cache_key / 内容派生键绑定账号
- **可观测性**：逐请求用量统计、请求指标与 JSONL 归档、运行日志（含对话频道）、账号余额查询
- **Web 面板**：账号池、批量添加、运行状态、用量、模型配置、配置、运行日志

## 快速开始

### 1. 准备配置

```bash
cp config.example.json config.json
```

编辑 `config.json`，至少确认：
- `api_key`：面板和 API 鉴权密钥（留空 = 不鉴权，建议仅本机/私网使用）
- `gateway.chat_base`：上游 chat 端点（默认 `https://mobilework.10086.cn/llm/v1/chat/completions`）
- `gateway.oauth_base`：认证网关（默认 `https://mobilework.10086.cn`）
- `auth_dir` / `state_file`：凭证目录与状态文件

`moma` 模式（默认 `gateway.moma: true`）使用 MobileWork App 的 `X-Ai-*` 请求头，无需 `appid/appkey`；关闭则使用三签名头模式。

### 2. 启动

**源码运行：**

```bash
go build -trimpath -ldflags="-s -w" -o mw2api ./cmd/server
./mw2api -config config.json
```

**Docker Compose：**

```bash
docker compose up -d --build
```

国内网络可指定 Alpine 镜像源：

```bash
APK_MIRROR=https://mirrors.aliyun.com \
  PUID=$(id -u) PGID=$(id -g) docker compose up -d --build
```

面板地址：`http://127.0.0.1:7863/panel/`。

## 登录 / 添加账号

### 面板添加

- **添加账号**（顶栏弹窗）：SIM 授权推送 / 短信验证码 / 账号密码
- **批量添加**（左侧视图）：
  - SIM 授权：每行一个手机号，手机 App 逐个确认
  - 短信验证码：每行一个手机号，发送后逐行填写验证码提交
  - 账号密码：每行 `用户名,密码` 或 `用户名=密码`
  - Token 导入：每行 `access_token` 或 `id=access_token`（通过 userinfo 自动识别账号）
  - 队列支持状态展示、失败重试、移除、自动刷新账号池

### 命令行 `cmd/mwlogin`

```bash
# SIM 授权推送（手机 App 确认）
go run ./cmd/mwlogin -sim -phone 138xxxxxxxx -auth-dir ./auths

# 短信验证码（交互输入验证码）
go run ./cmd/mwlogin -sms -phone 138xxxxxxxx -auth-dir ./auths

# 账号密码（密码从环境变量读取）
MW_PWD='***' go run ./cmd/mwlogin -password -user <用户名> -auth-dir ./auths

# 查询账号余额（剩余 / 总额 / 已用）
go run ./cmd/mwlogin -balance -auth-dir ./auths
```

成功后写入 `auths/mw-<id>.json`（0600，不打印 token）。

### 凭证文件格式

`auths/mw-<id>.json`：

```json
{
  "auth": {
    "accessToken": "access_token 明文",
    "obtainedAt": 1797759847303,
    "expiresAt": 1797846290879
  },
  "account": { "id": "138xxxxxxxx", "loginType": "sim", "label": "可选昵称" }
}
```

- 兼容桌面端 `report-token.json`（`token` / `accessToken` + `accessTokenExpiresAt`）
- 扫描文件名：`mw-*.json`、`mobilework-*.json`、`report-token.json`
- 面板「重扫」按钮或 `POST /panel/api/accounts/rescan` 可热对齐目录

## 模型配置

默认对外模型：

| 对外模型 ID | 上游 ModelId |
|---|---|
| `moma-deepseek-v4-1-flash` | `DeepSeek-V4.1-Flash` |
| `moma-glm-v5-3-flash` | `GLM-V5.3-Flash` |

- `models.list`：对外暴露的模型列表（`/v1/models` 只列出其中的非隐藏项）
- `models.aliases`：对外模型 ID → 上游 modelId 映射
- `models.hidden`：隐藏的模型（不列出且拒绝调用）
- `models.default_model`：客户端未传 `model` 时兜底（默认 `moma-deepseek-v4-1-flash`）
- `models.default_max_tokens`：客户端未传 `max_tokens` 时兜底（默认 `32768`）

## API 接口

鉴权：`Authorization: Bearer <api_key>`；Anthropic 接口额外兼容 `x-api-key: <api_key>`。`/healthz` 无鉴权。

### OpenAI 兼容

```bash
API_KEY=$(python3 -c 'import json;print(json.load(open("config.json"))["api_key"])')

curl http://127.0.0.1:7863/v1/chat/completions \
  -H "Authorization: Bearer $API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "moma-deepseek-v4-1-flash",
    "messages": [{"role": "user", "content": "你好"}],
    "max_tokens": 128
  }'
```

- 支持 `stream: true`（SSE 透传）与非流式（上游强制流式后本地聚合）
- 保留 `reasoning_content`（非流式会聚合进 `message.reasoning_content`）
- `GET /v1/models`：模型列表
- `GET /healthz`：无鉴权健康检查（池无可服务账号时 503）
- `GET /status`：池计数、账号状态、模型锁、粘性会话数

### Anthropic Messages 兼容

Claude Code 环境变量：

```bash
export ANTHROPIC_BASE_URL=http://127.0.0.1:7863
export ANTHROPIC_API_KEY=<config.json 中的 api_key>
```

> `ANTHROPIC_BASE_URL` 只填到端口，**不要**带 `/v1/messages`；Claude Code 会自动拼接 `/v1/messages`。

直接调用：

```bash
curl http://127.0.0.1:7863/v1/messages \
  -H "x-api-key: $API_KEY" \
  -H "anthropic-version: 2023-06-01" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "moma-deepseek-v4-1-flash",
    "max_tokens": 64,
    "messages": [{"role": "user", "content": "只回复OK"}]
  }'
```

支持：
- 请求：`system`（字符串/文本块数组）、文本、图片（base64/url）、`tools`、`tool_choice`、`tool_use` / `tool_result`、`stop_sequences`、`top_p`、`temperature`
- 响应：文本块与 `tool_use` 块、`stop_reason`（`end_turn` / `max_tokens` / `tool_use`）、usage
- 流式事件：`message_start`、`content_block_start/delta/stop`、`message_delta`、`message_stop`
- 错误格式：Anthropic `{"type":"error","error":{"type":"...","message":"..."}}`

## Web 管理面板

访问 `http://127.0.0.1:7863/panel/`，输入 `api_key` 进入：

| 视图 | 功能 |
|---|---|
| 账号池 | 状态/冷却倒计时、余额（剩余/总额）、解冻/禁用/暂停/恢复/续期/移除、全部保活、备注 |
| 批量添加 | SIM 授权/短信/账密/Token 导入的批量队列，状态、重试、移除 |
| 运行状态 | 服务概览（账号数、运行时长、粘性会话）与请求指标（成功率、失败数、平均耗时、归档状态） |
| 用量 | Token 用量卡片、时序图、按账号/模型明细、时间范围查询 |
| 模型配置 | 静态模型列表（对外 ID / 上游 ModelId / 默认标记） |
| 配置 | 本地模型接入地址展示与复制、在线编辑 `config.json`（热生效/需重启提示） |
| 运行日志 | 请求记录（可点击展开详情：状态、TTFB、tokens、来源 IP/UA、请求 ID）、运行日志（全部/对话/系统频道） |

### 面板 API（`/panel/api/*`，Bearer 鉴权）

- `GET overview` / `logs` / `request_metrics` / `request_logs` / `models` / `usage` / `config`
- `GET accounts/{uid}/balance` / `GET balances`：余额查询（30s 缓存）
- `POST accounts/{uid}/revive|disable|pause|resume|remove|renew`
- `POST accounts/rescan` / `POST accounts/import`
- `POST keepalive_all` / `POST usage/save` / `POST config`
- `POST login/password`
- `POST login/sms/send` / `POST login/sms/verify`
- `POST login/sim/start` / `POST login/sim/result`

## 配置说明

| 字段 | 默认 | 说明 |
|---|---|---|
| `listen` | `:7863` | 监听地址 |
| `api_key` | 空 | Bearer / x-api-key 鉴权密钥 |
| `auth_dir` | `./auths` | 凭证目录 |
| `state_file` | `./data/state.json` | 池状态文件 |
| `dns_servers` | `[]` | 出站 DNS，空 = 系统解析器 |
| `server.read_timeout` | `300s` | 入站读超时 |
| `logging.*` | 见示例 | 请求指标/JSONL 归档开关、保留天数、容量上限、调用来源记录 |
| `cooldown.soft_rate` | `600s` | 429 软冷却基数 |
| `cooldown.soft_rate_max` | `2h` | 软冷却退避上限，也是 hard 冷却默认时长 |
| `cooldown.auth_dead` | `30m` | token 判死后的账号硬冷却时长 |
| `gateway.moma` | `true` | MobileWork App 的 moma 模式（`X-Ai-*` 头，无签名） |
| `gateway.chat_base` | `https://mobilework.10086.cn/llm/v1/chat/completions` | 上游 chat 端点（未以 `/chat/completions` 结尾会自动补全） |
| `gateway.upstream_host` | 空 | 可选 Host 头（空 = 使用 URL 主机） |
| `gateway.appid` / `appkey` / `capability` | 空 / 空 / `longshortmem` | 非 moma 模式的三签名凭据 |
| `gateway.oauth_base` / `oauth_prefix` / `mw_version` | `https://mobilework.10086.cn` / `/mw2yunxi/api/rbacmgr/api` / `MW-V1.0.1` | 认证网关配置 |
| `models.list` / `hidden` / `aliases` / `default_model` / `default_max_tokens` | 见示例 | 模型列表、黑名单、别名映射、默认模型与最大输出 |
| `upstream.timeout_seconds` / `header_timeout_seconds` / `idle_timeout_seconds` | `300` / `60` / `60` | 短 RPC / SSE 首字节 / SSE 空闲超时 |
| `upstash.url` / `token` | 空 | 可选 Redis/Upstash 状态镜像 |
| `pool.strategy` | `weighted_random` | `weighted_random` / `round_robin` / `sequential_exhaust` |
| `pool.account_order` | `[]` | 有序策略的固定账号顺序 |
| `pool.max_in_flight` | `8` | 单账号最大在途请求数 |
| `pool.breaker_*` | 见示例 | 熔断阈值与退避时长 |
| `pool.degrade_*` | 见示例 | 连败降权阈值与时长 |
| `pool.idle_weight_*` | `0.5` / `5.0` | 闲置补偿权重 |
| `session_sticky.enabled` / `ttl` / `gc_interval` | `true` / `30m` / `5m` | 会话粘性开关、TTL、GC 周期 |

环境变量覆盖（非空才生效）：`MW2A_LISTEN` · `MW2A_API_KEY` · `MW2A_AUTH_DIR` · `MW2A_STATE_FILE` · `MW2A_DNS` · `MW2A_SOFT_RATE` · `MW2A_SOFT_RATE_MAX` · `MW2A_TIMEOUT_SECONDS` · `MW2A_HEADER_TIMEOUT_SECONDS` · `MW2A_IDLE_TIMEOUT_SECONDS` · `MW2A_GATEWAY_APPID` · `MW2A_GATEWAY_APPKEY` · `MW2A_GATEWAY_CHAT_BASE` · `MW2A_GATEWAY_OAUTH_BASE`。

## 核心行为

- **选号权重**：`weight = 1 + 闲置补偿(min(闲置小时 × idle_weight_per_hour, idle_weight_max))`
- **401**：先强制续期重放一次；仍失败则账号按 `cooldown.auth_dead` 硬冷却
- **429**：优先解析响应中的重置时间；否则按 `soft_rate × 2^streak` 冷却（封顶 `soft_rate_max`），支持 `Retry-After`
- **5xx**：连续失败达 `breaker_threshold` 触发熔断退避，成功清零
- **超时 / 传输错误**：连续达 `degrade_threshold` 降权出池
- **其他 4xx**：错误透传、不罚号
- **轮转换号**：最多 `MaxRotate` 次，间隔 `500ms × 2^i` 封顶 8s（±25% 抖动）
- **会话粘性**：请求成功绑定，失败解绑，TTL 滚动续期
- **Token 续期**：距过期 <1h 惰性续期；后台每 12h 全量主动续期，失败指数退避（60s→30m），连续 24 次失败降频记 ERROR

## 开发与测试

```bash
gofmt -l .
go vet ./...
go build ./...
go test ./...
node --check internal/panel/app.js
node --check internal/panel/mobile.js
```

## 安全与合规

- `auths/` 保存明文 access_token，请勿提交或泄露；`.gitignore` 已忽略 `auths/`、`data/`、`config.json`
- 建议启用 `api_key` 并仅在可信网络暴露；`/healthz` 恒无鉴权仅返回池计数
- 本项目仅供学习与个人自用；使用者应遵守目标平台服务条款与所在地法律，自行承担账号与使用风险
- 再分发时请保留原仓库 MIT 版权与许可声明（见 [LICENSE](LICENSE)）
