# Oak S1：做减法

**Goal:** 把 Acorn 里只为服务器和手机存在的部分删掉：安卓 App、HTTP 传输、设备配对与推送、VPS 的安装部署与容器镜像。删完以后，开线程、发起与续跑 run、处理审批这些服务照常工作，由测试直接调用，S3 的桌面界面也从这里接。

**Architecture:** `internal/api` 里约四分之三是不依赖 HTTP 的服务、DTO 与投影（约 6300 行），四分之一是传输（23 个文件，约 2100 行）。服务留下，传输删除。组合根 `wire.Container` 现在只在 `Handler()` 里把服务交给 HTTP 层，改成直接给出服务集合。测试先从"经 HTTP"换到"调服务"，再删传输，所以每个 Task 结束时全量测试都是绿的。

**Tech Stack:** Go 1.27、Eino ADK、SQLite（modernc.org/sqlite）。不引入新依赖。

**Baseline / Authority Refs:**
- `docs/adr/0021-oak-desktop-and-acorn-kernel.md`（§决策、分期 S1 行、§代价）
- `AGENTS.md`、`docs/architecture/INVARIANTS.md`

**Owner 决策（2026-12-12）:**
- 安卓 App 删除。
- 所有东西在本机一个进程里，界面直接调用 Go 服务；`/v1`、设备配对、推送、VPS 部署都不要。
- agent 直接在 Mac 上执行，容器工作机退场。工作机的 HTTP 客户端与服务端留到 S3，由本机执行取代时一起删。
- 整个重构在 `feat/oak` 分支的独立工作树里做，不碰主检出。

**Compatibility Boundary:**
- 保持不变：各服务的行为（`ThreadService`、`RunService`、`RunResumeService`、`PendingActionService`、`EventService` 等）；run 事件与 `projection.go` 的投影；审批与跨重启续跑；唤醒调度、记忆、新闻、技能、MCP；`internal/workstation` 的客户端、服务端与 `acorn workstation serve`；命令 `init`、`doctor`、`run`、`smoke`、`memory`、`skills`、`persona`、`owner`、`settings`、`backup`、`restore`。
- 硬切换（无兼容层）：
  - `mobile-kotlin/` 整个目录。
  - `internal/api` 的 HTTP 传输、`docs/openapi.yaml`、`acorn serve`。
  - 设备配对与鉴权：`acorn pair`、`acorn token`、`acorn devices`，表 `devices`、`pairing_codes`。
  - FCM 推送：`internal/notify/fcm.go`、配置 `notify.fcm`、表 `push_installations`。
  - 浏览器画面流：`/v1/browser/*` 与工作机里的 `view.go`、`drag.go`。
  - `deploy/`、`scripts/`、发布流水线、`docs/user/self-hosted-onboarding.md`。
  - 表结构升到 v42，只删上面三张表。
- 不再产出发布包。现有主机停在 v0.19.0-rc.19。

**TDD Route:**
- Mode: off
- Decision: skipped
- Strict authority: not applicable
- Test posture: 行为不变的搬迁由现有测试守住；测试换入口时断言不放松；新增的迁移有结构快照测试
- Reason: 用户 TDD 模式为 off；本期没有新行为。
- Verification: 每个 Task 末尾的命令；全量门禁见 Task 12。

**Verification（全量）:**
- `make format-check && make lint && go test -race ./... && make test-architecture`
- `go mod tidy` 之后 `git diff --exit-code go.mod go.sum`
- `deadcode ./...`，结果逐条看过（见 Plan Basis）

---

## Plan Basis

- **Requirement Ready Check:** ready。依据是 ADR 0021 的 S1 行与上面的决策。验收：全量门禁通过；仓库里没有 `mobile-kotlin/`、`docs/openapi.yaml`、`deploy/`；`acorn run` 在本机跑完一次对话。
- **Change Necessity:** code-change。这些路径没有使用者了，留着会让 S2 的分层多背一半无用的类型、表和测试。
- **Existence Check:**
  - `api.Services` 与 `Container.Services()`：replace。现有的 `api.Dependencies` 已经是服务的集合，改名并去掉只给 HTTP 用的字段（`DeviceAuth`、`Browser`、`Logger`、`Config`），由 `Container` 直接给出。不新建类型。
  - `notify.Pusher`：replace。从"向一个安装实例发送"改成"发送一条消息"。S1 里没有实现，`notify_owner` 工具按现有逻辑以"未配置"停用；S3 接上桌面通知。
  - 不新增包、表、命令和配置项。
