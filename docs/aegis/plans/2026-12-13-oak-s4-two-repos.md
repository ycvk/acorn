# Oak S4：拆成两个仓库

**Goal:** 把现在的一个仓库拆成两个。`ycvk/acorn` 只留内核：一个没有可执行程序的 Go 模块，包都在仓库根下，别的模块可以导入。新建的 `ycvk/oak` 放产品：个人代理、编码线程、界面、组合根和命令行，它以模块依赖使用 Acorn。两个仓库各自通过全量门禁。Oak 的配置与数据搬到 macOS 桌面程序惯用的位置。

**Architecture:** 分三段。第一段（Task 1–4）还在 Acorn 仓库的 `feat/oak` 上，把拆分准备成一次纯粹的搬动：配置按归属分开，装配内核的代码从 `internal/wire` 提成根包 `acorn`，内核的包移出 `internal/`，内核有自己的端到端测试。第二段（Task 5–7）建 Oak 的本地仓库并搬入产品，Acorn 删去搬走的部分，Oak 换到新的数据位置。第三段（Task 8–9）上线：推送、建远端仓库、两边的 CI 与验收，其中推送和建远端仓库由 owner 动手。每个 Task 结束时，当时存在的每个仓库全量测试都是绿的。

**Tech Stack:** Go 1.27.3、Eino ADK、SQLite（modernc.org/sqlite）；MyGo v1.0.0-beta.12 只在 Oak 仓库。本期不新增依赖，Acorn 的 `go.mod` 去掉 MyGo 和只有产品用到的模块。

**Baseline / Authority Refs:**
- `docs/adr/0021-oak-desktop-and-acorn-kernel.md`（§Oak 是产品，Acorn 是内核、§内核与产品的边界、分期 S4 行）
- `docs/architecture/INVARIANTS.md`
- `docs/aegis/plans/2026-12-12-oak-s2-layering.md`、`docs/aegis/plans/2026-12-12-oak-s3-first-version.md`（两期留给本期的事）
- 代码：`internal/wire/kernel.go`、`internal/wire/container.go`、`internal/config`、`tests/architecture`

**Owner 决策（2026-12-12，见 ADR 0021）:**
- 新建 `ycvk/oak`，产品与界面搬过去。
- 内核的包移出 `internal/`。Acorn 没有自己的可执行程序。
- 验收：Oak 以模块依赖使用 Acorn，两个仓库各自通过全量门禁。

