# Oak S3：Oak 第一版

**Goal:** 做出 ADR 0021 说的第一版：一个 MyGo 写的 macOS 程序，在本地 git 仓库里开线程，agent 在这个线程自己的工作树里改代码、跑命令，推送和开 PR 经 owner 批准。界面有线程列表、对话、差异和终端。agent 的命令与文件操作直接在这台 Mac 上执行，工作机的 HTTP 客户端与服务端退场。Oak 重启以后，等审批的 run 和被打断的 run 都接着做。

**Architecture:** 分两段。前一段（Task 1–6）改内核与产品的后端，每一步都能用 `acorn run` 和测试验证：进程内的本机执行、线程的工作目录、对外动作的审批、工作树、重启后的续跑。后一段（Task 7–11）加 MyGo 的入口和界面。界面的包 `internal/oak/ui` 只调用 `internal/api` 与 `internal/oak/api` 的服务；`cmd/oak` 是入口，负责启动与装配。MyGo 只出现在这两处，内核的包不导入它。界面文字用中文，只写能告知情况或引导操作的话。每个 Task 结束时全量测试都是绿的。

**Tech Stack:** Go 1.27、Eino ADK、SQLite（modernc.org/sqlite）。新增依赖 MyGo（`github.com/egoist/mygo`，写计划时最新的是 v1.0.0-beta.12）：原生界面 `ui`、`ui/markdown`、`ui/editor` 的差异查看器、终端插件 `plugins/terminal`、命令行工具 `mygo`（作为 `go.mod` 里的 tool）。

**Baseline / Authority Refs:**
- `docs/adr/0021-oak-desktop-and-acorn-kernel.md`（§所有东西在本机一个进程里、§agent 直接在这台 Mac 上动手、§第一版：编码线程、分期 S3 行）
- `docs/adr/0006-agent-workstation.md`（`shell`、`files` 与审批、审查的三档规则）
- `AGENTS.md`、`docs/architecture/INVARIANTS.md`
- MyGo 文档：<https://mygo.run/docs.md>（`ui/views`、`ui/markdown`、`ui/diff-viewer`、`ui/list`、`ui/testing`、`plugins/terminal`、`app`、`native`、`configuration`）

**Owner 决策（2026-12-12，见 ADR 0021）:**
- 第一版是编码线程：选一个本地 git 仓库开线程，默认新建工作树和分支，也可以在当前检出里干。
- 界面是线程列表、对话（流式回复、工具步骤、审批卡片、插话、停止）和差异、终端两个标签页。
- 命令以 owner 的账户直接在 Mac 上执行，把关的是规则、审查、审批三层；推送与开 PR 默认要审批。
- 提交、推送和开 PR 由 agent 用 `git` 与 `gh` 完成；模型沿用三种协议和配置文件；子代理是现有的子 run。
- 队长与组员、议题、PR 面板、个人代理的界面、Windows 与 Linux、签名与自动更新都在第一版之外。

**本计划定下的做法（请 owner 过目）:**
1. **本机执行是进程内的一个包。** `internal/workstation` 变为 `internal/local`，`local.Host` 在 Oak 进程里直接跑命令、后台任务、文件、技能包、技能包的 MCP 服务和触发器。HTTP 的客户端与服务端、bearer token、`acorn workstation serve`、配置里的 `workstation` 一节删除。它自己的文件放在 `<storage_dir>/local/` 下：owner 发来的文件、技能包、后台任务的输出、关切与子 run 的工作目录。owner 的主目录里不放这些。
2. **线程的工作目录是内核的概念。** `sessions` 加一列 `work_dir`，建线程时给定，之后不变。命令的默认目录和文件工具的相对路径以它为准。没有工作目录的线程在 `<storage_dir>/local/home/` 里执行，那是 agent 自己放东西的地方。工作树归产品：`internal/oak/coding` 建好工作树，把路径交给内核。
3. **命令的环境取自 owner 的登录 shell。** Oak 从 Finder 启动时拿不到 shell 的环境：`PATH` 里没有 Homebrew、`go` 和 `gh`，配置里的 `${OPENAI_API_KEY}` 也展不开。Oak 启动时运行一次 owner 的登录 shell，取出环境变量写进进程环境。命令用 `bash -c` 在这份环境里执行，配置文件用 `${NAME}` 引用过的变量不传给命令。所以 `gh` 要靠 `gh auth login` 的登录态。
4. **把关按真机补三处。**
   - 现在的审批规则只按工具名匹配，`shell` 调用只有配了审查服务才会被拦下。内核加一条确定的规则：`git push` 和会改动 GitHub 上内容的 `gh` 子命令等 owner 批准，`approval.allow` 里写了 `shell` 的除外。
   - 审查的问题把"agent 自己的电脑"上的操作都算作无害，这是对容器说的。问题改按 owner 的 Mac 来问，并增加一问：命令是否改动线程工作目录以外的文件、系统设置或全局安装的软件。
   - `files` 写到线程工作目录与 `<storage_dir>/local/` 以外的路径时等 owner 决定。zsh 的启动文件并入现有的"登录文件"名单。
