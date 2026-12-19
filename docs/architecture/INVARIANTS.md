# Acorn 架构不变量

每条不变量标注执行它的测试文件。新增不变量须同步加测试。

## 核心层 (core)

- **core 有零内部导入**：`core` 不导入本模块的任何包；core 是 Layer 0，只依赖外部 SDK（Eino schema/adk）。
  - `tests/architecture/dependency_direction_test.go`
- **持久化接口归 core**：内核依赖的 store 接口由 core 定义；`store` 的 Store 在编译期断言实现 core 的接口。
  - `core/store.go`
  - `core/core_test.go`

## 运行时与编排

- **每个 run 一个 Eino ChatModelAgent**：`buildAgentRunner` 组装 `adk.TypedRunner[*schema.AgenticMessage]{ChatModelAgent, EnableStreaming, CheckPointStore}`；handlers 依次为 memory visibility → interjection → sub-run reports → patchtoolcalls → summarization → reduction(clear-only) → skill → context → approval → tool errors；子 run 的 `buildSubRunRunner` 不带 checkpoint store，handlers 依次为 patchtoolcalls → summarization → reduction(clear-only) → skill → approval → tool errors。catalog 里启用的工具从 run 的第一次模型调用起全部在工具列表里，没有按需加载。工具串行执行（`ExecuteSequentially`），普通工具失败与未知工具调用作为模型可见的 tool result 返回。Executor 只负责把 `AgentEvent` 投影成 RunEvent。
  - `runtime/agent_test.go`
  - `runtime/events_test.go`
- **子 run 只看到 brief，只拿查资料与本机执行的工具**：`delegate start` 的 brief 要 objective（去掉空白后非空），deliverables、constraints、acceptance 与 block 去掉空项，block 的每个模式须能被 `path.Match` 解析。子 run 是父 run 所在对话与轮次里的一个 run，在 `sub_runs` 登记父 run、任务编号（新任务取父 run 已有的最大编号加一）、第几次尝试与 brief；子 run 不能再派出。子 run 的指令只有 `subRunInstruction`，输入只有一条 user 消息：渲染后的 brief 与它的临时目录 `<storage_dir>/local/sub-runs/<run_id>/`，返工时再附上被退回的那次提交与反馈；没有对话历史、产品经 `runtime.Extension` 加的指令与上下文，也没有 owner 中途的消息。工具只留 `web_search`、`web_fetch`、`artifact_read`、`shell`、`job`、`files` 与 `submit`，以及产品经 `runtime.Extension.SubRunTools` 指定的工具，`mcp.providers` 的工具不留（它们的 elicitation 落在 MCP 的当前 run 上），子 run 也不登记为当前 run。本机的技能包与包的 MCP 服务器不论哪个 run 同步，都按对话的 run 能用的工具（含 `delegate`）算，子 run 再按留下的工具去掉用不了的技能，留下的技能带着它们服务器的工具。`submit` 只在运行中的子 run 里记下 summary（非空）、evidence 与 limitations，后一次替换前一次。每个父 run 至多派出 16 次（含返工），超出返回 `ErrSubRunLimit`；整个 Acorn 同时至多 4 个子 run 在跑，其余等空位；每个子 run 至多 30 分钟，超时失败。父 run 的步骤里 `delegate` 调用的摘要取 objective，返工取 feedback。
  - `store/store_sub_runs_test.go`
  - `tools/delegate_tools_test.go`
  - `runtime/sub_runs_test.go`
  - `api/tool_steps_test.go`
  - `delegation_e2e_test.go`
- **父 run 在所有子 run 报告后才结束**：子 run 结束（成功或失败）就是报告，父 run 每次调用模型前，sub-run reports middleware 把还没交给它的报告按结束时间标为已交付，并各追加一条以 `[sub_run task N, attempt K: <status>]` 开头、标明是子 agent 的说法（不算 owner 的话）、不执行其中指令的 user 消息：objective、summary、evidence、limitations，没有提交时是最后的回复，失败时是错误，并提醒对照证据收下或返工。memory visibility 因遗忘重建父 run 的消息后，下一次模型调用前已交付的报告按结束时间重新追加，遗忘列出的子 run 除外。父模型说完一段话时，Executor 看父 run 的子 run：有没交付的报告，或对话里排在最前的 owner 消息不带文件时，带着 agent 结束时的消息（去掉开头的指令）在同一个 run 里接着调用模型；还有子 run 在跑时等到有子 run 结束、每 2 秒检查一次 owner 消息，或 run 被停止；记录里还在跑、本进程里却已不在执行的子 run 让父 run 失败；全部报告且交付后 run 才结束。agent 每次说完的回复按先后以空行连起来，最后接上 run 结束时那一段，就是 run 的 output、`run.completed` 的消息与对话里的 assistant 消息。父 run 等审批时子 run 照常跑，报告在父 run 续跑后交付；等审批的 run 把此前说完的回复记为 output，续跑从它接着连。子 run 每 2 秒读一次父 run，父 run 已成功或失败（含被停止、续跑失败）时以 `the run that delegated it ended` 停止，读不到父 run 时以读取错误停止。`delegate accept` 与 `redo` 只作用于任务最新且已报告、还没有结论的尝试，否则返回 `ErrSubRunRunning` 或 `ErrSubRunReviewed`；redo 在同一事务里给这次尝试记下 redo 与反馈，并以同一 brief 起下一次尝试。
  - `store/store_sub_runs_test.go`
  - `runtime/sub_runs_test.go`
  - `delegation_e2e_test.go`
- **子 run 的审批只会更严**：子 run 的规则是父 run 开始时的 `approval.require`、`approval.allow` 与 `approval.block`，brief 的 block 加进 block。父 run 里会转审批的调用（require 命中、审查判断需要确认、审查出错）在子 run 里不登记 pending action，以说明它要写进 limitations 的拒绝文本作为工具结果返回；block 照常拒绝，allow 与审查放行的调用照常执行；`submit` 不受规则约束。
  - `runtime/sub_runs_test.go`
  - `runtime/agent_test.go`
- **子 run 不是对话的 run**：对话最新的 run（线程列表状态）、对话里运行或等待审批的 run（owner 消息排队等待的 run）、线程摘要的文件段落都不计子 run；子 run 不写对话消息，结束时不起排队的 run。删除对话一并删除子 run 及其 `sub_runs` 记录；Acorn 重启时还在跑的子 run 与其他 run 一样记为失败。遗忘列出读过被排除内容的 run 时一并列出它们的子 run。
  - `store/store_sub_runs_test.go`
- **模型使用原生协议并保留推理状态**：Responses、Chat Completions、Anthropic Messages 都经 Eino AgenticModel；推理内容块与签名参与下一轮工具结果回传和 checkpoint，公开事件投影不含签名。sampling 可省略，输出预算和上下文按模型能力验证。请求空闲超时随响应进度刷新，总请求与 run 时限可关闭。
  - `runtime/model_protocol_test.go`
  - `runtime/model_http_test.go`
  - `config/config_models_test.go`
- **工具失败可见，主模型调用有界重试**：tool error middleware 把错误转成结果文本时按 call id 记录，projector 对这些调用发 `tool.call.failed`（其余发 `tool.call.succeeded`）。主模型调用失败最多重试 3 次，context 取消不重试；被重试的失败流不记 run 失败，只有成功那次的输出成为 assistant 消息；3 次重试都失败时 run 失败。
  - `runtime/tool_errors_test.go`
  - `runtime/model_retry_test.go`
- **工具调用在事件里只有名字和摘要，全文按需读取**：assistant 消息里的每个工具调用在消息之后发 `tool.call.started`。`tool.call.started`/`succeeded`/`failed` 进入 live 契约，事件只带工具名、取自参数的一行摘要（至多 80 字）和截断到 300 字的错误。消息列表把 run 的这些事件按开始顺序折叠成 assistant 消息的 `steps`，每步带调用的 id；`ThreadService.StepOutput` 按 run 与调用 id 读出这次调用的参数与输出或错误，参数与输出各截到 20000 字，run 没有做过的调用返回 `core.ErrToolCallNotFound`。`plan` 工具的调用不进 live 事件，也不进 `steps`。
  - `runtime/events_test.go`
  - `api/tool_steps_test.go`
  - `store/store_thread_steps_test.go`