**本计划定下的做法（请 owner 过目）:**
1. **内核的十五个包全部搬到仓库根下。** Go 不让别的模块导入 `internal/` 下的包，而这十五个包产品都直接导入（`mcp` 与 `review` 只有组合根用）。搬完以后是 `github.com/ycvk/acorn/core`、`runtime`、`api`、`store` 这样的路径，包名不变。
2. **内核的装配入口是根包 `acorn`。** `internal/wire` 里有四个文件只装配内核，约 460 行。它们提成根包，导入路径就是 `github.com/ycvk/acorn`。用法分两步，和现在一样：`acorn.Open` 建出各个 run 共用的部分（技能库、本机执行、网页抓取、run 的调度），产品拿这些部分建好自己的东西，再调用 `Start` 把工具、run 的扩展和几个钩子交进来，换回内核的服务。数据库仍由产品打开后交给内核，因为产品要在打开时登记自己的表、清理函数和旧库的升级。启动时把上一个进程没跑完的 run 记为失败、关闭时停掉 run，这两件事收进入口。设置、线程摘要的写法、删除线程时的遗忘这三个钩子，内核没有自己的实现，调用方必须给。
3. **配置文件还是一个，Go 结构分两半。** 内核只认 `providers`、`runtime`、`web_access`、`mcp`、`files`、`review` 六节；`memory`、`watch`、`backup` 三节归产品。产品的配置结构内嵌内核的，文件只严格解析一次，写错的字段照旧报出名字和行号。密钥引用的环境变量名单由两边合并，命令的环境里照旧没有它们。数据目录在内核里没有默认值，由产品给。网页抓取对 RSSHub 地址的放行原来读 `watch` 一节，改成产品打开内核时给的一个选项。
4. **内核仓库有自己的端到端测试。** 现在 45 个端到端测试文件都在 `internal/wire`，都要整个产品才能跑；拆开以后它们跟着产品走，内核仓库只剩单元测试。所以把只涉及内核行为的场景改写到根包的测试里：回复与工具步骤、审批与重启后续跑、推送等审批、被打断的 run 接着做、停止、插话、子 run、线程的工作目录与文件、计划、技能包的工具。脚本模型、临时配置、临时仓库这些辅助放进公开的包 `acorntest`，Oak 的测试也导入它。一个场景只在一个仓库里测。
5. **Oak 仓库的布局与历史。** 模块路径 `github.com/ycvk/oak`。`internal/oak/<包>` 去掉一层成为 `internal/<包>`；`internal/wire`、`internal/cli`、`cmd/oak` 原样过去。Oak 仓库从一次初始提交开始，提交说明写明出自 Acorn 的哪一次提交，此前的历史留在 Acorn 仓库。本地目录是 `~/GolandProjects/oak`。
6. **命令行跟着产品走，改名 `oakctl`。** `init`、`doctor`、`run`、`settings`、`memory`、`skills`、`persona`、`owner`、`backup`、`restore`、`smoke` 用的都是整个产品，Oak 也还没有它们的界面。`cmd/acorn` 搬成 Oak 仓库的 `cmd/oakctl`，文案里的 `acorn <子命令>` 跟着改。Acorn 仓库不产出可执行文件。
7. **Oak 用伪版本钉住内核的一次提交。** Oak 的 `go.mod` 写内核某次已推送提交的伪版本。本地同时改两边时用不入库的 `go.work`。改内核的顺序是：在 Acorn 改、过门禁、推送，再到 Oak 升级依赖。给内核打 tag 由 owner 定，本期不要求。
8. **配置与数据搬到 `~/Library/Application Support/Oak`。** 配置是这个目录下的 `config.yaml`，数据在同一个目录里；MyGo 已经把窗口状态存在这里。Oak 与 `oakctl` 只读这个位置。owner 的 Mac 上还没有 Oak 的数据库，所以不写迁移程序；主机上的数据由 owner 拷进新目录，结构升级走现有的迁移链，步骤写进 Oak 的 README。数据库与锁文件的名字不改。
9. **文档各归其位。** 不变量按守住它的测试所在的仓库分：测试都在内核包里的留在 Acorn，测试在产品与组合根里的去 Oak，两边都有的按行为拆成两条。ADR 留在 Acorn，记到 0021 为止；Oak 的新 ADR 放在 Oak 仓库并接着编号，0020 留给邮箱接入，新的从 0022 起。两个仓库各有自己的 README 与协作约定。
10. **推送、建远端仓库、合并都等 owner。** 执行到 Task 5 之前和 Task 8 各停一次：前一次因为要在 Acorn 的检出之外新建目录，后一次因为要推送和建 GitHub 仓库。

**Compatibility Boundary:**
- 保持不变：
  - 各服务方法的行为与返回值，run 事件的投影。
  - 表结构、两个模块的结构版本（内核 2、产品 3）、迁移链与已记录的结构快照。
  - 设置的键与默认值；工具名与参数；发给模型的内容，`model_input.golden` 逐字节不变。
  - 配置文件的各节与字段；Oak 窗口的行为；数据库与锁文件的名字。
- 硬切换（无兼容层）：
  - 导入路径：内核 `github.com/ycvk/acorn/internal/<包>` 变为 `github.com/ycvk/acorn/<包>`，产品变为 `github.com/ycvk/oak/internal/<包>`。
  - `internal/wire` 里装配内核的函数由根包 `acorn` 取代。
  - `config.Config` 去掉 `Memory`、`Watch`、`Backup`；`runtime.storage_dir` 在内核里没有默认值；找不到配置文件的报错里不提任何命令。
  - `acorn` 命令改为 `oakctl`。
  - 默认的配置与数据位置；`~/.acorn` 不被读取。
  - 记录用的环境变量在 Oak 仓库叫 `OAK_RECORD_SCHEMA`、`OAK_RECORD_UI_EVENTS`；内核仓库的 `ACORN_RECORD_SCHEMA` 不变。