5. **被重启打断的 run，由同一线程里的一个新 run 接着做。** 检查点只在 run 停下来等 owner 时保存；Oak 退出或崩溃时正在执行的 run，现在会在下次启动时记为失败。本期在启动时多做一步：线程最新的 run 是 owner 的消息起的、又这样失败了，就在这个线程里起一个新的 run，告诉 agent 上一次停在半路，从线程历史接着做。等审批的 run 照旧从检查点恢复。调度起的 run 照现有的规则：目标的 run 由唤醒调度重起，例程等下一次触发。同一线程连续两次这样续跑仍被打断，第三次留给 owner。ADR 验收里"进行中的 run 接着跑"按这个意思落实。
6. **个人代理的后台工作在 Oak 里照常启动。** 唤醒调度、记忆与新闻的后台处理随 Oak 启动。通知经 macOS 的通知中心发出，`notify_owner` 和审批的提醒恢复可用。第一版没有个人代理的界面：对话里遇到视图，只显示一行说明；早安卡这类例程照设置运行，用 `acorn settings` 开关。
7. **数据与配置的位置不动。** Oak 读 `~/.acorn/acorn.yaml`，数据在 `~/.acorn`，与 `acorn` 命令共用。`cmd/acorn` 保留到 S4，去掉 `workstation serve`，`run` 增加 `--repo`。
8. **删线程时工作树一起删，分支留下。** 工作树里未提交的改动随目录消失，删除前的确认框写明这一点；已提交的内容仍在分支上。

**Compatibility Boundary:**
- 保持不变：
  - 各服务方法的行为与返回值（`ThreadService.CreateThread` 多一个参数），run 事件的投影。
  - 审批绑定具体调用、遗忘、检查点恢复的行为；`INVARIANTS.md` 里与工作机无关的每一条。
  - 工具名 `shell`、`job`、`files`、`send_file` 与它们的参数；后台任务的等待、输出上限与搜索；技能的同步、触发器与技能包工具的行为。
  - 设置的键与默认值；现有的表与列；`acorn` 的其余命令。
- 硬切换（无兼容层）：
  - `internal/workstation` 变为 `internal/local`；HTTP 协议、token、`workstation serve`、伴随进程（`--keep`）删除。
  - 配置去掉 `workstation` 一节，带着它的配置文件加载失败并指出这一节；`runtime` 下新增 `chromium`。
  - 命令不带 `HOME` 覆盖，不走登录 shell；`~/uploads`、`~/work`、`~/skills`、`~/.jobs`、`~/sub-runs` 这些位置变为 `<storage_dir>/local/` 下的绝对路径。
  - 工具说明、指令里关于"Linux 工作机"的文字按 owner 的 Mac 重写，`model_input.golden` 重新记录。
  - 内核模块升到第 2 版（`sessions.work_dir`），产品模块升到第 3 版（`coding_threads`）。
  - `wire.NewContainer` 多一个选项参数，通知的出口从这里给。
- 本期不做：
  - 队长与组员、议题、PR 面板与 CI 唤醒。
  - 个人代理的界面：记忆、早安卡、知识库、视图的绘制、设置与技能的页面。
  - 在对话里发送文件；在差异页里编辑；多窗口。
  - 正式图标、签名、公证、磁盘映像与自动更新。Windows 与 Linux 不作为产品目标，CI 在 Linux 上的测试仍要通过。
  - 把数据搬到 `~/Library/Application Support`；配置里的 `memory` 与 `watch` 两节；内核对外的装配入口。这些在 S4。
  - 旧主机工作机上 `~/work` 里关切的工作目录不迁移，需要的由 owner 拷进 `<storage_dir>/local/work/`。

**TDD Route:**
- Mode: off
- Decision: skipped
- Strict authority: not applicable
- Test posture: 新行为各有测试，跟着实现写：本机执行沿用工作机的测试，工作目录、推送的审批、重启续跑、工作树各有端到端测试，对话的归并有单元测试，界面的流程用 `ui.NewTester` 不开窗口地驱动。
- Reason: 用户 TDD 模式为 off。
- Verification: 每个 Task 末尾的命令；全量门禁与验收见 Task 13。

**Verification（全量）:**
- `make format-check && make lint && go test -race ./... && make test-architecture`
- `go mod tidy` 之后 `git diff --exit-code go.mod go.sum`
- `go tool mygo build -skip-dmg cmd/oak` 产出 `Oak.app`
- 已记录的每个旧结构升级后与新建库逐条相同（现有测试，加上内核第 1 版到第 2 版、产品第 2 版到第 3 版）

---

## Plan Basis