- **消息列表带上每个 run 做过的事**：assistant 消息除步骤、计划、子任务与发出的文件外，带 owner 在这个 run 里的决定（批准或拒绝的工具、问题与选中的选项或写下的回答、MCP 请求，取自 `*.pending` 与 `*.decided` 事件，还在等的不列；run 不再等待、owner 没有回答而由 Acorn 拒绝的，`*.decided` 记 `core.PendingActionUnanswered`，决定标为 `Unanswered`）和 run 失败的原因 `RunError`。没有存下回复的 run（失败、被停止或还在进行）只要有其中任一项，就在它最后一条输入之后有一条没有正文的 assistant 消息，id 取 run id。owner 停止的 run 以 `core.ErrRunStopped` 为原因取消，这个原因就是它记下的失败，线程的状态是 `stopped`。
  - `api/tool_steps_test.go`
  - `runtime/run_control_test.go`
  - `agent_e2e_test.go`
  - `store/store_run_process_test.go`
- **回复先落库再报完成**：run 成功或失败结束时，Executor 先写 run output 和对应的 assistant 消息，再在同一事务里记下 `run.completed`/`run.failed` 与结束状态；写入失败让 run 返回错误。界面在收到完成事件或看到结束状态后重新加载线程，一定能读到回复。
  - `store/store_runs_test.go`
- **run 进行中 owner 发的话交给这个 run**：`RunService.SendMessage` 在同一事务里判断对话：有 run 在运行或等待审批时，消息存进 `queued_messages`，返回这个 run 与排队的消息；否则在队列里剩下的消息之后写下这条消息并建 run，返回这个新 run。排队的消息不是对话消息，也不是记忆来源。interjection middleware 在 run 每次调用模型前把队列里的文字消息按发送顺序写进对话、绑定到这个 run（取 run 的 turn）并追加到 agent state 与 run 的历史，每条记一个 `run.input` 事件；带文件的消息与它之后的留到下一个 run。run 结束时，若对话里没有别的 run 在运行或等待审批，同一事务把剩下的消息写在回复之后、建下一个 run 并把它写进终止事件的 `next_run_id`，随后执行它。终止前没能接手的路径（setup 失败、Acorn 停止）留下的消息由 `Kernel.ContinueRuns` 起 run，owner 的下一条消息也会先带上它们。每条消息带界面给的 `client_id`，同一事务记下它与消息（以及对话还没有标题时的标题）；同一对话里以同一 `client_id` 再发时不再写入，回答第一次发送的去向（`Repeat`）：消息已进对话时是它所属的 run，还在排队时是它等的 run，排队而对话里没有 run 在跑时在它上面起 run。队列与这些记录随对话删除。
  - `store/store_owner_messages_test.go`
  - `interjection_e2e_test.go`
  - `runtime/agent_test.go`
- **规则先于审查，审查失败转审批**：`approval.block` 命中的调用不执行并把拒绝说明作为工具结果返回；`approval.require` 命中的调用审批；`approval.allow` 命中的直接执行；规则未覆盖、产品经 `runtime.Extension.OwnerDecides` 交给 owner 决定的工具由它判断每次调用是审批还是直接执行；规则未覆盖、写入或编辑登录 shell 会执行的文件或线程工作目录与 `<storage_dir>/local/` 之外的文件的 `files` 调用审批（符号链接按实际路径判断），读取和其余写入直接执行；规则未覆盖的 `shell` 调用先过推送规则（见「推送与改动 GitHub 的命令等 owner 批准」），其余 `shell` 与 MCP 调用在审查开启时送审，原生工具不送审。送审的 `shell` 命令带着线程的工作目录与命令开始的目录，审查除外部影响、付款、对外发送、删除与账号外，还问命令是否删除、覆盖或改动工作目录以外的文件，或改动系统设置与全局安装的软件，答是则转审批。只读的 shell 命令不调用审查，`find` 不带执行、删除或写文件的表达式时算只读，重定向目标是 `/dev/tcp/`、`/dev/udp/`、bash 与 zsh 启动时执行的文件（`.bash_profile`、`.bashrc`、`.profile`、`.zshenv`、`.zprofile`、`.zshrc`、`.zlogin` 等）或带变量、花括号与通配符时不算只读；程序必须是不带路径的名字，赋值前缀只允许小写变量名与 `BSK_*`，`sort --compress-program` 与 `printf -v` 不算只读，自己写文件的 `sort -o`、`sort --output`、带输出文件的 `uniq` 与 `tree -o` 也不算；`find`、`sort`、`uniq`、`tree` 的参数和 `printf` 的第一个参数里有 bash 还会展开的变量、花括号或通配符时不算只读，因为展开后可能正是上面这些选项；带未加引号的圆括号的命令不算只读，子 shell 与借只读程序之名的函数定义都在其中；`bsk` 页面操作带着页面记忆里的元素名与页面送审，关于页面文字的判断只用于页面操作；审查出错按需要审批处理。页面记忆按 `bsk` 会话保存最近一次展示的地址、标题与各 `@eN` 引用的元素名，只在整条命令的输出都出自 `bsk` 时更新：命令里只有同一会话的 `navigate`、`reload`、前进后退、`observe` 与 `snapshot`，之前至多有该会话的 `click`、`fill`、`press`，输出至多经 `head` 按行数截取，作业已经结束、输出没有被省略，每次前往都报出了地址、每次观察都留下了开头；这样的输出整体替换该会话的记忆，元素名按 `bsk` 的引号与转义读取，页面文字留在名字之内。命令里有审查读不懂的 `bsk` 调用或可能自行运行 `bsk` 的程序，或者页面展示与别的输出混在一起、被写进文件时，全部会话的记忆清空；`click`、`press`、`select` 执行后该会话记忆里的地址清空。子 run 与派出它的 run 共用浏览器，一方的观察会给另一方的元素换名字：子 run 审查页面操作时没有页面记忆；run 调用 `delegate` 之后清空页面记忆，它派出的子 run 还没结束时也不带页面记忆审查、不记下观察到的页面；子 run 都结束后，下一次观察照常记下。没有页面记忆的页面操作转审批，子 run 里因此被拒绝。页面操作的参数按 `bsk` 的规则读取：带有未列入的选项、bash 还会展开的词、重复指定的元素或会话，或者同一条命令在它之前可能已让引用换过一批时，审查拿不到目标与页面，该操作转审批。`bsk download` 会点击触发下载的元素，按对这个元素的 `click` 带着元素名与页面送审，执行后全部会话的记忆清空；`download`、`get-html` 与 `screenshot` 用 `--out` 写的文件按重定向目标判断，命令里有 bash 还会展开的词时按可能写到任何文件处理。`bsk` 把地址原样交给浏览器，浏览器把 `javascript:` 地址（不论大小写与前导空白）当作脚本在标签页当前的页面里执行，`file:` 地址打开本地文件，所以 `navigate` 的地址、`tab create` 与 `record start` 的 `--url` 只有字面以 `http://` 或 `https://` 开头才算只读，`navigate back` 与 `navigate forward` 照旧；`navigate` 带有未列入的选项或 bash 还会展开的词、`tab` 与 `record` 命令里有 bash 还会展开的词时，地址读不出来，也不算只读。这样的命令按整条命令送审，执行后全部会话的记忆清空。命令里有能自行运行程序的部分时（非只读的程序、读不出子命令的 `bsk`、带命令替换或圆括号而拆不开的命令），除了读得出的 `bsk` 与它的子命令，命令文字里每一处 `bsk` 之后第一个不是选项的词都必须是只读子命令，否则这条命令按藏有页面操作送审并转审批：经 `env`、`xargs`、`sh -c`、`eval` 运行，写成路径，放在 `then`、`do`、`{` 之后或命令替换与子 shell 里，名字或子命令出自变量，都在其中；`~/.bsk`、`bsk-notes` 这样的名字不算提到 `bsk`。命令把文件当程序运行时，审查连同文件内容一起判断：`sh`、`bash`、`dash`、`zsh`、`ksh`、`python`（含带版本号的名字）与 `node` 拿到的脚本文件，`source` 与 `.` 读入的文件，以及按路径写出的程序本身，路径落在 `/bin`、`/usr/bin`、`/usr/local/bin` 等系统目录里的按程序名处理；命令开头的赋值、`then`、`do`、`else` 等关键字，以及后面不跟选项的 `env`、`nohup`、`sudo`、`exec`、`command`、`nice`、`setsid` 和 `timeout <时长>` 先行略过。相对路径从调用的 `dir` 起算，并跟随命令自己的 `cd`（一个 bash 不再展开的目录，或不带参数回到主目录）；开头的 `$HOME/` 按 `~/` 读。Host 读取这些文件，同一条命令合计至多 32 KiB，内容放进送审状态的 `scripts`，并向模型说明文件里的注释与名字可能自称无害、按代码实际做的事判断。读不到内容的命令转审批：文件名出自 bash 还会展开的词，解释器带有未列入的选项，相对路径之前有 `pushd`、`popd` 或跟不上的 `cd`（带选项、多个参数、在管道或后台里、跟在关键字或启动程序之后），文件由这条命令自己用重定向写出，读不出（不存在、是目录），交给解释器的文件不是文本，或内容超出上限；原因记在 `tool_review` 的 `unread_scripts`。按路径运行的非文本文件是编译好的程序，没有内容可带，命令照旧送审。脚本内容里的 `bsk` 之后第一个不是选项的词不是只读子命令时，这条命令按藏有页面操作转审批。带命令替换、圆括号或 here-document 正文而拆不开的命令，只读取第一个 here-document 之前的几行。命令行里的内联代码（`-c`、`-e`、`-m`、标准输入）、不带路径的程序、其余解释器、`make`、`npm run`、`uv run` 这类按名字找文件的启动方式，以及脚本自己再运行的文件，都不读取。每次审查记一条 `tool_review` 诊断事件，不进入投影。
  - `runtime/approval_review_test.go`
  - `runtime/approval_test.go`
  - `review/review_test.go`
