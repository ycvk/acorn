# Oak S2：仓库内分层

**Goal:** 把仓库里的包分成内核与产品两层，解开 ADR 0021 点名的三处：`internal/core` 里混着的产品类型、`internal/store` 的一个包一条迁移链、`internal/runtime` 里写死的记忆与 presence。做完以后，内核的包不导入任何产品的包，由架构守卫守住；已有的数据库升级后与新建库结构一致；`acorn run` 与各服务的行为不变。

**Architecture:** 产品的包集中到 `internal/oak/` 下，内核的包留在原处，`wire` 与 `cli` 是两边都导入的组合层。S4 拆仓库时 `internal/oak/` 整个搬走，内核的包移出 `internal/`。先把产品的包和类型搬过去，同时立起守卫；守卫带一张例外清单，记下那一刻内核对产品的每一条导入。之后每个 Task 解掉几条，清单清空、例外机制删除时本期完成。每个 Task 结束时全量测试都是绿的。

**Tech Stack:** Go 1.27、Eino ADK、SQLite（modernc.org/sqlite）。不引入新依赖。

**Baseline / Authority Refs:**
- `docs/adr/0021-oak-desktop-and-acorn-kernel.md`（§内核与产品的边界、分期 S2 行）
- `AGENTS.md`、`docs/architecture/INVARIANTS.md`
- `tests/architecture/dependency_direction_test.go`

**Owner 决策（2026-12-12，见 ADR 0021）:**
- 产品依赖内核，内核不认识产品。
- 记忆、关切、约定、追踪项、新闻与早安卡、知识库、视图、通知是产品；run 的执行与续跑、审批与审查、子 run、工具注册、技能、MCP、网页抓取、模型协议、线程与 run 的存储和服务是内核。
- S1 到 S3 都在 Acorn 仓库的 `feat/oak` 分支上做。

**本计划定下的做法（请 owner 过目）:**
1. **来源与遗忘这组表归内核。** 线程消息的正文存在 `memory_sources` 里，遗忘的版本号（`memory_state.epoch`）决定检查点能否恢复，线程摘要也按它失效。所以 `memory_sources`、`memory_source_links`、`memory_exclusions`、`memory_state`、`thread_summaries`、`thread_summary_sources`、`context_snapshots`、`context_snapshot_refs` 八张表和线程历史、摘要的代码属于"线程与 run 的存储"。记忆里归产品的是从来源派生出来的东西：记录与修订、证据、实体、向量、画像、关切、后台任务与用量。
2. **产品的包放在 `internal/oak/` 下。** 守卫的规则只有一句：`internal/oak/`、`internal/wire`、`internal/cli` 以外的包不得导入 `internal/oak/`。
3. **产品的类型集中在一个包 `internal/oak/domain`。** 类型只搬家，不改名。它像 `core` 一样只放类型与接口，只导入 `core`。
4. **`store` 分成两个包，共用一个数据库和一条写连接。** `internal/store` 管内核的表，`internal/oak/store` 管产品的表。产品的 SQL 可以读写内核的表，内核的 SQL 不碰产品的表。
5. **结构版本按模块记。** 新增一张表 `schema_modules(module, version)`，内核与产品各有自己的版本号和迁移列表。现有的 41 步迁移里有 10 步同时改两边的表，这条链整体冻结，连同它的结构定义和快照交给产品保管，只用来把旧库升到分模块的起点。
6. **运行时给出扩展点，产品往里挂。** 指令、每次模型调用末尾追加的上下文、消息附注、run 开始前后的钩子、辅助模型调用的计量、run 自己的工具，都由产品实现后在 `wire` 里交给运行时。
7. **唤醒调度整个算产品。** `wake` 包连同约定、目标、follow-up 一起进 `internal/oak/`。技能包里触发器的定义、状态与事件随技能留在内核，轮询它们的仍是 `wake`。
8. **设置这项功能算产品。** 运行时只需要时区与审批规则，由一个只含这两项的读取接口给它。

**Compatibility Boundary:**
- 保持不变：
  - 各服务方法的行为与返回值（一部分方法换了所属的服务，见 Task 6），run 事件的投影，发给模型的内容。
  - 审批、遗忘、检查点与跨重启续跑的行为，`INVARIANTS.md` 的每一条。
  - `acorn` 的各个命令、配置文件的格式、设置的键与默认值。
  - 表名与在用的列；`session_messages`、`events` 上触发器的效果。