- **Requirement Ready Check:** ready。依据是 ADR 0021 的 S3 行与「第一版：编码线程」一节。验收：在一个本地仓库开线程，agent 在工作树里完成一次改动，经审批开出 PR；Oak 重启后进行中的 run 接着跑。
- **Change Necessity:** code-change。仓库里没有桌面程序；命令只能经一个单独的 HTTP 服务执行，而且不分线程。
- **现状（S2 之后，`0f2f1df7`）:**
  - 后端只经 `*workstation.Client` 调用工作机，各使用方依赖自己的小接口：`tools.WorkstationService`、`tools.SkillPackageReader`、`runtime.UploadHost`、`runtime.SkillServerHost`、`skills.PackageHost`、`skills.ServerHost`、`skills.TriggerHost`、`skills.ServerReporter`、`agent.WorkHost`、`agent.JobReader`、`wake.Workstation`、`watch.Renderer`。
  - 工作机是一个全局的主目录，没有按线程、按 run 的目录。路径不设限：绝对路径和 `../` 都放行。后台任务的列表也是全局的。
  - 每次 `shell` 调用都是一个后台任务，命令是 `bash -lc`，环境是服务进程的环境加 `HOME` 覆盖，`PATH` 前面固定加 `/usr/local/bin:/usr/bin:/bin`。服务进程退出时任务被停掉，下次启动记为丢失。
  - 技能包的 MCP 服务由工作机长驻并监管，经 `/v1/mcp/{name}` 的 HTTP 桥给后端。
  - 两处调用方靠 HTTP 状态码判断：`wake` 的 `gone()` 看 404，审批读脚本时看 422。
  - 工具说明与指令里写着"Linux workstation (Debian … apt)"。
  - 审批规则用 `path.Match` 匹配工具名。`shell` 与 `mcp__*` 在配了审查服务时送审，没配就直接执行。
  - 启动时 `FailAbandonedRuns` 把上一个进程没跑完的 run 记为失败；`ContinueRuns` 恢复审批已决定的 run，并给有排队消息的线程起 run。有目标的线程由唤醒调度重新起 run，别的线程停在失败上。
  - `acorn serve` 删除以后，唤醒调度、记忆与新闻的后台处理没有进程启动；没有通知出口，`notify_owner` 停用。
  - 界面要用的服务都在：`ThreadService`（列表、消息、排队的消息、删除）、`RunService`（`SendMessage` 兼管插话，`InterruptRun`）、`EventService.Follow`（每 100 毫秒读一次新事件）、`PendingActionService`（列表、详情、决定）。
  - CI 在 Ubuntu 上跑 `make format-check`、`make lint` 与 `go test -race ./...`。
- **Existence Check:**
  - `internal/local`：由 `internal/workstation` 改成。去掉 HTTP 以后剩下的是这台机器上的执行，名字跟着改。
  - `sessions.work_dir`：new。内核要知道一个线程的命令在哪个目录执行，这个目录由产品给。
  - `internal/oak/coding` 与 `coding_threads` 表：new。工作树的建立与清理、线程与仓库的对应、差异的读取，现在没有任何包管。
  - `internal/oak/ui`、`cmd/oak`：new。界面与它的入口。
  - `runtime.chromium`：new。渲染网页的 Chromium 路径原来是 `workstation serve` 的 `--chromium` 参数，命令删除后改由配置给。
  - 依赖 MyGo：new。终端插件在运行时加载一个原生库（libghostty-vt），由 `mygo build` 放进程序包；它要求 macOS 13 以上。
  - 不新增设置。
- **Ripple Signal Triage:**
  - 发给模型的内容会变两次：Task 2 的环境文字，Task 3 与 Task 5 的工作目录与仓库信息。每次重新记录 `model_input.golden`，提交里只应出现这些文字的差异。
  - `INVARIANTS.md` 有 48 行提到工作机，涉及的条目在改行为的 Task 里同步。
  - 模型的密钥在进程环境里。命令的环境去掉配置引用过的变量，由测试守住。
  - `ui.NewTester` 要能在 CI 的 Linux 上运行。Task 7 的第一个界面测试就验证这一点。
  - S4 时内核要作为模块交出去，所以内核的包不能导入 MyGo，由守卫守住。
- **Complexity Budget:** 新增 3 个包与 1 个入口、1 列、1 张表、1 个配置项、1 个依赖。`internal/local` 比 `internal/workstation` 少掉客户端、路由、token 与 MCP 的 HTTP 桥。
- **Plan Pressure Test:** 顺序是先让后端在没有界面时就能完成一次"工作树里改动、推送等审批"（Task 1–6），再做界面（Task 7–11）。遇到下面的情况停下来报告，不加兜底：`ui.NewTester` 在 CI 上跑不了；技能包的 MCP 服务不经监听端口就连不上；MyGo 的某个组件做不出计划里的界面。

