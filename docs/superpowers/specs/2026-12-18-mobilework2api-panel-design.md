# mobilework2api-panel 设计文档

日期：2026-12-18
状态：待批准

## 1. 意图

把多个 **mobilework 账号**（中国移动云犀/MobileWork 体系，OAuth access_token 凭证）包装成一个自托管的 **OpenAI 兼容反向代理网关**：对外暴露统一的 `POST /v1/chat/completions`（流式 + 非流式），对内做多账号池轮转、熔断冷却、会话粘性，并附一个 Web 管理面板用于添加账号（账密登录 / 短信验证码登录）、查看状态与日志。

上游 chat 服务与参考项目 `~/Code/proxy` 完全相同：moma 网关（签名头 + Bearer token + `plugins: auto-router` 路由到 GLM/DeepSeek 等模型），OpenAI 兼容。

**为什么**：`proxy` 解决了单账号的认证与协议转发，但全局单 token、无池、无面板；`workbuddy2api-panel` 有完整的池/面板/熔断/粘性架构，但代理的是另一套上游且绑定大量积分运营功能。本项目取前者之认证内核、后者之架构骨架，砍掉全部运营功能。

## 2. 目标 / 非目标 / 反目标

### 目标

- `POST /v1/chat/completions`（stream / non-stream）、`GET /v1/models`、`GET /healthz`、`GET /status`。
- 多账号池：加权随机 + 轮询两种选号策略；账号级冷却、熔断、连败降权；失败自动换号重试。
- 会话粘性：同一 conversation 尽量落到同一账号，TTL 滚动续期。
- 账号认证全生命周期：账密登录、短信验证码登录（含滑块破解）、token 链式自续期（惰性 + 401 兜底 + 后台主动）、token 判死冷却。
- Web 管理面板（go:embed 单文件前端，无构建链）：账号列表/添加/启停/删除、实时状态、请求日志、在线配置。
- 单二进制 + Docker 部署；Bearer api_key 鉴权；纯文件存储（可选 Upstash Redis 镜像粘性绑定与池状态）。

### 非目标（明确砍掉）

- 签到 / 活跃上报 / 猫猫旅行 / 连登 / 夜猫子 / 开学季 / 成长任务一键完成 / 补偿查领 / trial 领取等**全部运营功能**。
- 积分（credits）体系及依赖它的路由逻辑：成本分层 costTier、积分保底 credit_floor、快过期优先 prefer_expiring、积分日报 cmd/credit、credithist。
- 双 realm（cn/global）体系——mobilework 只有一个上游。
- Anthropic Messages API 转换（`proxy` 有，本项目不做；只做 OpenAI 形态）。
- 多租户/用户体系/计费。

### 反目标（做坏了也算失败）

- 为了"以后可能用得上"预埋抽象；模块按当前需求裁剪。
- 凭证明文落盘到非预期位置、日志打印 token 内容。

## 3. 约束与关键事实（来自参考项目，移植时必须遵守）

来自 `~/Code/proxy`（mobilework 侧，错误即失败）：