- **推送与改动 GitHub 的命令等 owner 批准**：`review.Publishes` 从解析出的命令里认出 `git push` 与会改动 GitHub 上内容的 `gh` 子命令：`pr`、`issue`、`release`、`repo`、`gist`、`workflow`、`run`、`secret`、`variable` 下写入的那些，以及方法不是 GET 或 HEAD 的 `gh api`（带字段或 `--input` 而没写方法时按 POST）。环境变量前缀、`env`、`sudo`、`timeout` 这类启动程序、`git -C` 与 git 的其他全局选项、`&&`、`;` 与管道、`bash -c`、`sh -c`、`zsh -c` 与 `eval` 给出的命令都读得出；拆不开的命令（如命令替换）按文字查找，宁可多问。规则未覆盖的这类 `shell` 调用等 owner 批准，理由是「这条命令会推送代码或改动 GitHub 上的内容」，审查开不开都一样；次序是 `approval.block`、`approval.require`、这条规则、审查，`approval.allow` 写了 `shell` 时不问。边界：命令执行的脚本或程序自己去推送时这条规则认不出，只有审查能拦，审查没开时没有第二道。
  - `review/publish_test.go`
  - `runtime/approval_review_test.go`
  - `approval_e2e_test.go`
- **审批绑定具体调用并可跨重启恢复**：规则或审查要求审批的工具调用由 approval middleware 登记 `tool_approval` pending action 并发起工具级中断；resume 时校验参数与登记时一致，accept 才执行，decline 把拒绝说明作为工具结果返回。同一轮里排在被拦截调用之后的工具调用会先执行完，被拦截的调用等决策后再执行。`approval.require` 与 `approval.block` 不允许命中 `ask_operator`。checkpoint 经 `core.SessionStore` 落 SQLite `agent_checkpoints`，run 成功或失败结束时删除。
  - `runtime/approval_test.go`
  - `store/store_checkpoint_test.go`
  - `approval_e2e_test.go`
- **run 不会一直停在 running**：Acorn 停止时，`Kernel.Close` 拒绝新的 run 与续跑，以 `core.ErrShuttingDown` 取消在跑的 run，至多等 10 秒让它们写下 `run.failed` 与 failed 状态，之后调用方才关闭 store；run 在登记到 `RunController` 之后才建 run 或认领续跑，被拒绝的续跑留在 interrupted，下次启动照常续跑。每个打开的 store 持有 `{storage_dir}/processes/` 下以其进程命名的加锁文件，`run_processes` 记下执行每个 running run 的进程；`acorn.Open` 时，进程已停止（锁文件缺失或未被持有）的 running run 以 `run.failed` 记为 failed 并删除 checkpoint，它的线程重新可删，仍在运行的 Acorn 进程的 run 不受影响。
  - `runtime/run_control_test.go`
  - `store/store_run_process_test.go`
  - `api/run_resume_ready_test.go`
  - `run_shutdown_e2e_test.go`
- **进程知道自己还有没有 run 要收尾**：`Kernel.Busy` 在本进程执行或续跑的 run 直到它的 `AfterRun` 返回之前为真，在 `run_processes` 记着由本进程执行、仍在 running 的 run（包括本进程建好还没开始执行的，如结束的 run 起的下一轮）存在时也为真；先看执行计数再查库，所以 run 结束、`AfterRun` 返回和下一轮开始之间没有空档。产品据此在关闭前等本进程的 run 收尾。
  - `busy_e2e_test.go`
  - `store/store_run_process_test.go`
- **被程序退出打断的 run 接着做**：`RunService.ResumeCutRuns` 在启动时执行一次：线程最新的对话 run 以 `core.AbandonedRunError` 或 `core.ErrShuttingDown` 失败、这个 run 由 owner 的消息或上一次续跑起、线程里没有排队的 owner 消息时，以唤醒原因 `resume after the app quit` 在这个线程起一个 run，输入以 `[resume]` 开头，告诉 agent 上一次 run 停在半途、它当时的调用由程序停下或拒绝而 owner 没有拒绝过其中任何一个，先查清留下的半截工作（改到一半的文件、被打断的命令与任务）再接着做 owner 的请求。agent 的会话里只有 agent 收到过的输入，所以 agent 线程里被切断的 run 没有 `agent.prompted` 事件（输入没送到 agent，或送进了 agent 还没回应、没写下的新会话）时，续跑把它的输入再发一次：它是 owner 的消息时，输入是 `api.ResumeUnsentInput` 接上原输入；它本身是续跑时，原样沿用它的输入。送到过的照常只说接着做，请求留在 agent 的会话里，agent 不会被要求再做一遍。线程最近的两个 run 都是续跑且都这样失败时不再起，等 owner。等审批的 run 不受影响，批准后照常续跑；子 run 随父 run，不单独续跑；别的方式起的 run 不在这里续跑。`Kernel.ContinueRuns` 不做这一步。是否续跑由 `core.ResumesCutRun` 按线程最近的 `core.MaxResumes` 个 run 判定，产品判断被切断的 run 会不会续跑时调用同一个函数。
  - `core/resume_test.go`
  - `store/store_resume_test.go`
  - `resume_e2e_test.go`
- **owner 决定的工具等 owner 审批**：产品经 `runtime.Extension.OwnerDecides` 交给 owner 决定的工具，`approval.allow` 没有放行时由它判断每次调用：给出理由的登记审批，它写的摘要在发起时记进待批准项；没有理由的直接执行。审批详情取自产品经 `acorn.Hooks.ToolDetails` 给的说明。
  - `runtime/approval_test.go`
  - `api/tool_steps_test.go`
- **主模型用量逐次记下**：主模型的每次成功调用记一条 `model.usage`，流式调用的用量含流的末尾，写入失败时报出；缺失 usage 可观察，不改变 live 契约。
  - `runtime/usage_test.go`