- 本期不做：
  - 队长与组员、议题；个人代理的界面。
  - 签名、公证、磁盘映像与自动更新；Windows 与 Linux。
  - 内核文字里的 Acorn 字样（模型看到的 `Acorn quit` 等）和 `acorn.db`、`acorn-package.yaml` 这些文件名。
  - 内核的 v1 与接口稳定的承诺。
  - `feat/mail-subscriptions` 分支的移植。
  - 把已有的 ADR 搬去 Oak。

**TDD Route:**
- Mode: off
- Decision: skipped
- Strict authority: not applicable
- Test posture: 搬动不改行为，靠现有测试守住；新写的只有根包的端到端测试、配置分两半的测试和新位置的测试。
- Reason: 用户 TDD 模式为 off。
- Verification: 每个 Task 末尾的命令；全量门禁与验收见 Task 9。

**Verification（全量）:**
- Acorn：`make format-check && make lint && go test -race ./... && make test-architecture`；`go mod tidy` 之后 `git diff --exit-code go.mod go.sum`；`go list ./...` 里没有 `cmd/` 与 `internal/`，`go.mod` 里没有 MyGo。
- Oak：`make format-check && make lint && go test -race ./... && make test-architecture`；`GOWORK=off go build ./...`；`make oak-build` 产出 `Oak.app`。
- Oak 的 `internal/wire/testdata/model_input.golden` 与搬动前 Acorn 里的那一份逐字节相同。
- 已记录的每个旧结构升级后与新建库逐条相同：内核的在 Acorn，冻结的迁移链与产品的在 Oak。

---

## Plan Basis

- **Requirement Ready Check:** ready。依据是 ADR 0021 的 S4 行。验收：Oak 以模块依赖使用 Acorn，两个仓库各自通过全量门禁。
- **Change Necessity:** code-change。Go 的 `internal/` 规则让另一个模块导入不了现在的内核包；组合根把两边装配在同一个包里；配置结构里有产品的三节。
- **现状（S3 与窗口修复之后，`a834d469`）:**
  - 内核 15 个包、312 个 Go 文件，都在 `internal/` 下。产品在 `internal/oak/` 下 15 个包、246 个文件。`internal/wire` 57 个文件，其中测试 45 个、7,718 行。`internal/cli` 18 个文件。
  - 内核的包不导入产品，测试文件也算，由 `TestKernelDoesNotImportProduct` 守住。
  - `internal/wire` 的 12 个非测试文件里，`kernel.go`、`local.go`、`review.go`、`memory_barrier.go` 只导入内核。建网页抓取的 `buildWebFetcher` 在 `watch.go` 里，读了 `cfg.Watch.RSSHubBaseURL`。
  - 产品经 `kernelHooks` 把东西交给内核：线程与来源的 store、设置、run 的扩展、工具的注册与名单、审批详情、线程摘要、删线程时的遗忘、run 之后的动作、事件的投影。`kernel.start` 无条件调用其中的 `RegisterTools` 与 `AfterRun`。
  - 产品的 store 打开内核的 store，并在打开时给出扩展和旧库的升级函数。内核的 store 只被 `internal/oak/store` 与 `internal/wire` 导入。
  - `config.Config` 有九节，`Memory`、`Watch`、`Backup` 只有产品读。默认数据目录是 `~/.acorn`。找不到配置文件的报错里写着 `acorn init`。
  - 45 个端到端测试文件都经 `NewContainer` 建出整个产品；脚本模型 `fakeOpenAI` 等辅助只在 `internal/wire` 的测试里。
  - 指向内核包的导入语句 660 行，指向产品、组合根与命令行的 380 行。
  - `INVARIANTS.md` 有 102 条，测试引用 363 行：内核包 138、产品包 154、`internal/wire` 63、`internal/cli` 3、`tests/` 5。
  - 只有产品用到的直接依赖：MyGo、`goldmark`、`cascadia`、`golang.org/x/term`。
  - `feat/oak` 没有推送过，远端只有 `main`；最新的 tag 是 `v0.19.0-rc.19`。CI 在 Ubuntu 上跑格式、lint 与竞争检测。
  - MyGo 把 Oak 的窗口状态存在 `~/Library/Application Support/Oak`。
