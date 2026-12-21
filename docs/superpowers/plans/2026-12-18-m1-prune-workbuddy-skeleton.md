# M1：workbuddy2api-panel 删除手术 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 以 workbuddy2api-panel-main 为起点复制出新仓库 mobilework2api-panel，删除全部运营功能（签到/活跃/旅行/保活排程/连登/夜猫子/成长任务/补偿/trial/积分体系），构建与既有测试全绿。

**Architecture:** 纯删除 + 编译器驱动的调用点修复，不新增功能、不改上游链路（上游改写属 M2）。保留：pool 状态机、session 粘性、server HTTP 层、panel 骨架、token keepalive 调度。

**Tech Stack:** Go 1.22.5+（go.mod；本机 go1.26.5）、标准库 net/http、go:embed、redis/go-redis/v9（可选）。

**Spec:** `docs/superpowers/specs/2026-12-18-mobilework2api-panel-design.md`（§2 非目标、§6 删除清单是本计划的依据）

**源仓库:** `<upstream-workbuddy-repo>`（module `github.com/linguo2625469/workbuddy2api-panel`，182 个 .go 文件，含测试）

## Global Constraints

- 只做删除与编译修复：不重构保留代码、不改函数签名（除非签名本身属于被删功能）、不改行为语义。
- 代码注释保持中文，与项目现有风格一致。
- 每个任务结束必须 `go build ./... && go test ./...` 全绿（Task 1 记录的基线失败除外，且失败数不得增加）。
- 不读取、不复制任何真实凭证：源仓库的 `auths/`、`data/`、`config.json` 一律不拷贝。
- 双 realm、模型前缀、WAF fail-fast、usage/reqlog、Redis 镜像：本里程碑**保留不动**（realm 收缩在 M2 随上游改写一起做）。
- git commit 步骤仅在用户明确授权后执行；未授权时跳过 commit 步骤，改动留在工作区。

## Review Focus

1. **被删功能的测试残留**：`internal/panel/autotask_*_test.go`、`credit_*_test.go`、`compensation_*_test.go` 等测试文件引用被删代码——每个删除任务的验证步骤必须含 `go test ./...` 全绿（编译器会抓住残留引用）。
2. **前端 JS 调用已删 API**：`app.js`/`mobile.js` 里 `fetch('/panel/api/checkin_all')` 之类调用编译期查不出——Task 5 含 grep 残留检查步骤。
3. **旧 state.json 兼容**：`data/state.json` 含 credits 等旧字段，pool 加载不得报错——Task 6 含黄金测试。
4. **Dockerfile / CI 引用已删二进制**：构建期不暴露（本地不跑 docker build）——Task 2 含 grep 残留检查步骤。
5. **main.go `saveConfig` 热更新分发**引用将删的 pool setter（`SetCreditFloor`/`SetPreferExpiring`/`SetCostExploreInterval`）与 scheduler 方法（`SetBalanceInterval`/`SetExpiringSoonWindow`）——Task 6 显式修复而非等编译器报错后随意处置。

---

### Task 1: 仓库初始化与基线

**Files:**
- Create: `<repo-root>/` 全量（自源仓库复制）
- Modify: `go.mod:1`（module 改名）

**Interfaces:**
- Consumes: 源仓库 `<upstream-workbuddy-repo>`
- Produces: module 路径 `mobilework2api-panel`（后续所有任务的 import 根）、基线测试结果记录

- [ ] **Step 1: 复制源仓库（排除凭证与 VCS）**

```bash
rsync -a --exclude '.git' --exclude 'auths/' --exclude 'data/' --exclude 'config.json' \
  <upstream-workbuddy-repo>/ <repo-root>/
```

- [ ] **Step 2: 确认无凭证混入**

Run: `ls <repo-root>/auths <repo-root>/data <repo-root>/config.json 2>&1`
Expected: 三个路径均 "No such file or directory"

- [ ] **Step 3: module 改名**

