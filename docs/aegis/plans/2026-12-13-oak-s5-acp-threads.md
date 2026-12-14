# Oak S5：ACP 线程

**Goal:** 线程可以交给订阅里的 agent 执行。建线程时选定执行它的一方：配置里的某个 ACP agent（Antigravity 的 `agy acp`、Grok 的 `grok agent stdio`，以及 owner 自己加的别的），或内核自带的运行时。agent 的回复、工具调用和权限请求出现在现有的对话、步骤与审批卡片里。没有模型 API 时 Oak 也能启动和开线程。验收是用 Antigravity 与 Grok 的订阅各走一遍从改动到开 PR。

**Architecture:** 分三段。第一段（Task 1–6）在 Acorn 仓库：核对 Go SDK 能解析两家真 agent 的消息，加 `agents` 配置和线程上的两列，写按脚本应答的假 agent，新的 `acp` 包把一轮 ACP 对话翻译成内核的事件，`runtime.Executor` 在建 run 和收尾之间多一条"交给 agent"的路，权限请求成为待办。第二段（Task 7–9）在 Oak 仓库：升级内核，建线程时带上 agent，没有模型 API 时的启动，界面上的选择与显示。第三段（Task 10）用真 agent 验收。每个 Task 结束时当时改动的仓库全量测试是绿的。

**Tech Stack:** Go 1.27.3、Eino ADK、SQLite（modernc.org/sqlite）、MyGo v1.0.0-beta.12（只在 Oak）。Acorn 新增一个依赖 `github.com/coder/acp-go-sdk` v0.20.0：只依赖标准库，Apache-2.0，实现 ACP v1（schema 1.25.0）的客户端与 agent 两侧。

**Baseline / Authority Refs:**
- Oak 仓库 `docs/adr/0022-acp-threads.md`（决策全文、分期 S5 行）
- `docs/adr/0021-oak-desktop-and-acorn-kernel.md`（S3 的重启接续；被 0022 取代的"不做"一条）
- `docs/architecture/INVARIANTS.md`（两个仓库各一份）
- ACP v1：`https://agentclientprotocol.com/protocol/v1/`（会话建立、一轮 prompt、工具调用与权限请求）
- 代码：`acorn.go` 的 `Start`、`runtime/executor.go`、`runtime/projection.go`、`runtime/events.go`、`mcp/elicitation_handler.go`、`api/pending_action_service.go`、`store/store_run_process.go`；Oak 的 `internal/api/coding_service.go`、`internal/store/store_coding.go`、`internal/ui/threads.go`、`internal/ui/thread_view.go`、`cmd/oak/main.go`

**Owner 决策（2026-12-13，见 ADR 0022）:**
- 支持 ACP：owner 没有按量付费的模型 API，只有 Grok、Claude、Antigravity 三家订阅。
- 权限全交给 agent：agent 来问的做成审批卡片，没问的 Oak 不拦。

**本计划定下的做法（请 owner 过目）:**
1. **协议翻译是独立的包 `acp`，run 的记账留在 `runtime.Executor`。** `acp` 只做三件事：起 agent 进程、说 ACP、把它报回的内容变成内核的流式条目，它不碰 store。建 run、绑定消息、发 `run.started`、记输出、结束 run、接着起排队的下一轮，这些 `Executor` 已经在做，两条路共用同一段代码。`runtime` 经 `core` 里的一个接口用到 `acp`，根包把它装进去。
2. **每一轮起一个 agent 进程，这一轮结束就退出。** 线程的第一轮建会话并把会话 ID 记在线程上；之后每一轮起新进程，凭会话 ID 把会话接回来（agent 声明了 `session/resume` 就用它，否则用 `session/load` 并丢掉重放的内容）。Oak 重启后走的是同一条路，没有常驻进程要管。代价是每一轮多几秒：实测载回会话 Antigravity 约 4 秒、Grok 约 2 秒。
3. **等 owner 决定时 run 保持 running，在进程内等。** agent 的权限请求挂着不答，直到待办有了决定；做法与内核现有的 MCP 询问一致。等待期间 Oak 退出，那一轮作废。
4. **被打断的 run 走现有的接续。** 启动时把上个进程没跑完的 run 记为失败，这一步同时把这些 run 还挂着的待办作废；Oak 已有的 `ResumeCutRuns` 在同一线程起一个 `[resume]` run，它凭会话 ID 接回会话再继续。
5. **配置的形状。** `agents` 一节是列表，每项 `name` 与 `command`（参数数组）。没有内置的 agent，没有密钥字段。Oak 不调用协议里的登录方法：agent 回答需要登录时，这个 run 失败，错误里写明要 owner 到终端登录。实测 Antigravity 与 Grok 在有缓存登录时都直接可用。
6. **步骤怎么显示。** 步骤名用 ACP 的工具种类（`read`、`edit`、`execute` 等），摘要用 agent 给的标题，展开后是它的原始参数与输出。一个工具调用在离开 `pending`、被问到权限或结束时才成为步骤，取当时最完整的标题。
7. **这一期不接的东西直接拒绝或不记。** 发给 ACP 线程的消息带文件时拒绝发送；agent 报的用量不记成内核的用量事件；agent 的斜杠命令、模式与模型选择不出现在 Oak 里。
8. **没有模型 API 时。** 内核运行时的线程建不了，建线程的表单里不出现这一项；唤醒调度不启动（记忆与新闻的处理现在就是这样）；`oakctl doctor` 列出配置了哪些 agent 和哪些功能停着。
9. **测试用假 agent。** `acorntest` 里加一个按脚本应答的 ACP agent 程序，两个仓库的端到端测试都起它。真 agent 只出现两次：Task 1 的核对和 Task 10 的验收，都会用到订阅里很少的额度。
10. **内核自带的运行时保留。** 配了模型 API 时照常可选。这一条 owner 没有单独表态，按 ADR 0022 写。
11. **分支与停点。** Acorn 的改动在从 `main` 切出的 `feat/acp` 上，Oak 的在它的 `main` 上。Task 6 之后停下等 owner 推送 Acorn 的分支，Oak 才能钉住那次提交；Task 10 开始前停下等 owner 给一个练手的 GitHub 仓库并同意写真实的配置。