- **Existence Check:**
  - 根包 `acorn`：由 `internal/wire` 的四个文件改成。另一个模块要装配内核，得有一个公开的入口。
  - `acorntest`：new，由 `internal/wire` 的测试辅助改成。两个仓库的端到端测试都要脚本模型。
  - 产品的配置包：new。`memory`、`watch`、`backup` 三节要有归属。
  - `cmd/oakctl`：由 `cmd/acorn` 改名。
  - Oak 仓库：new。
  - 不新增表、设置与依赖。
- **Ripple Signal Triage:**
  - 导入路径的改写波及几乎每个文件，由编译和全量测试守住。
  - `.golangci.yml` 里按路径写的两条例外（`internal/mcp/transport.go`、`internal/store/store_schema.go`）和 `Makefile` 里 `mygo vet` 的路径要跟着改。
  - 不变量的测试引用都要改路径，由 `TestInvariantsAnnotatedWithTests` 守住。
  - 守卫按路径最后一段分层，包移到根下后规则不变。"内核不导入产品"在 Acorn 仓库落成"`go.mod` 不依赖 Oak 与 MyGo"。
  - Oak 的结构快照文件名带内核的版本号（`kernel-v2-oak-v3.sql`）。内核以后加迁移，Oak 升级依赖时要重新记录。
  - `oakctl` 与 Oak 同时开着是现有的用法，靠进程登记与锁，本期不动。
  - 根包导入 `internal/` 的状态只存在于 Task 2 与 Task 3 之间。
- **Complexity Budget:** 新增 2 个公开包（根包、`acorntest`）、1 个产品包（配置）和 1 个仓库；`internal/wire` 少 4 个文件。没有新的抽象层：根包是现有的装配代码换了位置并导出。
- **Plan Pressure Test:** 前四个 Task 不动仓库的边界；做完以后，搬走产品只剩复制、改导入路径和删除。遇到下面的情况停下来报告，不加兜底：为了让产品能用，内核的某个包要导出一大批原本没打算公开的东西；根包的测试离了产品写不出某个场景；`acorntest` 要导入产品的类型；Oak 在 `GOWORK=off` 下解析不到内核的提交。

## 划分

| 现在的位置 | 拆分以后 |
|---|---|
| `internal/{api,config,core,cron,history,local,mcp,redact,review,runtime,skills,store,textedit,tools,webaccess}` | Acorn 的 `<包>/` |
| `internal/wire/{kernel,local,review,memory_barrier}.go` 与 `buildWebFetcher` | Acorn 的根包 `acorn` |
| `internal/wire` 测试里的脚本模型、临时配置、临时仓库 | Acorn 的 `acorntest/` |
| `internal/wire` 里只涉及内核行为的端到端场景 | Acorn 根包的测试 |
| `internal/oak/<包>`（agent、api、coding、domain、knowledge、memory、news、notify、presence、settings、store、ui、views、wake、watch 和新的 config） | Oak 的 `internal/<包>` |
| `internal/wire` 的其余部分、`internal/cli` | Oak 的 `internal/wire`、`internal/cli` |
| `cmd/oak`、`cmd/acorn` | Oak 的 `cmd/oak`、`cmd/oakctl` |
| `tests/architecture` | 内核的守卫留在 Acorn，产品的去 Oak |
| `docs/adr`、`docs/aegis/plans` | 留在 Acorn |
| `docs/architecture/INVARIANTS.md` | 按测试所在的仓库分成两份 |

## Tasks

### Task 1：配置分成两半

- **Files:** `internal/config/`（`config.go`、`config_defaults.go`、`config_load.go`、`config_validate.go`，删去 `config_memory.go`、`config_watch.go`）；新的 `internal/oak/config/`；`internal/wire/{container,agent,memory,watch,backup,news}.go`；`internal/cli/`；`cmd/oak/main.go`；各自的测试。
- **Change:**
  - 内核的 `Config` 留下 `Providers`、`Runtime`、`WebAccess`、`MCP`、`Files`、`Review`。加载拆成可以给产品复用的几步：读文件并严格解析进调用方给的结构、展开密钥引用的环境变量并记下名单、解析目录、校验。
  - 产品的配置结构内嵌内核的 `Config`，加上 `Memory`、`Watch`、`Backup`，有自己的默认值、环境变量展开与校验。密钥变量的名单两边合并后放回内核的 `SecretEnv`。
  - `runtime.storage_dir` 的默认值从内核移到产品，值暂时还是 `~/.acorn`，Task 7 再改。
  - 内核找不到配置文件时只报路径；`init` 的提示由命令行加上。
  - `buildWebFetcher` 的 RSSHub 放行改为参数。