```bash
cd <repo-root>
go mod edit -module mobilework2api-panel
grep -rl 'github.com/linguo2625469/workbuddy2api-panel' --include='*.go' . | xargs sed -i '' 's|github.com/linguo2625469/workbuddy2api-panel|mobilework2api-panel|g'
```

- [ ] **Step 4: 建立基线（全量构建+测试，记录结果）**

Run: `go build ./... && go test ./... 2>&1 | tee /tmp/m1-baseline-test.log`
Expected: build 成功；测试全绿。若有失败，记入 `/tmp/m1-baseline-test.log` 作为基线（后续任务只允许减少不允许增加）。

- [ ] **Step 5: git init + 基线提交（需用户授权 commit；未授权则只做 git init）**

```bash
git init && git add -A && git commit -m "chore: fork workbuddy2api-panel as mobilework2api-panel baseline"
```

---

### Task 2: 删除运营入口、脚本与部署瘦身

**Files:**
- Delete: `cmd/signin/`、`cmd/trial/`、`cmd/credit/`、`signin.sh`、`credit.sh`、`login.sh`、`scripts/task_*.py`、`scripts/probe_active.py`、`scripts/probe_max_tokens.py`
- Modify: `Dockerfile`、`docker-compose.yml`、`.github/workflows/*.yml`

**Interfaces:**
- Consumes: Task 1 的仓库
- Produces: 唯一入口 `cmd/server`；`Dockerfile` 只构建/拷贝 `server` 一个二进制

- [ ] **Step 1: 删除文件**

```bash
rm -rf cmd/signin cmd/trial cmd/credit signin.sh credit.sh login.sh
rm -f scripts/task_*.py scripts/probe_active.py scripts/probe_max_tokens.py
```

- [ ] **Step 2: Dockerfile 瘦身**

删除 signin/login/credit/trial 二进制的构建与拷贝行；若 `python3`/`bash` 仅为被删脚本服务则一并移除。保留：server 构建、EXPOSE 7863、HEALTHCHECK `/healthz`、PUID/PGID、TZ。

- [ ] **Step 3: CI 对齐**

`.github/workflows/` 中 go-binaries 类 workflow 的构建矩阵只留 `cmd/server`。

- [ ] **Step 4: 残留检查（Review Focus #4）**

Run: `grep -rn 'signin\|cmd/credit\|cmd/trial\|login\.sh' Dockerfile docker-compose.yml .github/ 2>/dev/null`
Expected: 无输出

- [ ] **Step 5: 构建+测试全绿**

Run: `go build ./... && go test ./...`
Expected: PASS（对比基线无新增失败）

- [ ] **Step 6: Commit**

```bash
git add -A && git commit -m "chore: remove ops entrypoints, scripts; slim Dockerfile and CI"
```

---

### Task 3: scheduler 收缩为 token 保活 + schedule 配置裁剪

**Files:**
- Delete: `internal/scheduler/travel.go`、`streak.go`、`blackcat.go`、`compensation.go` 及对应 `*_test.go`
- Modify: `internal/scheduler/scheduler.go`（删 `RunCheckinNow`/`runActivity`/`StartTaskSweep`/`StartBalanceRefresh`/六类 `nextWake` 枚举，只留 keepalive 排程与 `RunKeepaliveNow`/`Reconfigure`）
- Modify: `cmd/server/config.go:71-119`（删 checkin/travel/activity/blackcat/growth/task_sweep/balance_refresh/include_disabled_in_tasks 字段与 `checkHourRange` 对应调用 683-700，保留 keepalive_hours/keepalive_enabled）
- Modify: `cmd/server/main.go:189`（`scheduler.New` 配置与启动调用点）

**Interfaces:**
- Consumes: Task 2 的仓库
- Produces: `scheduler.Scheduler` 仅剩方法：`New(Config)`、启动/停止、`RunKeepaliveNow(ctx)`、`Reconfigure(...)`（签名为裁剪后实际保留者）；panel 的 `keepaliveAll` 继续可用