## 划分

| 层 | 本期新增或改动的包 |
|---|---|
| 内核 | `internal/local`（原 `internal/workstation`） |
| 产品 | `internal/oak/coding`、`internal/oak/ui` |
| 组合 | `cmd/oak`、`wire`、`cli` |

依赖方向：`cmd/oak → internal/oak/ui、wire`；`internal/oak/ui → internal/api、internal/oak/api`；`internal/oak/coding → 内核`。导入 `github.com/egoist/mygo` 的只有 `internal/oak/ui` 与 `cmd/oak`。

## 界面的验收标准

Task 9 到 Task 11 的每个操作都按下面几条做，并在 `ui.NewTester` 的测试里走到对应的状态。

- **空与等待:** 没有线程时，右边写明怎么开第一个线程。建工作树、读差异这类看得出耗时的操作显示进行中的状态，期间按钮停用。
- **失败:** 错误原文显示在出错的控件旁边，带下一步能做什么（换一个目录、先执行 `gh auth login`）。已经填的内容保留。
- **不重复生效:** 发送、批准、拒绝、删除在调用返回前停用；发送靠 `clientID` 保证重发不写两次；一张审批卡片只能决定一次，决定后显示结果。
- **草稿:** 每个线程的输入框内容在切换线程和发送失败后都还在。
- **run 的进展:** run 在跑时始终看得到它的状态和停止按钮；流式回复到达时，停在底部的列表跟着滚，往上翻看时不被拉回。
- **键盘:** 选中线程后焦点在输入框；新建线程有快捷键；审批卡片的按钮能用 Tab 走到。
- **没有覆盖的:** 读屏（VoiceOver）与对比度不在本期的验证里，Task 13 的报告写明。

## Tasks

### Task 1：`local.Host` 取代工作机的客户端与服务端

- **文件:** `internal/workstation/` 整包变为 `internal/local/`；`internal/wire/{kernel,workstation,agent,container,watch}.go`；`internal/tools/{workstation_tools,skill_tools}.go`；`internal/runtime/{approval,thread_files,types,skill_tools}.go`；`internal/skills`；`internal/oak/{agent,wake,watch}`；`internal/api/skill_service.go`；`internal/config`；`internal/cli/{cli,workstation,doctor_output}.go` 与 `acorn.init.yaml`
- **做什么:**
  - `local.New` 给出 `*local.Host`，带客户端原有的那些方法，由服务端原来的函数直接实现。上面列的使用方接口不变。
  - 删除：`client.go`，`server.go` 里的路由、鉴权与来源地址检查，`protocol.go` 的 token，`HTTPError`，伴随进程（`ParseCompanion`、`Supervisor.Run`），`internal/cli/workstation.go`，`config_workstation.go`。
  - 靠状态码判断的两处改用哨兵错误：路径不存在、任务不存在、文件不是文本。
  - 技能包的 MCP 服务仍由 `Host` 长驻并监管，哈希校验与工具同步的行为不变。运行时在进程内连接它，HTTP 桥与监听端口删除。
  - 本 Task 里 `Host` 的主目录是 `<storage_dir>/local/`，命令的执行方式不变，留给 Task 2 改。
  - 本机执行总是可用：`kn.workstation != nil` 的分支、`noWorkstation` 的停用原因、`agent.ToolNames` 的参数、`localEligibilityToolNames` 里按 URL 去掉工具的逻辑一并删除。
  - 配置：去掉 `workstation`；`runtime.chromium` 是 Chromium 或 Chrome 的可执行文件路径，留空时 `web_rendered` 的追踪项报告需要浏览器。同步 defaults、validation、`acorn.init.yaml` 与测试。
  - `acorn doctor` 的 Workstation 一段改报本机执行：目录、`bsk` 的状态、Chromium。
- **测试:** 包内的测试改为直接调用 `Host`。别处启动过 HTTP 服务的测试（`internal/wire` 6 个文件，`internal/tools` 与 `internal/oak/agent` 各 1 个文件）在 `t.TempDir()` 上建一个 `Host`。
- **验证:** `go build ./... && go test -race ./internal/local/... ./internal/tools/... ./internal/skills/... ./internal/runtime/... ./internal/oak/... ./internal/wire/... ./internal/cli/... ./internal/config/... && make test-architecture && make lint`；仓库里没有 `internal/workstation` 的导入。

### Task 2：执行环境按 owner 的 Mac 改写