- **Compatibility:** 配置文件的写法不变。
- **Verify:**
  - `go test ./internal/config/ ./internal/oak/config/ ./internal/wire/ ./internal/cli/`
  - 新测试：`memory` 一节里拼错的字段加载失败，并报出字段名与行号；内核的加载遇到产品的节同样失败。
  - 命令的环境里没有配置引用过的变量，这条现有测试要覆盖到 `memory` 与 `watch` 里的密钥。
  - `git diff --exit-code internal/wire/testdata/model_input.golden`

### Task 2：根包 `acorn`，内核的装配入口

- **Files:** 仓库根下新的 `acorn.go` 等文件，内容来自 `internal/wire/{kernel,local,review,memory_barrier}.go` 和 `watch.go` 里的 `buildWebFetcher`；`internal/wire/{container,agent}.go` 改为调用它；这四个文件删除。
- **Change:** 导出的面如下，字段与现在的 `kernelHooks` 一一对应。

  ```go
  package acorn

  // Open builds what the kernel's runs share, on a store the caller opened.
  // It fails the runs the last process left running.
  func Open(ctx context.Context, cfg *config.Config, db *store.Store, opts Options) (*Kernel, error)

  // Start registers the kernel's tools and the caller's, builds the runtime
  // and the services. Sessions, Sources, Settings, Summarize and Forgetter
  // are required.
  func (k *Kernel) Start(hooks Hooks) error

  func (k *Kernel) Services() api.Services
  func (k *Kernel) ContinueRuns(ctx context.Context) error
  // Close stops the runs, then closes the runner factory and the host. The
  // caller closes the store.
  func (k *Kernel) Close() error
  ```

  产品建自己的部分时要用的东西各有一个读取方法：本机执行、技能库、工具调用的上下文、网页抓取与它的 URL policy、遗忘的屏障、触发器、技能包的状态。`Hooks` 里 `RegisterTools`、`AfterRun`、`Extension`、`Events` 可以不给，内核分别按没有额外的工具、run 之后不做事、没有扩展、只投影内核的事件处理；必须给的五项缺了就在 `Start` 报错并指出字段。
- **Compatibility:** `wire.NewContainer` 与 `Container` 的方法不变。
- **Verify:**
  - `go build ./... && go test ./internal/wire/ ./internal/cli/`
  - `git diff --exit-code internal/wire/testdata/model_input.golden`
  - `grep -rn 'func openKernel\|kernelHooks' internal/` 没有输出。

### Task 3：内核的包移出 `internal/`

- **Files:** 十五个包的目录；全部导入它们的文件；`tests/architecture/`；`.golangci.yml`；`Makefile`；`docs/architecture/INVARIANTS.md`；协作约定（`AGENTS.md`）里写到路径的地方。
- **Change:** `git mv internal/<包> <包>`，改写导入路径。守卫里"内核"的定义改为 `internal/` 以外的包，"内核不导入产品"仍然覆盖测试文件。`.golangci.yml` 的两条路径例外与不变量里指向内核测试的引用改成新路径。
- **Compatibility:** 只改路径，不改任何行为。
- **Verify:**
  - `make format-check && make lint && go test ./... && make test-architecture`
  - `go list ./... | grep '/internal/' | grep -v '/internal/oak\|/internal/wire\|/internal/cli'` 没有输出。
  - `git diff --exit-code internal/wire/testdata/model_input.golden`

### Task 4：`acorntest` 与内核的端到端测试