1. **token 交换绝不能带 client_id**（带上必返回 1011）；短信登录得来的 client_id 固定为 `858499690438881280`。
2. **refresh_token grant 在新网关不可用**（402），续期只能走「access_token 链式自续期」：`POST /gm/oauth/code`（现有 access_token 当 Bearer + PKCE S256）→ `POST /mw/auth/oauth2/token`（authorization_code grant，新 token 48h 有效）。
3. 只有 `/gm/oauth/code` 返回 **401 才判 token 彻底作废**（判死冷却 30min，期间一切续期短路）；1008 等配置错误不判死。
4. `report-token.json` 是单一事实来源，原子合并写（只覆盖 access_token 等 3 个字段，保留其余元数据，mkstemp + 0600 + os.replace）；时间戳一律**毫秒** epoch。
5. **强制上游 stream=true + 代理内聚合**：非流式大请求 60s 空闲会被中间设备 RST；`is_stream` 必须在覆盖 stream 前读取；usage 在空 choices 尾 chunk。
6. **TCP keepalive 不可移除**（SO_KEEPALIVE，空闲 10s/间隔 10s/8 次，60s 静默 RST 实测 3/3 复现）；连接池 pool_connections=20 / pool_maxsize=50；读超时 300s。
7. 签名头（`X-Server-Param`=base64{appid,csid}、`X-CurTime` 秒级、`X-CheckSum`=md5(APPKEY+X-CurTime+X-Server-Param)）必须在**重试循环内重新生成**（时间戳防过期）。`PROXY_CAPABILITY` 默认 `longshortmem` 并 ljust(24,"0")。
8. 上游必须注入 `plugins: [{"id":"auto-router","allowed_models":[...]}]` 与 `enable_moderation=false`，缺了无法路由。
9. 账密登录请求体字段名是 `cat`/`kit`（`cat` 是**用户名**如 `testuser`，不一定是手机号）而非 username/password；**账密登录同样会触发 4006 滑块挑战**（`password_login.py:155-166`，每轮换新图、每轮只提交一个候选）——滑块破解是两种登录方式共同的关键路径，不是短信登录独有；`trust_env=False`（Go 侧即不要用 ProxyFromEnvironment 或被环境代理干扰内网请求，默认直连）。
10. 滑块破解（tianai-captcha）的 6 个命中参数钉死在 `scripts/login.py:56-63` 注释，算法是 alpha 边缘提取 + 中心差分梯度 + smoothstep 轨迹，**不可改成教科书 Sobel/NCC**。
11. **`X-MW-Version: MW-V1.0.1` 头**：发码、账密登录、短信验码、`/gm/oauth/code`、token 交换**全部**要求（`proxy.py:73-75`）。
12. **Host 头虚拟主机路由**：chat 上游是裸 IP，必须显式设 `Host: moma.hq.cmcc`（`proxy.py:96-99,528`），配置项 `gateway.upstream_host`。
13. **model / max_tokens 兜底**：客户端未传 `model` 时兜底 `GLM5.2`（注意此值不在 auto-router 的 allowed_models 内，上游 model 匹配宽松——不在配置列表的 model 名一律透传，不 400）；未传 `max_tokens` 时兜底 32768（推理模型思考配额会吃光小 max_tokens 导致空答案），客户端显式传则以客户端为准（`proxy.py:76-83,712-714`）。
14. **认证网关基址**：`oauth_base` 默认 `http://<oauth-host>:8081`（桌面端实测新网关，`password_login.py:45-61`），前缀 `/mw2yunxi/api/rbacmgr/api` 可配置；历史 `login.py` 默认地址已标注下线，仅作历史参考。
15. **上游 200 包 JSON 错误 / 空流**：上游可能返回 200 但 body 是错误 JSON 或空流（`UpstreamEmptyResponse`，`proxy.py:598`），须归入错误分类并转 502，不能当成功透传。

来自 `~/Code/workbuddy2api-panel`（架构侧，可裁剪）：

- pool 四维正交状态（disabled / 账号冷却 until / 模型级冷却 / 熔断 breakerUntil + 连败降权 degradeUntil），迁移走唯一状态机。
- 选号管线：候选过滤 → 权重 → Top-N 截断加权随机 → minPickGap 防并发撞号；全冷却兜底选最早到期者。
- 粘性：会话键提取（`metadata.conversation_id` → `prompt_cache_key` → 派生 SHA256 键）、双段哈希（优先空闲账号）、TTL 30m 滚动 + 5m GC、成功才 Bind / 失败 Unbind。
- 面板：go:embed + 严格 CSP；HTML 无鉴权、`/panel/api/*` 走 Bearer；面板内登录流程 state 存内存 TTL 15min，成功后热加载免重启。

## 4. 方案选择（Approaches）

### 4.1 语言与骨架