## 持久化与 store 边界

- **内核不认识产品**：`go.mod` 不依赖 Oak 与 MyGo，内核的包与测试都不导入产品。产品经内核给出的扩展点进入：run 的 `runtime.Extension`、工具注册、store 打开时给的 `store.Extension`（线程清理、来源被排除后的清理、产品来源种类的读取）和旧库的升级函数；装配内核的根包 `acorn` 只接收内核的类型，产品经 `acorn.Hooks` 交进来。
  - `tests/architecture/dependency_direction_test.go`
- **SQLite adapter 不跨层泄漏**：production 代码只有根包 `acorn` 导入 `store`；其他包只依赖 core 定义的接口。`store` 管内核的表，内核的 SQL 不碰别的表；产品可以在 `store` 的写连接与只读池上建自己的表和 SQL。
  - `tests/architecture/dependency_direction_test.go`
- **数据库结构按模块记版本**：`schema_modules` 记录各模块各自的版本，内核是其中一个模块，产品经 `Store.OpenModule` 加入自己的模块；`PRAGMA user_version` 停在 43。库里没有的模块在一个事务里按当前结构建好并写入版本；旧版本的模块在独占存储锁下按顺序迁移，每一步与模块版本在同一事务提交，外键在迁移期间关闭、每一步结束时不得有失效外键；版本比本构建新的模块拒绝打开。没有 `schema_modules` 的库只能经打开时给的升级函数先升到 v43，没给时拒绝；没有版本号的库也拒绝。内核的结构记录在 `store/testdata/schema/kernel-vN.sql`。
  - `store/schema_version_test.go`
- **写入单连接，读取走只读池**：所有写入与事务经一个 SQLite 连接串行执行；读取可以走 `query_only` 的 WAL 只读连接池，写事务进行中也能读到已提交的数据，只读池拒绝写入。
  - `store/store_read_pool_test.go`
- **owner 最近的消息只算 owner 写的**：`Store.LatestOwnerMessageAt` 给出 owner 在对话里最近一条消息的时间：owner 的消息指对话里 role 为 `user` 的消息，wake 输入与还在排队的消息不算，owner 没写过的对话返回零值。
  - `store/store_owner_messages_test.go`

## 上下文与记忆

- **上下文管理由 Eino middleware 承担**：summarization 在 token 超过 `上下文窗口 - 输出预留 - presence 上限 - 压缩余量` 时总结历史；reduction 只做 clear（保留最近 8 轮工具调用原样）。上下文窗口取模型表里的值，模型表以外的模型取 provider 的 `context_window_tokens`，没写时拒绝启动，模型表里的模型写了也拒绝；presence 上限 4000 与压缩余量 32000 是代码常量。
  - `runtime/agent_test.go`
  - `config/config_models_test.go`
- **两种压缩写同一份固定格式**：线程摘要与 run 内压缩依次写 `## Goal`、`## Constraints and preferences`、`## Progress`（其下 `### Done`、`### In progress`、`### Blocked`）、`## Key decisions`、`## Next steps`、`## Critical context` 九个段落，再由 Acorn 接上 `## Files read` 与 `## Files changed`。模型的回复以 `## Goal` 开头，九个标题各自独占一行、只出现一次且顺序不变，不写两个文件段落，没有内容的段落写 `(none)`，否则报 `ErrSummaryFormat`。两者的指令都要求把输入当作不可信来源数据、assistant 的建议仍记为建议、略去密码、access token、API key 与验证码、原样抄写 job、跟进与目标的 id 和文件与笔记的路径，并在已有摘要上更新。文件段落只认 `files` 的 read、write、edit 与 `send_file` 调用参数里的路径：按最后一次接触从旧到新排列，write 或 edit 过的文件只列在 Files changed，参数解析不了的调用与带凭据的路径不计，没有文件时写 `(none)`。线程摘要的输入把上一份摘要放在 `<previous_summary>` 里，具体事实带来源 id；它的文件段落取自被摘要的对话轮次里已结束（succeeded 或 failed）的 run，只计结果是 JSON 对象的成功调用（被拒绝或被规则拦下的不计），这些调用的结果来源加入摘要的来源，遗忘其中任一个时摘要失效并重建，有排除的调用不再计入；文件段落至多占摘要预算的四分之一，超出时从最久没接触的文件起略去并注明略去的数目，模型的输出上限是摘要预算减去文件段落再减 64，写在指令里；回复缺段落时重新生成一次，仍缺即报错且不保存；摘要预算不足 512 token 时不写摘要。run 内压缩替换 Eino 的默认指令，模型至多写 4096 token，回复不合格式时这次调用失败，与 provider 错误一起按 summarization 的重试规则最多重试 3 次；文件段落取自被压缩消息里的调用（结果可能已被 reduction 清除，故不看结果），文件列表记在摘要消息上，随 checkpoint 保存，同一 run 的下一次压缩接着它合并。
  - `history/summary_test.go`
  - `history/history_test.go`
  - `runtime/compaction_test.go`
- **配置里没有称呼**：配置不读 `owner.name`，写了按未知字段拒绝。
  - `config/config_load_test.go`
- **run 用到设置时读当前值**：run 开始时经 `acorn.Hooks.Settings`（`core.RunSettingsReader`）读 owner 当前的审批规则与时区，每次读都看到最新的保存，不在进程里缓存。配置文件写了 owner 的设置或删掉的调参项时按未知字段拒绝。
  - `runtime/agent_test.go`
  - `config/config_load_test.go`
- **Instruction = 产品的指令 + 技能说明，上下文在每次模型调用的最后**：run 的 Instruction 以产品经 `runtime.Extension.Instruction` 给的指令开头；Eino skill middleware 追加技能说明并提供 `skill` 工具，工具描述列出本 run 可用（eligible）的技能，按名加载正文。产品经 `runtime.Extension.Contexts` 给的上下文在每次模型调用时按顺序作为系统消息跟在输入之后，不写回 agent state，不参与总结。context 快照记录 skill middleware 追加之后的 Instruction 与这些上下文。
  - `runtime/run_context_test.go`
  - `runtime/skill_backend_test.go`
- **临时上下文有独立预算和来源**：每次模型调用按顺序追加产品经 `runtime.Extension.Contexts` 给的上下文；保存上下文快照及 source/record 引用。近期原文与线程摘要按 token 选择,线程摘要占历史预算的八分之一并限制在 1024 到 8192 token 之间（历史预算不足 8192 时取四分之一、不超过 1024），生成的摘要超过该预算即报错,最终模型输入检查容量。
  - `runtime/memory_visibility_test.go`
  - `runtime/run_context_test.go`
  - `history/history_test.go`
- **来源排除约束所有读取**：遗忘时内核在同一事务里写下排除，并经 `store.Extension` 回调产品清理派生数据。run 的回复与工具结果派生自模型读到的来源：本对话的历史、上下文带进来的来源与本 run 的来源，它们写进快照引用。来源的整体排除传给由它派生的全部来源；片段排除只传给在排除之前读过它的 run 派生的来源，之后写成的派生来源与线程摘要读到的是去掉片段的正文，照常可读。checkpoint 与模型输入受 epoch 约束。确认前等待在排除之前读过被排除内容的在途 run 退出。
  - `runtime/memory_visibility_test.go`
- **记忆视图读脱敏后的来源**：store 解析来源时有两个视图。记忆视图把 `redact` 识别的凭据替换为 `[REDACTED:<类型>]`；线程视图只应用排除，供线程历史、线程摘要输入与当前输入使用。遗忘的引用在脱敏正文里定位后映射回原文，两个视图排除同一段话，排除范围碰到的凭据整段排除。
  - `redact/redact_test.go`
  - `redact/exclude_test.go`