- **Files:** 新的 `acorntest/`；根包的 `*_e2e_test.go`；`internal/wire` 的测试改为导入 `acorntest`，搬走的场景从那里删除。
- **Change:**
  - `acorntest` 放脚本模型（按请求顺序回放、可以卡住某次请求、记录请求体）、回复的构造函数、写临时配置、建临时 git 仓库、等 run 到某个状态。它只导入内核的包。
  - 根包的测试用 `acorn.Open` 与 `Start` 建内核。三个必须给的钩子用测试里的实现：固定的 run 设置（审批规则由每个测试给）、返回一份合格摘要的函数、遗忘的钩子。
  - 搬过来的场景，逐个从这些文件里挑：`approval_restart_e2e_test.go`、`approval_push_e2e_test.go`、`resume_e2e_test.go`、`run_shutdown_e2e_test.go`、`interjection_e2e_test.go`、`delegation_e2e_test.go`、`thread_work_dir_e2e_test.go`、`thread_files_e2e_test.go`、`plan_e2e_test.go`、`package_tools_e2e_test.go`、`run_catalog_test.go`、`local_test.go`。只经内核的服务就能写出的搬走，用到产品的留下。
  - 遗忘的钩子用内核 store 的 `ExcludeSources` 实现，删除线程的场景因此也能在内核仓库里测。
- **Compatibility:** 不改非测试代码。测试需要而内核没有导出的东西，先停下来报告。
- **Verify:**
  - `go test -race . ./acorntest/`
  - `go list -deps -test . ./acorntest/ | grep 'internal/oak\|internal/wire'` 没有输出。
  - `go test ./internal/wire/`
  - 搬走的每个测试函数名在 `internal/wire` 里搜不到。

### Task 5：建 Oak 的本地仓库并搬入产品

开始前停下来问 owner：要在 `~/GolandProjects/oak` 新建目录。

- **Files（Oak 仓库，全部新建）:**
  - `internal/<包>`，来自 `internal/oak/<包>`；`internal/wire`、`internal/cli`；`cmd/oak`；`cmd/oakctl`，来自 `cmd/acorn`。
  - `go.mod`（`module github.com/ycvk/oak`，依赖 `github.com/ycvk/acorn`，MyGo 的命令行工具作为 tool）；不入库的 `go.work`，指向 Acorn 的工作树。
  - `Makefile`（`build` 产出 `bin/oakctl`，另有 `doctor`、`oak-dev`、`oak-build`、`test`、`test-architecture`、`lint`、`format`、`format-check`）、`.golangci.yml`、`.editorconfig`、`.gitignore`、`LICENSE`、`.github/workflows/ci.yml`（Ubuntu 上的格式、lint 与竞争检测）。
  - `tests/architecture/`：MyGo 只在 `internal/ui` 与 `cmd/oak`；`internal/ui` 不导入 `internal/wire`、`internal/store` 和内核的 `runtime`、`store`；`internal/store` 只由 `internal/wire` 导入，内核的 `store` 只由 `internal/store` 与 `internal/wire` 导入；产品包之间的依赖方向；工具参数的说明标签；不变量的测试引用。
  - `docs/architecture/INVARIANTS.md`：测试引用指向产品、组合根与命令行的条目。`docs/adr/README.md`：说明此前的 ADR 在 Acorn 仓库，新的从 0022 起。`README.md` 与协作约定。
- **Change:**
  - 导入路径：`github.com/ycvk/acorn/internal/oak/<包>` 改为 `github.com/ycvk/oak/internal/<包>`，`internal/wire`、`internal/cli` 同理；内核的包用 Task 3 之后的路径。
  - 命令名与文案里的 `acorn <子命令>` 改为 `oakctl <子命令>`；`internal/cli/acorn.init.yaml` 改名 `config.init.yaml`。
  - 记录用的环境变量改名 `OAK_RECORD_SCHEMA`、`OAK_RECORD_UI_EVENTS`。
  - 初始提交的说明写明出自 Acorn 的哪一次提交。
- **Compatibility:** 只改路径与名字。结构快照、迁移链、`model_input.golden`、界面的录制文件原样带过去。
- **Verify（在 Oak 目录，`go.work` 生效）:**
  - `make format-check && make lint && go test -race ./... && make test-architecture`
  - `make oak-build`
  - `diff internal/wire/testdata/model_input.golden <Acorn 工作树>/internal/wire/testdata/model_input.golden` 没有输出。
  - `grep -rn 'ycvk/acorn/internal' --include='*.go' .` 没有输出。

### Task 6：Acorn 仓库删去搬走的部分

