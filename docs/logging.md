# 日志（G46）

本文说明 Jelee 的运行日志、访问日志、安全日志、慢查询日志、媒体日志、任务日志、崩溃日志、审计日志的输出位置、配置、脱敏规则、保留与查询方式，以及尚未完成的部分。内容按 2026-10-06 的代码核对：`internal/platform/logging/`、`internal/platform/config/logging.go`、`internal/adapter/http/server.go`（`boundary`）、`internal/adapter/http/access_log.go`、`internal/adapter/http/logging_admin.go`、`internal/adapter/postgres/log_settings.go`、`cmd/jelee-cli/logs.go`、`internal/adapter/postgres/audit.go`、`internal/diag/`。日志与追踪的串联（traceId、spanId、采样、Loki 查询示例）见[可观测性](observability.md)；诊断命令与运维错误码见[故障排查](troubleshooting.md)。

## 日志分类

| 类别 | 去向 | 内容 | 能否被日志级别关闭 |
| --- | --- | --- | --- |
| 运行日志 | stdout 和／或日志文件（JSON） | 组件事件、错误码、耗时、追踪 ID；只允许白名单字段 | 可以，按全局或组件级别 |
| HTTP 访问日志 | 同上，组件 `http` | 每个请求一条 `request completed`：方法、路由样式、状态码、耗时、响应字节、`requestId`／`traceId`／`spanId`、`userId`／`clientId`／`deviceId`、媒体请求标记；panic 另写一条 ERROR（含遮罩后的堆栈） | 可以（INFO） |
| 安全日志 | 同上，组件 `security`（强制范围） | 登录失败、账号锁定、登录限速、被屏蔽客户端、越权 403、CSRF 失败、SSRF 拦截、开发者模式变更、试图关闭审计日志 | **不能**调低或关闭 |
| 慢查询日志 | 同上，组件 `db` | 超过阈值的 SQL 语句样板（不含参数与字面值）、耗时、行数、结果 | 可以（WARN） |
| 媒体日志 | 同上，范围 `media` | 每次通过认证的直投一条：结束方式（完成、客户端断开、写入超时、读档失败、会话撤销、拒绝）、Seek（Range 命中 206）、首个请求偏移、If-Range 命中与否、拒绝的错误码；只写来源 ID | 可以（完成与断开为 DEBUG，写入超时与撤销 INFO，读档失败与服务端拒绝 WARN） |
| 任务日志 | 同上，组件 `jobs`（及任务自己的范围） | 任务开始、每分钟一条进度（`count`／`total`／`progress`）、完成；背景工作每次执行一条；全部带 `taskId`／`jobRunId`／`kind` | 可以（进度与完成 INFO，背景执行 DEBUG） |
| 崩溃日志 | 同上，组件 `system`，另存崩溃归档目录 | 进程级 panic、HTTP 请求 panic、上次进程未恢复的崩溃：类型与遮罩后的堆栈，归档文件名 | 可以（ERROR） |
| 审计日志 | PostgreSQL 表 `audit_logs`（只追加） | 管理操作、权限变更、安全事件（登录失败、锁定、开发者模式变更等），含操作者、来源地址、前后状态（已脱敏）、`request_id` | **不能**，与业务变更在同一事务写入 |

## 输出与配置（G46.1、G46.2）

日志使用标准库 `log/slog`。进程启动时按配置打开日志路由，失败时向 stderr 写 `Jelee logging: …` 并退出。配置可以写在 `JELEE_CONFIG` 指向的配置文件的 `"logging"` 段，环境变量覆盖配置文件：