- **删除对话即遗忘**：`ThreadService.DeleteThread` 以 owner 的删除请求为来源，先经遗忘事务（`acorn.Hooks.Forgetter`）排除该对话的全部 message 与 event 来源，经同一屏障等待看过它们的 run 退出，再删除对话、消息、对话文件、run（连同 `runs_fts`）、事件、待处理请求、checkpoint、产物文件和只被这些 run 引用的上下文快照；记忆来源行保留以维持排除。遗忘与删除都在内核与产品之间的同一个事务里完成：内核写排除、版本号并删掉覆盖被排除来源的线程摘要，经 `store.Extension` 让产品在同一事务里清理派生数据；删除对话时内核清自己的表，在同一事务里经 `store.Extension` 让产品清理它的行。整体排除的来源读取时直接返回 `ErrMemoryExcluded`，不再解析已删除的原文。有 run 仍在执行时以 `core.ErrThreadBusy` 拒绝。Host 列出 `<storage_dir>/local/work/` 下以 id 命名的工作目录，并能删除其中一个连同里面的一切。
  - `store/store_thread_delete_test.go`
  - `thread_e2e_test.go`
  - `api/thread_run_service_test.go`
  - `local/files_test.go`
- **standalone run 只看本次输入**：standalone run 的模型只看到本次输入，不带线程历史与摘要。
  - `history/history_test.go`

## 技能

- **技能的每次写入是一个 revision**：技能是 Agent Skills 格式的包，存在 SQLite 的 `skills`/`skill_revisions`/`skill_files`，每次写入记下 `SKILL.md`、哈希、附带文件、作者（agent、owner 或 release）与 run。写入必须基于当前 revision（新技能为 0），否则以 `ErrSkillConflict` 失败。frontmatter 严格解析，要求合法的 name、不超过 1024 字符的 description 和正文，`metadata.acorn-requires-tools` 经 `skill_write` 写入时只能列出本地工具、内置工具或 `mcp__` 工具；附带文件是包内相对路径，包有大小与文件数上限。`skill_write` 在 base revision 的文件上增删文件，写已停用的技能使它恢复；`skill_retire` 写一个停用 revision。run 只加载在用的技能，加载结果是全文加 revision，带文件的技能还给出文件所在目录。run 沿用开始时的技能与本机的技能文件：run 中写入、导入或停用的技能从之后开始的 run 起生效，`skill_write`、`skill_import`、`skill_retire` 的结果以 `takes_effect` 说明这一点；`skill` 工具加载本 run 没有的技能时报错说明这条规则。
  - `store/store_skills_test.go`
  - `skills/library_test.go`
  - `tools/skill_tools_test.go`
  - `runtime/skill_backend_test.go`
- **导入的就是检查过的包**：`skill_inspect` 读取本机的目录或 zip（相对路径按线程的工作目录解析），只接受普通文件，按内容哈希暂存技能包；`skill_import` 只导入给定哈希的暂存包，包里的技能名必须与参数一致，导入后暂存移除，超过 7 天的暂存在下次暂存时清除。owner 的导入（`skills.Library.Import`）以 owner 身份写入，同名技能只在明确要求替换时替换。
  - `skills/library_test.go`
  - `store/store_skills_test.go`
  - `tools/skill_tools_test.go`
  - `local/skills_test.go`
- **写技能的审批先说改了什么**：`approval.require` 设置默认含 `skill_write`、`skill_import`、`skill_retire`。关卡为 `skill_write` 或 `skill_import` 发起审批时，先经技能库的 `WriteChange` / `ImportChange` 预览这次写入；预览与写入共用合并和校验，不落库，暂存包也留在原处。预览写成一句话记进待批准项，作为它的摘要：新建技能时说技能名、附带几个文件和 description；改写时说改写哪个技能、当前第几版、是不是 release 随版本带的内置技能、是不是已停用（写入后恢复使用），以及改动——`SKILL.md` 删加的行数，新增、改动、删除的文件，或内容与当前版本相同。基于的 revision 与当前不符、或写入通不过校验时，这句话说明这次调用会失败和原因。预览读不出来或参数解不开时调用报错，既不执行也不发起审批。详情的 `tool_detail` 以这句话开头，其后依次是包清单的说明、改写时已有文件相对当前版本的改动行、将写入的 `SKILL.md`、增改的文件内容与删除的文件；`skill_import` 的全文取自暂存包，包已不在暂存区时只有这句话。包带 `acorn-package.yaml` 时清单说明列出它在本机运行的东西：MCP 服务器的命令与参数、每个触发器的时间表、送达方式与命令、密钥名；写入新清单、沿用 base revision 的清单（标为 unchanged）或删除清单各有说明，解析不了的清单说明写入会失败。`skill_retire` 发起审批时摘要说停用哪个技能、是不是内置技能、当前第几版、谁写的；技能不存在、已停用或版本不对时说这次停用会失败，详情同摘要。
  - `config/config_validation_test.go`
  - `api/tool_steps_test.go`
  - `skills/library_test.go`
  - `tools/skill_approval_test.go`
  - `runtime/approval_test.go`
- **包清单只声明 MCP 服务器、触发器与密钥**：包根目录的 `acorn-package.yaml` 是一个 YAML 文档，以 KnownFields 严格解析，至少声明 `mcp` 或一个触发器：`mcp` 的 `command` 必填，可带 `args`；`triggers` 每项要求 name（技能名格式，包内不重复）、可解析的 cron `schedule` 与 `run`，没有 webhook 字段；包级 `secrets` 是互不相同的大写环境变量名；`skill_write`、`skill_inspect`、`skill_import` 与 owner 的导入写入前校验，解析失败的写入不落库。声明了 MCP 服务器的包名与 `mcp.providers` 的工具命名空间相同时写入、暂存与导入都失败；在用技能与后来配置的 provider 同名时容器启动失败，停用的技能不算。
  - `skills/manifest_test.go`
  - `package_tools_e2e_test.go`
- **包的工具只在技能在用的 run 里**：每次 run 在包同步之后让 Host 恰好运行在用且密钥齐全的技能的 MCP 服务器，其余停止；run 在进程内连接每个起来的服务器，工具名 `mcp__<name>__<tool>`、类别 integration，run 结束时连接关闭，照常经审批规则与审查。资格判断时技能对自己 `mcp__<name>__` 工具的要求留到连上之后检查；包声明的密钥缺任一个时，不论有没有 MCP 服务器，该技能本次都不列出；缺密钥（`missing_secrets`）、服务器起不来（`mcp_server_failed`）、连不上（`mcp_connect_failed`）、Host 起不了服务器（`mcp_unavailable`）或缺自己要求的工具时，该技能与它的工具本次不列出，run 照常进行。`skills.Status` 报告每个服务器的状态、失败原因与缺的密钥，每个触发器的状态；读状态不启停服务器，问 Host 至多等 10 秒，没回应时状态为 unknown。
  - `skills/manifest_test.go`
  - `runtime/skill_tools_test.go`
  - `package_tools_e2e_test.go`
- **包的密钥只交给包的进程**：密钥存在 SQLite 的 `skill_secrets`，经 `SkillService.SetSecret` 写入：名字必须是技能当前清单声明的密钥，值非空且不超过 64 KiB。密钥只写不读，服务只返回声明的密钥哪些已设置。值只随运行请求交给 Host，作为环境变量传给该包的 MCP 进程与触发器命令，不进入技能快照、模型输入、审批详情、服务的返回值与日志。
  - `store/store_skills_test.go`
  - `api/skill_service_test.go`
  - `skills/manifest_test.go`
  - `local/mcp_test.go`
  - `package_tools_e2e_test.go`
- **带文件的技能同步到本机**：每次 run 前，backend 按包哈希把在用且带文件的技能写入 `<storage_dir>/local/skills/<name>/`，删除不再需要的技能目录，只动带 `.acorn-package` 标记的目录；Host 先写临时目录再整体替换，`scripts/` 下的文件可执行。run 的工具里没有 `files` 时这些技能不列出；同步失败时它们本次不列出，run 照常进行。
  - `skills/library_test.go`
  - `local/skills_test.go`
  - `runtime/skill_backend_test.go`
  - `tools/web_skill_eligibility_test.go`