- 硬切换（无兼容层）：
  - 产品包的导入路径：`internal/{memory,presence,knowledge,news,watch,wake,notify,views,settings}` 变为 `internal/oak/...`。
  - `core` 里的产品类型搬到 `internal/oak/domain`；`core.MemoryStore`、`core.ActivityStore` 按归属拆成两个接口。
  - `runtime.RuntimeDeps`、`tools.NativeToolDeps`、`api.Services` 里产品的字段移走。
  - `core.ExecuteRequest.Commitment` 换成一个 run 建好后调用的回调。
  - 表结构升到 v43，这是最后一个统一的版本；之后产品模块升到第 2 版，删掉 `news_reactions`、`owner_settings`、`persona_revisions` 三张表上已无人写入的 `device_id` 列。
- 本期不做：
  - 配置文件里的 `memory` 与 `watch` 两节仍在 `internal/config`。S3 把配置改给桌面程序时一并处理，最迟在 S4。
  - 类型与表不改名，来源与遗忘这组类型继续叫 `MemorySource`、`MemoryExclusion`。
  - 内核对外的装配入口。本期 `wire` 仍是唯一的组合根。
  - 把定时唤醒、follow-up 这类机制提进内核，等队长与组员的 ADR。

**TDD Route:**
- Mode: off
- Decision: skipped
- Strict authority: not applicable
- Test posture: 行为不变的搬迁由现有测试守住；Task 4 开工前加一个记录模型输入的回归测试；新的守卫、模块版本与旧库升级各有测试
- Reason: 用户 TDD 模式为 off；本期不增加产品行为。
- Verification: 每个 Task 末尾的命令；全量门禁见 Task 11。

**Verification（全量）:**
- `make format-check && make lint && go test -race ./... && make test-architecture`
- `go mod tidy` 之后 `git diff --exit-code go.mod go.sum`
- 从每个已记录的旧结构（v1 到 v43）升级，结果与新建库逐条相同

---

## Plan Basis

- **Requirement Ready Check:** ready。依据是 ADR 0021 的 S2 行。验收：守卫通过；v41 的数据库升级后的结构与新建库一致；全量门禁通过。
- **Change Necessity:** code-change。内核现在导入产品的包，`core` 与 `store` 不分归属，S4 无法把内核作为模块交给另一个仓库。
- **现状（S1 之后，`4659cecc`）:**
  - 导入产品包的内核包有三个：`runtime`（`compaction.go`、`memory_context.go`、`memory_model.go`、`presence.go`）、`tools`（6 个文件）、`api`（6 个文件）。另有 `skills/manifest.go` 用了 `presence.ParseCron`。
  - `core` 的 32 个文件里，16 个全部或大半是产品类型。内核的包里引用这些文件里的类型的是 `runtime`（10 个文件）、`tools`、`api` 与 `store`；`review`、`mcp`、`workstation`、`webaccess`、`config` 不引用。
  - `store` 有 76 张表。跨两边的外键 5 条，全部是产品表指向 `memory_sources`，方向正确。触发器里有两个挂在内核表上却写产品的 `memory_jobs`：`memory_message_ai`、`memory_source_link_ai`。
  - 内核一侧的 store 函数里，SQL 碰到产品表的有：`DeleteThread`（清理通知、新闻卡消息、follow-up、目标、视图）、`registerMemorySource`（排提取任务）、`loadMemorySource`（按来源种类读 `knowledge_revisions`、`watch_items`）、`MemoryExclusions`（读被排除的记录）、`ListSessions`（滤掉只有新闻长文的线程）、`SkillLoadsSince`（排除夜间反思的 run）。