**Compatibility Boundary:**
- 保持不变：
  - 内核运行时线程的全部行为：审批规则、审查、检查点续跑、插话、子 run；发给模型的内容，`model_input.golden` 逐字节不变。
  - run 事件的种类与客户端投影的数据类型；待办的种类与决定的取值。
  - 配置文件已有的各节与字段；已记录的结构快照。
- 硬切换（无兼容层）：
  - 内核的结构版本 2 → 3：`sessions` 加 `agent` 与 `agent_session` 两列。
  - `store.CreateSessionInDir` 与 `api.ThreadService.CreateThread` 多一个 `agent` 参数；`api.Thread` 与 `api.SystemCapabilities` 各多一个字段。
  - 建执行器时不再检查模型 API 是否就绪，检查移到内核运行时那条路的开头，报的错不变。
  - Oak 的 `OpenThreadRequest` 多一个 `Agent` 字段；`store.CreateCodingThread` 写入 `agent`。
- 本期不做：
  - 把 Oak 的工具、人格与记忆交给 ACP 线程；队长与组员。
  - 在 Oak 里选 agent 的模型与权限模式；agent 的斜杠命令。
  - 远程 agent；ACP v2；向 agent 声明代为读写文件和执行命令的能力。
  - 删线程时清掉 agent 自己保存的会话。

**TDD Route:**
- Mode: off
- Decision: skipped
- Strict authority: not applicable
- Test posture: 新行为由两个仓库的端到端测试守住，测试起假 agent；配置、结构升级与事件翻译各有单元测试。
- Reason: 用户 TDD 模式为 off。
- Verification: 每个 Task 末尾的命令；全量门禁见下，验收见 Task 10。

**Verification（全量）:**
- Acorn：`make format-check && make lint && go test -race ./... && make test-architecture`；`go mod tidy` 之后 `git diff --exit-code go.mod go.sum`；CI 用的 golangci-lint 版本比本机新，推送前用 2.16.0 再跑一遍 `golangci-lint run ./...`。
- Oak：`GOWORK=off` 下 `make format-check && make lint && go test -race ./... && make test-architecture`；`make oak-build` 产出 `Oak.app`。
- `git diff --exit-code` 两边的 `model_input.golden`。
- 已记录的每个旧结构升级后与新建库逐条相同：内核的 `kernel-v1.sql`、`kernel-v2.sql` 升到 3；Oak 的各份快照升到 `kernel-v3-oak-v3.sql`。

---

## Plan Basis