- **Files:** 删除 `internal/`（`oak`、`wire`、`cli`）、`cmd/`、产品的守卫；`Makefile`（去掉 `build`、`doctor`、`oak-dev`、`oak-build`）；`go.mod`、`go.sum`；`docs/architecture/INVARIANTS.md`；`README.md`；协作约定；`.gitignore`。
- **Change:**
  - `go mod tidy` 去掉 MyGo、`goldmark`、`cascadia`、`golang.org/x/term`。
  - 守卫加一条：`go.mod` 不依赖 `github.com/ycvk/oak` 与 MyGo。`TestNoDirectStoreImportOutsideWire` 改为内核的 `store` 只由根包导入；`TestKernelDoesNotImportProduct` 与界面的两条守卫随产品离开。
  - 不变量留下测试都在内核包与根包里的条目；两边都有测试的条目按行为拆开，产品的那一半已经在 Oak。
  - `README.md` 改写成内核模块的说明：它管什么、产品怎样用 `acorn.Open` 与 `Start` 装配它、怎样跑测试。
- **Compatibility:** 内核各包的代码不动。
- **Verify:**
  - `make format-check && make lint && go test -race ./... && make test-architecture`
  - `go mod tidy && git diff --exit-code go.mod go.sum`
  - `go list ./... | grep '/cmd/\|/internal/'` 没有输出；`grep -c mygo go.mod` 是 0。
  - 回到 Oak 目录再跑一遍 `go test ./...`，确认它不靠 Acorn 里已经删掉的东西。

### Task 7：Oak 的配置与数据位置

- **Files（Oak 仓库）:** `internal/config/`（默认值）；`internal/cli/`（`init`、各命令的默认路径、`doctor` 的输出）；`cmd/oak/main.go`；`README.md`；相关测试。
- **Change:**
  - 默认配置路径是 `~/Library/Application Support/Oak/config.yaml`，默认数据目录是 `~/Library/Application Support/Oak`。`oakctl init` 写到这里。
  - README 写明从主机搬数据的步骤：停掉主机上的服务，把数据目录拷进新位置，写好配置，运行 `oakctl doctor`。
- **Compatibility:** `-c` 指定别处的配置、配置里写别的 `storage_dir` 仍然有效。
- **Verify:**
  - `go test ./...`；测试都把 `HOME` 指到临时目录。
  - 新测试：`HOME` 是临时目录时，`oakctl init` 写出 `<HOME>/Library/Application Support/Oak/config.yaml`，Oak 的默认路径指向同一个文件。
  - `grep -rn '\.acorn' --include='*.go' .` 没有输出。

### Task 8：推送与两边的 CI

停下来等 owner 做两件事：推送 Acorn 的 `feat/oak`（或者合并后推送）；在 GitHub 上建 `ycvk/oak`，公开还是私有由 owner 定。

- **Change（Oak 仓库）:** `GOWORK=off go get github.com/ycvk/acorn@<已推送的提交>`，`go.mod` 里是这次提交的伪版本；提交后由 owner 推送。
- **Verify:**
  - `GOWORK=off go build ./... && GOWORK=off go test ./...`
  - `GOWORK=off go list -m github.com/ycvk/acorn` 显示的是那次提交的伪版本。
  - 两个仓库的 CI 都通过。

### Task 9：验收与收尾

- **验收（对应 ADR 的 S4 行）:**
  - Acorn 与 Oak 各自跑「Verification（全量）」里自己的那几条，全部通过。
  - Oak 仓库里 `TestOakCodingThreadPushesAfterApprovalAndContinuesAfterRestart` 通过：编码线程在工作树里改动、提交，推送等审批，重启后接着做。
  - 从 Oak 仓库打包出的 `Oak.app` 用临时配置和脚本模型启动，开一个线程走完一轮。
- **文档:**
  - ADR 0021 的分期表里，S4 行补上落地的做法：根包 `acorn`、`oakctl`、配置与数据的位置。状态是否改为 Accepted 由 owner 定。
  - 两个仓库的协作约定与 README 核对一遍命令和路径。

## 执行

- **路线:** inline。各 Task 前后有依赖，不拆给并行的子代理。
- **提交:** 每个 Task 验证通过后一次提交。Acorn 的在 `feat/oak` 上，Oak 的在它自己的 `main` 上。不推送，不合并。
- **停点:** Task 5 开始前（在检出之外新建目录）；Task 8（推送与建远端仓库）。
- **真模型:** 本期不用。开发、端到端测试与验收都用脚本模型。
- **之后:** 队长与组员另立 ADR，写在 Oak 仓库。
