# ADR 0015：兼容层直投与图片的会话绑定短效票据

- 状态：已采纳（第 15 阶段 S15-2；图片缓存寿命的取舍待拥有者确认，E23）
- 日期：2026-11-29
- 相关需求：G24.2、G24.5、G48.3、G07.4、G47、G10.3、G46.3
- 相关代码：`internal/adapter/compat/ticket.go`、`router.go`、`playback.go`、`images.go`、`library.go`；`internal/adapter/http/compat_tickets.go`（由 `server.go` 的 `newCompat` 接上）；`internal/adapter/postgres/sessions.go` 的 `TicketSession`／`TouchSession` 与 `store.go` 的 `sessionPrincipalColumns`／`sessionLiveSQL`；`internal/platform/logging/devlog.go`；`internal/adapter/media/guard.go`（`enableAudioVbrEncoding`）
- 补充：[ADR 0004](0004-compat-stricter-than-upstream.md) 第 4、5 条（认证方式），不放宽其隐私原则
- 逐项对照：[兼容矩阵](../compat-matrix.md)“驗證”“播放模組”“圖片模組”

## 背景

Jellyfin Android TV 以标头完成登录与 PlaybackInfo，但它的 ExoPlayer（`OkHttpDataSource`）与图片加载器 Coil 使用不带任何标头、也没有拦截器的 HTTP 客户端：主串流网址由 Kotlin SDK 1.8.12 的 `getVideoStreamUrl` 组成（`static=true`、`tag=<MediaSource.ETag>`、`mediaSourceId`，以及 SDK 默认的 `streamOptions={}` 与 `enableAudioVbrEncoding=true`），外挂字幕直接使用 `DeliveryUrl`，海报网址只带 `tag=<ImageTags>`。上游允许这些端点匿名访问，并在 `DeliveryUrl` 里附上长期 `ApiKey`。兼容层要求原生会话（ADR 0004），且从不在它产生的网址里放令牌，`MediaSource` 也没有 `ETag`，因此这些请求全部 401：无法起播、外挂字幕载入失败、首页与媒体库海报全部空白。另外，转换守卫把 SDK 默认的 `enableAudioVbrEncoding=true` 当成转码参数，连带标头的直投请求也是 409。

## 决定