- **Requirement Ready Check:** ready。依据是 ADR 0022 与 owner 在 2026-12-13 定下的三件事。验收：用 Antigravity 和 Grok 的订阅各开一个线程，在本地仓库的工作树里完成一次改动并开出 PR；agent 来问的权限以审批卡片出现，批准和拒绝都生效；停止生效；Oak 重启后线程接着做；两个仓库各自通过全量门禁。
- **Change Necessity:** code-change。内核执行 run 的路只有一条，一上来就要一个启用的模型 API；线程上没有地方记"由谁执行"；Oak 的表单没有这个选择，启动后的唤醒调度在没有模型 API 时每次都失败。
- **现状（Acorn `804c139e`，Oak `6925224`）:**
  - 执行 run 的入口是 `acorn.go` 的 `Start` 里的两个函数值 `executeRun` 与 `resumeRun`，各自先调 `k.Executor()`。`runtime.NewExecutorWithRunRuntimeAndController` 在建执行器时调用配置的 `ValidateExecutionReady`，没有启用的 provider 就返回 `core.ErrExecutionNotReady`。`acorn.Open` 与 `Start` 本身不检查 provider。
  - `Executor.ExecuteMessages` 的顺序：登记到 `RunController`，`createBoundRun`，`LinkRunInputSources`，`req.Prepare`，`emitRunStarted`，建 ADK runner，`consume`，再由 `finishSucceededRun`、`finishFailedRun` 或 `finishInterruptedRun` 收尾。收尾里 `FinishRun` 在线程有排队消息时起下一个 run。
  - 流式条目经 `runtime.AppendStreamItem` 写进 store 并交给 sink。工具步骤的条目带 `tool_call_id`、`tool_name` 和 `arguments`、`output` 或 `error`；步骤的摘要由 `api.toolCallSummary` 从参数里推出来，条目里没有摘要。
  - 审批是待办加中断：`runtime/approval.go` 建 `tool_approval` 待办后让 run 停在 interrupted，决定经 `RunResumeService` 从检查点续跑。MCP 的询问是另一种：run 保持 running，`mcp/elicitation_handler.go` 每 500 毫秒查一次待办，30 秒超时。
  - run 结束、失败或被 `FailAbandonedRuns` 记为失败时，没有代码处理它还挂着的待办。
  - owner 在 run 进行中发的消息进 `queued_messages`；内核运行时在每次调用模型前取走，没被取走的在 run 结束时由 `FinishRun` 起下一个 run。
  - `sessions` 有 `session_id`、`title`、`created_at`、`updated_at`、`work_dir`。内核结构版本 2，唯一的迁移是 `addSessionWorkDir`。
  - 配置六节，严格解析。`DefaultConfig` 带一个启用的 provider，密钥为空。`local.Host.childEnv` 给子进程的环境去掉了配置引用的密钥变量，未导出。
  - 架构守卫按包名分层：`core` 0，`config`、`store`、`mcp`、`local` 等 2，`runtime` 3，`api` 4，根包与 `acorntest` 5；`go.mod` 的守卫只禁止依赖 Oak 与 MyGo。
  - 内核里没有任何 MCP 服务器，也没有 ACP 的代码。
  - Oak：`newThreadForm` 让 owner 选仓库、工作方式和第一条消息；`store.CreateCodingThread` 自己写 `sessions` 与 `coding_threads`。审批卡片来自 `PendingAction.List`，显示 `ToolName` 与 `ToolSummary`。`cmd/oak` 启动时调 `ResumeCutRuns`，再起唤醒调度、记忆、新闻和每分钟一次的 `ContinueRuns`；记忆与新闻在没就绪时记一条警告就返回，唤醒调度照常运转。
- **实测（2026-12-13，owner 的 Mac）:**
  - `agy` 1.5.29 与 `grok` 1.0.106 都回答协议版本 1，都声明 `loadSession` 和 `sessionCapabilities.resume`，都接受 HTTP 的 MCP 服务器。
  - 两家在有缓存登录时不调用 `authenticate` 也能建会话。
  - Antigravity 的默认模式下，每次编辑和每条命令都发 `session/request_permission`，选项是 `allow_once` 与 `reject_once`；工具调用带 `kind`、`title`、`rawInput`、`rawOutput`，编辑带 `diff` 内容。它对同一个调用先报 `in_progress`，再报 `pending`，批准后又报 `in_progress`。
  - Grok 在 owner 开着"总是批准"的设置下不发权限请求；它的工具调用第一条通知只有工具名，随后的更新才带种类和可读的标题；它另外发大量 `_x.ai/` 开头的扩展通知。
  - 进程结束后，两家都能凭会话 ID 用 `session/load` 载回历史。
- **Existence Check:**
  - 包 `acp`：new。内核里没有说 ACP 的代码；`mcp` 包管的是另一个协议。
  - `core` 里的 agent 一轮的接口与类型：new。`runtime` 要经接口用到 `acp`。
  - `acorntest` 的假 agent：new。脚本模型应答的是模型 API，替不了一个 ACP agent 进程。
  - `sessions` 的两列：new。线程上没有可以借用的列。
  - 配置的 `agents` 一节：new。`mcp.providers` 描述的是 MCP 服务器，含义不同。
  - 等决定的轮询：现有 `mcp/elicitation_handler.go` 的 `waitForDecision`，提出来两处共用。
  - 给子进程的环境：现有 `local.Host.childEnv`，导出后复用。
  - 被打断后的接续：现有 `FailAbandonedRuns` 与 `ResumeCutRuns`，不新写。
