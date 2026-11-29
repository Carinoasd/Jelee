# Jelee 渐进替换架构

## 决策与边界

采用需求已指定的 Strangler Fig 路线：在根目录新增独立 Go module。上游 .NET 服务源码已于 2026-10-04 移出工作树，以标签 `upstream-csharp-final` 保留，供行为比对时取回（见 [Git 与回滚流程](git-workflow.md)）。Go 服务不会透传请求给旧服务，因此旧服务的转码、下载与直播不会通过新入口重新出现。仅明确实现并测试的路由可用；未接管的能力返回 404。

首个增量采用 chi 路由、fx 生命周期、pgx/v5 连接池、golang-migrate 嵌入式迁移。配置启动校验、数据库连通及 schema 版本检查先于监听。数据库不使用 SQLite 回退（[ADR 0005](adr/0005-postgresql-only-state.md)），schema 版本政策见 [ADR 0006](adr/0006-migration-version-policy.md)。Go 版本统一为官方发布的 1.27.4。

目录责任：`internal/domain` 存放无 I/O 的模型；`internal/app` 定义目录用例与仓储端口；`internal/adapter` 实现 HTTP、数据库、媒体读取及 NFO 解析；`internal/platform` 管理配置、日志和服务生命周期；`cmd` 提供程序入口。

领域与应用层不得依赖适配器，架构测试检查这条依赖方向。当前 HTTP 与 PostgreSQL 适配器都直接依赖 `internal/adapter/media` 中的资源、解析器及错误契约；HTTP 还使用其传输实现。因此，适配器尚未完全解耦。`internal/platform/runtime` 通过 fx 装配服务，CLI 入口装配各自使用的适配器。

适配器依赖平台层，反向不行（G28.2）：`internal/platform/**` 的非测试代码不得导入 `internal/adapter/**`，由 `internal/architecture/platform_direction_test.go` 强制；新增反向边即失败，白名单中不再使用的条目也失败。适配器与平台都要读的类型下沉到 `internal/app` 或 `internal/domain`（例：作业时间窗 `domain.DailyWindow`、图片与字幕 OCR 计数快照 `app.ImageProcessorStats`／`app.ImageStoreStats`／`app.SubtitleOCRStats`，适配器以类型别名沿用原名）。白名单 3 个包、4 条：

| 平台包 | 可导入的适配器 | 理由 |
| --- | --- | --- |
| `internal/platform/runtime` | 全部 | 组合根：按配置构建每个适配器并接入 fx 生命周期 |
| `internal/platform/consistency` | `adapter/images`、`adapter/scan` | 作业执行器与 `jelee-cli` 检查／修复共用的装配片段：图片变体探针与 `os.Root` 文件探针 |
| `internal/platform/setupenv` | `adapter/postgres` | `NewPostgresSetup` 是服务与 `jelee-cli setup` 共用的装配片段：读数据库事实与本二进制要求的 schema 版本 |

测试文件不受此限：平台测试可驱动真实适配器验证契约（例如处理器满足遥测数据源接口），不会进入二进制。

领域对象与主要数据表见[领域模型](domain-model.md)；各功能的当前状态以[需求追溯矩阵](requirements-traceability.md)为准。

## 请求管线（G08.1、G08.7）

每个 HTTP 请求依序经过：request-id → panic 恢复 → 访问日志 → 追踪（根 span，响应带 `traceparent`；入站 `traceparent` 不采用，见 G46.6）→ 处理时限 → 请求体上限 → 匿名请求限流 → 路由 → 认证 → 已认证请求限流 → 授权 → 校验。前四步在 `server.go` 的 `boundary` 中完成（Host 白名单、禁止转换、已移除功能与设置向导拦截也在此）；时限、上限与限流在 `request_guard.go`。