| 方案 | 取舍 | 结论 |
|---|---|---|
| **A. Go，fork workbuddy2api-panel 裁剪 + 移植 proxy 认证逻辑**（已选定） | 池/面板/熔断/粘性/部署是工作量主体，直接继承；单二进制 + go:embed + Docker 干净。代价：签名/PKCE/续期移植简单，**滑块破解移植（Python/Pillow → Go image）是最大风险点** | ✅ 用户选定 |
| B. Python，proxy.py 扩写 + 反向移植 Go 的池/面板 | 认证零移植；但池与面板架构要重写，部署与并发模型（http.server 每请求一线程）撑不起面板 | 放弃 |

骨架做法：**复制 workbuddy2api-panel 仓库为起点，做删除手术**（第 6 节列出删除清单），再新增 `internal/mwauth` 与改写 `internal/upstream` 的 chat 链路。比从零新建省事，比抽象成"可配置上游"诚实。

### 4.2 登录方式（用户已选定两个，均保留）

- 面板内**账密登录**（主路径，可批量，移植 `scripts/password_login.py`）。
- 面板内**短信验证码登录**（移植 `scripts/login.py` 全链路含滑块；两段式 API：发码 → 验码，中间态存内存 TTL 15min）。
- **手动导入**：因为凭证就是 `auths/` 目录下每账号一个 JSON 文件，用户直接丢文件进目录即可被扫描加载——零代码兜底，面板提供"重新扫描"按钮即可。

无浏览器 OAuth 授权页（mobilework 侧无此入口，设备流不适用）。

### 4.3 模型列表

`GET /v1/models`：静态配置 `models.list`（默认 = proxy 的 auto-router allowed_models 三个模型）+ 可选 `models.upstream_fetch` 开关用任一健康账号透传上游 `/v1/models`（10min 缓存 + 5min 负缓存）。首版只实现静态列表 + hidden 黑名单，动态拉取留作构建者可选。

## 5. 架构

```
client ──OpenAI──▶ server(HTTP层/轮转主循环/错误处置)
                      │
                      ├─ session（粘性键→uid 绑定，内存+可选Redis镜像）
                      ├─ pool（选号/冷却/熔断/降权状态机，state.json 持久化）
                      ├─ mwauth（凭证加载/原子写/链式续期/判死/账密登录/短信登录/滑块）
                      └─ upstream（签名头/强制流式/聚合/SSE透传/KeepAlive/错误分类）

panel(go:embed) ──▶ /panel/api/* ──▶ pool / mwauth / livecfg / reqlog
scheduler：仅 token 主动续期循环（12h），无任何运营排程
```

### 目录结构（自 workbuddy2api-panel 裁剪后）

```
cmd/server/            唯一入口（main + config）
internal/mwauth/       【新增】mobilework 认证：凭证结构、链式续期、判死、账密/短信登录、滑块
internal/upstream/     chat SSE 客户端、payload 改写（plugins 注入等）、SSE 聚合/透传、签名、错误分类
internal/pool/         选号、冷却、熔断、降权、状态机、持久化
internal/session/      会话粘性
internal/server/       /v1/* HTTP 层、轮转主循环
internal/panel/        go:embed 前端 + /panel/api/*
internal/scheduler/    仅 token 续期循环（约 50 行，也可并入 mwauth）
internal/livecfg/      热配置快照
internal/httpauth/     Bearer 鉴权
internal/reqlog/       请求指标 + JSONL 归档
internal/redisstore/   可选 Upstash 镜像（Noop 降级）
auths/                 每账号一个凭证 JSON
data/                  state.json、request-logs/
```

## 6. 从 workbuddy2api-panel 的删除清单（手术范围）