- [ ] **Step 1: 删除运营排程文件**

```bash
rm -f internal/scheduler/{travel,streak,blackcat,compensation}.go internal/scheduler/{travel,streak,blackcat,compensation}_test.go
```

- [ ] **Step 2: 编译器驱动修复 scheduler.go**

`go build ./internal/scheduler/` 按报错逐个删除引用已删类型的代码（`RunCheckinNow`、`runActivity`、`StartTaskSweep`、`StartBalanceRefresh`、`nextWake` 中六类任务枚举只留 keepalive 分支）。`StartBalanceRefresh` 删除理由：余额查询依赖将删的 billing API 与 credits 概念。

- [ ] **Step 3: config.go 裁剪**

删除字段：`CheckinHours/TravelHours/ActivityHours/BlackcatHours/GrowthHours`、`CheckinEnabled/TravelEnabled/ActivityEnabled/BlackcatEnabled/GrowthEnabled`、`BalanceRefreshEnabled/BalanceRefreshMinutes`、`TaskSweepEnabled/TaskSweepMinutes`、`include_disabled_in_tasks`；保留 `KeepaliveHours/KeepaliveEnabled`。同步删除 `checkHourRange` 中对已删字段的校验调用与 `TaskSweepInterval` 派生字段。

- [ ] **Step 4: 修复 main.go 与测试**

`go build ./...` 按报错修 `main.go`（scheduler.New 配置、被删方法的调用点）；`cmd/server/config_test.go` 中引用已删字段的用例删除或改写。

- [ ] **Step 5: 构建+测试全绿**

Run: `go build ./... && go test ./...`
Expected: PASS（无新增失败）

- [ ] **Step 6: Commit**

```bash
git add -A && git commit -m "refactor: shrink scheduler to token keepalive only; prune schedule config"
```

---

### Task 4: 删除 upstream 运营 API

**Files:**
- Delete: `internal/upstream/tasks.go`、`travel.go`、`streak.go`、`blackcat.go`、`school.go`、`compensation.go`、`trial.go`、`desktop.go`、`report.go`、`profile.go` 及对应 `*_test.go`
- Modify: `internal/upstream/client.go`（删 `DailyCheckin`/`ClaimGift`/`checkinMeterPaths` 等签到相关方法）
- Modify: `internal/panel/login.go`（删登录成功后顺带签到/trial/注册激活分支——这是编译依赖点，最小修改：删掉调用，不做其他改动）

**Interfaces:**
- Consumes: Task 3 的仓库
- Produces: `upstream.Client` 仅剩 chat/refresh/models 三类方法；`panel` 登录成功后只做「写凭证 + `Pool.Add` + `Revive`」

- [ ] **Step 1: 删除文件与 client.go 签到方法**

```bash
rm -f internal/upstream/{tasks,travel,streak,blackcat,school,compensation,trial,desktop,report,profile}.go
rm -f internal/upstream/{tasks,travel,streak,blackcat,school,compensation,trial,desktop,report,profile}_test.go
```

- [ ] **Step 2: 编译器驱动修复**

Run: `go build ./...` 逐个修调用点；预期集中在 `internal/upstream/client.go`（签到方法本体）、`internal/panel/login.go`（登录后顺带动作）、`internal/panel/` 其余将在 Task 5 删除的文件（**本任务不新删 panel 文件，只让编译过：对将在 Task 5 删除的文件里的报错，直接提前删除该文件并转入 Task 5  Step 同步执行**）。

注意：`report.go` 删除时把 `BillingHeaders`/`billingJSON` helper 一并删除（余额功能随 credits 体系在 Task 5/6 移除，mobilework 无 billing）。

- [ ] **Step 3: 构建+测试全绿**

Run: `go build ./... && go test ./...`
Expected: PASS（无新增失败）

- [ ] **Step 4: Commit**

```bash
git add -A && git commit -m "refactor: remove ops upstream APIs (checkin/travel/streak/tasks/trial/report)"
```