- **Ripple Signal Triage:**
  - `CreateSessionInDir` 与 `ThreadService.CreateThread` 加参数，两个仓库的调用处都要跟着改，由编译守住。
  - 内核结构版本变 3：Acorn 记录 `kernel-v3.sql`；Oak 升级依赖后记录 `kernel-v3-oak-v3.sql`，已有快照的升级测试要覆盖到新版本。Oak 的 `CreateCodingThread` 直接写 `sessions`，要带上新列。
  - 就绪检查换位置后，内核运行时的 run 在没有 provider 时仍要在建 run 之前失败并报同一个错，现有的测试守住这一条。
  - `api.Thread` 与 `api.SystemCapabilities` 多字段，属于 DTO 变更，各自的测试同步。
  - `failRunsOfStoppedProcess` 开始作废待办，这也覆盖内核运行时里挂着的 MCP 询问：它们的 run 已经失败，待办本来就无人应答。
  - 新包要在 `tests/architecture` 的 `layerRank` 里有一行。
  - `ResumeCutRuns` 的 `[resume]` 文案提到 Acorn 退出，外部 agent 也读得懂，本期不改。
- **Complexity Budget:** 新增 1 个内核包（`acp`）、1 个测试用的程序（假 agent）、1 节配置、2 列、1 个依赖；`core` 多一个接口和几个类型。`runtime.Executor` 多一条分支，不多一个执行器。Oak 不新增包。
- **Plan Pressure Test:** 记账只有一份，所以排队消息、停止、关闭时停 run、被打断后的接续都不用为 ACP 另写。遇到下面的情况停下来报告，不加兜底：SDK 解析不了某一家真 agent 的消息；agent 进程在一轮结束后不肯退出或退出时丢了会话；`session/resume` 之后 agent 不记得之前的对话；为了共用收尾代码要大改 `Executor` 现有的那条路；Oak 在 `GOWORK=off` 下解析不到内核的提交。

## 对应关系

| ACP（v1） | 内核 |
|---|---|
| 会话（`sessionId`） | 线程；ID 记在 `sessions.agent_session` |
| 一轮 `session/prompt` | 一个 run |
| `agent_message_chunk`、`agent_thought_chunk` | `assistant.delta` 的正文与思考；一段消息结束时的 `assistant_message` |
| `tool_call`、`tool_call_update` | `tool.call.started`、`tool.call.succeeded`、`tool.call.failed` |
| `plan` | `plan.updated` |
| `session/request_permission` | `tool_approval` 待办与 `tool_approval.pending` 事件 |
| `session/cancel` | 停止（`RunController.Interrupt`） |
| `stopReason: end_turn` | run 成功；最后一段消息是它的输出 |
| 其他 `stopReason`、JSON-RPC 错误、进程退出 | run 失败，错误里写明原因 |
| `session/resume` 或 `session/load` | 同一线程的下一个 run 开头 |

## Tasks

### Task 1：引入 SDK 并核对两家真 agent

- **Files:** `go.mod`、`go.sum`；新的 `acp/doc.go`、`acp/probe_test.go`；`tests/architecture/dependency_direction_test.go`。
- **Change:**
  - `go get github.com/coder/acp-go-sdk@v0.20.0`。
  - 建包 `acp`，先只有包注释；`layerRank` 里给它第 2 层，它只导入 `core` 与 SDK。
  - 写一个默认跳过的测试 `TestRealAgentSpeaksTheProtocol`：环境变量 `ACORN_REAL_AGENT` 给出启动命令时才跑。它用 SDK 的客户端一侧走一遍握手、建会话、一轮很小的 prompt（在临时目录里建一个文件）、进程退出后新进程接回会话，并断言每条通知都被 SDK 解析成功、工具调用拿到了种类与标题、接回之后 agent 能说出上一轮建的文件名。权限请求一律批准。
- **Compatibility:** 不影响任何现有行为；这个测试在 CI 里跳过。
- **Verify:**
  - `ACORN_REAL_AGENT='agy acp' go test ./acp/ -run TestRealAgentSpeaksTheProtocol -v`
  - `ACORN_REAL_AGENT='grok agent stdio' go test ./acp/ -run TestRealAgentSpeaksTheProtocol -v`
  - 两条都通过。任何一家有 SDK 解析不了的消息就停下来报告那条消息。
  - `go test ./acp/` 不带环境变量时跳过。