- **Existence Check:**
  - `internal/oak/domain`：new。产品类型要离开 `core`，而 `store`、`memory`、`wake`、工具与服务共用它们，放进各自的功能包会成环。
  - `internal/history`：new。线程历史与摘要回到内核后，`runtime` 要用它，记忆引擎也要用它的切分函数与批量上限；按现有的层次，记忆引擎不能导入 `runtime`，所以它单独成包。
  - `internal/cron`：new。cron 表达式的解析现在在产品的 `presence` 里，内核的 `skills` 也要用；它有三处使用者，不属于其中任何一个。
  - `internal/oak/agent`：new。放个人代理加在 run 上的东西：指令、上下文、钩子与产品工具。它们现在散在 `runtime` 与 `tools` 里。
  - `internal/oak/store`、`internal/oak/api`：new。内核的 `store` 与 `api` 不能导入产品类型，产品的表与服务需要自己的包。
  - `schema_modules` 表：new。两个模块各有版本号，一个 `PRAGMA user_version` 记不下。
  - 运行时的扩展点、内核 store 开放给产品的接口：new。范围限于下面 Task 4 与 Task 7 列出的那几项，本期没有使用者的不加。
  - 不新增命令、配置项与设置。
- **Ripple Signal Triage:**
  - 遗忘的不变量跨两层：排除来源在内核，清理派生记录在产品，两者必须在同一个事务里。内核的 store 提供事务内的调用与回调来保证。
  - 产品的触发器挂在内核的表上。内核以后重建这些表时触发器会随表消失，所以产品模块每次打开都重新确认自己的触发器存在。
  - `INVARIANTS.md` 对本期会搬动或拆分的包有两百多处测试引用。搬文件的 Task 同步改引用，`TestInvariantsAnnotatedWithTests` 每个 Task 都要过。
  - 搁置在 `feat/mail-subscriptions` 上的工作接回时，表归产品模块，迁移写进产品的列表。
- **Complexity Budget:** 新增 6 个包（其中 `cron` 与 `history` 是原样搬出的代码）、1 张表、两组接口。`runtime`、`store`、`tools`、`api` 四个包各自变小，没有文件因此变大。
- **Plan Pressure Test:** 顺序是先搬家立守卫（Task 1），再按依赖从上往下解：运行时（Task 2–4）、工具与服务（Task 5–6）、存储（Task 7–8）。任何一处若不改行为就解不开，停下来报告，不加兜底分支，也不把例外留在清单里过关。

## 划分

| 层 | 包 |
|---|---|
| 内核（留在 `internal/` 原处） | `core`、`runtime`、`history`、`cron`、`review`、`tools`、`workstation`、`skills`、`mcp`、`webaccess`、`config`、`store`、`api`、`redact`、`textedit` |
| 产品（`internal/oak/` 下） | `domain`、`memory`、`presence`、`knowledge`、`news`、`watch`、`wake`、`notify`、`views`、`settings`、`agent`、`store`、`api` |
| 组合 | `wire`、`cli` |

内核的表（31 张）：`sessions`、`session_messages`、`runs`、`runs_fts`、`events`、`agent_checkpoints`、`pending_actions`、`sub_runs`、`artifacts`、`thread_files`、`queued_messages`、`owner_message_sends`、`run_processes`、`mcp_oauth_tokens`、`skills`、`skill_revisions`、`skill_files`、`skill_package_stages`、`skill_package_stage_files`、`skill_secrets`、`skill_triggers`、`skill_trigger_events`、`skill_threads`，以及来源与遗忘的八张。其余的表归产品。

## Tasks

### Task 1：产品的包与类型搬到 `internal/oak/`，立起守卫