- **文件:** `internal/local`、`internal/config`、`internal/review/shell.go`、`internal/runtime/{approval,sub_runs,skill_backend,thread_files}.go`、`internal/tools`、`internal/oak/agent`、`internal/oak/wake/thinking.go`
- **环境:** 命令用 `bash -c` 执行。环境是进程的环境去掉配置文件在密钥字段里用 `${NAME}` 引用过的变量，`config` 给出这份名单。不覆盖 `HOME`，不在 `PATH` 前面加固定目录。技能密钥仍只作为环境变量交给对应的进程。
- **路径:** `~` 指 owner 的主目录，相对路径从 `<storage_dir>/local/home/` 解析。`Host` 自己的目录都以绝对路径交给模型：owner 发来的文件、技能包目录、关切的工作目录、子 run 的临时目录（`<storage_dir>/local/sub-runs/<run>/`）。
- **文字:** `shell`、`job`、`files`、`send_file`、`skill_inspect`、`follow_up`、`delegate` 的说明，`oak/agent/instruction.go` 的指令，技能文件的说明格式，文件附注，审批的理由，任务丢失的说明。写明命令在 owner 的 Mac 上以 owner 的账户执行，去掉 Debian、apt 与免密 sudo 的说法。
- **登录文件:** `review.loginFiles` 加上 `.zshenv`、`.zprofile`、`.zshrc`、`.zlogin`、`.zlogout`。写这些文件仍等 owner 决定，理由改为"这个文件会在你的 shell 启动时执行"。
- **基准:** 重新记录 `model_input.golden`。
- **验证:** `go test -race ./internal/local/... ./internal/config/... ./internal/review/... ./internal/runtime/... ./internal/tools/... ./internal/oak/... ./internal/wire/...`；新增测试：配置引用过的变量不出现在命令的环境里；`grep -rn -i 'debian\|passwordless sudo\|linux workstation' internal --include='*.go'` 无结果。

### Task 3：线程的工作目录

- **文件:** `internal/store`（`kernelModule.Migrations`、`store_session.go`、`testdata/schema/kernel-v2.sql`）、`internal/oak/store/testdata/schema/kernel-v2-oak-v2.sql`、`internal/core`、`internal/api/thread_service.go`、`internal/tools`、`internal/local/jobs.go`、`internal/runtime/approval.go`、`internal/review`
- **存储:** 内核模块第 2 版给 `sessions` 加 `work_dir`（默认空串）。`core.SessionRecord` 与 `api.Thread` 带上它。`ThreadService.CreateThread` 增加工作目录参数，要求是存在的绝对路径；store 一侧新增带工作目录的创建方法，现有的 `CreateSession` 留给不带目录的线程。
- **工具:** `shell` 的默认目录、它的 `dir` 参数，`files`、`send_file`、`skill_inspect` 的相对路径，都从线程的工作目录解析；线程没有工作目录时用 `<storage_dir>/local/home/`。模型从 `shell` 的说明里读到这个目录。子 run 用所属线程的目录。审查读脚本时也按这个目录解析相对路径。
- **后台任务:** 任务记下所属线程，`job` 的列表只列本线程的任务。按编号读取、搜索与停止不变。
- **`files` 的范围:** 写入或编辑的路径在线程工作目录与 `<storage_dir>/local/` 之外时等 owner 决定，`approval.allow` 里写了 `files` 的除外。读取不受限。
- **验证:** `go test -race ./internal/store/... ./internal/oak/store/... ./internal/api/... ./internal/tools/... ./internal/runtime/... ./internal/wire/...`；新增测试：两个线程在各自的目录里执行 `pwd`；相对路径的读写落在线程目录；一个线程看不到另一个线程的任务；目录外的写入生成审批。重新记录 `model_input.golden`。

### Task 4：推送与开 PR 的审批，审查按真机改写

- **文件:** `internal/review/{shell,subq}.go` 与标注用例、`internal/runtime/approval.go`
- **确定的规则:** `review` 从解析好的命令里认出两类：`git push`，以及会改动 GitHub 上内容的 `gh` 子命令（`pr`、`issue`、`release`、`repo`、`gist`、`workflow`、`run`、`secret`、`variable` 下写入的那些，和方法不是 GET 的 `gh api`）。带环境变量前缀、`git -C`、用 `&&` 或管道连起来的写法都要认得。`shell` 调用里出现这两类时等 owner 批准，理由是"这条命令会推送代码或改动 GitHub 上的内容"。次序：`approval.block`、`approval.require`、这条规则、审查。`approval.allow` 里写了 `shell` 时不问。
- **边界:** 命令执行的脚本里再去推送，这条规则认不出，靠审查。审查没开时没有第二道。这一点写进 `INVARIANTS.md`。
- **审查的问题:** "the agent's own computer" 的说法改为 owner 的电脑和线程的工作目录，`review.Call` 带上工作目录。增加一问：命令是否删除、覆盖或改动工作目录以外的文件，或者改动系统设置与全局安装的软件；答是则转审批。标注用例同步。
- **验证:** `go test -race ./internal/review/... ./internal/runtime/... ./internal/wire/...`；新增测试：上述各种写法的 `git push` 与 `gh pr create` 生成审批，`git status`、`gh pr view` 不生成；没配审查服务时规则照样生效。