- **整包删除**：`cmd/signin`、`cmd/trial`、`cmd/credit`、`scheduler/travel.go`、`streak.go`、`blackcat.go`、`compensation.go`。
- **upstream 删除**：`tasks.go`、`travel.go`、`streak.go`、`blackcat.go`、`school.go`、`compensation.go`、`trial.go`、`desktop.go`、`report.go`（注意把余额查询用的 `BillingHeaders`/`billingJSON` helper 一并删——mobilework 无 billing）、`profile.go`、`client.go` 的 `DailyCheckin`/`ClaimGift` 等。
- **panel 删除**：`autotask.go`、`taskcenter.go`、`tasks.go`、`tasksweep.go`、`import.go`（cockpit 导入不适用）；panel.go 路由中全部 `checkin|tasks|travel|activity|school|compensation` 端点；前端对应视图。
- **pool 删除**：credits 字段族、costTier/floorBlocked/prefer_expiring、`NoteCheckinDone`/`CheckinDone`/`CooldownUntilTomorrow4AM`（硬冷却改为固定时长 + 自然到期）。
- **scheduler 收缩**：只留 token 续期（替代原 keepalive）；删 `RunCheckinNow`/`runActivity`/`StartTaskSweep`/`StartBalanceRefresh`（无余额概念）与六类排程枚举。
- **config 删除**：`schedule.checkin/travel/activity/blackcat/growth/task_sweep/balance_refresh/*`、`global.*` 整段、`pool.credit_floor/cost_explore_interval/prefer_expiring*`、`panel.package_detail_limit`、`models` 条件查询页可简化。
- **前端**：任务中心、积分构成、补偿等卡片/视图删除；账号卡片去掉积分显示。
- **部署**：Dockerfile 只构建 server 一个二进制；删 signin.sh/credit.sh/login.sh 的签到段（login.sh 整体删除，登录已面板化）。

## 7. 核心模块设计

### 7.1 mwauth（新增，移植自 proxy）

- **凭证格式**（`auths/mw-<账号标识>.json`，账号标识为用户名或手机号，取决于登录路径）：
  ```json
  {"auth": {"accessToken": "...", "obtainedAt": 1730000000000, "expiresAt": 1730172800000},
   "account": {"id": "testuser", "loginType": "password|sms", "label": "可选展示名"}}
  ```
  兼容直接解析桌面端 `report-token.json`（`token`/`accessToken` 双字段）。注意：同一真实账号可能经账密（用户名）与短信（手机号）两条路径分别入库，网关不识别为同一人、池内会并存——接受此行为，用户自行避免重复添加（README 说明）。
- **续期**：`Renew(accessToken)` → `/gm/oauth/code`(PKCE S256) → `/mw/auth/oauth2/token`（不带 client_id）。每账号独立 mutex + 内存缓存（10s）+ 判死戳（deadUntil，30min）。距过期 <1h 惰性续期；401 兜底每轮请求最多续一次；后台循环每 12h 全量主动续期（失败指数退避 60s→1800s，连续 24 次失败降频并记 ERROR）。
- **账密登录**：`PasswordLogin(phone, password)` → 字段 `cat`/`kit` → 短信态 client_id `858499690438881280` 换 token（链路细节以 `scripts/password_login.py:122-126` 为准）。
- **短信登录**：`SmsSend(phone)`（含 tianai 滑块破解）→ `SmsVerify(phone, code)` → 同上升 token。中间态（滑块上下文等）存内存 map，TTL 15min。
- **滑块移植**：`scripts/login.py` 的 `solve_slider`/alpha 边缘提取/中心差分梯度/smoothstep 轨迹移植为 Go（标准库 `image` + `golang.org/x/image`，禁 Pillow 依赖），6 个命中参数原样照抄。**滑块是两种登录方式共同的关键路径**（账密登录同样触发 4006），因此移植验证前置到 M2：先用 proxy 项目的真实滑块样本做 Go 版黄金测试，通过后才排面板开发。**风险备案**：若黄金测试长期不过，首版面板登录整体不可用，仅靠手动丢 `auths/` 文件 + rescan 兜底——此状态下不得宣布项目完成。
- 成功后：原子写凭证文件（tmp+rename，0600）→ `pool.Add` → 热加载生效。

### 7.2 upstream（改写自 workbuddy2api 的 client.go + proxy 的签名/流式）