- **搬包:** `internal/{memory,presence,knowledge,news,watch,wake,notify,views,settings}` 整包移到 `internal/oak/` 下，只改导入路径。
- **搬类型:** 新建 `internal/oak/domain`。`core` 的 `commitment.go`、`follow_up.go`、`goal.go`、`knowledge.go`、`news.go`、`owner.go`、`persona.go`、`portrait.go`、`presence.go`、`routine.go`、`story_message.go`、`thread_view.go`、`watch.go` 整个搬过去。`memory.go` 与 `memory_processing.go` 里，内核在本期结束后仍要用的类型留在 `core`：来源、排除及其结果、线程摘要（`MemorySource`、`MemoryExclusion`、`MemoryExcludedFragment`、`MemoryForgotten`、`MemoryForgetResult`、`ThreadSummary`、`ToolCallRecord`、`ErrMemoryExcluded`、`ErrMemoryConflict`），其余搬走。这些类型里的 `RecordIDs` 对内核是不解释的字符串，由产品填。全仓库的引用从 `core.X` 改为 `domain.X`。
- **拆接口（编译需要）:** `core` 不能引用 `domain`，所以方法里出现产品类型的接口随类型搬走。`core.MemoryStore` 拆成 `core.SourceStore`（版本号、来源的登记与读取、检查点、线程消息、线程摘要、快照引用）与 `domain.MemoryStore`（内嵌前者，加上其余方法）；`core.ActivityStore` 的 `SaveContextSnapshot` 并入 `core.SourceStore`，其余进 `domain`。`core.CommitmentWake` 与 `core.Settings` 暂留，分别在 Task 4 与 Task 2 处理。
- **守卫:** `tests/architecture/dependency_direction_test.go` 增加 `TestKernelDoesNotImportProduct`：`internal/oak/`、`wire`、`cli` 以外的包导入 `internal/oak/` 即失败。带一张例外清单，逐条写"哪个内核包导入哪个产品包"，现在是 16 条（以搬完后的实际为准）：`runtime` 3 条、`tools` 6 条、`api` 5 条、`skills` 1 条、`store` 1 条。清单外出现新的导入失败，清单里的导入已不存在也失败。`layerRank` 给 `domain` 记第 0 层，其余产品包按包名沿用现有的层。
- **同步:** `.golangci.yml` 里按路径写的规则；`INVARIANTS.md` 的测试引用。
- **验证:** `go build ./... && go test ./... && make test-architecture && make lint`

### Task 2：cron 解析与设置的读取

- **cron:** `presence/cron.go` 与它的测试搬到新包 `internal/cron`（`layerRank` 记第 2 层），它只依赖标准库。技能清单校验触发器的周期要用它，约定的周期与唤醒调度也用它。`skills` 对 `presence` 的导入消失。
- **设置:** `core` 新增只含时区与审批规则的 `RunSettings` 和它的读取接口，`runtime`、内核的工具与服务改用它。`ApprovalRules` 留在 `core`，`core.Settings` 与 `core/settings.go` 的其余类型搬到 `domain`；`internal/oak/settings` 的服务实现这个读取接口。
- **验证:** `go test ./internal/skills/... ./internal/runtime/... ./internal/oak/settings/... ./internal/oak/wake/...`；例外清单去掉 `skills → oak/presence`。

### Task 3：线程历史与摘要回到内核

- **文件:** 新建 `internal/history`（`layerRank` 记第 2 层）；`internal/oak/memory/context.go`、`summary.go`、`process.go`；`internal/runtime/compaction.go`、`memory_context.go`
- **做什么:** `History`、`summarizeThrough` 及其辅助函数，摘要的指令、格式检查与文件清单（`CompactionInstruction`、`CheckSummary`、`FileTouches`），按 token 切分文本的 `fitPrefix`，连同 `HistoryTokens` 与 `BatchTokens`，从记忆引擎搬进 `internal/history`。它的依赖是 `core.SourceStore`、token 计数、时钟和一个生成摘要的函数。这个函数由 `wire` 给：仍是记忆引擎那条带每日预算的模型调用，用量照旧记在 `thread_summary` 名下。`Engine.RefreshRecall` 留在记忆引擎，记忆引擎的提取改用 `history` 的切分函数。
- **验证:** `go test -race ./internal/history/... ./internal/runtime/... ./internal/oak/memory/... ./internal/wire/...`；`runtime/compaction.go` 不再导入 `oak/memory`。

### Task 4：运行时的扩展点