---

### Task 5: 删除 panel 运营模块、路由与前端视图

**Files:**
- Delete: `internal/panel/autotask.go`、`taskcenter.go`、`tasks.go`、`tasksweep.go`、`import.go` 及全部相关测试（`autotask_*_test.go`、`compensation_*_test.go`、`credit_*_test.go`、`model_probes_test.go` 若 probe 功能随删则同删）
- Modify: `internal/panel/panel.go:153-199`（路由表）
- Modify: `internal/panel/index.html`、`app.js`、`mobile.js`（内嵌前端）
- Modify: `internal/panel/overview*.go`（卡片数据去掉积分/credits 字段）

**Interfaces:**
- Consumes: Task 4 的仓库（登录后顺带动作已删）
- Produces: 路由表只保留——静态资源 4 条、`overview`、`logs`、`request_metrics`、`request_logs`、`models`、`login/start|poll|regions`、`accounts/{uid}/revive|disable|pause|resume|remove`、`keepalive_all`、`usage(+save)`、`config` GET/POST

- [ ] **Step 1: 删除文件**

```bash
rm -f internal/panel/{autotask,taskcenter,tasks,tasksweep,import}.go
rm -f internal/panel/{autotask_lock,autotask_claim,compensation_frontend,compensation_queue,credit_upgrade,credit_frontend_adversarial,credit_history_boundary}_test.go
```
（以实际存在的测试文件为准，`ls internal/panel/*_test.go` 核对后删净运营相关者）

- [ ] **Step 2: 路由表删除**

`panel.go routes()` 删除：`checkin`、`balance`、`tasks*`（5 条）、`tasks/scan_all|run_queue|queue`、`school/vouchers`、`checkin_all`、`travel_all`、`activity_all`、`balance_all`、`packages`、`credit_history`、`compensation*`（3 条）、`import/cockpit`、`model_probes`（若删）。保留清单见 Produces。

- [ ] **Step 3: 编译器驱动修复 + 前端视图删除**

`go build ./...` 修 handler 引用；前端 `index.html`/`app.js`/`mobile.js` 删除任务中心、积分构成、补偿、签到/旅行/活跃按钮等视图与对应 JS 函数。

- [ ] **Step 4: 前端残留检查（Review Focus #2）**

Run: `grep -n 'checkin\|travel\|activity_all\|tasks/\|compensation\|packages\|credit_history\|import/cockpit\|school' internal/panel/app.js internal/panel/mobile.js internal/panel/index.html`
Expected: 无输出（注释除外则人工确认）

- [ ] **Step 5: 构建+测试全绿**

Run: `go build ./... && go test ./...`
Expected: PASS（无新增失败）

- [ ] **Step 6: Commit**

```bash
git add -A && git commit -m "refactor: remove ops panel modules, routes and frontend views"
```

---

### Task 6: pool 去积分化 + credithist 删除 + 硬冷却改固定时长

**Files:**
- Delete: `internal/credithist/` 整包
- Modify: `internal/pool/pick.go`（删 costTier 分层/floorBlocked，`weightOf` 改为 `1 + 闲置补偿(min(小时×0.5,5))`）
- Modify: `internal/pool/entry.go`、`state.go`、`cooldown.go`、`persist.go`（删 credits 字段族、`NoteCheckinDone`/`CheckinDone`/`lastCheckinDay`；`CooldownUntilTomorrow4AM` 改为 `CooldownFor(d)` 固定时长——暂以 `soft_rate_max` 为时长，M2 接 mobilework 错误分类时再定夺）
- Modify: `internal/pool/realm.go`（删 prefer_expiring 快过期虚拟实例加权）
- Modify: `cmd/server/config.go`（删 `credit_floor`、`cost_explore_interval`、`prefer_expiring*`）、`cmd/server/main.go:292-294`（credithist 装配）、`main.go:453-462` `saveConfig` 热更新分发（**Review Focus #5**：删 `SetCreditFloor`/`SetPreferExpiring`/`SetCostExploreInterval`/`SetBalanceInterval`/`SetExpiringSoonWindow` 分发分支）
- Delete: `cmd/server/credit_floor_config_test.go` 等积分配置测试
- Test: `internal/pool/persist_test.go`（新增旧格式兼容测试）