### Task 5：编码线程与工作树

- **文件:** 新建 `internal/oak/coding`；`internal/oak/store`（`Schema.Migrations`、`testdata/schema/kernel-v2-oak-v3.sql`）；`internal/oak/domain`；`internal/oak/api`（`CodingService`，并入 `Services`）；`internal/oak/agent`；`internal/wire`；`internal/cli`（`run --repo`）
- **表:** 产品模块第 3 版建 `coding_threads`：线程、仓库路径、分支、起点提交、方式（`worktree` 或 `checkout`）、建立时间。线程删除时经现有的清理回调删行。
- **开线程:** `CodingService.OpenThread` 核对路径是 git 仓库并取它的顶层目录，记下当时的 HEAD 作为起点。`worktree` 方式执行 `git worktree add`，分支名 `oak/<线程 ID 前 8 位>`，目录在 `<storage_dir>/worktrees/<仓库名>-<路径哈希>/<线程 ID 前 8 位>`；`checkout` 方式的工作目录就是仓库的顶层目录。随后用这个目录建线程并写 `coding_threads`。中途失败时撤掉已建的工作树。
- **改动:** `Changes` 列出相对起点的改动：已提交的、未提交的和未跟踪的文件，带状态与增删行数。`FileDiff` 给出一个文件在起点的内容与磁盘上的内容；二进制文件和超过 1 MiB 的文件只给标记。
- **删线程:** `CodingService.DeleteThread` 先走内核的线程删除，再执行 `git worktree remove --force`，分支不动。第二步失败时报错并给出留下的目录。
- **给 agent 的信息:** 编码线程的 run 多一段上下文：仓库路径、分支、起点提交、方式。指令补上这类线程的做法：改动提交在这个分支上；推送和开 PR 直接执行 `git push`、`gh pr create`，会等 owner 批准；`worktree` 方式下不动原仓库检出的分支。
- **命令:** `acorn run --repo <路径> [--here] "任务"` 开一个编码线程并跑完一次对话，`--here` 用 `checkout` 方式。
- **验证:** `go test -race ./internal/oak/coding/... ./internal/oak/store/... ./internal/oak/api/... ./internal/wire/... ./internal/cli/...`；测试用临时目录里的真实 git 仓库：工作树建在新分支上；run 里的命令在工作树里执行；`Changes` 同时列出三类改动；删线程后目录消失而分支仍在；`checkout` 方式不新建目录。基准测试加一个编码线程的 run。

### Task 6：被重启打断的 run 接着做

- **文件:** `internal/api/run_service.go`、`internal/store`、`internal/wire/container.go`、`internal/local/jobs.go`
- **做什么:** `RunService` 新增启动时调用一次的续跑。它找这样的线程：最新的 run 因 `core.AbandonedRunError` 或 `core.ErrShuttingDown` 失败，这个 run 是 owner 的消息起的或是上一次续跑起的，线程里没有排队的消息。每个这样的线程起一个新的 run，带一个专用的唤醒原因。输入告诉 agent 上一次 run 在程序退出时停下，先查清留下的半截工作再继续。线程最近的两个 run 已经是续跑、又这样失败，就不再起。子 run 随父 run，不单独续跑。`Container.ContinueRuns` 的定时清扫不做这一步。
- **调度起的 run:** 不在这一步里。目标的 run 仍由唤醒调度重起，例程等下一次触发。
- **后台任务:** `Host` 关闭时停掉在跑的任务，记为"程序退出时停止"；续跑的 run 能从任务记录里读到。
- **验证:** `go test -race ./internal/api/... ./internal/store/... ./internal/wire/... ./internal/oak/wake/...`；新增端到端测试：run 卡在一个工具调用上时关闭容器，在同一个目录上重开并调用续跑，线程里出现一个新的 run 并跑完；等审批的 run 重开后仍能批准并恢复；连续第三次不续跑；目标的 run 被打断后只由唤醒调度重起一次。`INVARIANTS.md` 加一条。

### Task 7：Oak 的入口

