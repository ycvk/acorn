# Architecture Decision Records

ADR 记录 Acorn 架构方向级决策的"为什么"。current-state 架构真相在 `AGENTS.md` 与 `docs/architecture/INVARIANTS.md`;ADR 不是 current truth,是决策记录。

| ADR | Title | Status | Date |
|-----|-------|--------|------|
| [0001](0001-ambient-agent-direction.md) | 从 reactive agent 转向 ambient agent | Superseded by 0003 | 2026-06-27 |
| [0002](0002-three-layer-memory.md) | 三层记忆架构 — Active Memory + Archive + Periodic Review | Superseded by 0003 | 2026-06-28 |
| [0003](0003-personal-agent-direction.md) | 个人代理方向 — 唤醒驱动、工作记忆、知识库与信息追踪 | Accepted | 2026-10-02 |
| [0004](0004-personal-memory.md) | 个人记忆的证据与行动模型 | Accepted | 2026-10-09 |
| [0005](0005-knowledge-in-sqlite.md) | 知识库笔记存进 SQLite | Accepted | 2026-10-10 |
| [0006](0006-agent-workstation.md) | agent 的工作机 — 在 VPS 上有一台能动手的隔离电脑 | Accepted | 2026-10-12 |
| [0007](0007-agent-maintained-skills.md) | agent 维护自己的技能 | Accepted | 2026-10-12 |
| [0008](0008-persona-in-app.md) | 人格存进 SQLite，owner 在 App 里编辑 | Accepted | 2026-10-15 |
| [0009](0009-background-work-on-concerns.md) | 后台把关切推进到成品 | Accepted | 2026-10-17 |
| [0010](0010-package-tools-and-triggers.md) | 技能包带上工具与触发器 | Accepted | 2026-10-17 |
| [0011](0011-views-in-replies.md) | 回复里的界面 | Accepted | 2026-10-21 |
| [0012](0012-live-updates-for-runs.md) | 进行中的 run 在 App 外可见 | Superseded by 0021 | 2026-10-21 |
| [0013](0013-news-desk.md) | 新闻编辑部：收集、整理与早安卡精选 | Proposed | 2026-10-22 |
| [0014](0014-owner-settings-in-app.md) | owner 的设置存进 SQLite，在 App 里修改 | Proposed | 2026-10-22 |
| [0015](0015-briefing-news-reactions.md) | owner 对早安卡新闻的反馈 | Proposed | 2026-10-24 |
| [0016](0016-briefing-story-follow.md) | 从早安卡的事件进入对话与跟进 | Proposed | 2026-10-29 |
| [0017](0017-delegation-to-sub-runs.md) | agent 把一部分工作交给自己的子 run | Proposed | 2026-11-03 |
| [0018](0018-briefing-pieces.md) | 早安卡把今日关注的事讲透 | Proposed | 2026-11-10 |
| [0019](0019-watched-questions.md) | Acorn 自己留意 owner 问过、答案会变的事 | Proposed | 2026-11-14 |
| [0021](0021-oak-desktop-and-acorn-kernel.md) | Oak：桌面上的编码线程，Acorn 收为它的内核 | Proposed | 2026-12-12 |

## Status 约定

- **Proposed** — 方向已定,未实施或部分实施
- **Accepted** — 已实施并成为现状
- **Superseded** — 被后续 ADR 取代