- **Ripple Signal Triage:**
  - 表结构：v42 删 `devices`、`pairing_codes`、`push_installations`。归属是 `internal/store`。从 v41 升级只做删除，不搬数据；设备令牌随之作废，已无客户端使用。
  - 搁置在 `feat/mail-subscriptions` 上的改动也占用了 v42，接回时重新编号。
  - `notifications` 表与免打扰、每小时上限的逻辑保留，S3 的桌面通知沿用。
- **中间状态:** S1 之后没有常驻进程。唤醒调度器、记忆与新闻 worker 原本由 `acorn serve` 启动，S3 起由 Oak 启动；这期间只有测试会启动它们。
- **deadcode:** 删掉 handler 以后，许多服务方法只剩测试在调用，`deadcode` 会把它们列出来。这些是 S3 界面的入口，保留；其余新出现的条目照常删除。
- **Plan Pressure Test:** 顺序上先换测试入口（Task 1–3），再删实现（Task 4–10），最后对齐文档（Task 11）。任何一步让全量测试变红，都说明服务里缺了原本写在 handler 里的逻辑，回到 Task 3 补上，不在后面的 Task 里绕过。

## Tasks

### Task 1：组合根给出服务集合

- **文件:** `internal/api/server.go`、`internal/wire/container.go`
- **做什么:** `api.Dependencies` 改名为 `api.Services`，只留服务字段。`Container` 增加 `Services() api.Services`，返回已经装配好的那一组；`Container.Handler` 暂时改为用它组装，Task 4 删除。
- **验证:** `go build ./... && go test ./internal/wire/... ./internal/api/...`

### Task 2：`internal/wire` 的端到端测试改为调用服务

- **文件:** `internal/wire/paired_client_test.go` 及使用它的约 30 个 `*_test.go`
- **做什么:** `pairedClient` 的 `do` 与 `postJSON`（共约 94 处调用）换成对 `c.Services()` 的直接调用。原来断言 HTTP 状态码的地方，改为断言返回的错误（`errors.Is`）。只断言配对或鉴权的用例删除。测试里的 `httptest.NewServer` 是假的模型与上游服务，保留。
- **对应关系:**

  | 原请求 | 服务方法 |
  |---|---|
  | `POST /v1/threads` | `Threads.CreateThread` |
  | `GET /v1/threads/{id}/messages` | `Threads.ListMessages` |
  | `DELETE /v1/threads/{id}` | `Threads.DeleteThread` |
  | `POST /v1/threads/{id}/runs` | `Runs.SendMessage` |
  | `POST /v1/threads/{id}/files` | `Threads.UploadFile` |
  | `POST /v1/threads/{id}/views/{view_id}/actions` | `Runs.SendViewAction` |
  | `GET /v1/runs/{id}` | `Runs.GetRun` |
  | `POST /v1/runs/{id}:interrupt` | `Runs.InterruptRun` |
  | `GET /v1/runs/{id}/events` | `Events.LoadRunEventsAfter`，轮询到 `Runs.RunIsTerminal` |
  | `GET /v1/runs/{id}/detail` | `Events.LoadRunEventsForDetail` |
  | `GET /v1/pending-actions` | `PendingAction.List` |
  | `POST /v1/pending-actions/{id}:decide` | `PendingAction.Decide` |

  其余端点按同一规则：被替换的 handler 里调用的那个服务方法，就是测试的新入口。
- **验证:** `go test -race ./internal/wire/...`

### Task 3：`internal/api` 的测试落到服务上

- **文件:** `internal/api/*_test.go`
- **做什么:** 先逐个读 23 个传输文件里的 handler。handler 里除了解码请求、调用服务、写响应以外的逻辑（校验、组合几个服务、默认值），搬进对应的服务。然后处理测试：
  - 经 `performClientRequest*` 走真实服务的用例，改为直接调用服务。
  - 只验证路由、状态码、鉴权或 JSON 形状的用例连同它们的桩一起删除：`client_handler_stub_test.go`、`client_route_stubs_test.go`、`client_test_http_helpers_test.go`、`client_legacy_routes_test.go`、`client_resource_surface_test.go`、`openapi_test.go`、`handlers_browser_test.go`、`push_installation_handler_test.go`、`client_device_auth_test.go`、`client_device_auth_service_store_test.go`。