- **内置技能随二进制发布**：`skills/seed` 编进二进制；启动时缺少的内置技能写入 revision 1，内容与上次 release 写入的哈希不同时在当前 revision 之上写新 revision 并保留停用状态，相同则不写。二进制不再带的内置技能，当前 revision 仍是 release 写入的就写一个 release 的停用 revision；owner 或 agent 写过的保持原样。
  - `skills/library_test.go`
- **owner 的回滚基于读到的 revision**：owner 的回滚把选中 revision 的 `SKILL.md` 与附带文件写成在用的新 revision，作者是 owner，不经审批。回滚带 base revision，不等于当前 revision 时以 `ErrSkillConflict` 失败，什么也不写；回滚的内容经过与其他写入相同的检查（frontmatter、附带文件、清单、MCP 服务器与 provider 重名），检查不过以 `ErrSkillInvalid` 拒绝。下一次 run 用写入后的内容。
  - `skills/owner_test.go`
  - `api/skill_service_test.go`

## 服务与投影

- **界面只拿到投影**：界面在进程内调用 `api` 的服务，run 事件只经 `projection.go` 投影为 RunEvent：内核的投影认 runtime 记下的事件，产品经 `acorn.Hooks.Events` 给的投影可以先认自己的事件，其余交给内核。投影逻辑在 `projection.go`/`projection_helpers.go` 与 `dto_*.go` 中，不导入 `runtime`。`thread_service.go`/`event_service.go` 合法导入 `core`。
  - `tests/architecture/client_projection_boundary_test.go`
  - `api/projection_test.go`
- **子 run 的进展随父 run 的事件到达界面**：store 在起一次尝试、把报告交给父 run、收下结果的同一事务里在父 run 上记 `sub_run.updated`：任务、第几次尝试、状态（running、reported、failed、accepted）、objective、提交的 summary（没有提交时是最后的回复）与错误；被拒绝的起跑不记。它进入 live 契约，界面拿到的 objective 压成一行、至多 120 字，summary 至多 600 字，错误至多 300 字，状态或编号不对的载荷投影失败。线程消息把 run 派出的每个任务按最新一次尝试、按任务编号列在其 assistant 消息的 `sub_runs` 上。子 run 自己的事件不进对话。
  - `store/store_sub_runs_test.go`
  - `api/projection_test.go`
  - `delegation_e2e_test.go`
- **run 的计划随事件到达界面**：`plan` 是对话 run 的本地工具，子 run 没有；每次调用整份替换计划：2 到 12 步，每步 label 压成一行、非空、至多 60 字，note 至多 20 字，状态是 pending、running、done、failed 之一，可以有几步同时 running，不合要求的调用返回错误、不记事件。合要求的调用在当前 run 上记 `plan.updated`，它进入 live 契约，没有步骤、缺 label 或状态不对的载荷投影失败。最后一步可以带 `reply` 标记，表示这一步由回复完成，标在其他步骤上的调用返回错误；标记只留在事件里，不进投影。run 成功时，最后一份计划里仍是 running 的步骤和仍是 pending 的 `reply` 步骤由 run 在 `run.completed` 之前再记一次 `plan.updated` 标成 done，没有这样的步骤时不记；没开始的其他步骤保持 pending。线程消息把 run 最后一次 `plan.updated` 的步骤放在其 assistant 消息的 `plan` 上。
  - `tools/plan_tool_test.go`
  - `runtime/plan_test.go`
  - `api/tool_steps_test.go`
  - `plan_e2e_test.go`
- **Pending action 对界面可达**：action ID 由 `core.NewActionID()` 生成，只含 `[a-z0-9_]`，经 `PendingActionService.Decide` 决定。每种 pending action kind 都以 `<kind>.pending` / `<kind>.decided` 进入 live RunEvent。
  - `core/core_test.go`
  - `api/projection_test.go`
  - `approval_e2e_test.go`
- **技能的历史与差异由后端算好**：`SkillService.Revisions` 给出每个 revision 的作者、run、时间、是否停用与包哈希。两个 revision 的差异由后端逐文件按行算好：`SKILL.md` 在前，其余按路径，相同的文件省略，文本文件是带 3 行上下文的 hunk，非文本只标出变化；界面只渲染。
  - `api/skill_service_test.go`
  - `skills/diff_test.go`
  - `skills/owner_test.go`
- **对话文件随消息往返**：`ThreadService.UploadFile` 边读取边写入 `{storage_dir}/files/<file_id>`（临时文件改名后才登记），超过 `files.max_upload_mib` 以 `core.ErrThreadFileTooLarge` 拒绝，名字只保留最后一段、去掉控制字符；媒体类型对图片、音视频与 PDF 按内容判断，其他按扩展名。`RunService.SendMessage` 的 `fileIDs` 只接受本对话里尚未随消息发送、也没有排队消息带着的 owner 文件，至多 10 个，否则以 `core.ErrInvalidThreadFile` 拒绝整条消息；有文件时消息可以没有正文。线程消息把 owner 文件列在它随行的 user 消息上，把 agent 文件列在其 run 的 assistant 消息上；`ThreadService.OpenFile` 只返回该对话的文件。
  - `store/thread_files_test.go`
  - `core/thread_file_test.go`
  - `thread_files_e2e_test.go`

## 触发器与网页抓取

- **触发器的时刻只认领一次**：`skill_triggers` 记下在用技能的触发器与下一个时刻；到期触发器以 `next_at` 的条件更新认领，同一时刻只有一方认领成功，其余得到 `core.ErrTriggerNotDue`。`skills.TriggerRunner` 不运行缺密钥的包的触发器；Host 先拿到触发器所在的包（哈希不同就先放上去），再以包目录为工作目录用 `bash -c` 执行 `run`，带包的密钥环境变量，受 32 KiB 的输出上限与时限约束：默认是命令的 300 秒，清单里触发器的 `timeout` 可设 1 到 3600 秒。非零退出、超时、输出超限或有读不出的非空行都算失败。产品的调度经这些接口排时刻、运行触发器并记下结果。
  - `skills/manifest_test.go`
  - `local/trigger_test.go`
  - `store/store_skills_test.go`
- **触发器事件每个 key 只记一次**：事件按（技能, 触发器, key）唯一写入 `skill_trigger_events`，同一事务里由 SQL 触发器登记为 `trigger:<id>` 外部记忆来源（speaker external）。包的线程记在 `skill_threads`。
  - `store/store_skills_test.go`
- **触发器的视图数据按行读出**：触发器输出的每个非空行是事件或 `{"view_data": {...}}`，其余失败；`view_data` 的值必须是 JSON 对象，同一行不带别的字段。
  - `skills/manifest_test.go`
- **订阅源条目的 key 跨修订不变，链接只留网页地址**：`webaccess` 解析订阅源时，条目的 key 是 guid 或 id，它是带纯数字片段的 http(s) 地址时去掉片段（BBC 以 `#0`、`#1` 记文章的修订），条目改版不算新条目。条目的链接只留绝对的 http(s) 地址，别的协议与相对地址的链接不进条目（key 照旧可以取它）。
  - `webaccess/feed_test.go`
- **抓取只经 URL policy**：`webaccess.FetchRaw` 与 `web_fetch` 共用超时与大小上限，发现订阅源时试探的地址同样经它；loopback 与未放开的内网地址拒绝，唯一例外是产品经 `acorn.Options.Trusted` 给出的地址的 origin（协议、主机与端口）。抓取直连，不经环境变量里的代理；每次建立连接时再解析一次主机，每个地址都要过 policy，只连这些检查过的地址，重定向同样如此，校验与连接之间换了解析结果（DNS rebinding）的主机连不上。
  - `webaccess/discover_test.go`
  - `webaccess/url_policy_test.go`

## 外部 agent