与需求原文“……认证 → 授权 → 校验 → 限流”的差异与理由：(1) 授权与校验在各路由处理器内进行，没有统一的中间件位置，因此已认证请求的限流放在认证之后、路由工作之前，被拒请求不会触发任何查询；(2) 没有凭据的请求无从认证，在路由前按客户端地址计数；(3) 请求体上限放在认证前，超大请求体不消耗会话查询。直投、轨道、图片与播放信息豁免限流、时限与请求体上限。限流状态只在单实例内存中，多实例各自计数。Jelee 不带 OpenTelemetry 追踪 SDK，追踪以日志为存储（见[可观测性](observability.md)）。

## 数据与权限

会话令牌使用密码学随机数生成，只把 SHA256 摘要存入 PostgreSQL。会话类型由服务端持久化，Web 会话不能通过更换 User-Agent 获得直投权限。目录与流查询在 SQL 中通过统一权限过滤器下推过滤；没有权限的条目与不存在条目使用相同 404（[ADR 0003](adr/0003-unified-access-filter-in-sql.md)）。各角色可调用的路由见[权限矩阵](permission-matrix.md)。

原媒体以 `os.OpenRoot` 根目录句柄进行只读访问，拒绝逃逸。原文件 Range 投递由标准 HTTP 内容服务处理，不执行外部程序，不改变字节。生产转码、HLS/DASH 和 remux 能力均不实现，正式镜像不含 ffmpeg（[ADR 0007](adr/0007-no-encoder-direct-play-only.md)）。

## 错误与生命周期

所有外部错误使用固定错误码与可本地化的安全消息，不回传路径、连接串或原始数据库错误。日志不记录请求体、令牌、查询字符串与原始底层错误。HTTP 关闭先停止接受连接，再排空请求，最后关闭连接池。后台生命周期必须可取消。

goroutine 泄漏检测（G29.3）不引入第三方依赖：`internal/platform/testutil` 的 `TrackGoroutines(t, 忽略前缀...)` 在测试开始时快照全部 goroutine 栈，测试与其 cleanup 结束后比对，新增且仍在运行的 goroutine 在 2 秒宽限内未退出即失败并打印其栈；测试框架、`runtime.runfinq`／`runCleanups`、`os/signal` 默认忽略。需要在测试中途检查时用 `SnapshotGoroutines(...).Check(t)`。忽略前缀只用于确实应活过测试的 goroutine（如测试替身服务端的连接），不得掩盖被测代码该回收的 goroutine。已接入：HTTP 服务器关闭（含中途断开的流与客户端控制写入器）、作业执行器 `Runner` 与背景工作线 `Background`、`app.RunBackground`、日志路由与转发器（含收集端挂起时关闭）、OTLP 导出器关闭（含截止时间与收集端挂起）。

## 验证与切换

编译、单元与契约测试完成后才记录通过。真实 PostgreSQL、Windows 与 Linux race、真实客户端、前端及性能验收分别记录；跳过不能计为通过。当前保留的上游代码使全仓品牌清理尚未完成；不添加整仓白名单掩盖此状态。

完整替换与一次性重写未采用：前者必须等全部契约和迁移完成，后者无法在缺少等价回归证据时保护既有能力。详见审计和逐项追溯矩阵。

## 掃描觸發生命週期

持久排程與目錄監看由 runtime 隨既有 worker 啟停。排程在短交易內選定到期定義並提交任務；監看使用持久租約、定義版號與根目錄世代，將事件合併成待處理世代，再以同一交易提交掃描及接受世代。兩者共用既有工作容量、管理員資格與掃描意圖驗證。停止服務會取消並等待觀察器結束，再停止工作執行器。詳細契約見 [排程](scan-schedules.md)及 [監看](scan-watch.md)。

## 文档地图