### Task 2：`agents` 配置与线程上的两列

- **Files:** `config/config.go`、新的 `config/config_agents.go`、`config/config_validate.go` 与测试；`core/domain.go`、`core/store.go`；`store/schema_version.go`、`store/store_schema_bootstrap.go`、`store/store_session.go`、`store/testdata/schema/kernel-v3.sql` 与测试；`api/thread_service.go`、`api/capability_service.go` 与各自的测试；`acorn.go`；`CreateSessionInDir` 与 `CreateThread` 的全部调用处。
- **Change:**
  - `config.Config` 加 `Agents []AgentConfig`（`yaml:"agents"`），`AgentConfig{Name string; Command []string}`。`ValidateBase` 要求名字非空、不含空白、互不重复，`command` 至少一项且第一项非空。`DefaultConfig` 里没有 agent。
  - 迁移 `addSessionAgent`：`sessions` 加 `agent TEXT NOT NULL DEFAULT ''` 与 `agent_session TEXT NOT NULL DEFAULT ''`，建库的 DDL 同步；用 `ACORN_RECORD_SCHEMA=1` 记录 `kernel-v3.sql`。
  - `core.SessionRecord` 加 `Agent`、`AgentSession`。`CreateSessionInDir` 多一个 `agent` 参数；`core.SessionStore` 加 `SetSessionAgentSession(ctx, sessionID, agentSession string) error`。
  - `api.ThreadService.CreateThread` 多一个 `agent` 参数：空值是内核运行时，其余必须是配置里的名字，否则返回包级错误 `core.ErrUnknownAgent`。`api.Thread` 加 `Agent`。
  - `api.SystemCapabilities` 加 `Agents []string`，是配置里的名字。
- **Compatibility:** 旧库升级后每个线程的 `agent` 为空，照旧由内核运行时执行。
- **Verify:**
  - `go test ./config/ ./core/ ./store/ ./api/ .`
  - 新测试：重名、空命令的 `agents` 加载失败并报出字段；`kernel-v1`、`kernel-v2` 升级后与 `kernel-v3.sql` 逐条相同；用没配置的名字建线程返回 `ErrUnknownAgent`。

### Task 3：按脚本应答的假 agent

- **Files:** 新的 `acorntest/agent/main.go`（可执行程序）、`acorntest/agent.go`。
- **Change:**
  - 程序用 SDK 的 agent 一侧说 ACP v1。脚本是一个 JSON 文件，路径由环境变量给出，内容是每一轮要做的事：说几段话、报思考、报计划、发起一个工具调用（种类、标题、参数、输出、成功或失败，可以要求先问权限，可以真的在工作目录里写一个文件）、等到被取消、中途退出进程、以指定的 `stopReason` 结束。
  - 脚本的开关：不声明 `session/resume`、两种恢复都不声明、建会话时回答需要登录。
  - 它把收到的每个请求（建会话、恢复、prompt 的文字、取消、每个权限请求的结果）逐行追加到日志文件，把会话 ID 存在日志旁边，恢复时认得出不存在的 ID。
  - `acorntest` 导出：`BuildAgent(t) string` 编译这个程序，一个测试进程只编一次；脚本的 Go 类型与 `WriteAgentScript(t, script) (配置里的 command, 日志路径)`；`AgentLog(t, 路径)` 读回日志。
- **Compatibility:** 只是测试辅助。
- **Verify:**
  - `go build ./acorntest/... && go vet ./acorntest/...`
  - 它的行为由 Task 4、5 的端到端测试用到每一种。

### Task 4：`acp` 包与 `Executor` 的 agent 一路