- **先加回归测试:** 在 `internal/wire` 加一个端到端测试，用测试时钟跑一次带记忆、约定、关切和人格的 run，把假模型收到的系统消息与消息顺序记成基准文件。本 Task 结束时基准一字不变，测试保留。
- **扩展点:** `runtime` 新增一个由 `wire` 填好的扩展结构，接口里只出现内核类型。

  | 产品加进 run 的东西 | 扩展点 | 现在的代码 |
  |---|---|---|
  | 指令：owner 的名字与操作规则 | 返回指令文本的函数 | `runner.go` 的 `operatingRules`、`buildStableInstruction`，`deps.Owner` |
  | 每次模型调用末尾追加的系统消息：记忆上下文、当下、人格 | 上下文来源：开 run 时报出要留的 token，每次调用返回文本与它用到的来源 ID、记录 ID。运行时按顺序追加，不写回 agent 状态，保存快照与引用，检查总量 | `presence.go`，`memory_context.go` 的召回与 `render`，`deps.Persona` |
  | owner 消息上的附注：视图操作、新闻卡 | 按线程返回"消息 ID → 附注"的函数 | `view_actions.go`、`story_messages.go` |
  | run 建好后、组装前要做的事 | `ExecuteRequest` 上的回调；组装前的钩子 | `executor.go` 的 `StartCommitmentOccurrence`，`concern_work.go` |
  | 辅助模型调用的计量 | 按用途包一层模型的函数；给 run 的 context 打计量标记的函数 | `deps.Memory.MeterCompaction`、`memoryScope` |
  | 跟 run 一起构建的工具 | 返回这次 run 的工具 spec 的函数 | `follow_up`，现在随工作机工具构建 |
  | 哪个工具的结果算确认了一次排除 | 工具名 | `memoryForgetConfirmed` 里写死的 `memory_forget` |

- **内核留下的:** 线程历史、遗忘版本号变化时重建历史（`memoryVisibilityMiddleware`）、检查点的版本号校验、插话、子 run 汇报、上下文压缩、审批。`runMemory` 里的召回、画像与预算交给记忆的上下文来源，其余留在运行时。运行时的代码里不出现产品工具的名字。快照的内容与 `presence.snapshot` 事件保持现在的样子。
- **产品的实现:** 新建 `internal/oak/agent`（`layerRank` 记第 3 层），放指令文本、三个上下文来源（依次是记忆上下文、当下、人格）、附注、钩子和计量的实现。`runtime/memory_model.go` 搬到 `internal/oak/memory`，它需要的模型构造由 `wire` 传入。
- **`RuntimeDeps`:** 去掉 `Persona`、`Owner`、`Activity`、`MemoryStore`、`Memory`、`Commitments`、`FollowUps`、`Goals`、`Views`、`Stories`，换成 `core.SourceStore` 与扩展结构。`core.CommitmentWake` 搬到 `domain`。
- **验证:** `go test -race ./internal/runtime/... ./internal/oak/... ./internal/wire/...`；基准文件无变化；例外清单去掉 `runtime` 的 3 条。

### Task 5：工具分开

- **搬到 `internal/oak/agent`:** `tools` 包的 `memory_tools.go`、`presence_tools.go`、`knowledge_tools.go`、`news_tools.go`、`watch_tools.go`、`feed_tools.go`、`notify_tool.go`、`views_tool.go`、`goal_tool.go`、`follow_up_tool.go` 与它们的测试。
- **修改:**
  - `tools/configured.go` 的 `localToolNames` 与 `configuredLocalSpec` 只留内核的工具；产品的工具名与 spec 由 `oak/agent` 自己声明。
  - `tools.NativeToolDeps` 去掉 `Presence`、`Goals`、`Notify`、`Knowledge`、`Watch`、`Views`。`oak/agent` 提供自己的注册函数，往同一个 `core.ToolRegistry` 里登记，`wire` 两个都调用。
  - `tools.WorkstationToolsConfig` 去掉 `FollowUpStore`，`follow_up` 走 Task 4 的 run 工具扩展点。
  - `tests/architecture/tool_schema_tags_test.go` 覆盖两个包。
- **验证:** `go test -race ./internal/tools/... ./internal/oak/agent/... ./internal/wire/...`；一次 run 的工具目录在改动前后相同（`CapabilitiesService` 的现有测试）；例外清单去掉 `tools` 的 6 条。

### Task 6：服务分开

- **搬到 `internal/oak/api`:** `memory_service.go`、`knowledge_service.go`、`portrait_service.go`、`persona_service.go`、`owner_service.go`、`now_service.go`、`dto_settings.go` 与它们的测试。
- **从内核服务里拿出来:**
  - `RunService` 的 `SendViewAction`、`SendStoryMessage`、`StartStoryPiece`、`storyOnCard`，`ThreadService` 的 `PinView`、`UnpinView`：进产品的服务，经内核 `RunService` 公开的方法发起 run。
  - `ThreadService.ListMessages` 往消息上挂视图与新闻卡的部分：产品的线程服务先调内核的 `ListMessages`，再按消息 ID 补上。内核的 `Message` 不带产品字段。
  - `projection.go` 里 `view.shown`、`view.updated` 的投影：进产品的投影。`EventService` 的投影函数在构造时传入；产品传入的那个先认自己的事件种类，其余交给内核的 `ProjectRunEventData`。
  - `CreateScheduledRun` 的参数改用内核类型。