- **签名**：`SignedHeaders(appid, appkey, capability)` 生成三头；**每次重试重新生成**。APPID/APPKEY 为网关级配置（所有账号共用一对，与 proxy 一致）。chat 上游裸 IP 时显式设 `Host` 头（`gateway.upstream_host`）。
- **Chat 请求**：强制 `stream=true`、注入 `plugins:auto-router`（allowed_models 来自配置）与 `enable_moderation=false`；`model` 缺省兜底 `default_model`（默认 `GLM5.2`，刻意不在 allowed_models 内，上游匹配宽松）、`max_tokens` 缺省兜底 `default_max_tokens`（默认 32768），客户端显式传的一律以客户端为准，未知 model 名透传不拦截；剥离 realm 前缀等 workbuddy 遗留逻辑删除。
- **响应**：`stream:true` → SSE 帧透传（workbuddy 的 normalizeFrame 白名单重建可简化保留；DSML 修复删除——那是 DeepSeek 特性，先验证 mobilework 上游是否需要，留配置开关默认关）；`stream:false` → 本地 Aggregate（tool_calls 按 index 聚合、arguments 最后 json.loads、usage 在空 choices 尾 chunk）。**上游 200 但 body 为错误 JSON / 空流 → 归 ErrServer 处理并转 502**（proxy 实测存在，见 `UpstreamEmptyResponse`）。
- **传输**：KeepAlive transport（TCP keepalive 参数照第 3.6 条）、连接池 20/50、三段超时（短 RPC 总时长 / SSE 首字节 / 流中空闲）。
- **错误分类**（精简为 6 类）：`ErrAuth`(401) / `ErrRate`(429) / `ErrServer`(5xx) / `ErrBadRequest`(4xx 其他，透传不罚号) / `ErrTimeout` / `ErrTransport`。错误体原文透传 + `gateway_hint` 附加。

### 7.3 pool（裁剪自 workbuddy2api）

- 状态：disabled / cooldownUntil(+kind) / modelCooldowns / breakerUntil+fails / degradeUntil+consecutiveFails / inFlight。删 credits 全家。
- 选号：默认 `weighted_random`（权重 = 1 + 闲置补偿 min(小时×0.5, 5)），支持 `round_robin`；过滤条件：非禁用/冷却/熔断/降权、inFlight < max_in_flight；Top-5 加权随机 + minPickGap 100ms；全冷却兜底选最早到期（401 判死号除外）。
- 处置矩阵：
  | 触发 | 处置 |
  |---|---|
  | 401 且续期失败/判死 | 账号级冷却 30min（对齐判死窗口） |
  | 429 | 软冷却 600s × 2^streak 封顶 2h（有上游重置墙钟则对齐） |
  | 5xx 连续 ≥3 | 熔断 30min × 2^retry 封顶 6h，NoteSuccess 清零 |
  | 超时/传输错误连续 ≥5 | 降权出池 10min（封顶 2h） |
  | 4xx 其他 | 不罚号，错误透传 |
  | 上游超时 | 不换号不罚号（沿用 workbuddy 语义） |
- 轮转：MaxRotate=3，换号退避 500ms×2^i 封顶 8s ±25% 抖动。
- 持久化：`data/state.json`（原子写），可选 Upstash 镜像，重启择新恢复。

### 7.4 session（基本照抄 workbuddy2api）

会话键：`metadata.conversation_id` → `conversationId` → 顶层同名 → `prompt_cache_key` → 派生 `d-`+SHA256(system+首条user) 前 16 字节；带 user_id 不派生。双段哈希分配（优先未被绑定账号）。TTL 30m 滚动 + 5m GC。成功 Bind / 失败 Unbind。可选 Redis 镜像。

### 7.5 server（HTTP 层）

- 端点：`POST /v1/chat/completions`、`GET /v1/models`、`GET /healthz`、`GET /status`（池/熔断/降权指标透出）。
- 主循环：粘性解析 → 选号 → Acquire 在途租约 → token 临期先续 → upstream 调用 → 错误分类处置（上表）→ 成功 Bind+NoteSuccess。
- 无请求体大小上限（沿用）；WAF IP fail-fast 删除（mobilework 场景无 WAF 语义）。

### 7.6 panel（裁剪自 workbuddy2api）