- **Files:** `core/`（新的 `agent.go`）；新的 `acp/`（`runner.go`、`session.go`、`updates.go` 与测试）；`runtime/executor.go`、`runtime/types.go`（`RuntimeDeps` 多一项）；`local/host.go`；`api/projection_helpers.go`、`api/projection.go`、`api/run_service.go`；`acorn.go`；新的根包测试 `agent_e2e_test.go`。
- **Change:**
  - `core`：`AgentTurn`（run、线程、agent 的名字、工作目录、已有的会话 ID、输入文字）、`AgentTurnEnd`（输出文字）、`AgentTurnHooks`（发一个流式条目、发一次计划、会话建好了、问权限）和接口 `AgentRunner`（`RunTurn`）。
  - `acp.Runner` 实现 `AgentRunner`。一轮的步骤：按名字找到命令，找不到就返回错误；在线程的工作目录起进程，环境由调用方给；握手时协议版本 1，不声明读写文件与终端的能力；没有会话 ID 就 `session/new` 并报告新 ID，有就按 agent 声明的能力 `session/resume` 或 `session/load`（载回期间的通知丢掉），两种都没声明就返回错误；发 `session/prompt`；这一轮结束后关掉输入并等进程退出，不退就杀掉。
  - 通知的翻译：消息与思考的分片成为 `assistant.delta`，遇到工具调用或一轮结束时把这一段收成 `assistant_message`，最后一段是输出；工具调用按 `toolCallId` 合并前后的通知，在离开 `pending` 或结束时发 `tool_call_started`（`tool_name` 用种类，缺省 `other`；`arguments` 是 `rawInput`；另带 `summary`，值是标题），结束时发 `tool_call_succeeded`（输出取内容里的文字，没有就用 `rawOutput`）或 `tool_call_failed`；一轮结束时还开着的调用记为失败；`plan` 成为 `core.PlanUpdate`；其余通知（可用命令、模式、标题、用量、扩展通知）忽略。
  - 结束的判定：`end_turn` 成功；`cancelled` 返回上下文取消的原因；其他 `stopReason`、JSON-RPC 错误和进程提前退出返回错误，带 `stopReason` 或进程标准错误的最后一段；需要登录的错误单独成句，写明 agent 的名字和"到终端里登录"。
  - 取消：上下文取消时发 `session/cancel`，等 prompt 返回，5 秒不返回就杀进程。
  - `runtime.Executor`：建执行器时不再调用 `ValidateExecutionReady`。`ExecuteMessages` 开头读线程的记录。`Agent` 为空时先做就绪检查，不就绪就和现在一样在建 run 之前返回 `core.ErrExecutionNotReady`，就绪则走现有的路。`Agent` 非空时，建 run、绑定消息、`emitRunStarted` 照旧，之后调用 `AgentRunner.RunTurn`：条目经 `AppendStreamItem` 写出并累计成 `RunState`，会话建好时调 `SetSessionAgentSession`，最后用现有的 `finishSucceededRun` 或 `finishFailedRun` 收尾。`ResumeWithTargets` 开头做同样的就绪检查。
  - 投影：`tool.call.*` 的条目带 `summary` 时用它，否则照旧从参数推。
  - `api.RunService.SendMessage`：线程的 `agent` 非空而消息带文件时返回 `ErrInvalidRequest`。
  - `local.Host` 的 `childEnv` 导出为 `ChildEnv`。
  - `acorn.go`：用配置的 `agents` 与本机执行的 `ChildEnv` 建 `acp.Runner`，交进 `RuntimeDeps`。
- **Compatibility:** 内核运行时的线程行为不变；没有 provider 时它的 run 仍在建 run 之前失败，错误不变。
- **Verify:**
  - `go test ./acp/ ./runtime/ ./api/ ./local/ . && make test-architecture`
  - 新的端到端测试（假 agent）：回复流式到达且 run 成功，线程历史里有 owner 的消息和 agent 的回复；工具步骤带种类、标题，`StepOutput` 取得到参数与输出；计划出现在 `plan.updated`；配置里没有启用的 provider 时 ACP 线程照常跑完；第二轮的日志里是恢复同一个会话 ID；只声明 `session/load` 的脚本第二轮也成功且重放的内容没有进事件。
  - 失败的场景各一个：配置里删掉了线程的 agent、命令不存在、agent 中途退出、回答需要登录、两种恢复都不声明时的第二轮、`stopReason` 是 `max_tokens`。每个都以 `run.failed` 结束，错误写明原因。
  - 给 ACP 线程发带文件的消息被拒绝。
  - `git diff --exit-code` 根包与 `runtime` 里记录模型输入的 golden。

### Task 5：权限请求、停止、排队与重启

- **Files:** `core/`（等决定的函数）；`mcp/elicitation_handler.go`；`runtime/executor.go` 或新的 `runtime/agent_permission.go`；`acp/session.go`；`api/inbox_service.go`；`store/store_run_process.go` 与测试；`agent_e2e_test.go`。
- **Change:**
  - 把 `waitForDecision` 里"按间隔查待办直到有决定或上下文结束"的一段提成 `core` 里的一个函数，MCP 的询问与这里共用；MCP 那边的 30 秒超时留在它自己手里。
  - `Executor` 给 `RunTurn` 的"问权限"钩子：建 `tool_approval` 待办（载荷里有 `tool_name`、`arguments`、`summary`），发 `tool_approval.pending`，等决定，返回批准或拒绝。上下文结束时把待办记为拒绝并写明原因，与 MCP 的询问相同。
  - `acp`：收到 `session/request_permission` 时先保证这个调用已经成为步骤，再调钩子。批准时选第一个允许类的选项，优先 `allow_once`；拒绝时选第一个拒绝类的选项，优先 `reject_once`；没有对应的选项就回答 `cancelled`。
  - 待办的摘要：载荷带 `summary` 时用它。
  - `failRunsOfStoppedProcess` 在同一个事务里把这些 run 还挂着的待办记为拒绝。