- **`api.Services`:** 只留 `Threads`、`Runs`、`Events`、`PendingAction`、`Skills`、`Capabilities`、`Inbox`。产品有自己的服务集合，包住内核的这一组。`Container.Services()` 返回产品的集合。
- **同步:** `tests/architecture/client_projection_boundary_test.go` 的文件清单加上产品的投影与 DTO。
- **验证:** `go test -race ./internal/api/... ./internal/oak/api/... ./internal/wire/...`；例外清单去掉 `api` 的 5 条。

### Task 7：`store` 分成两个包

- **归属规则:** 一个方法的签名里有产品类型，或者 SQL 里出现产品的表，它就属于 `internal/oak/store`。产品的 store 由内核的 store 构造，用同一条写连接和同一个只读连接池。本 Task 只分方法；建表语句、迁移和两个跨层触发器在 Task 8 分。
- **内核 store 开放给产品的:** 写连接与只读池上的查询与事务入口；时间戳、扫描行等辅助函数；事务内的来源操作（登记来源、读取来源、排除来源、读版本号）；三个注册点：线程清理回调、来源被排除后的回调、来源种类的读取函数。
- **逐处解开:**

  | 现在 | 做法 |
  |---|---|
  | `DeleteThread` 在一个事务里清两边的表 | 内核清自己的表，并在同一事务里调用产品注册的线程清理回调 |
  | `ForgetMemory` 同时写排除记录与派生数据 | 方法归产品：把要忘的记录解析成来源，在一个事务里调用内核的排除来源。内核写完排除记录、版本号与线程摘要后，回调产品清理派生数据。线程删除走的是同一条路 |
  | `loadMemorySource` 按种类读 `knowledge_revisions`、`watch_items` | 内核认得 `message`、`event`、`request`、`trigger`；产品为 `knowledge`、`watch` 注册读取函数 |
  | `MemoryExclusions` 读被排除的记录 | 内核给出按来源算的结果；产品的 store 在此之上补记录 ID 与经记录受影响的 run。运行时拿到的是 `wire` 交给它的那一个 |
  | `ListSessions` 滤掉只有新闻长文的线程 | 内核列出全部线程；带这个过滤的查询归产品的 store，产品的线程服务用它 |
  | `SkillLoadsSince` 排除夜间反思的 run | 只有 `wake` 调用：从 `core.SkillStore` 拿掉，方法归产品的 store |
  | `SaveSettings` 同时写设置、记忆任务与新闻认领 | 整个归产品，`owner_settings` 是产品的表 |
  | `registerMemorySource` 给 owner 的来源排提取任务 | 留到 Task 8，改由产品的触发器来排 |

- **其余:** `memory_sources.go`、`memory_history.go`、`memory_ingestion.go`、线程摘要与快照留在内核；记忆的记录、读取、任务、向量、画像、别名、关切，以及约定、follow-up、目标、知识库、新闻、追踪项、通知、人格、owner、routine、用量、视图的文件搬到产品。测试随方法走。
- **守卫与同步:** `TestNoDirectStoreImportOutsideWire` 同样约束 `internal/oak/store`，它自己可以导入 `internal/store`。`.golangci.yml` 里按路径写的规则跟着文件走。
- **验证:** `go test -race ./internal/store/... ./internal/oak/store/... ./internal/wire/...`；内核 store 里除建表、迁移和 `registerMemorySource` 以外，SQL 不出现产品的表名；例外清单去掉 `store → oak/domain`。

### Task 8：结构版本按模块记

- **v43，最后一个统一版本:** 在现有迁移链末尾追加一步。
  - 两个跨层的触发器各拆成两个：`memory_message_ai`、`memory_source_link_ai` 只写内核的表；产品新增两个触发器，一个在 `memory_sources` 插入 owner 的来源（请求除外）时排提取任务，一个在 `memory_exclusions` 插入整条排除时结束该来源的任务。`registerMemorySource` 里排任务的那一句随之删除。逐条核对与原来等价，由 `memory_contract_test.go` 等现有测试守住。
  - 建 `schema_modules`，写入 `kernel` 与 `oak` 各为第 1 版。
  - 记录 `v43.sql`。`PRAGMA user_version` 从此停在 43，新建库也写 43。