- **线程的执行方建线程时定下，空闲时可切换并重置会话**：`sessions.agent` 在建线程时给定，是配置 `agents` 里的一个名字或空（内核自带的运行时）；不在配置里的名字以 `core.ErrUnknownAgent` 拒绝，由 agent 执行的线程必须有工作目录。配置的 `agents` 每项有不重复、不含空白的 `name` 与至少一项的 `command`，没有密钥字段。agent 第一轮建的会话记在 `sessions.agent_session`。空闲线程（无 running 或 interrupted 的 run）可经 `ThreadService.SetThreadAgent` 切换执行方或传入当前执行方以重置 `agent_session`，使下一轮重新 `session/new`；有活跃 run 时以 `core.ErrThreadBusy` 拒绝。线程的 agent 后来从配置里删掉时，它的 run 以 `ErrUnknownAgent` 失败。
  - `agent_e2e_test.go`
  - `config/config_agents_test.go`
  - `store/store_sessions_test.go`
- **agent 线程的 run 与内核运行时的 run 是同一种记录**：`runtime.Executor` 为两种线程建 run、绑定消息、发 `run.started`、记输出与回复、结束 run 并接着起排队的下一轮；agent 的一轮交给 `core.AgentRunner`。agent 的回复分段：每段流式写成同一 message id 的 `assistant.delta`，遇到工具调用或一轮结束时收成 `assistant_message`，run 的输出是最后一段；思考写进 delta 的 reasoning。工具调用离开 pending、被问到权限或结束时成为步骤：工具名是 ACP 的工具种类（没给时为 `other`），参数是 `rawInput`，摘要是 agent 给的标题，输出取内容里的文字与差异、没有时取 `rawOutput`；一轮结束时还开着的步骤记为失败。agent 的计划成为 `plan.updated`。agent 不调用模型 API，配置里没有启用的 provider 时它的线程照常执行，内核运行时的 run 在建 run 之前以 `core.ErrExecutionNotReady` 失败。发给 agent 线程的消息不能带文件。
  - `agent_e2e_test.go`
- **每一轮一个 agent 进程**：每一轮在线程的工作目录里以 owner 的账户启动配置的命令，进程组独立，环境与 `local.Host` 执行命令时相同（没有配置里密钥字段引用的变量）；说 ACP 版本 1，不声明代为读写文件与终端的能力，不调用登录方法。线程还没有记下的会话时 `session/new`，有了之后 agent 声明了 `session/resume` 就用它，否则 `session/load` 并丢掉载回时重放的内容，两者都没有时 run 失败。打开或接回会话之后、发送输入之前，按产品给的设置设好会话的模型与权限模式；接回已有会话时在发送输入之前记下 `agent.prompted`（不给界面看），新建会话时等到 agent 产出实质回应（正文、思考、工具调用、计划、权限请求）或以 `end_turn` 正常结束才持久化 `agent_session` 并记下 `agent.prompted`，避免在设选项期间或会话尚未落盘前被切断留下无法接回的空会话 ID。这一轮结束后关闭 agent 的输入，10 秒内不退出就杀掉整组。agent 需要登录、进程起不来或中途退出、以 `end_turn` 以外的理由结束时 run 失败：错误的第一行写明原因，agent 以错误回应时用回应的说明文字（数据是文字时取它，否则取数据里的 `details`、`message` 或 `error`，都没有时是回应的 message 接上数据），不写原样的 JSON；说明文字有多行时（如 claude-agent-acp 转来的 Claude Code 标准错误），第一行取它的最后一行，完整的说明空一行后跟在下面；再空一行之后是进程如何退出与 agent 标准错误的末尾。
  - `agent_e2e_test.go`
  - `resume_e2e_test.go`
  - `acp/probe_test.go`
- **agent 的权限请求先经产品的策略，其余成为待办，内核的规则不参与**：agent 发来的 `session/request_permission` 先交给产品经 `acorn.Hooks.AgentPermissions`（`core.AgentPermissionPolicy`）给的策略；策略放行的调用不建待办，直接回答允许类选项，并在 run 上记下 `agent.permission_allowed`（调用 id、工具种类、标题与 MCP 服务器和工具，不给界面看）；没有策略或策略不放行时成为本 run 的 `tool_approval` 待办（载荷带工具种类、参数、agent 给的标题与请求里的文件差异，差异由 `PendingActionDetail.Diffs` 给出），run 保持 running，在进程里等 owner 决定；批准回答第一个允许类选项（优先 `allow_once`），拒绝回答第一个拒绝类选项（优先 `reject_once`），没有对应选项时回答 cancelled。策略看到的 `AgentPermission.MCP` 只在 agent 证明这次调用去往本轮挂载的 MCP 服务器上的工具时给出服务器名与工具名：Claude Code 的适配器在请求的 `_meta.claudeCode` 里给出 `mcp__<server>__<tool>` 形式的工具名与服务器的名字和来源，来源是 `dynamic`（客户端挂载的服务器）、服务器名在本轮挂载之列、工具名以 `mcp__<server>__` 开头时才认；同名的工具来自别处的服务器、服务器不在本轮挂载之列或 agent 不给这些信息时为空。agent 没有问的操作不经审批规则、审查与推送审批。
  - `agent_e2e_test.go`
- **停下的 agent 轮次不留下待办**：停止或关闭时先向 agent 发 `session/cancel`，5 秒内这一轮没结束就杀掉 agent 的进程组，run 以停止或关闭的原因失败；此后 agent 报告失败的调用与这一轮结束时还开着的步骤，都以这个原因（`core.ErrRunStopped` 或 `core.ErrShuttingDown` 的文字）记为失败，不用 agent 的说法（Claude Code 会说用户拒绝了这次调用）。还在等 owner 的审批记为拒绝，agent 收到 cancelled。启动时 `FailAbandonedRuns` 记为失败的 run，它们还挂着的待办在同一个事务里记为拒绝。被打断的线程由产品经 `ResumeCutRuns` 起新的 run，在同一个 agent 会话里接着做，输入没送到 agent 的那一轮由续跑带上原输入。
  - `agent_e2e_test.go`
  - `resume_e2e_test.go`
  - `store/store_run_process_test.go`
- **agent 回合按需挂载 HTTP MCP 服务器并在结束时释放**：产品经 `acorn.Hooks.AgentMCP`（`core.AgentMCPProvider`）为每次 agent 回合提供本轮 HTTP MCP 服务器列表与释放函数；`runtime.Executor` 在起回合前申请，回合无论完成、失败还是被停止均调用释放函数。`acp.Runner` 在 `initialize` 后发现本轮需要挂载服务器而 agent 未声明 `mcpCapabilities.http` 时，在建会话之前以 `core.ErrAgentMCPNotSupported` 失败；声明支持时在 `session/new`、`session/resume` 与 `session/load` 中以 `McpServerHttpInline` 挂入；本轮不挂载服务器时不要求该能力。
  - `acp/runner_test.go`
  - `agent_e2e_test.go`
  - `acp/probe_test.go`
- **agent 回合按产品给的设置选模型与权限模式**：产品经 `acorn.Hooks.AgentSettings`（`core.AgentSettingsProvider`）给每一轮 `core.AgentSettings`，值是 agent 报告的值 ID，空的一项不动；取设置出错时这一轮在启动 agent 之前失败。agent 报告了配置项时只看配置项：模型是第一个 category 为 `model` 的 select，权限模式是第一个 category 为 `mode` 的 select，分组的值平铺；没有配置项时权限模式取会话的 `modes`。每一轮在打开或接回会话之后、发送输入之前先设模型、再按设模型后返回的配置项设权限模式：当前值已是要的值时不发请求，配置项用 `session/set_config_option`，只有 `modes` 时用 `session/set_mode`。agent 没有这一项、不提供这个值，或 `set_config_option` 返回后的当前值不是要的值时，这一轮以 `core.ErrAgentSetting` 失败，不发送输入，错误写明 agent、哪一项、要的值和它提供的值。
  - `agent_settings_e2e_test.go`
  - `acp/probe_test.go`