- **Compatibility:** 内核运行时的审批仍是中断加续跑。
- **Verify:**
  - `go test ./core/ ./mcp/ ./runtime/ ./store/ ./api/ . && go test -race ./acp/ ./runtime/ .`
  - 新的端到端测试（假 agent）：权限请求出现在 `PendingAction.List`，run 保持 running；批准后 agent 收到允许并写出文件，拒绝后 agent 收到拒绝且没有写；等待时停止，run 以 owner 停止结束，待办不再挂着，agent 的日志里有取消。
  - 一轮进行中再发一条消息：它排队，这一轮结束后自己成为下一个 run，agent 的日志里是两轮。
  - 重启：第一个内核在等权限时关闭，run 以关闭的原因失败；第二个内核打开同一个库，`ResumeCutRuns` 起的 run 恢复同一个会话并成功，旧的待办已经作废。
  - 上个进程没跑完的 run 被记为失败时，它挂着的待办一并作废（store 的测试）。

### Task 6：内核的文档与全量门禁

- **Files:** `docs/architecture/INVARIANTS.md`、`AGENTS.md`、`docs/adr/0021-oak-desktop-and-acorn-kernel.md`（"不做"里那一条后面指向 Oak 的 ADR 0022）。
- **Change:**
  - `INVARIANTS.md` 新开一节"外部 agent"，每条引用守住它的测试文件：线程的执行方建线程时定下；ACP 线程的 run 与内核运行时的 run 是同一种记录和事件；agent 的权限请求成为待办，Oak 的审批规则不参与；每一轮一个进程，结束即退出；agent 进程的环境里没有配置引用的密钥变量；被打断的 run 的待办作废；没有 provider 时 ACP 线程照常执行。
  - `AGENTS.md`：项目一节提到 ACP；配置由六节变七节；安全边界写明规则、审查和推送审批只管内核运行时的线程，ACP 线程由 agent 自己的权限模式把关；结构快照是 `kernel-v3.sql`。
- **Verify:** 「Verification（全量）」里 Acorn 的各条。

停下来等 owner 推送 `feat/acp`。

### Task 7：Oak 升级内核，建线程时带上 agent

- **Files（Oak 仓库）:** `go.mod`、`go.sum`、不入库的 `go.work`；`internal/store/store_coding.go`、`internal/store/testdata/schema/kernel-v3-oak-v3.sql`；`internal/domain/coding.go`；`internal/api/coding_service.go`；`internal/wire/container.go`、`internal/wire/agent.go`；`cmd/oak/main.go`；`internal/cli/`（`run`、`doctor`、`config.init.yaml`）；因 `CreateThread` 多了参数而要改的测试；新的 `internal/wire/oak_agent_e2e_test.go`。
- **Change:**
  - `GOWORK=off go get github.com/ycvk/acorn@<已推送的提交>`，`go.work` 里带版本的 `replace` 同步。用 `OAK_RECORD_SCHEMA=1` 记录 `kernel-v3-oak-v3.sql`。
  - `domain.CodingThread` 加 `Agent`；`CreateCodingThread` 写入 `sessions.agent`；`OpenThreadRequest` 加 `Agent`。
  - `CodingService.OpenThread`：`Agent` 必须是配置里的名字，或为空；为空时内核的配置必须就绪，否则返回说明"没有配置模型 API"的错误。新方法 `Executors`，返回可选的执行方：配置里的 agent，内核就绪时再加上内核运行时。
  - `cmd/oak`：内核的配置没就绪时不起唤醒调度，记一条警告；`ResumeCutRuns` 与 `ContinueRuns` 照常。
  - `oakctl run` 加 `--agent`；`doctor` 加一行列出配置的 agent，并在没有模型 API 时写明记忆、新闻、唤醒与线程摘要停着；`init` 的模板里加一节注释掉的 `agents` 示例（Antigravity、Grok、Claude）。
