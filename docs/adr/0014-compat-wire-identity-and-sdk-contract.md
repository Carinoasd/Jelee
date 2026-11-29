# ADR 0014：兼容层的上游协议常量与 SDK 必填成员

- 状态：已采纳（第 15 阶段 S15-2）
- 日期：2026-11-29
- 相关需求：G24.3、G24.5（并涉及 G24.1、G24.2、G10.4）；需求原文“二、命名与兼容边界”
- 相关代码：`internal/adapter/compat/`（`wire.go`、`system.go`、`users.go`、`library.go`、`collections.go`、`sdk_contract_test.go`）
- 相关决定：[ADR 0004](0004-compat-stricter-than-upstream.md)、[ADR 0007](0007-no-encoder-direct-play-only.md)
- 逐项对照：[兼容矩阵](../compat-matrix.md)

## 背景

需求原文“二、命名与兼容边界”：

> 允许保留旧名称的位置（须集中隔离并加入扫描白名单 `tools/brand-scan/allowlist.txt`）：Jellyfin/Emby 协议兼容 DTO、JSON 字段、HTTP 路由、请求头、客户端识别字符串……
>
> 用户直接看到的产品名称以 Jelee 为方向，但不为此阻挡功能开发。

G24.3 要求“旧 JSON 字段、ID 形态、大小写与必要请求头保持一致”，G24.5 要求以黄金 JSON 文件做契约测试。

1. Jellyfin Kotlin SDK（`org.jellyfin.sdk`；Jellyfin Android TV、官方 Android、Findroid 使用）在添加服务器时读取 `/System/Info/Public`。`RecommendedServerDiscovery` 把 `ProductName` 不等于 `Jellyfin Server` 的服务器记为 `InvalidProductName`、评分 BAD；Android TV、官方 Android 与 Findroid 都只接受 GREAT／GOOD。兼容层原来回 `Jelee Server`（`/System/Ping` 也是），这些客户端无法添加服务器。
2. SDK 1.8.12（以 10.11.11 的 OpenAPI 生成）用 kotlinx.serialization 解码（`explicitNulls=false`、`coerceInputValues=true`、`ignoreUnknownKeys=true`）：非空且没有默认值的成员是必填，缺少或为 null 时整个响应解码失败；必填枚举成员的未知值同样失败；`Int` 为 32 位。兼容层按“上游可为 null 的成员省略”的原则省略了 SDK 中非空的成员：`UserPolicy` 的 `InvalidLoginAttemptCount`、`LoginAttemptsBeforeLockout`、`MaxActiveSessions`、`RemoteClientBitrateLimit`，`MediaStream.IsInterlaced`，以 `omitempty` 省去 false 的 `IsHearingImpaired`、`IsTextSubtitleStream`、`SupportsExternalStream`，`MediaSourceInfo.TranscodingSubProtocol`，`ChapterInfo.ImageDateModified`。结果是 SDK 客户端的登录（UserDto）、条目详情与 PlaybackInfo 全部解码失败。码率以 int64 输出且没有上限，超出 int32 时同样无法解码。
3. 当时没有任何测试拿线上格式对照 SDK 模型，黄金文件里也没有章节，`ChapterInfo` 从未被检查。

## 决定