| 主题 | 文档 |
| --- | --- |
| 部署与上手 | [快速开始](quickstart.md)、[部署](deployment.md)、[初始设置](setup-wizard.md)、[备份与还原](backup-restore.md)、[故障排查](troubleshooting.md) |
| 领域与数据 | [领域模型](domain-model.md)、[存储布局](storage-layout.md)、[NFO 兼容性](nfo-compatibility.md)、[图片资产](image-assets.md) |
| API 与权限 | [API 参考](api-reference.md)、[权限矩阵](permission-matrix.md)、[访问控制](access-control.md)、[兼容矩阵](compat-matrix.md)、[安全模型](security-model.md) |
| 运维与可观测性 | [日志](logging.md)、[可观测性](observability.md)、[指标](metrics.md)、[开发者模式](developer-mode.md)、[性能报告](perf-report.md) |
| 开发 | [贡献指南](contributing.md)、[工具链](toolchain.md)、[质量门禁](quality-gates.md)、[Git 与回滚流程](git-workflow.md) |

## 架构决定记录（ADR）

编号 ADR 位于 `docs/adr/`，写法见[贡献指南](contributing.md#架构决定adr)。

| 编号 | 决定 | 状态 |
| --- | --- | --- |
| [0001](adr/0001-external-process-start.md) | 外部工具以 `os.StartProcess`／Windows Job 启动，而非 `os/exec` | 已采纳（E1） |
| [0002](adr/0002-no-redis-cache-boundary.md) | 不引入 Redis；缓存留在进程内存，跨实例协调用 PostgreSQL | 已采纳（E15） |
| [0003](adr/0003-unified-access-filter-in-sql.md) | 统一权限过滤器在 SQL 中下推，隐藏与不存在同样回应 | 已采纳 |
| [0004](adr/0004-compat-stricter-than-upstream.md) | 兼容层 `/compat` 比上游更严格（隐私优先） | 已采纳（E11） |
| [0005](adr/0005-postgresql-only-state.md) | PostgreSQL 是唯一的持久状态，不提供 SQLite 回退 | 已采纳（E13） |
| [0006](adr/0006-migration-version-policy.md) | 每个版本只接受一个确切的 schema，已发布迁移不可修改 | 已采纳（不可修改门禁待建） |
| [0007](adr/0007-no-encoder-direct-play-only.md) | 正式镜像不含 ffmpeg，服务只做原文件直投 | 已采纳 |
| [0008](adr/0008-setup-bootstrap-token.md) | 初始设置向导使用一次性引导令牌 | 已采纳（E14） |
| [0009](adr/0009-access-keywords-time-windows-bulk.md) | 关键字封锁、限制时段、分级代码表与批量授权 | 已采纳 |
| [0010](adr/0010-image-output-formats.md) | 图片输出格式（WebP 用纯 Go 无损编码、AVIF 不提供）与裁切 | 已采纳 |
| [0011](adr/0011-windows-media-tool-confinement.md) | Windows 媒体探测以受限 token＋Job Object 隔离，不采用 AppContainer | 已采纳（Windows 实机验证待拥有者执行） |
| [0012](adr/0012-probe-process-model.md) | 媒体探测采用“每个文件一个受限子进程＋有界 worker”，不用常驻进程池 | 已采纳（记录既有决定） |
| [0013](adr/0013-no-remux-no-keyframe-table.md) | 不提供 Remux（正式与开发者模式皆然），以容器内 seek 索引代替关键帧表 | 已采纳 |
| [0014](adr/0014-compat-wire-identity-and-sdk-contract.md) | 兼容层的 `ProductName` 是上游协议常量 `Jellyfin Server`；输出满足 Kotlin SDK 1.8.12 的必填成员 | 已采纳（第 15 阶段） |
| [0015](adr/0015-compat-delivery-tickets.md) | 兼容层直投与图片路由接受会话绑定的短效票据（`jt1.`），网址不放长期令牌 | 已采纳（第 15 阶段；图片缓存取舍待拥有者确认 E23） |

前端技术选型另见[前端架构决策](frontend-adr.md)（未编号，2026-10-04 采用）。其他已由项目决定的事项（E1–E16）记录在[验证清单](owner-verification-queue.md)的 E 节。