- **文件:** `go.mod`（MyGo 与它的 tool）；新建 `cmd/oak/{main.go,mygo.json}`；新建 `internal/oak/ui`；`internal/local`（登录 shell 的环境）；`internal/wire/container.go`（选项）；`tests/architecture`；`Makefile`；`.gitignore`
- **启动顺序:** 取单实例锁；运行一次 owner 的登录 shell 取环境变量（带超时）并写进进程环境；读 `~/.acorn/acorn.yaml`（`-c` 可指定别的）；加载终端的原生库；建容器；续跑（Task 6）；启动唤醒调度、记忆与新闻的后台处理和续跑的定时清扫，做法照 `main` 分支的 `internal/cli/serve.go`；开窗口。任何一步失败都用系统对话框报出原文，然后以非零状态退出。
- **退出:** 停掉后台工作，调用 `Container.Close()`，它在 10 秒内让各 run 记下结束。
- **通知:** `wire.NewContainer` 接收选项，其中有通知的出口。`internal/oak/ui` 用 `mygo.NewNotification` 实现它。有了出口，`notify_owner` 与审批的提醒按现有的通知策略发出。
- **`mygo.json`:** 名字 `Oak`，标识符 `com.ycvk.oak`，`macos.minimumSystemVersion` 为 `13.0`。图标用 MyGo 的默认图标。
- **本 Task 的界面:** 一个窗口，侧栏列出线程的标题，右边留空。用来走通入口、服务与测试。
- **守卫:** 只有 `internal/oak/ui` 与 `cmd/oak` 导入 MyGo；`internal/oak/ui` 不导入 `runtime`、两个 store 与 `wire`；`layerRank` 记上 `local`、`coding`、`ui`。
- **Makefile:** `make oak-dev`（`go tool mygo dev cmd/oak`）、`make oak-build`（`go tool mygo build -skip-dmg cmd/oak`）；`make lint` 加上 `go tool mygo vet`，检查的范围要包含 `internal/oak/ui`。`.gitignore` 加上 MyGo 的构建目录。
- **验证:** `go test -race ./internal/oak/ui/... ./internal/local/... ./internal/wire/... && make test-architecture && make lint`；第一个 `ui.NewTester` 测试：窗口里有已有线程的标题。`make oak-build` 产出 `Oak.app`，打开后看到线程列表，退出后进程结束、没有残留的锁文件。

### Task 8：界面的状态

- **文件:** `internal/oak/ui`（无视图的部分）
- **对话的归并:** 纯函数。一个从 `ThreadService.ListMessages` 的结果得到一行行内容，一个把一条 `RunEvent` 并进去。要认的事件：`run.started`、`assistant.delta`、`tool.call.*`、计划更新、子 run 更新、`run.input`、`tool_approval.*`、`operator_question.*`、`elicitation.*`、`run.interrupted`、`run.resume_requested`、`run.completed`、`run.failed`，以及产品的视图事件（归成一行说明）。遇到不认识的事件类型返回错误，界面把它显示在这个线程里。
- **线程的状态:** 每个线程一组信号：内容行、run 的状态、等 owner 的事项、排队的消息、草稿。线程有 run 在跑时，一个 goroutine 用 `EventService.Follow` 从上次的序号读事件，经窗口的 `Post` 回主线程并入；run 结束时按 `NextRunID` 接着跟下一个，并用 `ListMessages` 的结果校正一次。
- **列表的状态:** 定时读 `ThreadService.ListThreads`、`PendingActionService.List` 与 `CodingService` 的线程信息，得出每个线程的仓库与状态：在跑、等你、失败、空闲。
- **验证:** `go test -race ./internal/oak/ui/...`；单元测试用脚本化 run 录下的事件序列，覆盖流式回复、工具步骤、审批、插话、子 run、失败与重启续跑；另有一个测试列出两层投影的全部事件类型，逐个交给归并函数，新增类型而没处理时失败。

### Task 9：线程列表与新建线程

- **文件:** `internal/oak/ui`、`cmd/oak`、`internal/wire`（界面的端到端测试）
- **侧栏:** 线程按仓库分组，没有仓库的归在"其他"下。每行是标题和状态标记，点选后右边显示这个线程。
- **新建:** 一个表单：用 `mygo.Dialog.Open`（`Directory`）选目录，选方式（新建工作树，或在当前检出里），写第一条消息。提交后调用 `CodingService.OpenThread` 再发消息。目录不是 git 仓库这类错误显示在表单里。
- **删除:** 右键菜单里删除，先用 `mygo.Dialog.Message` 确认；`worktree` 方式的线程写明未提交的改动会随工作树删除。
- **通知:** 点击通知把窗口带到前面并选中对应的线程。
- **菜单:** 标准的应用菜单与编辑菜单，复制粘贴的快捷键在输入框里可用。
- **验证:** `go test -race ./internal/oak/ui/... ./internal/wire/...`；端到端测试用 `ui.NewTester`、临时 git 仓库和脚本化模型：新建线程后列表里出现它并归在仓库名下；选中；删除后列表与工作树都没有它。选目录的对话框由一个可替换的函数提供，测试直接给路径。

### Task 10：对话

- **文件:** `internal/oak/ui`、`internal/wire`（端到端测试）
- **内容:** `ui.List` 带 `FollowEnd`。各行的画法：
  - owner 的消息与 agent 的回复。回复在 run 进行中用 `markdown.Stream`，结束后用 `markdown.View`；链接在浏览器里打开。
  - 工具步骤：一步一行，写工具名、摘要与结果，连续的步骤收成一组。
  - 计划是一张勾选清单；子 run 一行，写标题与状态。
  - 等 owner 的卡片三种。工具审批：工具名、命令或参数、理由、命中的规则、可展开的详情，批准与拒绝两个按钮。agent 的提问：选项或自由回答。MCP 的 elicitation：schema 是一层的字符串、数字、布尔与枚举时画成表单，别的形状显示 schema 原文，只能拒绝。
  - run 的状态行：在跑、等你、失败（带错误原文）、因退出而停止并已续跑。