| 环境变量 | 配置文件键 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `JELEE_LOG_LEVEL` | `level` | `info` | `debug`、`info`、`warn`（`warning`）、`error`；默认不会是 DEBUG |
| `JELEE_LOG_COMPONENTS` | `components` | 空 | 按组件设置级别，如 `scan=debug,http=warn`；设置后整体替换配置文件中的值 |
| `JELEE_LOG_FORMAT` | `format` | `json` | `json` 或 `console`（`time LEVEL msg k=v`，便于开发时阅读）；只影响 stdout，文件始终是 JSON |
| `JELEE_LOG_OUTPUT` | `output` | `stdout` | `stdout`（容器部署）、`file` 或 `both` |
| `JELEE_LOG_FILE` | `file.path` | 空 | 日志文件的绝对路径；`output` 为 `file` 或 `both` 时必填 |
| `JELEE_LOG_MAX_SIZE_MB` | `file.maxSizeMB` | 100 | 0–10240，0 表示不按大小轮转 |
| `JELEE_LOG_ROTATE_HOURS` | `file.rotateHours` | 24 | 0–744，0 表示不按时间轮转 |
| `JELEE_LOG_MAX_BACKUPS` | `file.maxBackups` | 7 | 0–1000，保留的轮转备份数 |
| `JELEE_LOG_COMPRESS` | `file.compress` | `true` | 轮转备份是否 gzip 压缩 |
| `JELEE_LOG_BUFFER_ENTRIES` | `bufferEntries` | 4096 | 0–1048576，每个输出的异步队列长度 |
| `JELEE_LOG_IP_MODE` | `ipMode` | `redact` | `redact` 删除客户端 IP；`mask` 保留 IPv4 /24 或 IPv6 /48；没有写完整地址的选项（只有开发者模式的 `relax_public_ip_hiding` 能临时写出，见下文） |
| `JELEE_LOG_PATH_MODE` | `pathMode` | `redact` | `redact` 删除路径；`relative` 对位于 `pathRoots` 下的路径只输出相对路径 |
| `JELEE_LOG_PATH_ROOTS` | `pathRoots` | 空 | 用系统路径分隔符分隔的绝对路径，最多 64 个 |
| `JELEE_TRACE_SAMPLE_RATE` | `traceSampleRate` | 0.1 | 0–1，只影响 span 记录，普通日志从不采样 |
| `JELEE_TRACE_EXPORTER`、`JELEE_TRACE_OTLP_*` | 顶层 `tracing.*` | `none` | 可选的 OTLP 追踪导出，导出的 span 与 span 记录同一采样；见[可观测性](observability.md#otlp-匯出) |
| `JELEE_DB_SLOW_QUERY_MS` | `slowQueryMs` | 500 | 0–600000，慢查询日志阈值（毫秒），0 关闭 |
| `JELEE_LOG_CRASH_DIR` | `crashDir` | 日志文件所在目录下的 `crash/` | 崩溃归档目录（绝对路径，不存在时以 0700 建立）；只输出 stdout 且未设定时不归档 |
| `JELEE_LOG_CRASH_KEEP` | `crashKeep` | 20 | 0–1000，保留的崩溃报告数，超出时删最旧的；0 关闭归档（崩溃记录照写日志） |

配置校验失败时，错误信息不包含配置值。

组件（级别范围）：G46.2 的 13 个 `http`、`auth`、`access`、`scan`、`probe`、`nfo`、`images`、`jobs`、`webhook`、`compat`、`media`、`db`、`gc`，加上 `system`（启动自检、进程生命周期）；另有两个**强制范围** `security` 与 `audit`（见下文 G46.10）。代码中使用的其他组件名是别名，按所属范围过滤，日志中照原样写出：

| 别名 | 范围 |
| --- | --- |
| `ignore` | `scan` |
| `metrics` | `db` |
| `webhooks` | `webhook` |
| `playback`、`watch_stats`、`subtitle_ocr`、`matroska` | `media` |
| `client_control`、`share` | `access` |
| `accounts`、`setup` | `auth` |
| `devmode` | `security` |
| `selfcheck` | `system` |

`JELEE_LOG_COMPONENTS` 或配置文件中给 `audit`、`security`（或别名 `devmode`）设级别会被拒绝启动（`audit and security log levels cannot be configured`）。

### 外部转发（G46.1）

每条 JSON 记录（与日志文件同一份：已脱敏，字段相同）可以同时转发到 syslog、Loki 与 OTLP/HTTP（OpenTelemetry Collector），最多 8 个目的地，默认全部关闭。转发器与文件、stdout 一样走各自的有界队列，请求路径只做一次入队，收集器变慢、离线或拒收都不会让请求等待。

配置写在 `logging.forwarders[]`，或用环境变量（每种至多一个，环境变量给出的种类会替换配置文件里同种类的全部条目）。密码与 token 不能写在配置文件里，只能用环境变量或 `*File`（配置文件写文件路径，≤ 4 KiB，去掉首尾空白）。只设了某一种的选项却没有设它的开关项（syslog 的 `ADDRESS`、Loki 的 `URL`、OTLP 的 `ENDPOINT`）、认证只给一半、同时给两种认证、凭证用明文 http 送往非环回主机、OTLP 明文 http 送往环回 IP 以外的地址，都会拒绝启动，错误信息不含配置值。

| 环境变量（`JELEE_LOG_FORWARD_` 之后） | 配置文件键 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `SYSLOG_ADDRESS` | `address` | 空 | 开关。`host:port`，或 `unix`／`unixgram` 的绝对路径 |
| `SYSLOG_NETWORK` | `network` | `udp` | `udp`、`tcp`、`tls`（RFC 5425，系统根证书或 `caFile`）、`unix`、`unixgram`；Windows 上 `unix*` 拒绝启动 |
| `SYSLOG_FACILITY` | `facility` | `local0` | `user`、`daemon`、`auth`、`authpriv`、`local0`–`local7` |
| `SYSLOG_APP_NAME`／`SYSLOG_HOSTNAME` | `appName`／`hostname` | `jelee`／本机主机名 | RFC 5424 的 APP-NAME 与 HOSTNAME |
| `SYSLOG_FRAMING` | `framing` | `octet-counting` | 流式连接的分帧：`octet-counting`（RFC 6587）或 `newline`；数据报每条一个包 |
| `LOKI_URL` | `url` | 空 | 开关。基础地址（自动补 `/loki/api/v1/push`，可带反向代理前缀）；`http` 或 `https`，不能含用户信息、查询或片段 |
| `LOKI_USERNAME`＋`LOKI_PASSWORD`（或 `_PASSWORD_FILE`） | `username`＋`passwordFile` | 空 | 基本认证，两项必须同时给 |
| `LOKI_BEARER_TOKEN`（或 `_BEARER_TOKEN_FILE`） | `bearerTokenFile` | 空 | Bearer 认证；与基本认证互斥 |
| `LOKI_TENANT_ID` | `tenantId` | 空 | 多租户 Loki 的 `X-Scope-OrgID` |
| `LOKI_SERVICE` | `service` | `jelee` | 标签 `service` 的值 |
| `OTLP_ENDPOINT` | `endpoint` | 空 | 开关。Collector 的基础地址，自动补 `/v1/logs`（已以它结尾则不补，可带反向代理前缀）；不能含用户信息、查询或片段 |
| `OTLP_HEADERS`（或 `_HEADERS_FILE`） | `headersFile` | 空 | 每次推送附带的标头（认证、租户），写成 `名称=值,名称=值`，值按百分号编码解码（同 `OTEL_EXPORTER_OTLP_HEADERS`）；文件里也可以一行一个，≤ 16 KiB。最多 16 个、合计 8 KiB，不能覆写 `Content-Type`、`Content-Encoding`、`Host`、`User-Agent` 等；标头多半是令牌，配置文件只能写文件路径 |
| `OTLP_INSECURE` | `insecure` | `false` | 允许明文 `http://`，**只限环回 IP 字面值**（`127.0.0.0/8`、`[::1]`，不接受 `localhost`）；其余一律 `https://`，`https` 配 `insecure` 拒绝启动 |
| `SYSLOG_`／`LOKI_`／`OTLP_` 加 `CA_FILE` | `caFile` | 空 | PEM 文件（可含多张 CA 证书），设定后只信任这些证书、不再用系统根证书；只用于 syslog `tls`、Loki 与 OTLP 的 `https`，其他网络或 `http` 拒绝启动；文件不存在、读不了、不是纯证书 PEM（例如混入私钥）也拒绝启动 |
| `SYSLOG_`／`LOKI_`／`OTLP_` 加 `NAME` | `name` | 种类名 | 指标标签 `destination`，1–32 个小写字母、数字、`-`、`_`；重名自动加序号 |
| `SYSLOG_`／`LOKI_`／`OTLP_` 加 `QUEUE_ENTRIES` | `queueEntries` | 4096 | 该目的地自己的队列长度，1–1048576 |
| `SYSLOG_`／`LOKI_`／`OTLP_` 加 `BATCH_SIZE` | `batchSize` | 100 | 每次推送最多条数，1–10000（也受每批 1 MiB 限制） |
| `SYSLOG_`／`LOKI_`／`OTLP_` 加 `BATCH_INTERVAL_MS` | `batchIntervalMs` | 1000 | 记录最多等多久凑批，10–60000 |
| `SYSLOG_`／`LOKI_`／`OTLP_` 加 `TIMEOUT_MS` | `timeoutMs` | 10000 | 一次连接或推送的上限，≤ 120000 |

**syslog 消息**：RFC 5424，`<PRI>1 时间戳 主机名 jelee 进程号 组件 - BOM+JSON`。PRI＝facility×8＋severity（DEBUG→7、INFO→6、WARN→4、ERROR→3），时间戳取记录自己的时间（UTC，微秒），MSGID 是记录的 `component`，没有结构化数据，MSG 是完整的 JSON 记录，因此收集器可以直接解析所有字段。数据报每条一个包（超过 32 KiB 的记录丢弃并计数）；流式连接断开后在下一批自动重连。

**Loki 推送**：`POST /loki/api/v1/push`，`{"streams":[{"stream":{"service","component","level"},"values":[["<unix 纳秒>","<JSON 记录>"]]}]}`；同一批按 `component`＋`level` 分流、流内按时间排序。`component` 只允许 32 字符内的标识符（否则 `unknown`），`level` 是 `debug`／`info`／`warn`／`error`。其他字段留在日志行里，用 LogQL 的 `| json` 取出。TLS 一律校验证书：默认用系统根证书，设了 `caFile` 就只信任该文件里的证书（自签或内部 CA 的收集器用它），没有关闭校验的选项；不跟随重定向（避免把凭证带到别处）。

**OTLP 推送**：`POST <endpoint>/v1/logs`，OTLP/HTTP **protobuf** 编码（`Content-Type: application/x-protobuf`）、gzip 压缩，一批一个请求（`ExportLogsServiceRequest`，一个 Resource、一个 Scope）。每条 JSON 记录对应一条 LogRecord：

| JSON 字段 | LogRecord |
| --- | --- |
| `msg` | `body`（字符串） |
| `level` | `severity_number`＝slog 级别＋9（DEBUG→5、INFO→9、WARN→13、ERROR→17，`INFO+2` 之类按偏移，限制在 1–24）；`severity_text` 是原样的级别名 |
| `time` | `time_unix_nano`；`observed_time_unix_nano` 是转发器打包的时间 |
| `traceId`（32 位十六进制）＋`spanId`（16 位） | `trace_id`／`span_id`，与日志文件、追踪导出（[可观测性](observability.md#otlp-匯出)）的识别码相同；格式不对或全零时留作普通属性，没有 `traceId` 时 `spanId` 也留作属性 |
| 其他字段 | 同名属性，按记录中的顺序；数字是 int／double、布尔是 bool、`null` 是空值，slog 分组是 kvlist、数组是 array |

Resource 只有 `service.name=jelee` 与 `service.version`（构建版本），Scope 是 `github.com/MoYuanCN/Jelee/internal/platform/logging`＋同一版本；不读 `OTEL_RESOURCE_ATTRIBUTES`、`OTEL_SERVICE_NAME`、主机名或进程信息，`OTEL_EXPORTER_OTLP_*` 也不能改变端点、标头、压缩或超时。属性就是已脱敏记录的字段，不会比日志文件多任何信息（`TestSensitiveSamplesDoNotReachOTLPCollector` 扫描请求字节零命中）。连接比照追踪导出：不使用 `HTTP_PROXY` 等环境代理、不跟随重定向（标头里的令牌不会被带到别处）、TLS 1.2 以上并校验证书（系统根证书或 `caFile`），没有关闭校验的选项。只有服务器 `jelee` 链接 OTLP 编码（`internal/platform/logging/otlplog`），`jelee-cli`、`jelee-migrate` 不链接；配置检查在 `internal/platform/logging`，三个程序都会拒绝半套配置。

**队列、重试与丢弃**：

- 请求路径的 `Write` 只复制记录并入队；队列满时丢弃新记录并计数，绝不阻塞。超过 256 KiB（数据报 32 KiB）的记录丢弃并计数，不截断 JSON。
- 一批推送失败（连不上、超时、证书不被信任、HTTP 429／408／5xx）时，指数退避（0.5 秒起，上限 30 秒，带抖动，`Retry-After` 优先，最长 60 秒）重试同一批，最多 8 次，用尽后整批丢弃并计数。Loki 或 OTLP Collector 回 400／401／403／413 等其他 4xx（条目过旧、过长、认证错误、请求过大）或 3xx（重定向不跟随）重试无用，整批丢弃并计数，不重试。OTLP 的 2xx 部分成功（`partial_success`）视为已送达。
- 投递从正常变为失败、再恢复时，行程 stderr 各写一行 `Jelee log forwarder <名称>: delivery failing (<类别>)`／`delivery recovered`，类别是固定词（`network`、`timeout`、`tls`、`status 503`、`rejected 400`），不含地址、凭证或记录内容。
- 关机时 `Flush`／`Close` 有 5 秒期限（调用方给了期限则以它为准）：在期限内尽力把已入队的记录送出，送不出的计入丢弃，不会因收集器离线而卡住关机。
- 投递是至少一次：一批中途失败重试时，收集器可能收到重复记录；TCP 对端关闭后的第一次写入可能被内核吞掉，那条记录可能丢失而不报错。

**指标**（见 [metrics](metrics.md)）：三种目的地共用 `jelee_logging_forward_dropped_total{destination}`、`jelee_logging_forward_failures_total{destination}`、`jelee_logging_forward_sent_total{destination}`；默认告警 `JeleeLogForwardDropped`。原有的 `jelee_logging_records_dropped_total` 只统计路由器入口队列（stdout、文件、各转发器前的缓冲）满了的丢弃；转发器前的缓冲丢弃同时计入该目的地的 `forward_dropped`。

Loki 示例（环境变量，凭证走 Docker／systemd 的文件机密）：

```
JELEE_LOG_FORWARD_LOKI_URL=https://loki.example.org
JELEE_LOG_FORWARD_LOKI_USERNAME=jelee
JELEE_LOG_FORWARD_LOKI_PASSWORD_FILE=/run/secrets/loki_password
JELEE_LOG_FORWARD_LOKI_TENANT_ID=home
JELEE_LOG_FORWARD_LOKI_SERVICE=jelee-prod
```

等价的配置文件片段：

```json
{"logging": {"forwarders": [
  {"kind": "loki", "url": "https://loki.example.org", "username": "jelee",
   "passwordFile": "/run/secrets/loki_password", "tenantId": "home", "service": "jelee-prod"},
  {"kind": "syslog", "network": "tcp", "address": "syslog.example.org:514", "facility": "local0"}
]}}
```

收集器用自签证书或内部 CA 时，把 CA 证书（PEM）挂进容器，指给 `caFile`：

```
JELEE_LOG_FORWARD_SYSLOG_ADDRESS=syslog.internal:6514
JELEE_LOG_FORWARD_SYSLOG_NETWORK=tls
JELEE_LOG_FORWARD_SYSLOG_CA_FILE=/run/secrets/log-ca.pem
JELEE_LOG_FORWARD_LOKI_URL=https://loki.internal
JELEE_LOG_FORWARD_LOKI_CA_FILE=/run/secrets/log-ca.pem
```

```json
{"logging": {"forwarders": [
  {"kind": "loki", "url": "https://loki.internal", "caFile": "/run/secrets/log-ca.pem"},
  {"kind": "syslog", "network": "tls", "address": "syslog.internal:6514", "caFile": "/run/secrets/log-ca.pem"}
]}}
```

查询：`{service="jelee-prod", component="http", level="error"} | json | status >= 500`。仍然保留 stdout 或文件输出时，`jelee-cli logs` 与诊断导出照常可用。

OTLP 示例（经 OpenTelemetry Collector 转到 Loki、Elasticsearch 等任意后端；令牌放在文件机密里）：

```
JELEE_LOG_FORWARD_OTLP_ENDPOINT=https://otel-collector.internal:4318
JELEE_LOG_FORWARD_OTLP_HEADERS_FILE=/run/secrets/otlp_headers
JELEE_LOG_FORWARD_OTLP_CA_FILE=/run/secrets/collector-ca.pem
```

`/run/secrets/otlp_headers`（一行一个，值中的逗号写成 `%2C`）：

```
Authorization=Bearer <collector-token>
X-Scope-OrgID=home
```

等价的配置文件片段：

```json
{"logging": {"forwarders": [
  {"kind": "otlp", "endpoint": "https://otel-collector.internal:4318",
   "headersFile": "/run/secrets/otlp_headers", "caFile": "/run/secrets/collector-ca.pem"}
]}}
```

Collector 端（`otelcol-contrib`，OTLP/HTTP 接收并验 Bearer 令牌，转送 Loki；与追踪导出可共用同一个 Collector 与接收端口）：

```yaml
extensions:
  bearertokenauth:
    token: ${env:COLLECTOR_TOKEN}
receivers:
  otlp:
    protocols:
      http:
        endpoint: 0.0.0.0:4318
        auth:
          authenticator: bearertokenauth
        tls:
          cert_file: /etc/otelcol/collector.pem
          key_file: /etc/otelcol/collector-key.pem
processors:
  batch: {}
exporters:
  otlphttp/loki:
    endpoint: https://loki.internal/otlp
service:
  extensions: [bearertokenauth]
  pipelines:
    logs:
      receivers: [otlp]
      processors: [batch]
      exporters: [otlphttp/loki]
```

同机测试可以不设 TLS：Collector 只听 `127.0.0.1:4318`，Jelee 设 `JELEE_LOG_FORWARD_OTLP_ENDPOINT=http://127.0.0.1:4318`、`JELEE_LOG_FORWARD_OTLP_INSECURE=true`。在 Collector 加 `debug` exporter（`verbosity: detailed`）可以逐条看到 `SeverityNumber`、`TraceId`、`SpanId` 与属性。

### 运行时调整级别（G46.2）

管理员可以不重启地调整全局级别或单个范围的级别：

| 路由 | 说明 |
| --- | --- |
| `GET /api/v1/admin/logging/levels` | 全局与每个范围的配置级别、覆写（含到期时间）与当前生效级别，`production` 与 `debugMaxTtlSeconds` |
| `PUT /api/v1/admin/logging/levels` | 本体 `{"component":"global"|范围|别名,"level":"debug"|"info"|"warn"|"error"|"reset","ttlSeconds":N}`；`reset` 删除覆写，回到配置级别 |

```sh
echo "$ADMIN_TOKEN" | jelee-cli logs level --component scan debug --ttl 30m --token-stdin
echo "$ADMIN_TOKEN" | jelee-cli logs level --component scan reset --token-stdin
echo "$ADMIN_TOKEN" | jelee-cli logs levels --token-stdin
```

- 覆写存在表 `log_settings`（迁移 000085）的 `level_overrides`，所有实例共用：发出请求的实例立即生效，其他实例在 15 秒内读取生效。覆写到期按各实例本机时钟立即失效，数据库不可用时也一样。
- 生效顺序：管理员覆写 > 开发者模式 `debug_verbose_logging`（只影响全局）> 配置级别。
- `ttlSeconds` 为 0 表示一直有效直到 `reset`，最大 86400。**生产环境（`JELEE_ENV=production`）的 DEBUG 必须到期**（G46.8 “DEBUG 不得在生产默认开启”）：不给 `ttlSeconds` 时为 1 小时，超过 4 小时返回 400；其他级别不受限。
- 每次修改写审计 `logging.level_changed`（目标 `log_level:<范围>`，前后覆写），并在 `audit` 范围写一条 WARN `log level changed by an administrator`。
- 对 `audit`、`security` 或别名 `devmode` 的任何修改返回 409 `log_component_mandatory`，写安全类审计 `logging.level_change_refused`，并在安全日志写一条 ERROR（`event=log_disable_refused`）。

日志文件按大小和／或时间轮转，备份文件名形如 `<名称>-20261006T120000.000000000Z.000<扩展名>`，文件权限 0600、目录 0700；只保留 `maxBackups` 个备份。文件位置登记在[存储布局](storage-layout.md)。

**背压**：每个输出前都有一个有界异步队列，队列满时直接丢弃并计数，不会阻塞请求。丢弃与写入失败的计数导出为指标 `jelee_logging_records_dropped_total`、`jelee_logging_write_failures_total`，默认告警 `JeleeLogRecordsDropped`（10 分钟内有丢弃即告警，见 [runbook](runbook.md#jeleelogrecordsdropped)）。

**性能（G46.8）**：`internal/platform/logging/bench_test.go` 的 `BenchmarkLogAccessRecord`、`BenchmarkLogContextFields`、`BenchmarkLogFilteredDebug`、`BenchmarkLogParallel` 与 `internal/adapter/http` 的 `BenchmarkBoundaryRequest`（整条请求边界含访问日志）由 `make bench` 运行、`tools/benchgate` 比较。开发机参考值（AMD Ryzen 7 9850X3D，2026-10-06）：一条访问日志约 2.1 µs、5 次分配；被过滤的 DEBUG 约 6 ns、0 分配；`GET /healthz` 经过边界由约 4.8 µs／51 次分配变为约 5.2 µs／58 次分配（加入状态码、字节数、路由与身份字段）。

## 脱敏（G46.5）

运行日志采用**白名单**：

- 只有少数键可以原样输出，而且值也要通过校验：时间、级别、消息、`status`／`durationMs`／`count`（只接受数值）、`component`（必须是已知组件）、`traceId`／`spanId`（固定长度十六进制）、`requestId`、`method`（只接受已知 HTTP 方法）、任务 `state`、少数固定的 `code` 等。**其他任何键的值一律写成 `[redacted]`**。
- 客户端 IP 只认 `clientIp` 键，按 `ipMode` 删除或掩码；路径只认 `path` 键，按 `pathMode` 删除或改为相对路径。
- 消息必须是固定文案；含 URL、`=`、路径或长令牌的消息会被替换。不安全的键名本身也会被改名。

- 其他白名单字段各有校验：`userId`、`clientId`、`itemId`、`libraryId`、`taskId`、`rule`、`sourceId` 只接受 UUID；`kind` 只接受小写标识符（任务种类）；`seek` 只接受布尔；`offset`、`progress`、`total` 只接受数值；`ifRange` 只接受 `hit`／`miss`；`crashFile` 只接受崩溃报告的文件名（`crash-<时间>.log`，不含目录）；`jobRunId` 为 `<任务 UUID>:<租约代数>`；`deviceId` 由客户端上报，**只写摘要** `d_` + SHA-256 前 16 位十六进制；`route` 只接受服务端注册过的路由样式（`chi.Walk` 登记）与 `unmatched`；`code` 接受 snake_case 代码（开发者模式代码仍只在开关生效时放行）；`reason`、`toggles`、`expiresAt`、`ttl`、`logLevel`、`scope`、`check`、`status`（自检的 `ok`／`warn`／`fail`）等按固定格式校验。
- 慢查询的 `sql` 与 panic 的 `stack` 只接受 `logging.SQLTemplate`、`logging.PanicStack` 包装的值，同名键下的普通字符串写成 `[redacted]`。

因此运行日志中不会出现令牌、密码、Cookie、`Authorization` 头、数据库连接串、查询字符串、请求体或完整路径。HTTP 访问日志只记录路由样式（如 `/api/v1/items/{id}`），不记录实际路径、查询字符串与客户端 IP。兼容层的短效直投票据（`jt1.` 开头，[ADR 0015](adr/0015-compat-delivery-tickets.md)）只出现在查询串（`tag`）与回应主体里，所以同样不会进入访问、媒体与追踪日志；服务端代码也从不记录票据、`tag` 值或会话令牌摘要。反向代理的访问日志则可能记下查询串，见[部署](deployment.md#反向代理g373)。

审计日志的前后状态另有脱敏：键名为 `authorization`、`cookie`、`dsn`、`credential`、`privatekey` 等，或以 `password`、`token`、`tokenhash`、`secret`、`apikey` 结尾的值会被替换；以 `$argon2` 开头的值同样替换；单个状态超过 32 KiB 时改存大小与 SHA-256。

守门测试：`internal/platform/logging/` 的 `TestSensitiveSampleScanFindsNothing`（注入连接串、令牌等样本后扫描输出，包括上述新字段与上下文字段）、`TestComponentFieldsPassTheWhitelist`、`TestRouteFieldNeedsARegisteredPattern`、`TestRedaction`、`TestGroupedAttributesCannotExposeSensitiveValues`、`TestIPMaskOption`、`TestRelativePathOption`、`TestMessageAndKeyGuards`、`TestTraceFieldWhitelist`、`TestDebugIsOffByDefault`。

## 请求 ID 与追踪（G46.4、G46.6）

- 每个请求由服务端生成 16 字节随机数作为请求 ID，写入响应头 `X-Request-ID`。服务端**不信任**入站的 `X-Request-ID` 与 `traceparent`。
- 请求 ID 同时是该请求根 span 的 `traceId`；用这个上下文写的每条日志自动带 `traceId`／`spanId`。
- 错误响应的 `error.traceId` 与审计行的 `request_id` 是同一个值。用户报告错误时，用响应中的 `traceId` 即可在日志与审计中找到对应记录。

### 上下文字段（G46.4）

`domain.WithLogFields` 把字段放进 context，日志路由在写出时自动加上（调用处显式给出的同名字段优先），由该 context 派生、交给其他 goroutine 的 context 同样带上：

| 字段 | 注入位置 |
| --- | --- |
| `userId`、`clientId`（会话 ID）、`deviceId`（摘要） | 认证中间件（原生 API）；兼容层认证后写入访问日志 |
| `itemId`、`libraryId`、`taskId` | 认证中间件按匹配的路由参数（`/api/v1/items/{id}`、`{itemId}`、`/api/v1/libraries/{id}`、`{libraryId}`、`/api/v1/jobs/{id}`） |
| `taskId`、`libraryId`、`jobRunId`、`kind` | 任务执行器领取任务时（`internal/platform/jobs/runner.go`），该任务的所有日志与它启动的 goroutine |
| `kind` | 背景工作线（Webhook 投递、观看统计汇总、播放进度 flush、字幕 OCR、图片原图回收、任务历史清理）每次执行时（`internal/platform/jobs/background.go`），该次执行与任务自己写的日志；背景执行没有任务行，所以没有 `taskId`／`jobRunId` |

守门测试：`TestContextFieldsAreInjectedAcrossGoroutines`、`TestRouteFieldsAndRecordedIdentity`。

### 访问、安全、慢查询与 panic 日志（G46.3）

- **访问日志**：每个请求一条 `request completed`（组件 `http`，INFO）：`method`、`route`（路由样式；没有匹配为 `unmatched`）、`status`、`durationMs`、`bytes`（实际送出的字节，压缩后）、`media`（直投流、音轨、字幕、附件与兼容层视频／音频路由为 `true`）、`requestId`、`traceId`／`spanId`，已认证时加 `userId`、`clientId`、`deviceId`。
- **安全日志**：组件 `security`，WARN `security event`，`event` 为：`login_failed`、`second_factor_failed`（存储层在计数时记下）、`account_locked`、`login_while_locked`、`login_throttled`（错误码 `auth_rate_limited`）、`client_blocked`／`client_pending`／`client_rate_limited`、`access_denied`（错误码 `forbidden`、`share_forbidden`）、`csrf_failed`、`ssrf_blocked`（Webhook 目标被拒：创建时的错误码 `webhook_target_denied` 与投递时的出站拦截都记）、`setup_token_rejected`，以及 `log_disable_refused`。开发者模式控制器的日志（组件 `devmode`）同属安全范围。每种事件每秒最多 20 条，超出的计数在下一条以 `suppressed` 给出；安全事件强制保留追踪。
- **慢查询日志**：组件 `db`，WARN `slow database query`，`code=db_slow_query`：`sql`（语句样板：字面值替换为 `?`，参数占位符保留，压成一行，最多 512 字节）、`durationMs`、`thresholdMs`、`count`（行数）、`outcome`。阈值 `JELEE_DB_SLOW_QUERY_MS`／`logging.slowQueryMs`，默认 500，0 关闭，最大 600000；从不记录参数。
- **panic**：请求中的 panic 写一条 ERROR `request panic`：`route`、`panicType`（Go 类型名）与 `stack`（只保留函数名与模块内相对路径和行号，去掉参数值、goroutine 头与绝对目录，最多 64 帧／8 KiB）。panic 的值本身不写入（可能含请求数据）。堆栈随日志文件轮转、压缩与保留；有崩溃归档时另存一份报告，记录带 `crashFile`（见下文“崩溃日志与堆栈归档”）。

守门测试：`TestAccessSecurityAndPanicLogs`、`TestSecurityEventsClassification`、`TestBoundaryArchivesPanicStack`、`TestLoggingMandatoryScopesRefused`（HTTP，使用正式日志路由）、`TestSlowQueryLogThroughRouter`、`TestSQLTemplate`、`TestPanicStackIsMasked`，真 PG `TestLoginFailureNotesSecurityEvents`。

### 媒体日志（G46.3）

直投（`/api/v1/sources/{id}/stream`、外挂与内嵌轨、UTF-8 字幕副本、OCR 字幕与兼容层的同一条路径，`internal/adapter/media/medialog.go`）每次通过认证与会话检查后写一条范围 `media` 的记录，与访问日志共用 `traceId`／`userId`：

| 字段 | 内容 |
| --- | --- |
| `outcome` | `completed`、`client_aborted`（客户端断开或请求结束）、`write_timeout`（客户端停止读取超过写入超时）、`read_error`（读源文件失败）、`session_revoked`（播放中会话被撤销）、`rejected`（开始传输前被拒绝或 Range 无法满足） |
| `code` | 被拒绝时的固定代码：`media_not_found`、`stream_limit_reached`、`user_stream_limit`、`device_stream_limit`、`media_lookup_timeout`、`invalid_range`、`precondition_failed`、`media_unavailable`、`media_failed` 等；不写错误文字 |
| `seek`、`offset` | 带 Range 的请求：是否以 206 返回（即 Seek 命中）与第一个范围的起始字节 |
| `ifRange` | 同时带 Range 与 If-Range 时，验证值相符（`hit`，206）或不符（`miss`，整档 200） |
| `method`、`status`、`bytes`、`durationMs`、`sourceId` | 方法、状态码、实际送出的正文字节、耗时、来源 UUID |

级别：完成、Seek、客户端断开与一般拒绝为 DEBUG（播放器每次拖动都会中断上一个请求，默认不写），写入超时与会话撤销为 INFO，读档失败与服务端原因的拒绝（`media_unavailable`、`media_lookup_timeout`、`media_failed`）为 WARN。排查播放问题时用 `jelee-cli logs level --component media debug --ttl 30m` 临时打开。路径、根目录、文件名、请求头与错误文字从不写入。探测（`probe` 范围）原有的失败原因代码不变。

区分断开原因的方式：会话撤销看取消原因；读档失败只计入流仍在进行时文件返回的错误（流结束时关闭文件造成的错误不算）；写入超时要求写入错误是超时、而且当时已过了本流自己设定的写入期限（零拷贝路径由进度看门狗延长的期限也算），请求结束时把期限提前造成的超时算作断开。

守门测试：`TestMediaLogSeekIfRangeAndRefusals`（正式日志路由，Range／If-Range／416／404／失败，扫描根目录、目录名、文件名与错误文字零命中）、`TestMediaLogDisconnectReasons`（真 TCP 回环：客户端关闭、停止读取超过写入超时、会话撤销）、`TestStreamRecordClassification`。

### 任务日志（G46.3）

任务执行器领取任务后，该次领取的所有记录经 `domain.WithLogFields` 带 `taskId`、`jobRunId`（任务 UUID＋租约代数）、`libraryId` 与 `kind`（任务种类，旧的无种类任务为 `inventory_scan`）：

- `job started`（INFO）；
- `job progress`（INFO，组件 `jobs`）：心跳成功后读一次任务进度（`app.JobProgressReader`，PostgreSQL 以同一个租约围栏的单行查询读已提交状态，不写不续租），最多每分钟一条：`count`（已完成单位数，盘点为目录、其他种类为已处理项目）、`total` 与 `progress`（百分比，已知时）；读取失败时跳过，不影响租约；
- `inventory job completed`（INFO）：`state`、`code`，以及最后一次读到的 `count`／`total`／`progress`。

背景工作线（Webhook 投递、观看统计汇总、播放进度 flush、字幕 OCR、图片原图回收、任务历史清理）每次执行带 `kind`：执行结束写 DEBUG `background job run finished`（`outcome`、`durationMs`），没开始的执行写 DEBUG `background job run not started`（`outcome` 为 `skipped` 或 `cancelled`）；任务自己的记录也带 `kind`，并以 `count` 给出本次处理量（`watch statistics aggregated`、`webhook delivery round finished`、`playback progress flushed`、`job history trimmed`（另有 `durationMs`），DEBUG）。图片原图回收（`image_original_sweep`，组件 `images`）每轮写 DEBUG `image originals swept`（`count` 为删除的原图数，`total` 为对照引用检查过的原图数）；服务运行中某轮失败写 WARN `image original sweep failed`（`code` 为 `image_original_sweep_failed`），随服务停止而取消的一轮不写；存放区有原图而数据库一行 `item_images` 都没有时，这一轮跳过并写 WARN `image original sweep skipped`（`code` 为 `image_original_sweep_skipped`），不写 DEBUG 摘要；记录里没有内容摘要或路径。任务历史清理删除某个任务失败时写 WARN `job history trim failed`（组件 `jobs`，`code=job_history_trim_failed`，`taskId` 为删除失败而回滚、10 分钟内跳过的任务），见[任务 API](jobs-api.md#历史保留)。

守门测试：`TestRunnerLogsJobProgressWithTaskFields`、`TestRunnerProgressReadFailureIsSkipped`、`TestJobLogFieldsNameTheKind`、`TestBackgroundRunRecordsNameTheKind`（`internal/platform/jobs/`，正式日志路由），`TestMediaAndTaskFieldsPassTheWhitelist`（`internal/platform/logging/`），真 PG `TestJobProgressReadFencesWithoutWrites`。

### 崩溃日志与堆栈归档（G46.3）

`jelee` 服务器启动时打开崩溃归档（`internal/platform/logging/crash.go`）：默认是日志文件所在目录下的 `crash/`，可用 `JELEE_LOG_CRASH_DIR`／`logging.crashDir` 指定；只输出 stdout 而未指定时不归档（崩溃记录仍写 stdout）。

| 来源 | 处理 |
| --- | --- |
| 主 goroutine 的 panic | `cmd/jelee` 以 `logging.CapturePanic` 捕获：写 ERROR `process panic`（组件 `system`，`code=process_panic`、`panicType`、遮罩后的 `stack`、`crashFile`），写归档报告，冲刷并关闭日志，然后以同一个值再次 panic，进程照原样结束（退出码 2，stderr 照常有 Go 的输出） |
| HTTP 请求的 panic | 边界中间件原有的 `request panic` 记录之外，另写一份归档报告，记录带 `crashFile`；每秒最多归档一份，避免反复触发的 panic 变成磁盘写入 |
| 其他 goroutine 未恢复的 panic、Go 运行时的 fatal error | 启动时以 `debug.SetCrashOutput` 让 Go 运行时把崩溃输出另写到归档目录里本进程的 `pending-<时间>-<pid>.raw`（stderr 照常）；**下一次启动**时把上次进程留下的非空 pending 文件遮罩成报告、删除原文件，并写一条 ERROR `previous process crashed`（`code=process_crashed`，`panicType` 为 `panic`／`fatal_error`／`crash`）。正常停止时删除本进程的空 pending 文件；其他进程留下、超过一天的空 pending 文件也删除 |

报告文件名 `crash-<UTC 时间，纳秒>.log`，内容为固定的几行（时间、来源 `process_panic`／`request_panic`／`crash_output`、类型）加上遮罩后的堆栈，规则与日志中的 `stack` 相同：只留函数名与模块内相对路径和行号，不写 panic 的值、参数、goroutine 头与绝对目录。文件以 0600 独占建立、目录 0700，所有文件操作限制在归档目录内（`os.Root`）；只保留最新的 `crashKeep`（默认 20）份报告，目录中的其他文件不动。

守门测试：`TestCrashArchiveRecordMasksAndRotates`（0600、遮罩、保留数量轮替）、`TestCapturePanicLogsArchivesAndRepanics`、`TestArchivePanicIsInstalledAndRateLimited`、`TestCollectPendingCrashOutput`、`TestUnrecoveredGoroutinePanicIsArchived`（子进程在 goroutine 中 panic，退出码 2，下次 `Collect` 归档并记录，扫描样本零命中）、`TestArmAndDisarm`、`TestOpenCrashArchiveOptions`（`internal/platform/logging/`），`TestCrashArchiveOptions`（配置），`TestBoundaryArchivesPanicStack`（HTTP）。

详见[可观测性](observability.md)。

## 审计日志（G46.3、G46.9）

- 表 `audit_logs`（迁移 000001 建立，000002、000060 扩展）：`category`（`audit` 或 `security`）、事件名、操作者与来源地址、目标、前后状态、`request_id`、时间。
- **只追加**：触发器拒绝 UPDATE 与 TRUNCATE，写入时强制使用数据库时间；DELETE 只允许在 `purge_audit_logs()` 中删除超过保留期的行。
- 事件名是封闭集合（`internal/adapter/postgres/audit.go` 的 `auditEvents`），未知事件直接拒绝；安全类事件会强制保留对应的追踪记录。
- 保留期存在表 `audit_retention`：`audit_days`、`security_days`，默认都是 365 天，范围 7–36500。
- 查询：目前只有分享链接的访问记录可以通过 `GET /api/v1/shares/{id}/access` 查询（管理员）；其他审计事件只能直接查询数据库或通过 `pg_dump` 获取。审计行不进入元数据导出（保留期设置会导出），见[备份与还原](backup-restore.md)。

## 诊断导出与查询（G46.7）

- `jelee-cli doctor`：检查配置、数据库、目录、外部工具等；输出前先做敏感信息扫描，命中则不打印并报 `doctor_output_unsafe`。
- `jelee-cli diag export --out <文件>.zip [--since 24h] [--max-log-bytes …]`：生成诊断包。`--since` 默认 24 小时、最长 30 天；`--max-log-bytes` 默认 1 MiB、最大 16 MiB。只读取当前日志文件（不读轮转备份），并对每一行重新应用白名单脱敏；没有配置日志文件时在清单中标记 `no_log_file_configured`。
- `jelee-cli logs tail|filter|export`（G46.7）读取本机日志文件（`logging.file.path`，或 `--file`），包括已轮转与 gzip 压缩的备份，按时间顺序读取，每行重新套用白名单：

| 命令 | 说明 |
| --- | --- |
| `logs tail [--lines 100] [--follow]` | 当前文件最后 N 条符合条件的记录；`--follow` 持续输出新记录，轮转或截断后从新文件开头继续 |
| `logs filter [--limit 1000]` | 全部文件中符合条件的记录 |
| `logs export --out 文件|- [--max-bytes 67108864]` | NDJSON，最大 1 GiB；新文件以 0600 创建且不覆盖已有文件；达到上限时停止并提示 `logs_export_truncated` |

  过滤：`--level`（最低级别）、`--component`（范围或别名，按范围匹配）、`--since`／`--until`（RFC 3339 或“多久之前”，如 `2h`）、`--trace`（32 位十六进制）。`tail`／`filter` 可用 `--format console` 输出可读格式。轮转时间早于 `--since` 的备份直接跳过。

### Loki／Grafana／ELK 查询示例

字段都是 JSON 顶层键，可直接按字段过滤。

```text
# Loki / Grafana：某个请求的全部日志（traceId 即响应头 X-Request-ID）
{app="jelee"} | json | traceId="5f0c6a3b9d2e4f718a6b5c4d3e2f1a0b"
# 安全事件按类型计数（Grafana 面板）
sum by (event) (count_over_time({app="jelee"} | json | component="security" [1h]))
# 5xx 的路由排行
topk(10, sum by (route) (count_over_time({app="jelee"} | json | msg="request completed" | status >= 500 [15m])))
# 媒体请求的 P95 耗时
quantile_over_time(0.95, {app="jelee"} | json | msg="request completed" | media="true" | unwrap durationMs [5m]) by (route)
# 某个用户的操作（去识别化后只剩 UUID）
{app="jelee"} | json | userId="00000000-0000-4000-8000-000000000001"
# 慢查询
{app="jelee"} | json | code="db_slow_query" | line_format "{{.durationMs}}ms {{.sql}}"
```

```text
# Elasticsearch / Kibana（KQL），日志以 JSON 采集到 jelee-* 索引
component : "security" and event : ("login_failed" or "account_locked")
msg : "request completed" and status >= 500 and not route : "/healthz"
taskId : "0b6d1c2e-…" or jobRunId : 0b6d1c2e-*
code : "db_slow_query" and durationMs > 2000
```

```json
// Elasticsearch 查询 DSL：最近一小时某条 trace
{"query":{"bool":{"filter":[{"term":{"traceId":"5f0c6a3b9d2e4f718a6b5c4d3e2f1a0b"}},{"range":{"time":{"gte":"now-1h"}}}]}},"sort":[{"time":"asc"}]}
```

更多关联追踪的示例见[可观测性](observability.md)。

## 开发者模式下的日志

开发者模式（见[开发者模式](developer-mode.md)）提供四个日志相关开关：

| 开关 | 效果 |
| --- | --- |
| `debug_verbose_logging` | 全局级别临时改为 DEBUG，关闭或会话结束时恢复配置值 |
| `debug_sql_logging` | 每条 SQL 写一行：语句文本（压成一行、最多 512 字节，不含参数）、耗时、行数、是否失败 |
| `debug_body_logging`（危险开关） | 每个请求写一行：路由样式、状态码、JSON 请求体与响应体各最多 4 KiB，敏感键名的值替换为 `[redacted]` |
| `relax_public_ip_hiding`（危险开关） | `clientIp` 键不再按 `ipMode` 删除或掩码，而是写出完整地址（规范形式，去掉端口与 zone）；不是合法地址的值仍写成 `[redacted]`，其他键不受影响 |

这两类日志的字段（`statement`、`durationMicros`、`rows`、`failed`、`route`、`requestBody`、`responseBody`）与代码 `devmode_sql_log`、`devmode_body_log` 在白名单中另有规则（`internal/platform/logging/devlog.go`）：

- 只有在**对应开关此刻生效**时才放行；开关由 `jelee` 主程序在启动时接到日志路由（`Router.SetDeveloperLogging`，判断与 `devmode.Controller.Effective` 相同，生产环境与不可开发实例永远为否）。开关关闭、会话过期或被关掉之后，这些字段一律写成 `[redacted]`，而且调用方本身也不会再写这两类日志。
- 语句与请求体必须由 `logging.DeveloperSQL`、`logging.DeveloperBody` 包装；同名键下的普通字符串（例如别处误用 `statement`）照样写成 `[redacted]`。包装后的值交给普通 handler 输出时也只会显示 `[redacted]`。
- 放行前**再遮罩一次**：请求体与响应体重新解析 JSON，键名属于密码、令牌、密钥、`authorization`、`cookie`、`dsn`／连接串、`csrf`、`credential`、TOTP（`otp`、`totp`、`totpCode`、`recoveryCode(s)`、`uri`）或以 `password`、`token`、`secret`、`apikey`、`key` 结尾的值，数字形式的 `code`（一次性验证码），以及 `$argon2` 开头、`otpauth:`、`Bearer `／`Basic `、`jdm_`、`whsec_`、`jt1.`（兼容层直投票据）开头或带用户名密码的 URL 的值，都替换为 `[redacted]`；SQL 语句文本中的 URL 凭据、`password=…` 一类的赋值、`PASSWORD '…'`、`Authorization` 方案值与服务器签发的令牌格式同样被遮罩，参数占位符 `$1` 保留。兼容层回应里的直投票据（`MediaSource.ETag`、`DeliveryUrl` 的 `?tag=`、图片 tag `<hex>.<票据>` 点号之后的部分）不论在哪个键下、是否嵌在网址或其他文字中，都只把票据换成 `[redacted]`，路径与 64 位 hex 内容 tag 保持可读（`TestMaskSecretsRedactsDeliveryTickets`）。
- 诊断包（`diag export`）重新脱敏时没有开发者开关，这些字段一律写成 `[redacted]`。
- `relax_public_ip_hiding` 由 `Router.SetDeveloperClientIP` 接到同一个 `Effective` 判断：开关生效期间写出的那几行带完整地址，关闭、过期或被不可开发实例关掉之后立刻恢复 `ipMode`。已经写进文件或转发出去的行不会被改写；`diag export`、`logs tail|filter|export` 重新脱敏时没有开发者开关，会把这些完整地址按 `ipMode` 再删除或掩码一次。

守门测试：`TestDeveloperFieldsVisibleWhileSwitchedOn`、`TestDeveloperFieldsRedactedWhileSwitchedOff`、`TestDeveloperFieldsNeedTheMarker`、`TestMaskSecrets`、`TestDeveloperClientIP`（`internal/platform/logging/`），`TestQueryLogThroughRouter`（`internal/adapter/postgres/`），`TestDevModeBodyLoggingRedacts`（HTTP，使用正式日志路由），真 PG 端到端 `TestDevModeRuntimePostgres`（启动整个服务，开关打开后 SQL 与请求体可读、密码被遮罩、`clientIp` 为完整地址，关闭后不再出现）。

## 保留与清理（G46.9）

| 记录 | 保留方式 |
| --- | --- |
| 日志文件 | `JELEE_LOG_MAX_BACKUPS`、`JELEE_LOG_MAX_SIZE_MB`、`JELEE_LOG_ROTATE_HOURS`、`JELEE_LOG_COMPRESS`；另有按天保留期与总容量上限（`log_settings`，见下文）；stdout 由容器运行时或日志系统管理 |
| 审计日志与安全日志 | 表 `audit_retention`（`audit_days`、`security_days` 各自独立，默认 365 天）；服务器按 `JELEE_AUDIT_PURGE_*` 定期清理，可在清理前归档，见下文 |
| 任务历史 | `JELEE_JOB_HISTORY_LIMIT`（默认 20，范围 1–100），超出的已结束任务由背景工作 `job_history_trim` 删除（最旧的先删，每轮之间最多 30 秒，见[任务 API](jobs-api.md#历史保留)）；任务没有独立的日志存储 |
| Webhook 投递记录 | `JELEE_WEBHOOK_RETENTION_DAYS`（默认 14） |

### 保留期设置（G46.9）

| 路由／命令 | 说明 |
| --- | --- |
| `GET /api/v1/admin/logging/retention` | `logDays`、`logMaxTotalMB`、`auditDays`、`securityDays`，以及本实例是否写日志文件（`fileLogging`） |
| `PUT /api/v1/admin/logging/retention` | 四个字段都必填；`logDays` 0–3650（0 不按天删除），`logMaxTotalMB` 0–1048576（0 不设上限），审计两类 7–36500 |
| `jelee-cli logs retention [--log-days N] [--log-max-total-mb N] [--audit-days N] [--security-days N] --token-stdin` | 先读取，给了参数时只改这些字段 |

- 默认 `logDays=30`、`logMaxTotalMB=2048`。每个实例对自己的日志文件生效：轮转时与每小时一次删除轮转时间早于保留期的备份，以及总大小（当前文件加全部备份）超过上限时从最旧的备份删起；`maxBackups` 照旧生效；**当前文件从不删除**。
- 日志保留变更写审计 `logging.retention_changed`，审计保留变更写 `audit.retention_changed`；两者在同一交易。审计与安全保留期仍与普通日志独立。

### 用户数据删除时的日志处置

- **审计日志**：按[用户数据权利](user-data-rights.md#稽核紀錄的處理決定與理由)去识别化（清除 IP、改写前后状态），事件保留到各自保留期。
- **运行日志（stdout、日志文件、转发器）不改写**：日志只追加，内容经白名单只含随机 UUID（`userId`、`clientId`、条目 ID）、设备 ID 摘要、路由样式与固定代码，不含用户名、邮箱、IP（默认）、路径或请求内容；永久删除账号后这些 UUID 在数据库中再也对应不到任何人，成为假名。它们随日志保留期（`logDays`、`logMaxTotalMB`、`maxBackups`）自然删除。需要更快清除时缩短 `logDays`，或在日志系统（Loki、ELK）按 `userId` 删除。
- 诊断包与 `jelee-cli logs export` 的输出同样只含这些字段；导出文件由操作者自行保管与删除。

### 审计保留期清理

`jelee` 服务器启动后按固定间隔调用 `purge_audit_logs()`（`app.AuditJanitor` → `Store.PurgeAudit`），这是审计表触发器唯一放行的删除路径：只删除早于各自类别保留期（`audit_retention.audit_days`／`security_days`）的行，直接 `DELETE` 仍被拒绝，`UPDATE`／`TRUNCATE` 仍被拒绝。

| 环境变量 | 配置键 | 默认 | 说明 |
| --- | --- | --- | --- |
| `JELEE_AUDIT_PURGE_INTERVAL_MINUTES` | `audit.purgeIntervalMinutes` | 60 | 0–10080；0 关闭自动清理。第一次清理在启动后一个间隔执行 |
| `JELEE_AUDIT_PURGE_BATCH` | `audit.purgeBatch` | 1000 | 1–10000，单个事务最多删除的行数（与数据库函数的上限相同） |
| `JELEE_AUDIT_PURGE_MAX_BATCHES` | `audit.purgeMaxBatches` | 100 | 1–1000，一轮最多执行的批数；积压超过时下一轮继续 |

- 每一批在自己的事务中执行，删除了行时追加一条 `audit.retention_purged` 审计（记录两类各删除多少）。
- 一轮删除了行时写一条 INFO 日志（组件 `gc`，`count`、`auditRows`、`securityRows`、`batches`、`durationMs`）；达到批数上限时消息注明下一轮继续；失败写 WARN，下一轮重试；没有可删的行时不写日志。
- 多个实例共用数据库时每个实例都会清理；被别的实例先删掉的行会直接跳过，结果相同。
- 保留天数通过 `PUT /api/v1/admin/logging/retention`、`jelee-cli logs retention` 或元数据导入修改，见上文与[备份与还原](backup-restore.md)。

### 审计归档（G36.3）

设定 `JELEE_AUDIT_ARCHIVE_DIR`（绝对路径）后，清理删除过期行**之前**先把它们写成归档文件；未设定则保持上面只删除的行为。

| 环境变量 | 配置键 | 默认 | 说明 |
| --- | --- | --- | --- |
| `JELEE_AUDIT_ARCHIVE_DIR` | `audit.archiveDir` | 空（不归档） | 绝对路径，目录不存在时以 0700 建立；需要同时开启清理（`purgeIntervalMinutes` 非 0） |
| `JELEE_AUDIT_ARCHIVE_RETENTION_DAYS` | `audit.archiveRetentionDays` | 0（不按天删） | 0–36500，归档文件自己的保留期（审计类，以及未单独设定的安全类）；与数据库保留期无关 |
| `JELEE_AUDIT_ARCHIVE_SECURITY_RETENTION_DAYS` | `audit.archiveSecurityRetentionDays` | 0（同上一项） | 0–36500，安全类归档文件的保留期 |
| `JELEE_AUDIT_ARCHIVE_MAX_MB` | `audit.archiveMaxMb` | 0（不设上限） | 0–1048576，归档目录总大小上限，超过时从最旧的文件删起 |

- **顺序**：每一批在一个数据库事务里依序执行：锁定最旧的一批过期行（`FOR UPDATE`）→ 写归档文件并 fsync、目录 fsync → 调用 `purge_audit_logs()` 删除同一批 → 核对删除数与归档数一致 → 写 `audit.retention_purged`（含 `archivedFiles`）→ 提交。归档失败（磁盘满、权限、目录不存在）时事务回滚，**一行都不删**，过期行留在数据库，下一轮重试；该轮写 WARN（带 `error`），`jelee_audit_archive_failures_total` 加一，告警 `JeleeAuditArchiveFailed`。删除数与归档数不一致同样回滚。提交失败时已写好的文件会留下，重试时以相同或更大的编号区间重写，读取方以 `id` 去重。
- **文件**：每批依类别与 UTC 日期分檔，`audit-<audit|security>-<YYYYMMDD>-<第一个id>-<最后一个id>.ndjson.gz`，每行一条与管理员稽核列表相同形状的 JSON（`id`、`category`、`event`、`targetId`／`targetRef`、`actorId`、`actorIp`、`requestId`、`before`、`after`、`occurredAt`），gzip 压缩。先写 `.tmp-` 临时文件（0600、独占建立），fsync 后以硬链接取得正式名称——**永不覆盖**既有文件；正式名称已存在时必须验证通过才视为同一批的先前尝试，否则整批失败。所有路径操作限制在归档目录内（`os.Root`）。
- **归档自身的保留**：每轮清理结束后（即使清理失败）依 `archiveRetentionDays`／`archiveSecurityRetentionDays`（以文件日期当天结束起算）与 `archiveMaxMb` 删除旧归档文件，**只删归档、不动数据库**；只处理符合命名格式的文件，其他文件与 24 小时内的临时文件不碰。移除数量计入 `jelee_audit_archive_pruned_files_total`，归档目录所在磁盘出现在 `jelee_storage_*{volume="audit.archiveDir"}`。
- **安全日志**：依 G46.9「审计与安全日志保留期独立」，安全类（`category=security`，例如 `login.failed`）与审计类共用同一张表、各有自己的数据库保留期；归档**两类都做**（分开的文件，文件名带类别），归档保留期也各自可配。运行日志（stdout、日志文件、转发器）不在数据库，不归档，由上面的轮转、gzip 与 `log_settings` 保留期管理。
- **检查**：`jelee-cli audit archive list [--dir DIR] [--json]` 列出文件；`jelee-cli audit archive verify [--dir DIR] [--json]` 离线检查每个文件的 gzip 完整性（含校验和）、每行都是稽核记录、`id` 递增、类别与日期符合文件名、首尾 `id` 等于文件名区间，并输出行数；有损坏文件时退出码 3。`--dir` 缺省取 `JELEE_AUDIT_ARCHIVE_DIR`。两者不连数据库、不需令牌。
- 归档文件含稽核内容（操作者 ID、IP），权限 0600；备份与异地保管同数据库备份的要求，见[备份与还原](backup-restore.md#稽核歸檔g363)。

守门测试：`TestAuditJanitorPassIsBounded`、`TestAuditJanitorOptions`、`TestAuditJanitorRunStopsWithContext`、`TestAuditJanitorArchivesBeforeDelete`、`TestAuditJanitorArchiveFailureKeepsRows`（`internal/app/`），`internal/platform/auditarchive/` 的分檔、不覆盖、保留期与容量、损坏检测测试，`TestAuditArchiveCLI`，真 PG `TestAuditIntegrationArchiveBeforePurge`、`TestAuditIntegrationArchiveFailureDeletesNothing`，`TestAuditConfigDefaultsAndEnvironment`（配置），真 PG `TestAuditJanitorPurgesExpiredRowsPostgres`（分批删除过期行、保留期内的行与清理记录保留、直接 DELETE 仍被拒、日志字段通过正式白名单）。

## 审计日志不能关闭（G46.10）

- 审计行与业务变更在同一交易写入数据库，与日志级别无关。
- 运行日志中的 `audit`、`security` 范围（含别名 `devmode`）门槛永远不高于 INFO，全局设为 ERROR 时这两个范围的 INFO 仍写出；配置、`SetLevel`、管理员覆写都不能修改它们，试图修改时 API 返回 409 并留下安全审计与安全日志（见上文）。
- 守门测试：`TestMandatoryComponentsCannotBeLowered`、`TestLoggingRefusesMandatoryComponentLevels`（配置）、`TestLoggingMandatoryScopesRefused`（HTTP）、真 PG `TestLogSettingsIntegration`。

## 尚未完成

- 没有通用的审计查询接口（G49.6）；审计行只能直接查询数据库，分享链接的访问记录除外。
- 真实 Loki／rsyslog／syslog-ng 收集器的端到端验证见验证清单 D49，真实 OpenTelemetry Collector 见 D54；OTLP 只支持 HTTP／protobuf，不提供 gRPC 或 JSON 编码。
- `jelee-cli logs` 只读本机日志文件；多实例部署请在日志系统中集中查询。
- 级别覆写在其他实例上最多延迟 15 秒生效。
- 高 QPS 压测（P95）只有开发机基准，尚未在固定硬件上做端到端压测（需要长时间验证）。
- 其他 goroutine 未恢复的崩溃要到下一次启动才进入日志与归档（崩溃当下只有 Go 运行时的 stderr 与 pending 文件，内容未遮罩，权限 0600）；`kill -9`、OOM killer 等外部终止没有 Go 崩溃输出，不会留下报告。
- Windows 上崩溃归档目录与文件的 0700／0600 只是 Go 的模式位，实际权限由 NTFS ACL 决定，见验证清单 B30；崩溃归档在长时间运行与多次崩溃下的行为见 C53，真实部署（容器、systemd）下的实测见 D56。
- 媒体日志的完成与 Seek 记录默认是 DEBUG，需要时临时调高 `media` 范围；任务进度每分钟一条，执行不到一个心跳间隔（默认 10 秒）的任务没有进度记录。