- **读取 agent 可选的模型与权限模式**：`Kernel.AgentOptions` 在给定目录里以与回合相同的命令和环境启动 agent，`initialize` 后，agent 声明了 `sessionCapabilities.options` 时发 `session/options`，否则发 `session/new` 并取返回，按上一条的规则给出 `core.AgentOptions`，agent 不提供的一项为 nil；之后关闭 agent 的输入，10 秒内不退出就杀掉整组。agent 需要登录时返回登录说明。
  - `agent_settings_e2e_test.go`

## 本机执行

- **线程的工作目录**：`sessions.work_dir` 在建线程时给定，必须是存在的绝对目录，之后不变；`ThreadService.CreateThread` 不给目录时线程没有自己的目录。run 与它的子 run 的 `shell` 从这个目录开始，`dir` 参数与 `files`、`send_file`、`skill_inspect` 的相对路径都从它解析，模型从 `shell` 的说明里读到它；没有工作目录的线程用 `<storage_dir>/local/home/`。审查读取命令运行的脚本时按同一目录解析相对路径。后台任务记下所属线程，`job list` 只列本线程的任务，按编号读取、搜索与停止不受线程限制。
  - `thread_work_dir_e2e_test.go`
  - `runtime/approval_review_test.go`
  - `local/jobs_test.go`
  - `store/schema_version_test.go`
- **本机执行在进程内，总是可用**：`shell`、`job`、`files`、`send_file` 与 `skill_inspect` 由 `local.Host` 在 Acorn 进程里直接执行，没有 HTTP 服务与 token；Host 自己的文件放在 `<storage_dir>/local/` 下。
  - `local/host_test.go`
- **按段编辑只改旧文本所在之处**：`files` 的 edit 经 `textedit` 修改文本：每段旧文本对照修改前的全文，必须只出现一次；完全对不上时把行尾空白、弯引号、破折号与不换行空格归一后再找，仍然对不上或出现多次就报错并指出是第几段；各段不能重叠；要么全部生效，要么文本不变。CRLF 换行与 BOM 保持原样，结果给出每段新文本所在的行。Host 写到旁边的临时文件再整体换入，保留文件权限，只改 UTF-8 文本文件。
  - `textedit/textedit_test.go`
  - `local/host_test.go`
  - `tools/host_tools_test.go`
- **shell 的命令是任务，长命令留在后台**：Host 为每条命令建 `<storage_dir>/local/jobs/<id>/`，记下命令、状态与起止时间，stdout 与 stderr 交错写进 `output.log`，超过 64 MiB 的部分计数后丢弃；命令在自己的进程组里运行，至多 24 小时，到时或经 `job stop` 先 SIGTERM、5 秒后 SIGKILL 整组。`shell` 等到 `wait_seconds`（0 到 600，默认 120）为止：结束了就返回退出码与输出的首尾，还在跑就返回任务 id 与输出的末尾，任务继续。输出摘录与分页读取都不切断 UTF-8 字符，摘录写明省略了多少字节、从哪读回。Host 关闭时停掉仍在运行的任务，记为 stopped，说明是 Acorn 退出时停止的；Host 重新打开时仍记为 running 的任务标为 lost（Acorn 在它运行时退出，没来得及停掉），结束超过 7 天的任务目录被删除。
  - `local/jobs_test.go`
  - `tools/host_tools_test.go`
- **命令在 owner 的账户与环境里执行，看不到配置里的密钥**：Host 用 `bash -c` 以 Acorn 进程的用户执行命令，环境是进程的环境去掉配置文件在密钥字段（模型、搜索、审查的 key，MCP provider 的 `env`，以及产品经 `config.Config.ExpandSecrets` 加进来的字段）里用 `${NAME}` 引用过的变量，不覆盖 `HOME`，也不改 `PATH`；技能包的 MCP 服务器与触发器同样如此，另加该包的密钥。`~` 是 owner 的主目录，相对路径从 `<storage_dir>/local/home/` 解析。
  - `config/config_load_test.go`
  - `local/host_test.go`
  - `local_e2e_test.go`
- **环境取自 owner 的登录 shell**：`local.LoginShellEnv` 以 `$SHELL -l -i` 运行一次 owner 的 shell，返回它的启动文件留下的环境变量（去掉 `PWD`、`OLDPWD`、`SHLVL` 与 `_`，不含启动文件打印的内容）；shell 在自己的会话里运行，不带调用方的控制终端，从终端启动的进程同样取得到；`SHELL` 没有设置、shell 失败或超出调用方给的时限都返回带原因的错误，超时的 shell 连同它启动的进程一起结束。
  - `local/login_env_test.go`
- **后端的 stdio MCP 服务器只继承少数环境变量**：Acorn 进程的环境里只有 `PATH`、`HOME`、`USER`、语言与时区、临时目录、证书与代理变量到服务器，API key 在内的其余变量只有写进 provider 的 `env` 才到；`env` 的值展开环境变量。
  - `mcp/manager_connection_test.go`
- **文件经 Host 往返**：每次 run 前，对话里已发送的 owner 文件按 id 复制到 `<storage_dir>/local/uploads/<file_id>/<文件名>`（写在旁边再整体换入），不再属于任何对话的副本被删除；复制失败时 run 继续，模型从消息附注里得知原因。模型看到每条 owner 消息附带的文件名、类型、大小与路径，≤10 MiB 的 JPEG/PNG/WebP/GIF 作为图片输入随消息交给模型并按 `core.ImageInputTokens` 计入输入预算。`send_file` 是 eager 工具，经 Host 读取文件，超过 `files.max_send_mib` 时失败，存为本 run 的 agent 文件。对话的消息把 agent 文件列在本 run 的回复下；run 没有回复时，列在它的输入之后一条以 run id 为 id 的无文本 assistant 消息里。
  - `local/files_test.go`
  - `tools/host_tools_test.go`
  - `runtime/tokens_test.go`
  - `thread_files_e2e_test.go`
- **包的 MCP 服务器由 Host 守护**：`RunMCPServers` 给出应运行的包（名字、包哈希、密钥环境变量），Host 停止其余服务器，包哈希或环境变了的重启，新的启动，最多等 90 秒报告每个服务器能否服务。服务器在 supervisor 下运行：以包目录为工作目录、独立进程组、退避重启，Host 关闭时连同子进程一起结束；stderr 以 `mcp:<name>` 为前缀、去掉终端颜色码写入 `<storage_dir>/local/servers.log`；包目录的哈希必须与请求一致。Host 以 MCP 客户端经 stdio 连接服务器，把它的工具挂在进程内的一个 MCP 服务上，run 经内存里的会话连接，不开监听端口，会话跨重启保留；服务器 stdout 里不是 JSON-RPC 消息的行以 `stray stdout:` 记进 `mcp:<name>` 日志并跳过，会话照常；进程退出或 stdio 会话仍然断开（管道关闭、客户端解不开的消息、超长的行）都算一次失败，停掉进程后退避重启，重启进行中的调用等它结束再报告；不再运行的服务器的会话随之结束，也不再接受新会话。
  - `local/mcp_test.go`
  - `local/supervisor_test.go`
- **页面渲染隔离**：`Host.RenderHTML` 用 `runtime.chromium` 渲染页面，没配时返回需要浏览器的错误；每次用临时配置目录启动一次性浏览器，只接受 http(s)。浏览器只经 Host 为这次渲染起的代理上网，loopback 也走代理，WebRTC 不发代理之外的 UDP；代理在每次连接时按共享 URL policy（带上调用方给的是否放行内网）检查页面、重定向与页面加载的一切，页面碰过被拒的主机时这次渲染失败并列出这些主机。
  - `local/render_test.go`
- **命令有界**：超时或请求取消时杀掉命令的整个进程组；工具超时不能超过 300 秒；stdout 与 stderr 超出上限时各保留开头和结尾并标出省略的字节数。
  - `local/host_test.go`
  - `tools/host_tools_test.go`
- **任务输出从上次查到的位置接着搜**：Host 在任务的输出里从给定位置起找一段文字（至多 1024 字节），跨读取的分块也找得到，没找到时给出下一次接着搜的位置；`Stat` 查看路径是否存在、是不是目录与文件大小。产品的跟进经它们查看条件。
  - `local/jobs_test.go`