- **输入:** 多行输入框，回车发送，Shift 加回车换行。有 run 在跑时发出的消息是插话，先显示为排队，被 run 取走后归入对话。停止按钮调用 `RunService.InterruptRun`。每次发送带一个新的 `clientID`。
- **验证:** `go test -race ./internal/oak/ui/... ./internal/wire/...`；端到端测试：发消息后流式回复出现；工具步骤出现；审批卡片出现，点批准后 run 继续并结束；run 进行中插话；停止。每个测试结束时 `tt.Untracked()` 为空。

### Task 11：差异与终端两个标签页

- **文件:** `internal/oak/ui`、`cmd/oak`、`internal/wire`（差异页的端到端测试）
- **布局:** 编码线程的右侧是一个带两个标签的面板；没有仓库的线程只有对话。
- **差异:** 左边是 `CodingService.Changes` 的文件列表，带状态与增删行数；选中一个文件，用 `editor.DiffView` 只读地显示 `FileDiff` 的两份内容，并排与合并两种布局可切换。工具调用成功、run 结束、切到这个标签时刷新，另有一个刷新按钮。二进制与过大的文件显示一行说明。
- **终端:** 第一次切到这个标签时用 `terminal.New` 在线程的工作目录里开 owner 的登录 shell，每个线程一个，Oak 开着时一直保留；删线程和退出时关闭。shell 退出后标签里显示已退出和一个重开的按钮。
- **验证:** `go test -race ./internal/oak/ui/... ./internal/wire/...`；差异页的端到端测试：在工作树里改一个文件、加一个文件，刷新后两者都在列表里，选中后两份内容在视图里。终端页不写自动化测试（`go test` 下这个插件要联网下载原生库），在 `make oak-dev` 里手工确认：目录是工作树，能执行 `git status`。

### Task 12：文档

- **`AGENTS.md`:** 项目一段写 `cmd/oak` 与 `make oak-dev`；架构边界里工作机那一条换成本机执行与线程工作目录，加上界面的包只依赖两组服务、MyGo 只在两处；安全边界加上推送的审批、`files` 的范围与命令环境里没有模型密钥；改表结构的说明里快照文件名跟上新的版本号；配置一段去掉工作机。
- **`docs/architecture/INVARIANTS.md`:** 通读提到工作机的条目，按本机执行改写；补上线程工作目录、推送的审批及其边界、重启续跑、命令环境四条和守住它们的测试。
- **`docs/adr/0021-oak-desktop-and-acorn-kernel.md`:** 分期 S3 的验收补一句续跑的做法；「agent 直接在这台 Mac 上动手」补上三处把关的调整；写明数据与配置在 S4 之前留在 `~/.acorn`。
- **`README.md`:** 提到工作机的两处。
- **验证:** `make test-architecture`

### Task 13：全量验证与验收

- `make format-check && make lint && go test -race ./... && make test-architecture`
- `go mod tidy && git diff --exit-code go.mod go.sum`
- `make oak-build`
- **自动的验收（`internal/wire` 的端到端测试，脚本化模型）:** 临时仓库带一个本地的裸仓库作远端。开编码线程；agent 在工作树里改文件、提交、执行 `git push`；审批出现；批准后推送到达裸仓库。run 进行中关闭容器再重开，线程里的新 run 把事情做完。
- **手工的验收（真模型，花钱，先得到 owner 同意）:** 在一个真实的仓库里用 Oak 开线程，让 agent 完成一处小改动并开 PR；看到流式回复、工具步骤、差异页里的改动、终端页；推送与 `gh pr create` 各出现一张审批卡片；批准后 PR 开出。run 进行中退出 Oak 再打开，线程接着做完。
- 确认 `internal/` 下除 `internal/oak/ui` 以外没有对 MyGo 的导入，仓库里没有 `internal/workstation`。

## 执行

- **路线:** inline。各 Task 前后有依赖，不拆给并行的子代理。
- **提交:** 每个 Task 验证通过后一次提交，都在 `feat/oak` 上；不推送，不合并。
- **真模型:** 开发与自动验收都用脚本化模型。真模型的 run 只在 Task 13 的手工验收里做，先问 owner。
- **S4:** 在本期落地后另写计划。它从这里接手：`internal/oak/` 与 `cmd/oak` 整个搬到 `ycvk/oak`；内核的包移出 `internal/` 并给出对外的装配入口；数据目录与配置按桌面程序的习惯安置；`cmd/acorn` 的去留。