- **Compatibility:** 已有线程的 `agent` 为空；有模型 API 的配置下行为不变。
- **Verify:**
  - `GOWORK=off go build ./... && GOWORK=off go test ./internal/store/ ./internal/api/ ./internal/wire/ ./internal/cli/ ./cmd/...`
  - 新的端到端测试（假 agent）：没有 provider、没有 Voyage 密钥的配置下容器建得起来，`OpenThread` 带 agent 成功，第一条消息得到回复；不带 agent 时 `OpenThread` 返回"没有配置模型 API"；没配置的名字被拒绝。
  - 每份已记录的结构升级后与 `kernel-v3-oak-v3.sql` 逐条相同。
  - `GOWORK=off go list -m github.com/ycvk/acorn` 是那次提交的伪版本。

### Task 8：界面

- **Files（Oak 仓库）:** `internal/ui/threads.go`、`internal/ui/model.go`、`internal/ui/thread_view.go` 与测试；`internal/wire/oak_window_e2e_test.go` 或新的窗口测试文件。
- **Change:**
  - 新建线程的表单多一个"由谁执行"的分段选择，选项来自 `Coding.Executors`，默认第一项；只有一项时显示成一行文字。一项都没有时表单写明"还没有可用的执行方：在配置里加 `agents`，或配置模型 API"，开始按钮不可用。
  - 线程列表里，由 agent 执行的线程在标题后面带上 agent 的名字。
  - 审批卡片：待办来自 ACP 线程时，标题用 agent 给的那句话，工具种类显示成中文（读取、编辑、执行命令、联网、其他）；详情照旧是参数。
- **Compatibility:** 只有内核运行时可选时，表单与现在看起来一样。
- **Verify:**
  - `GOWORK=off go test ./internal/ui/ ./internal/wire/ && make lint`
  - 新的窗口测试（假 agent）：在表单里选 agent 开线程，回复出现在对话里；agent 问权限时出现审批卡片，点批准后它写出的文件出现在差异标签页；点停止后对话显示已停止。
  - 用 `make oak-dev` 开一次真窗口，配置指向假 agent，看一遍表单、卡片和线程列表。

### Task 9：Oak 的文档与全量门禁

- **Files（Oak 仓库）:** `README.md`、`AGENTS.md`、`docs/architecture/INVARIANTS.md`。
- **Change:**
  - README：配置示例加 `agents`，写明三家各自的启动命令、登录在各家命令行里完成、没有模型 API 时哪些功能停着。
  - `INVARIANTS.md`："Oak 程序"一节加：建线程时定下执行方且只能是配置里的名字；没有模型 API 时 Oak 能启动并执行 ACP 线程，唤醒调度不启动。各引用守住它的测试文件。
  - `AGENTS.md`：安全边界里写明 ACP 线程由 agent 自己把关。
- **Verify:** 「Verification（全量）」里 Oak 的各条。

### Task 10：真 agent 验收与收尾

开始前停下来等 owner 两件事：给一个可以推送和开 PR 的练手仓库；同意在 `~/Library/Application Support/Oak/config.yaml` 里写下 `agents`（没有密钥）。

- **验收（对应 ADR 0022 的 S5 行）:**
  - 用打包出的 `Oak.app` 各开一个 Antigravity 线程和一个 Grok 线程，仓库是练手仓库的本地检出，工作方式是新建工作树。让它改一个文件、提交、推送并用 `gh pr create` 开 PR。
  - Antigravity 的线程里，编辑和命令以审批卡片出现；批准一次、拒绝一次，都生效。
  - 一轮进行中点停止，对话显示已停止；再发一条消息，agent 记得之前的对话。
  - 一轮进行中退出 Oak 再打开，线程自己接着做。
  - Grok 的线程在 owner 现在的设置下不出卡片，这是预期。
  - 记下两家每一轮开头恢复会话花的时间。
- **文档:**
  - ADR 0022 的分期表里 S5 行补上落地的做法；状态是否改为 Accepted 由 owner 定。
  - 验收里发现的问题逐条列给 owner，不在这一步顺手改。

## 执行

- **路线:** inline。各 Task 前后有依赖，不拆给并行的子代理。
- **提交:** 每个 Task 验证通过后一次提交。Acorn 的在 `feat/acp` 上，Oak 的在它的 `main` 上。不推送，不合并。
- **停点:** Task 6 之后（推送 Acorn 的分支）；Task 10 开始前（练手仓库与真实的配置）。
- **真 agent:** 只在 Task 1 与 Task 10，用 owner 的 Antigravity 与 Grok 订阅，每次是一两轮很小的对话。其余开发与测试都用假 agent。
- **之后:** 队长与组员另立 ADR，届时把 Oak 的工具经 MCP 挂给 agent。Claude 经 `claude-agent-acp` 接入只需要 owner 在配置里加一项，接之前用 Task 1 的核对测试跑一遍。