1. **签发**：只在以真实凭据（标头、`ApiKey`／`api_key`）认证的请求中，只为该请求的原生会话签发。PlaybackInfo（在所有 `DeliveryUrl` 都产生之后）、`AdditionalParts` 与 `/Items/{itemId}` 的每个 `MediaSource` 带 `ETag`＝来源票据；同一来源的外挂字幕、提取的内嵌字幕、OCR 字幕、外挂音轨与字型附件的 `DeliveryUrl` 末尾附 `?tag=<同一来源票据>`；所有列表的 `ImageTags`／`BackdropImageTags` 为 `<原 64 位 hex tag>.<图片票据>`。票据永远不能换取新票据：只有直投与图片路由接受票据，而它们不回 JSON。
2. **格式**：`jt1.` + base64url（无填充，严格解码）。来源票据 53 字节（范围 1、到期 4（Unix 秒，大端）、会话 ID 16、来源 ID 16、MAC 16），文本 75 字符；图片票据 37 字节（没有来源），文本 54 字符。MAC＝HMAC-SHA256(会话密钥, `jelee-compat-ticket-v1\0` ‖ MAC 之前的全部字节 ‖ 路由的条目 ID 16 字节) 截断为 128 位，以常数时间比较。条目 ID 不写入票据，只进入 MAC：换到别的条目必然验证失败，票据本身也不透露条目。未知前缀、长度不符、非规范 base64url、范围不符、全 0 的会话或来源 ID 一律无效。
3. **密钥**：会话密钥＝HMAC-SHA256(pepper, `jelee-compat-ticket-key-v1\0` ‖ 会话令牌的 SHA-256)，后者就是数据库已保存的 `sessions.token_hash`。配置了有效主密钥（`JELEE_WEBHOOK_MASTER_KEY`／`_FILE`，与 Webhook、两步验证共用）时 pepper＝HKDF-SHA256(主密钥, info＝`jelee-compat-ticket-pepper-v1`)，否则（含主密钥无效）为固定标签。签发时由请求的令牌计算，验证时以票据中的会话 ID 读出 `token_hash` 再派生。不需要迁移；连同一数据库（并配置同一把主密钥）的所有实例都能互相验证，重启后照常有效。
4. **有效期**：按周期对齐，到期＝(⌊now／T⌋＋2)·T。来源票据 T＝12 小时（有效 12–24 小时，涵盖整部电影加长时间暂停后的拖动与重连），图片票据 T＝24 小时（有效 24–48 小时，海报网址一天内稳定）；同一周期内对同一会话、条目、来源签出的票据逐字节相同。到期只在请求开始时检查；实际有效期不超过会话本身。超过 2T＋5 分钟的“未来”票据无效（容忍实例间时钟误差）。
5. **验证**（只在 GET／HEAD `/Videos/{itemId}/stream[.{container}]`、`…/{mediaSourceId}/Subtitles/{index}[/{startPositionTicks}]/Stream.{format}`、`…/{mediaSourceId}/Audio/{index}/Stream.{format}`、`…/{mediaSourceId}/Attachments/{index}` 与 `/Items/{itemId}/Images/{imageType}[/{imageIndex}]`；`/Audio/{itemId}/stream*` 与其他所有路由不接受）：请求带任何凭据（含格式错误的）时一律以凭据为准，凭据无效不退回票据。否则 `tag` 必须恰好一个值（图片取第一个点号之后），先检查格式、到期、路由条目与来源绑定（路径的 `{mediaSourceId}` 或串流 query 的 `MediaSourceId`），全部不查数据库；再以会话 ID 查询会话——与令牌查询共用同一组列与“可用会话”条件（撤销、到期、停用、删除、分享有效），另限原生会话、非分享访客——以该会话的 `token_hash` 验 MAC；只有 MAC 成立后才记录最后使用时间与地址、执行客户端管控（会话登记的标签与该会话令牌的同一个 `api_key_fingerprint`）、建立统一权限过滤器的请求范围与访问日志身份。以来源票据认证的请求只能取票据的来源（省略 `MediaSourceId` 时的默认版本也一样）。之后的授权、隐藏状态、并发与带宽上限、撤销断流与带凭据的请求完全相同。所有拒绝都是空主体 401；查询失败与客户端管控的回应同令牌查询（503、403、429＋`Retry-After`）。
6. **图片缓存**：复合 tag 的 hex 部分保持原含义，管线仍以它判定长缓存（等于原图 SHA-256 时 `private, max-age=31536000, immutable`）与 304；带凭据的客户端送复合 tag 也一样。回应仍为 `private`，`Vary` 不变。取 `tag` 第一个点号之前的部分只在开启票据时进行；关闭时（第 8 条）`tag` 照引入票据之前的方式整个读取，复合 tag 不是内容 tag，回应为 `private, no-cache, must-revalidate`。
7. **日志**：服务端从不记录票据、`tag` 值、令牌或 `token_hash`；存取、媒体与追踪日志本来就不记 query string；开发者模式正文日志把 `jt1.` 票据（`ETag`、`DeliveryUrl` 的 `tag`、图片 tag 点号之后、一般文字中）换成 `[redacted]`。
8. **停用开关**：`compatDeliveryTickets`（配置文件）／`JELEE_COMPAT_DELIVERY_TICKETS`（环境变量，优先）默认开启，启动时校验（非布尔值即启动错误）。关闭时不签发也不接受任何票据，线上格式与行为与引入票据之前逐字节相同。
9. **附带修正**：上游 SDK 默认的 `enableAudioVbrEncoding=true`（以及空值、JSON `null`）不再视为转换请求，其他值仍 409（见[直投](../direct-delivery.md#拒绝清单来源g103)）；否则 SDK 组成的直投网址不论有无凭据一律 409。

## 理由

- 只有票据能同时满足：网址里不放长期令牌、条目 ID 不是访问凭据（G48.3）、不可见内容不外泄、撤销立即生效，并且让不带标头的播放器可用。上游的 `?ApiKey=<长期令牌>` 与匿名访问都违反前三项。
- 由 `token_hash` 派生密钥不需要新的密钥配置或迁移，默认就能用，重启与多实例都有效，会话结束即失效；配置主密钥即可封闭数据库备份外泄的残余风险。每进程随机密钥不支持文档化的多实例部署；服务器 ID 是公开值，不能当密钥；在数据库保存随机服务器密钥需要一个迁移，备份外泄时照样能伪造，不值得。
- 票据只出现在已经过统一过滤的回应里（G48.3），每次使用都重新查询会话、授权与客户端管控，所以 ADR 0004 第 5 条的精神不变，只是“需要登录”扩充为“需要登录，或持有登录会话签发、随会话失效的短效票据”。

## 代价

- 网址里带 12–48 小时有效、限定单一来源或单一条目图片的凭据：反向代理若记录查询串、客户端 logcat 或崩溃报告都可能记下它（建议代理日志不记查询串，见[部署](../deployment.md#反向代理g373)）。暴露范围远小于上游放进网址的长期 `ApiKey`。
- **E23（待拥有者确认）**：所有兼容客户端（包括会带标头的）的图片网址每 24 小时变化一次，客户端以网址为键的图片缓存寿命由一年降为一到两天，每台设备每天最多重新下载一次可见海报；列表 JSON 每个图片 tag 多 55 个字符（每页 100 个条目约多 30 KB 未压缩）。不接受时可用停用开关关闭票据（Android TV 海报会回到空白）。
- 未配置主密钥时，持有数据库备份者可为备份当时仍有效的会话伪造票据，在会话到期前读取该用户看得到的媒体原档与图片（仍不能调用任何 JSON 接口、不能取得令牌）。对策：配置主密钥；备份外泄后撤销全部会话。轮换主密钥只让尚未到期的票据失效（客户端重新请求 PlaybackInfo 或列表即恢复）；多实例的主密钥不一致会导致跨实例 401。
- 不回送 `ETag`、自行组字幕网址又不带凭据的客户端仍然 401；暂停超过来源票据有效期后再拖动会 401，需要重新播放（客户端会重新请求 PlaybackInfo）。
- 每个票据请求一次主键查询，与带标头请求的令牌查询成本相同；伪造的票据也要一次查询（与乱猜 `api_key` 相同），128 位 MAC 无法暴力破解，不另设限流。

## 守门

- `internal/adapter/compat/ticket_test.go`：`TestTicketFormat`、`TestTicketRejectsTampering`、`TestTicketExpiryWindow`
- `internal/adapter/compat/ticket_delivery_test.go`：`TestDeliveryTicketsAndroidTVReplay`、`TestDeliveryTicketsExtractedTracks`、`TestDeliveryTicketsAdditionalParts`、`TestDeliveryTicketRefusals`、`TestDeliveryTicketsOnlyOnDeliveryRoutes`（逐条走访全部路由，只有第 5 条列出的路由接受票据）、`TestDeliveryTicketsDisabledByDefault`、`TestPlaybackInfoTicketsGolden`（黄金文件 `playback_info_tickets.json`）、`TestImageTicketsReplay`；`playback_test.go` 的 `TestVideoStreamAcceptsKotlinSDKStreamURL`
- `internal/adapter/media/guard_params_test.go`：`TestGuardAcceptsUpstreamDefaultAudioVbrEncoding`
- `internal/platform/logging/devlog_test.go`：`TestMaskSecretsRedactsDeliveryTickets`
- `internal/adapter/http`：`TestTicketRequestsMatchAPIKeyFingerprintRules`、`TestCompatTicketSessionRecordsOnlyVerifiedTickets`、`TestCompatTicketPepper`；`internal/platform/config`：`TestCompatEnvironment`
- 真实 PostgreSQL：`TestTicketSessionIntegration`、`TestCompatDeliveryTicketsPostgres`、`TestCompatImagesPostgres`、`TestCompatPlaybackPostgres`、`TestPlaybackSelectionHTTPPostgres`