- **冻结旧链:** 42 步迁移、它们用到的建表语句（按 v43 定稿另存一份，不再跟随两个模块的定义变化）、`testdata/schema/v1.sql` 到 `v43.sql` 和 15 个按旧结构造数据的迁移测试，搬到 `internal/oak/store`，只负责把没有 `schema_modules` 的库升到 v43。
- **模块:**
  - 内核 store 打开数据库时：空库建内核的表并写版本；有 `schema_modules` 的库按 `kernel` 的版本升级；没有这张表的旧库交给调用方传入的升级函数，没传就拒绝打开。
  - 产品 store 构造时：建或升级 `oak` 模块，随后确认挂在内核表上的产品触发器都在。
  - 每步迁移与版本号在同一个事务里提交，升级前拿独占锁，外键检查照旧。`VerifyDatabase` 与备份、恢复改为核对两个模块的版本。
- **产品模块第 2 版:** 删 `news_reactions`、`owner_settings`、`persona_revisions` 的 `device_id` 列，连同 `domain` 类型与 DTO 上对应的字段。这是模块迁移的第一步，新机制由它走通。
- **快照与测试:**
  - 内核：只装内核模块的库记录为 `internal/store/testdata/schema/kernel-v1.sql`；内核自己的测试不依赖产品的表。
  - 产品：两个模块都装上的库记录为 `internal/oak/store/testdata/schema/kernel-v1-oak-v2.sql`。
  - 从 v1 到 v43 的每个旧结构升级到最新，结果与新建库逐条相同。
- **验证:** `go test -race ./internal/store/... ./internal/oak/store/... ./internal/wire/... ./internal/cli/...`；内核 store 的非测试文件里不出现任何产品的表名。

### Task 9：守卫收尾

- 例外清单此时为空：删掉清单与它的判断，`TestKernelDoesNotImportProduct` 只剩规则本身。
- `go list -deps` 核对：内核每个包的依赖里没有 `internal/oak/`。
- `wire` 里装配内核的部分集中到不接收产品类型的函数里，产品只经扩展结构、工具注册、store 的三个注册点和旧库升级函数进入。
- **验证:** `make test-architecture`；`deadcode ./...`，只在测试里调用的服务方法保留，其余新条目删除。

### Task 10：文档

- **`AGENTS.md`:** 架构边界写两层与组合层的依赖方向、两个 store 的分工；改表结构的做法改为按模块：升哪个模块的版本、迁移追加到哪个列表、用哪条命令记录哪个快照。
- **`docs/architecture/INVARIANTS.md`:** 各 Task 已同步测试引用，这里通读一遍；涉及遗忘与线程删除的条目补上"内核排除来源、产品清理派生数据在同一事务"的说法。
- **`docs/adr/0021-oak-desktop-and-acorn-kernel.md`:** 「内核与产品的边界」补一句：来源与遗忘这组表和线程历史属于内核，记忆归产品的是派生数据。
- **验证:** `make test-architecture`

### Task 11：全量验证

- `make format-check && make lint && go test -race ./... && make test-architecture`
- `go mod tidy && git diff --exit-code go.mod go.sum`
- 带数据的旧库：用 `main` 上的代码（结构 v41）构建一个 `acorn`，在临时目录里跑一次对话；再用本分支的构建打开同一个目录，确认升级完成，线程、消息与来源读得出来。
- 手动验收：`acorn run "列出当前目录的文件"` 跑完一次对话，工具步骤与回复都在。
- 确认 `internal/` 下除 `oak/`、`wire`、`cli` 以外没有对 `internal/oak/` 的导入。

## 执行

- **路线:** inline。各 Task 前后有依赖，改的是同一批包，不拆给并行的子代理。
- **提交:** 每个 Task 验证通过后一次提交，都在 `feat/oak` 上。
- **S3:** 在本期落地后另写计划。它从这里接手三样东西：运行时的扩展点（编码线程的指令与上下文挂在这里）、产品的服务集合（界面的入口）、内核的本机执行接口（取代工作机的 HTTP 客户端）。