1. `ProductName` 与 `/System/Ping` 的值是上游协议常量 `Jellyfin Server`，集中在 `wire.go`；品牌名只在 `ServerName`（`Jelee`），客户端界面显示的是 `ServerName`。`Version` 仍为协议版本 `10.11.0`，SDK 评分为 GOOD（`OutdatedServerVersion`）。
2. 兼容层输出的每个 DTO 必须满足 Jellyfin Kotlin SDK 1.8.12 模型的必填成员。没有 Jelee 来源的必填成员填上游默认值：`UserPolicy` 的 `InvalidLoginAttemptCount`=0、`LoginAttemptsBeforeLockout`=-1、`MaxActiveSessions`=0、`RemoteClientBitrateLimit`=0（上游对未设置值的表示；不反映服务器实际的失败计数、锁定门槛、会话与码率上限，这些仍由服务器执行且不公开）；`MediaStream.IsInterlaced`=false（探测不记交错扫描）；`IsHearingImpaired`、`IsTextSubtitleStream`、`SupportsExternalStream` 总是输出，`IsTextSubtitleStream` 由字幕格式决定、与是否直投无关；`MediaSourceInfo.TranscodingSubProtocol`=`http`；`ChapterInfo.ImageDateModified`=`0001-01-01T00:00:00.0000000Z`。后两者用只会输出这一个值的类型表示，零值即唯一值，任何构造路径都送不出空字符串。
3. `TranscodingSubProtocol` 不是转码能力：上游每个来源都带这个默认值，没有 `TranscodingUrl` 时它不描述任何转换。兼容层仍不输出 `TranscodingUrl`、`TranscodingContainer`、`TranscodeReasons`，`SupportsTranscoding`／`SupportsDirectStream` 仍为 false，ADR 0007 不变；`hls` 永远不出现。
4. SDK 的 `Int` 成员为 32 位：码率超出 int32 时省略（上游 C# 同为 `int?`），缺少只是未知，超出则整个响应无法解码。
5. `sdk_contract_test.go` 以 SDK 1.8.12 的模型表（`sdkModels`）与黄金文件对照表（`goldenModels`／`goldenExempt`）检查：全部黄金文件逐层满足必填成员（存在、非 null、类型、必填枚举值、32 位整数、UUID 形态），新黄金文件必须登记模型或豁免理由；每个模型至少出现在一个黄金文件里，否则须在 `goldenUncovered` 写明由哪些测试覆盖；`-update` 写入前同样检查，有问题即停止；各 DTO 零值不会丢失必填成员，表内每个模型都要有对应的线上类型；公开系统信息通过 SDK 服务器探索评分。新增 DTO 或路由时在这两张表登记。

## 理由

- 需求允许协议兼容 DTO、JSON 字段与客户端识别字符串保留旧名称（brand-scan 以目录白名单豁免 `internal/adapter/compat/`）；`ProductName` 是客户端用来识别服务器类型的字符串，不是展示给用户的品牌名。用户看到的服务器名称 `ServerName` 仍是 Jelee，满足“用户直接看到的产品名称以 Jelee 为方向”。
- G24.3 要求旧 JSON 字段保持一致；对 SDK 来说缺少必填成员不是“null”，而是整个响应无法解码。上游 C# 把这些成员定义为带默认值的值类型并总是输出，按“可为 null 就省略”处理是误读。
- 固定值不公开任何服务器设置，也不改变服务器行为；被省略的码率只让客户端少一个提示，不影响播放。
- 契约以 SDK 源码中的生成模型为准，可以逐成员核对，不依赖手工观察客户端行为；真实客户端验证（G24.5）仍须另做。

## 代价

- `ProductName` 不再写 Jelee；用户看到的仍是 `ServerName`。
- `MaxActiveSessions`=0、`RemoteClientBitrateLimit`=0 对会解读它们的客户端意味着“不限”；真正的限制仍在服务器端执行。
- 交错片源也报 `IsInterlaced`=false，直到探测记录 `field_order`（需探测升版）。
- 每个 SDK 版本的必填成员可能变化，模型表要随目标 SDK 维护。SDK 1.9 以上（Jellyfin 12 API）要求服务器 ≥ 12.0，并新增必填成员 `MediaStream.IsOriginal`；不在本 ADR 范围，提升协议版本前须另行决定并补一份 1.9 模型表。

## 守门

- `internal/adapter/compat/sdk_contract_test.go`：`TestGoldenResponsesDecodeWithSDK`、`TestGoldenResponsesCoverSDKModels`、`TestSDKRequiredMembersAreUnconditional`、`TestPublicSystemInfoPassesSDKDiscovery`、`TestMediaSourceDropsOutOfRangeBitRates`、`TestKotlinIntRange`、`TestTextSubtitleFlagFollowsFormat`；黄金比对 `TestGoldenResponses` 与 `checkGolden` 在比对或 `-update` 前调用 `assertSDKDecodable`。
- `TestLibraryNeverOffersTranscoding` 与播放测试的 `assertNoTranscoding`：`TranscodingSubProtocol` 只能是 `http`，转码地址与容器成员不得出现；真 PG 的 `TestCompatPlaybackPostgres` 同样禁止 `hls`。
- `make brand-scan-incremental`：`Jellyfin` 字样只允许出现在 `internal/adapter/compat/` 等白名单目录。