- **验证:** `go test -race ./internal/api/...`；`grep -rn "performClientRequest\|httptest" internal/api` 无结果。

### Task 4：删除 HTTP 传输

- **删除:**
  - `internal/api`：`routes.go`、`respond.go`、`errors.go`、`request_decode.go`、`client_sse.go`、`handlers_browser.go`、`handlers_device.go`、`handlers_inbox.go`、`handlers_knowledge.go`、`handlers_memory.go`、`handlers_message.go`、`handlers_now.go`、`handlers_owner.go`、`handlers_pending_action.go`、`handlers_persona.go`、`handlers_portrait.go`、`handlers_resource.go`、`handlers_run.go`、`handlers_settings.go`、`handlers_skills.go`、`handlers_thread.go`、`handlers_thread_files.go`、`handlers_views.go`；`server.go` 里的 `Server` 与 `NewHandler`。
  - `docs/openapi.yaml`。
  - `internal/cli/serve.go` 与 `cli.go` 里的 `serve` 分支；`Makefile` 的 `serve` 目标。
  - `Container.Handler`。
- **修改:** `tests/architecture/client_projection_boundary_test.go` 的文件清单去掉已删的文件，规则不变（投影与 DTO 不得导入 `internal/runtime`）。
- **验证:** `go build ./... && go test -race ./... && make test-architecture`；`go mod tidy` 后确认 chi、cors、kin-openapi 已不在 `go.mod` 里。

### Task 5：删除设备配对与鉴权

- **删除:** `internal/api/device_auth_service.go`；`internal/cli/devices.go`、`pair.go`、`token.go` 与 `device_auth_cli_test.go`；`internal/store/store_device.go` 及其测试；`core.PairingCode`、`core.Device` 与 `core` 里对应的 store 接口方法；`Container.DeviceAuth()`；`cli.go` 里的 `pair`、`token`、`devices` 分支。
- **验证:** `go build ./... && go test -race ./...`；`go mod tidy` 后确认 qrterminal 已不在 `go.mod` 里。

### Task 6：推送只留策略，FCM 删除

- **删除:** `internal/notify/fcm.go`；`internal/config/config_notify.go` 与 `Config.Notify`；`internal/cli/acorn.init.yaml` 里的 `notify` 一节；`store_push.go` 里的 `SetPushInstallation`、`ListPushInstallations`、`DeletePushInstallation`；`core.PushInstallation` 与 `core.NotificationStore` 里对应的方法。
- **修改:**
  - `internal/notify/sender.go`：`Pusher` 改为 `Send(ctx, msg Message) error`。`notify` 不再读安装实例，`deliver` 发送一次；`fits`、`ErrNoPushInstallation`、`ErrUnregistered` 与按 FCM 大小限制的检查删除。排队、免打扰、每小时上限与 `FlushDue` 不变。
  - `internal/wire/runtime.go`：`buildNotifier` 返回 nil 与原因"没有通知出口"，`notify_owner` 按现有逻辑停用，`PendingActionAnnouncer` 不装配。
  - `internal/notify/notify_test.go`：用假的 `Pusher` 覆盖排队、免打扰、上限与失败记录。
- **验证:** `go test -race ./internal/notify/... ./internal/wire/... ./internal/tools/...`

### Task 7：删除浏览器画面流

- **删除:** `internal/workstation/view.go`、`drag.go` 与 `view_test.go`、`drag_test.go`；工作机服务端为画面流注册的路由与处理；`internal/cli/workstation.go` 里装配 `View` 的部分；`workstation.Client` 上的 `BrowserTabs`、`BrowserFrames`、`BrowserInput`。
- **保留:** `RenderHTML` 与页面渲染，追踪项在用。
- **验证:** `go test -race ./internal/workstation/... ./internal/watch/...`；`go mod tidy` 后看 `coder/websocket` 是否还有使用者，没有就随之移出 `go.mod`。

### Task 8：表结构 v42