**Interfaces:**
- Consumes: Task 5 的仓库
- Produces: `pool.Pool` 无 credits 概念；选号权重 = `1 + idleWeight`；`CooldownFor(kind string, d time.Duration)` 供硬冷却类错误使用；`/status` 输出无 credit 字段

- [ ] **Step 1: 写旧 state.json 兼容的失败测试（Review Focus #3）**

```go
func TestLoadState_IgnoresLegacyCreditFields(t *testing.T) {
    // 含 "credits": 100、"lastCheckinDay": "2026-12-01" 等旧字段的 state.json
    // LoadState 不报错，账号正常入池
}
```

- [ ] **Step 2: 跑测试确认失败或 panic**

Run: `go test ./internal/pool/ -run TestLoadState_IgnoresLegacyCreditFields -v`
Expected: FAIL（字段尚存在时测试应断言新行为：旧字段被忽略且无 credits 暴露）

- [ ] **Step 3: 执行删除与修复**

删 credithist 包 → `go build ./...` 编译器驱动修复 main.go/panel/server；pool 内删 credits 字段族与 costTier/prefer_expiring；`weightOf` 简化；`CooldownUntilTomorrow4AM` 改 `CooldownFor`；config 删三项；saveConfig 分发删五支。

- [ ] **Step 4: 构建+测试全绿（含新测试）**

Run: `go build ./... && go test ./...`
Expected: PASS（无新增失败，新测试通过）

- [ ] **Step 5: Commit**

```bash
git add -A && git commit -m "refactor: strip credits system from pool; fixed-duration hard cooldown"
```

---

### Task 7: 配置样例、README 与全量收尾

**Files:**
- Modify: `config.example.json`（删全部已裁字段）
- Modify: `README.md`（最小手术：删签到/任务/旅行/积分/login.sh/signin.sh 章节与面板运营功能说明；完整重写留 M5）

**Interfaces:**
- Consumes: Task 6 的仓库
- Produces: M1 完成态——`mobilework2api-panel` 骨架（仍是 workbuddy 上游，M2 改写）

- [ ] **Step 1: config.example.json 与 config.go 对齐**

对照裁剪后的 `cmd/server/config.go` 结构删字段。

- [ ] **Step 2: 配置-代码一致性检查**

Run: `go run ./cmd/server -config /dev/null 2>&1 | head -5`（或以项目既有方式做配置解析冒烟）
Expected: 不因未知/缺失字段 panic

- [ ] **Step 3: README 最小手术**

删除运营功能章节、被删脚本/二进制的用法说明；在顶部加一行「🚧 mobilework2api-panel：基于 workbuddy2api-panel 裁剪改造中」。

- [ ] **Step 4: 全量验证**

Run: `gofmt -l . && go vet ./... && go build ./... && go test ./...`
Expected: gofmt 无输出、vet 无报警、build/test 全绿（对比 Task 1 基线无新增失败）

- [ ] **Step 5: Commit**

```bash
git add -A && git commit -m "docs: prune config example and README for M1 skeleton"
```

---

## Self-Review 记录

- **Spec 覆盖**：spec §6 删除清单逐项落位——入口/脚本(T2)、scheduler(T3)、upstream(T4)、panel(T5)、pool/credits/config(T6)、config.example/README/Docker(T2/T7)。`login.sh` 的 panel 登录顺带动作在 T4。✅
- **遗留说明**：realm 收缩、`cmd/login`（workbuddy 设备流登录）、模型 `cn:/global:` 前缀、WAF fail-fast 本计划**刻意保留**，属 M2 上游改写范围（spec §6 与里程碑定义）。✅