- 视图：账号池（状态/冷却倒计时/手动续期/启停/删除/批量）、添加账号（账密表单 + 短信两段式）、请求日志（表 + 详情）、运行状态、配置（在线编辑热生效）。
- 登录 API：`POST /panel/api/login/password`、`POST /panel/api/login/sms/send`、`POST /panel/api/login/sms/verify`；另有 `POST /panel/api/accounts/rescan`（扫描 auths/ 目录热加载，兜住手动导入）。
- 鉴权：`/panel/api/*` Bearer（常量时间比较），HTML 静态资源无鉴权；api_key 首启自动生成。

### 7.7 配置（config.json + env 覆盖，裁剪后）

```jsonc
{
  "listen": ":7863", "api_key": "",
  "auth_dir": "./auths", "state_file": "./data/state.json",
  "gateway": {"appid": "", "appkey": "", "capability": "longshortmem",
              "chat_base": "http://<moma网关IP:端口>/llm", "upstream_host": "moma.hq.cmcc",
              "oauth_base": "http://<oauth-host>:8081", "oauth_prefix": "/mw2yunxi/api/rbacmgr/api",
              "mw_version": "MW-V1.0.1"},
  "models": {"list": ["z.ai/glm-5.2","deepseek/deepseek-v4-flash","jiutian/jiutian-lan-236b"],
             "hidden": [], "default_model": "GLM5.2", "default_max_tokens": 32768},
  "upstream": {"timeout": 300, "header_timeout": 60, "idle_timeout_seconds": 60},
  "pool": {"strategy": "weighted_random", "max_in_flight": 8,
           "breaker_threshold": 3, "breaker_cooldown": 1800, "breaker_cooldown_max": 21600,
           "degrade_threshold": 5, "degrade_cooldown": 600, "degrade_cooldown_max": 7200,
           "idle_weight_per_hour": 0.5, "idle_weight_max": 5},
  "cooldown": {"soft_rate": 600, "soft_rate_max": 7200, "auth_dead": 1800},
  "session_sticky": {"enabled": true, "ttl": 1800, "gc_interval": 300},
  "logging": {"request_enabled": true, "request_retention_days": 7},
  "upstash": {"url": "", "token": ""}
}
```

## 8. 部署

- Dockerfile 两阶段（golang:1.23-alpine 构建 server → alpine:3.20），EXPOSE 7863，HEALTHCHECK /healthz，TZ=Asia/Shanghai，PUID/PGID。
- docker-compose：单服务，挂 `./auths`、`./data`、`./config.json`。
- README：快速开始（docker compose up → 面板加账号 → curl 测试）。

## 9. 测试规划

- 单元：签名头生成、PKCE、token 文件原子写/兼容解析、续期判死窗口、滑块核心函数（用 proxy 项目的真实滑块样本图做黄金测试）、pool 状态机迁移矩阵、选号过滤/兜底、session 键提取与 TTL。
- 集成：mock 上游（httptest）验证强制流式、聚合、错误分类→处置矩阵、401→续期→重放、MaxRotate 换号。
- 端到端：真实凭证手动冒烟（curl stream/non-stream、面板加号），不进 CI。
- 临时测试代码放 `temp_tests/`，验证后删除。

## 10. 里程碑（建议）

1. 删除手术：仓库跑通 `go build ./...` + `go test ./...` 全绿（砍掉运营功能后的 workbuddy 骨架）。
2. mwauth + upstream 改写 + **滑块 Go 移植黄金测试先行**（用真实滑块样本验证，两种登录方式都依赖它）：单账号 curl 打通 chat。
3. pool/session/server 接线上游：多账号轮转 + 熔断 + 粘性。
4. panel：账号管理 + 账密/短信登录 + 日志。
5. Docker + README + 真实凭证冒烟。

## 11. 留给构建者的决定

- SSE 帧重建白名单的具体取舍（先透传，出问题再收紧）。
- `/v1/models` 动态拉取是否本期做（默认不做）。
- 面板前端沿用 workbuddy 的 app.js 裁剪还是重写（建议裁剪）。
- Redis 镜像是否保留（建议保留接口、默认 Noop）。