- **文件:** `internal/store/schema_version.go`（版本号与 `migrations` 列表都在这里）、`internal/store/store_schema_bootstrap.go`、`internal/store/testdata/schema/v42.sql`
- **做什么:** `schemaVersion` 升到 42；在 `migrations` 末尾追加一步，删除 `devices`、`pairing_codes`、`push_installations`；新建库的结构同步去掉这三张表；用 `ACORN_RECORD_SCHEMA=1 go test ./internal/store -run TestOpenCreatesTheRecordedLayout` 记录 `v42.sql`。v41 及更早的快照不改。
- **验证:** `go test -race ./internal/store/...`，其中从每个已记录版本升级的结果与新建库一致。

### Task 9：删除安卓端

- **删除:** `mobile-kotlin/`；`.github/workflows/ci.yml` 的 `mobile-android` 任务；`.gitignore` 里 `/mobile-kotlin/` 开头的五行。
- **修改:** 测试里提到 App 的文字与夹具（`internal/notify/notify_test.go`、`internal/store/store_presence_test.go`、`internal/wire` 的端到端测试）改成与平台无关的说法。
- **验证:** `go test -race ./...`；`grep -rIl "mobile-kotlin\|gradlew" --exclude-dir=.git .` 只剩 ADR 里的历史记述。

### Task 10：删除 VPS 部署与发布

- **删除:** `deploy/`；`scripts/`；`.github/workflows/release.yml`；`ci.yml` 的 `release-artifacts` 任务；`Makefile` 的 `release`、`release-linux-amd64`、`release-linux-arm64` 目标；`docs/user/self-hosted-onboarding.md`。
- **修改:** `internal/cli/cli.go` 的用法说明去掉 `serve`、`pair`、`token`、`devices`；`doctor_output.go` 里提到 `serve` 的说法（如 "serve schedules it on its next tick"）改成与进程无关的说法。
- **验证:** `make build && ./bin/acorn doctor`；`make lint`。

### Task 11：文档与守卫对齐

- **`AGENTS.md`:** 项目一节写现状（Oak 的内核，重构进行中，见 ADR 0021）；常用命令去掉 `make serve`、发布与安卓；架构边界去掉 OpenAPI 与远程客户端两条；安全边界去掉设备鉴权一条。
- **`README.md`:** 改写为现状：这个仓库是什么、怎么构建和跑测试、方向见 ADR 0021。
- **`docs/architecture/INVARIANTS.md`:**
  - 「Remote API 与 mobile」一节：设备认证、OpenAPI、App 自身行为的条目删除；讲后端事实的条目保留，把 `/v1` 端点的说法换成服务方法，引用换成 Task 2、3 之后的测试文件。
  - 「约定、唤醒与追踪」里两条讲推送的，按 Task 6 之后的行为重写。
  - 「工作机」里讲浏览器画面与拖动的两条删除。
  - 其余条目里引用的测试文件若已改名或删除，同步更新。
- **`docs/adr/`:** `0012-live-updates-for-runs.md` 的 `status` 改为 `Superseded`，`README.md` 里对应一行改为 `Superseded by 0021`。
- **验证:** `make test-architecture`（其中 `TestInvariantsAnnotatedWithTests` 检查每条不变量都引用了存在的测试文件）。

### Task 12：全量验证

- `make format-check && make lint && go test -race ./... && make test-architecture`
- `go mod tidy && git diff --exit-code go.mod go.sum`
- `deadcode ./...`：只在测试里调用的服务方法保留，其余新条目删除。
- 手动验收：本机起 `acorn workstation serve`，配置指向它，`acorn run "列出当前目录的文件"` 跑完一次对话，工具步骤与回复都在。
- 确认 `ls mobile-kotlin docs/openapi.yaml deploy scripts` 全部不存在。

## 执行

- **路线:** inline。各 Task 改同一批文件，前后有依赖，不拆给并行的子代理。
- **提交:** 每个 Task 验证通过后一次提交，都在 `feat/oak` 上。
- **S2 到 S4:** 各自在前一期落地后另写计划。S2 的文件级内容取决于 S1 之后的代码，并且要先定三件事的做法：`core` 的类型怎么分、`store` 的迁移链怎么分、`runtime` 给产品留什么扩展点。
