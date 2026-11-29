# 基础服务容器

`Dockerfile` 构建三个静态 Go 可执行文件，运行镜像使用 scratch 和 UID/GID 65532，不包含 shell、转码工具或旧服务。构建阶段使用 Go 1.27.4-alpine3.24，固定镜像索引摘要 `sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280`（2026-11-29 核对，第 15 阶段 E22 由 1.27.1 升级；下文 2026-09-30 的容器验证仍是以 1.27.1 镜像构建），已记录于 `tools/manifest.json`。最终镜像包含项目 LICENSE、Go LICENSE/PATENTS 与 CA 证书。

当前支持登记后读取原媒体、离线 NFO 只读校验，以及可配置的持久只读盘点任务。ffprobe 探测、可选的 mkvtoolnix／MediaInfo（E4 已固定，不进生产镜像的只有 ffmpeg）、字幕提取与 OCR、图片处理、NFO 写回与其批量任务都已接入；G37 的完整镜像验收仍待正式容器实测（D6）。第3A镜像与只读扫描实测见[任务验证](jobs-verification.md)，以下保留首阶段镜像历史。

Compose 使用 PostgreSQL 16.15 精确镜像摘要、健康检查及先迁移再启服务。数据库卷在项目 `data/postgres`；媒体以只读卷挂载到 `/media`，宿主机必须给予 UID 65532 读取与父目录遍历权限。

设置 `JELEE_POSTGRES_PASSWORD`（建议随机十六进制，避免 URL 保留字符）、`JELEE_MEDIA_ROOT`（媒体目录）、`JELEE_ALLOWED_HOSTS` 后运行：

```sh
docker compose -f deploy/docker-compose.yml up --build -d
```

Compose 内部网络使用 sslmode=disable，仅用于此隔离网络；远程数据库应使用证书验证。HTTP 默认只向宿主环回发布。启用直投还需要 `JELEE_ENABLE_DIRECT=true` 与有效 native 会话，不能匿名访问媒体。令牌与媒体登记操作使用容器内 `/jelee-cli`。

## Linux 快速部署（Compose）

在有 Docker（含 compose 外掛）、`git`、`make`、`python3` 的 Linux amd64 主機上：

1. 取得原始碼並切到分支：`git clone https://github.com/Carinoasd/Jelee.git && cd Jelee && git checkout feat/jelee-ignore-family-worker`
2. 下載固定版本的工具到專案內 `.tools/`（不需 root，不寫入系統）：`make bootstrap bootstrap-media bootstrap-runtime bootstrap-matroska`
3. 建置網頁前端（映像本身不含前端，Compose 會把 `web/dist` 唯讀掛到 `/web` 並設 `JELEE_WEB_DIR=/web`）：`make web-install web-build`
4. 設定並啟動（密碼請用只含英數的強密碼）：
   `JELEE_POSTGRES_PASSWORD=… JELEE_MEDIA_ROOT=/你的/媒體目錄 JELEE_ENABLE_ACCOUNTS=true JELEE_ENABLE_JOBS=true JELEE_ENABLE_PROBE=true JELEE_ENABLE_DIRECT=true docker compose -f deploy/docker-compose.yml up -d --build`
5. 從 `docker compose -f deploy/docker-compose.yml logs jelee` 取得一次性引導權杖，瀏覽 `http://127.0.0.1:8097` 完成初始引導（見下一節）。服務只綁在本機 127.0.0.1；要從其他機器連，請透過 SSH 通道或依「反向代理」一節設定，並把對外主機名加入 `JELEE_ALLOWED_HOSTS`。

資料庫資料存於專案目錄外層的 `data/postgres`；媒體目錄一律唯讀掛載，Jelee 不會修改原始檔。

## 初始化（G18）

啟用帳號（`JELEE_ENABLE_ACCOUNTS=true`）的新安裝在完成初始引導前只開放引導 API、`/healthz`、`/readyz`、探索路由與前端外殼，其餘一律回 503 `setup_required`。`/healthz` 是存活檢查；`/readyz` 在資料庫可用時即回 200，並以 `data.setup` 標示 `required`／`completed`，因此等待引導的實例仍會接收流量；`data.checks` 另列各依賴狀態（見下文「啟動自檢與就緒檢查」）。完整說明見[初始引導](setup-wizard.md)。

1. 先執行遷移（`jelee-migrate up`；Compose 的 `migrate` 服務已處理）。遷移 `000071` 會把已有使用者或媒體庫的既有部署直接標為已完成，升級不會被鎖。
2. 擇一完成引導：
   - **瀏覽器**：啟動服務後，從 `docker compose logs jelee`（標準錯誤）取得一次性引導權杖，或設定 `JELEE_SETUP_TOKEN_FILE=/絕對路徑` 讓服務以 0600 寫入該檔；開啟網頁介面輸入權杖並逐步完成。每次重啟都換新權杖。
   - **無頭**：在服務第一次啟動前執行 `jelee-cli setup --non-interactive --password-stdin --admin-name NAME [--library 名稱=/media/路徑]...`，密碼從標準輸入讀。已完成時以 `setup_already_completed` 結束（exit 1），可安全放在每次啟動前。例如 `printf '%s\n' "$ADMIN_PASSWORD" | docker compose run --rm -T --entrypoint /jelee-cli jelee setup --non-interactive --password-stdin --admin-name admin --library Movies=/media --accept-degraded-tools`。
3. 多實例部署請在引導期間只啟動一個實例或改用 CLI；完成後其他實例最多 1 秒內放行。

未啟用帳號的部署沒有引導，也不受閘門影響。

## 多實例與快取（G04.7）

Jelee 不需要 Redis：快取都在各實例的記憶體內，以版本號、寫入事件或內容定址失效；跨實例協調用 PostgreSQL 的 advisory lock、任務租約和版本欄位。資料庫暫時讀不到時，各快取沿用上次的值。多個實例只要連到同一個資料庫即可，但要注意：

- 登入限速、客戶端 `rate_limit` 規則、串流並發與頻寬上限，都是各實例自己計數，請依實例數換算設定值，並對串流請求啟用工作階段黏著。
- TMDB 請求預算（間隔、並發、每日上限）同樣是各實例各自計算，見下方〈TMDB 請求預算〉。
- 字型白名單（CSP）在其他實例最多延遲 30 秒生效，開發者模式最多延遲 10 秒。
- 相容層的短效直投票據不需要工作階段黏著：連到同一資料庫的實例都能驗證彼此簽發的票據。設定主金鑰（`JELEE_WEBHOOK_MASTER_KEY`）時每個實例必須相同，否則跨實例 401；實例時鐘誤差容忍 5 分鐘。見下方〈相容層直投票據〉。

完整盤點、各項保證與限制見 [快取邊界](cache-boundaries.md)；決策見 [ADR 0002](adr/0002-no-redis-cache-boundary.md)。

## 資料庫連線池與串流上限

| 設定 | 環境變數 | 預設 | 範圍 | 說明 |
| --- | --- | --- | --- | --- |
| `maxConnections` | `JELEE_MAX_CONNECTIONS` | 64 | 1～1024 | 每個實例的 PostgreSQL 連線池上限；啟用任務時至少 `jobs.workers + 2`，啟用 NFO 寫回時至少 `jobs.workers + 3` |
| `maxStreams` | `JELEE_MAX_STREAMS` | 8 | 1～1024 | 每個實例同時進行的直投請求數，超過回 429 `stream_limit` |

上限只是防呆，實際可用值由資料庫決定：所有實例的 `maxConnections` 加上維運工具（`jelee-cli`、備份）的連線，總和要低於 PostgreSQL 的 `max_connections`（預設 100）。單實例用預設 64 即可；多實例請依實例數換算。

## TMDB 請求預算（G14.3）

設定 TMDB 憑據後，所有 TMDB 請求（啟動時的憑據檢查、搜尋、預覽、外部 ID 反查、圖片候選，含重試）都經同一個限流器。預算可用環境變數或設定檔的 `tmdb` 區段調整：

| 環境變數 | 設定檔 | 預設 | 範圍 |
| --- | --- | --- | --- |
| `JELEE_TMDB_REQUEST_INTERVAL_MS` | `tmdb.requestIntervalMs` | 250 | 20–60000（相鄰請求啟動的最小間隔，毫秒） |
| `JELEE_TMDB_MAX_CONCURRENT` | `tmdb.maxConcurrent` | 4 | 1–32（同時占用的請求數，含等待） |
| `JELEE_TMDB_DAILY_REQUEST_LIMIT` | `tmdb.dailyRequestLimit` | 0 | 0–10000000（每個 UTC 日的請求嘗試次數，重試也計；0 為不限） |

環境變數優先於設定檔。環境變數寫 `0` 的間隔或並發、非整數、負數都是啟動錯誤（`invalid JELEE_TMDB_…`），超出範圍則是 `tmdb requestIntervalMs must be between 20 and 60000` 這類訊息；錯誤不帶設定值。設定檔裡省略或寫 0 的間隔／並發代表預設值。

每日上限用完時不再送出請求，已在記憶體快取中的結果仍可讀，相關 API 回 503 `metadata_unavailable`，到下一個 UTC 日 00:00 自動恢復；啟動時的憑據檢查也計入，所以上限設太小會讓重啟後的啟動檢查失敗。429／503 的共享冷卻與 `Retry-After` 處理不受這些設定影響。

限制：預算與快取都只在單一程序內，多實例各自計算（請依實例數換算），重啟後每日計數歸零；跨實例共享限流與持久化快取不在本階段範圍（多實例協調屬第 14 階段）。行為細節見 [TMDB 請求限流](tmdb-governor.md)。

## 可選的執行時記憶體設定

在基礎檔後加入 `-f deploy/docker-compose.memory.yml`，可為 `jelee` 選用 `GOGC=100`、`GOMEMLIMIT=512MiB` 與容器 768 MiB 上限；三者均可覆寫，memory 與 memory+swap 上限保持相同，因此此設定不提供 swap。PostgreSQL 與遷移服務的預算另計。本輪固定混合負載的真容器驗收已通過，`GOGC=50` 比較組也通過；使用方式、實測數據與容量限制見[執行時記憶體設定](runtime-memory.md)。

## 自適應並發（G41.7）

預設關閉。開啟後，控制器每隔一段時間讀取系統壓力，在壓力大時把共用資源預算（CPU、I/O、總並發；見[共用工作預算](shared-work-budget.md)）的**生效上限**往下調，平穩後再逐步恢復。它只會往下調：`resources.cpuFactor`／`io`／`total` 是上限，永遠不會超過；佇列上限不變。下調不收回已取得的配額，執行中的工作照常完成，只是新工作要等。

| 設定（`resources.adaptive.*`） | 環境變數 | 預設 | 說明 |
| --- | --- | --- | --- |
| `enabled` | `JELEE_RESOURCE_ADAPTIVE` | `false` | 開關 |
| `intervalSeconds` | `JELEE_RESOURCE_ADAPTIVE_INTERVAL_SECONDS` | 10 | 讀取間隔（1～3600） |
| `dwellSeconds` | `JELEE_RESOURCE_ADAPTIVE_DWELL_SECONDS` | 30 | 兩次調整之間的最短停留時間 |
| `cooldownSeconds` | `JELEE_RESOURCE_ADAPTIVE_COOLDOWN_SECONDS` | 120 | 每一步恢復前，所有訊號須持續平穩的時間 |
| `minPercent` | `JELEE_RESOURCE_ADAPTIVE_MIN_PERCENT` | 25 | 生效上限的下限（設定值的百分比，至少 1 個並發） |
| `stepPercent` | — | 25 | 每次調整的幅度 |
| `loadHigh`／`loadLow` | — | 1.5／0.9 | 每顆 CPU 的 1 分鐘 load average |
| `throttleHigh`／`throttleLow` | — | 0.3／0.05 | cgroup CPU 被節流的週期比例（兩次讀取之間） |
| `memoryPressureHigh`／`memoryPressureLow` | — | 20／5 | PSI 記憶體 `some avg10`（%） |
| `memoryUsageHigh`／`memoryUsageLow` | — | 0.92／0.8 | 工作集（`memory.current − inactive_file`）÷ `memory.max` |

**滯後規則。** 每個訊號有一組上下門檻：任一訊號達到上門檻就算「有壓力」，所有可用訊號都在下門檻以下才算「平穩」，介於兩者之間則維持現狀（並重新計算平穩時間）。有壓力時每次下調 `stepPercent`，兩次調整至少相隔 `dwellSeconds`；平穩持續 `cooldownSeconds` 才上調一步，下一步需要再一段完整的冷卻。因此在門檻附近來回擺動的負載不會讓上限抖動。設定不合法（例如下門檻不小於上門檻）時服務拒絕啟動，即使開關是關的也會檢查。

**讀數。** Linux 讀取 `/proc/loadavg`，以及本程序所在 cgroup v2 目錄（由 `/proc/self/cgroup` 的 `0::` 行決定）下的 `cpu.max`、`cpu.stat`、`memory.pressure`、`memory.current`、`memory.max`、`memory.stat`；cgroup 沒有 `memory.pressure` 時改讀主機的 `/proc/pressure/memory`。每個檔案最多讀 8 KiB；每次讀取帶期限（間隔的一半，上限 2 秒），逾期即視為失敗。單一訊號缺失只是不參與判斷；讀取失敗或完全沒有訊號時**維持目前上限**，每 10 分鐘最多記一次 WARN。

**在容器中。** 以 `docker run --cpus=2 --memory=4g` 或 Kubernetes `limits` 執行時，cgroup v2 的 `cpu.max` 會把用於 load 比較的 CPU 數降為配額（例如 2，而不是主機的 64 核），`cpu.stat` 的節流比例反映配額是否用滿，`memory.max` 讓工作集比例生效（無限制時 `max` 不產生此訊號）。主機的 load average 在容器內看到的是整台主機的值，因此在共用主機上建議主要依賴節流與記憶體訊號，必要時調高 `loadHigh`。cgroup v1 或非 Linux 時沒有 cgroup 訊號，只用 load 與主機 PSI。

**Windows 與其他平台。** 沒有 load average、cgroup 或 PSI 可在不新增相依的情況下讀取；開關開了也只記一筆 INFO（`adaptive concurrency unavailable on this platform`）並維持設定的上限。Windows 上請以 `resources.*` 的固定值與作業系統的工作物件／容器限制控制並發。

**觀察。** 每次調整寫一筆 INFO（`adaptive concurrency lowered`／`recovering`／`restored`，含 `source`、`percent`、`cpuLimit`、`ioLimit`、`totalLimit`）。`/metrics` 的 `jelee_resources_{cpu,io,total}_effective` 是目前生效的上限，`jelee_resources_adaptive_pressure{source=...}` 指出是哪個訊號壓低了上限（見[共用資源指標](shared-work-budget.md#共用資源指標)）。追蹤欄位與採樣見[日誌與追蹤串聯](observability.md)。

## 內嵌封面擷取（G40.4）

預設關閉。

| 設定 | 環境變數 | 預設 | 說明 |
| --- | --- | --- | --- |
| `enableEmbeddedCovers` | `JELEE_ENABLE_EMBEDDED_COVERS` | `false` | catalog sync 結束時把已探測媒體的內嵌封面（`attached_pic`）原樣複製到圖片存放區 |

開啟時必須同時開啟 `JELEE_ENABLE_PROBE`（因此也需要 jobs／accounts 與已驗證的 Linux amd64 正式映像）、`JELEE_ENABLE_IMAGES` 並設定 `JELEE_IMAGE_STORE_ROOT`，否則啟動時設定驗證失敗。執行時探測能力不可用或存放區沒開時只記 WARN（`embedded_cover_prerequisite_unavailable`／`embedded_cover_runtime_unavailable`）並跳過這一段，服務照常啟動。它只用映像內已固定雜湊的 ffprobe 與既有沙箱，不需要也不會呼叫 ffmpeg（G37.1：正式映像不含 ffmpeg，本功能也沒有把它加進 Dockerfile）；`jelee-cli doctor` 在開關開啟時回報 `embedded_covers_ready`／`embedded_covers_tool_missing`；子行程同時 1 個、20 秒逾時、輸出 16 MiB、單張封面 3 MiB，每次 catalog sync 最多 512 次。schema 升到 79（新增 `item_embedded_cover_attempts`）；探測 parser 升為 `media-metadata-v3`（探測資料 schema 2，與 E4 的 MediaInfo 補充合併後的格式），升級後既有探測快取會在下次探測時重算。細節、優先序與界限見[本地圖片：內嵌封面擷取](local-images.md#內嵌封面擷取g404schema-79)。

## 章節圖擷取（G40.1）

| 設定 | 環境變數 | 預設 | 說明 |
| --- | --- | --- | --- |
| `enableChapterImages` | `JELEE_ENABLE_CHAPTER_IMAGES` | `false` | catalog sync 結束時（內嵌封面之後）把已探測媒體容器內已存的章節圖原樣複製到圖片存放區 |

前置條件與內嵌封面相同（探測、圖片、`JELEE_IMAGE_STORE_ROOT`），否則設定驗證失敗；執行時不可用只記 WARN（`chapter_image_prerequisite_unavailable`／`chapter_image_runtime_unavailable`），服務照常啟動。只用映像內固定雜湊的 ffprobe 與既有沙箱，**不從影格生成章節圖**（ADR 0007：正式映像不含 ffmpeg）；`jelee-cli doctor` 回報 `chapter_images_ready`／`chapter_images_tool_missing`。schema 升到 98（新增 `item_chapter_image_attempts`）。界限與行為見[圖片資產：章節圖](image-assets.md#章节图g401)。

## 遠端圖片抓取（G40.9）

預設關閉，即「僅本地圖片」模式：伺服器不發出任何圖片請求。

| 設定 | 環境變數 | 預設 | 說明 |
| --- | --- | --- | --- |
| `enableImageFetch` | `JELEE_ENABLE_IMAGE_FETCH` | `false` | 允許 `image_refresh` 任務把未鎖定、非手動、尚無內容的遠端圖片抓進圖片存放區 |

開啟時必須同時開啟 `JELEE_ENABLE_JOBS`、`JELEE_ENABLE_IMAGES` 並設定 `JELEE_IMAGE_STORE_ROOT`，否則設定驗證失敗。抓取只連公網 HTTPS 位址（SSRF 防護），規則與失敗處理見[圖片刷新任務](image-refresh-jobs.md)。關閉時 `image_refresh` 仍可送件與排程，只在原處讀取本地與 NFO 圖片檔、補填寬高、格式與顏色（G40.7），不發出網路請求。
## 相容層直投票據（G24.2，ADR 0015）

| 設定 | 環境變數 | 預設 | 說明 |
| --- | --- | --- | --- |
| `compatDeliveryTickets` | `JELEE_COMPAT_DELIVERY_TICKETS` | `true` | 相容層（`/compat`）為呼叫者的 native 工作階段簽發短效直投票據：PlaybackInfo、條目詳情與 AdditionalParts 的 `MediaSource.ETag`、`DeliveryUrl` 末尾的 `?tag=`、列表圖片 tag `<hex>.<票據>`；不帶任何驗證標頭的播放器（Jellyfin Android TV 的 ExoPlayer 與 Coil）因此能取串流、字幕、音軌、附件與海報 |

環境變數優先於設定檔。環境變數不是布林值（`true`／`false`／`1`／`0`…，含空字串）時啟動失敗（`invalid JELEE_COMPAT_DELIVERY_TICKETS`，不帶設定值），設定檔裡不是布林值則是 `invalid configuration file`。關閉時不簽發也不接受任何票據，回應與行為和引入票據之前逐位元組相同（不帶憑證的播放器回 401）；某個客戶端無法處理新的 `ETag`、`DeliveryUrl` 的 `tag` 或 119 字元的複合圖片 tag 時，可先關閉再回報。票據的金鑰由資料庫裡的工作階段權杖摘要與主金鑰（若有設定）派生，不需要遷移；有效期：串流與附屬檔 12～24 小時、圖片 24～48 小時，皆不超過工作階段本身，撤銷工作階段即失效。未設定主金鑰時資料庫備份外洩的風險與對策見[備份與還原](backup-restore.md#密鑰)，規則全文見[相容性矩陣](compat-matrix.md#驗證)與 [ADR 0015](adr/0015-compat-delivery-tickets.md)。

## Windows 上的媒體探測（G09.6）

Windows amd64 以「受限 token＋Job Object」直接執行已驗證的 `ffprobe.exe`，決定與理由見 [ADR 0011](adr/0011-windows-media-tool-confinement.md)，技術細節見[媒體 helper 隔離](media-sandbox.md#windows-amd64-confinement-g096)。

- **工具位置。** 只用清單固定的 Gyan 靜態版：`scripts/make.ps1 bootstrap-media` 後位於 `<安裝根>\.tools\media\windows-amd64\gyan-9.0.2\ffmpeg-9.0.2-essentials_build\bin\ffprobe.exe`，安裝根是 `jelee.exe` 所在 `bin\` 的上一層（例如 `C:\Jelee\bin\jelee.exe` 對應 `C:\Jelee\.tools\…`）。工作目錄與環境變數不能改變它；雜湊不符、路徑經過 junction／符號連結、放在網路共用（UNC）都視為不可用。路徑總長仍受 260 字元限制（見[探測驗證](probe-verification.md)的長路徑紀錄），請用短的安裝根。
- **執行身分。** 請以專用的標準使用者（非 Administrators、非 LocalSystem）執行服務，並只授予它媒體根目錄的讀取權。工具以低完整性（Low IL）執行：能讀服務使用者能讀的檔案，不能寫任何一般檔案或目錄，不能建立子程序，記憶體 2 GiB、CPU 30 秒，逾時或取消會終止整個 Job。不需要也不會改動媒體目錄的 ACL。
- **更新工具。** 服務執行期間 `ffprobe.exe` 被以「不共用寫入／刪除」的方式開著，無法覆寫、刪除或改名其上層目錄；更新 `.tools` 前請先停服務。
- **檢查。** `jelee-cli doctor probe`（或 `scripts/make.ps1 diag`）會實際以受限身分跑一次健康檢查，成功時 `reason` 為 `confined_process_verified`。
- **目錄探測與限制。** 沙箱健康檢查通過時，Windows 上的目錄掃描探測會啟用（探測身分與 `tool_versions` 在遷移 000108 起接受 `windows-amd64`，Windows 與 Linux 的快取結果分開）。開 `JELEE_ENABLE_PROBE=true` 時，啟動會跑一次健康檢查；失敗時記一筆 WARN（`code=probe_runtime_unavailable`，`reason=health_check_failed`），探測維持停用，沒有未隔離的備援。降級到 000108 之前的結構時，若已有 Windows 探測身分列會被拒絕，需先清除探測快取。只有 ffprobe 開放：MediaInfo、mkvtoolnix、Tesseract 在 Windows 仍是 `platform_unsupported`。

## 媒體庫語言設定的升級

第19／20版新增以下偏好；當前版本要求乾淨schema29，見[lock-only NFO](nfo-lock-only.md)。先執行資料庫遷移，再啟動新的服務；001–019保持原樣。第19版新增媒體庫文字語言及更新版本，第20版新增有序圖片語言清單。設定有更新時降版會拒絕丟失偏好；介面與回復限制見[媒體庫語言](tmdb-library-language.md)及[圖片語言](tmdb-image-preferences.md)。以下仍是首階段容器的歷史驗證。

## 首階段容器验证

2026-09-30 至 2026-10-01 在现有 WSL Docker 29.7.2 上构建并验证本地 `jelee/jelee:codex-current-test`，源码提交为 `f21d15668477bd5806e7e525149bfb373d9a68bd`，没有推送。构建使用 `docker build --network host`；这仅用于处理本机下载网络问题，不能据此改变部署网络边界。

- 镜像 ID：`sha256:17c550a0d89547b8d33f22d74bb205a2653d07017d1b1152b3600faddfe60c16`，Linux amd64。
- 配置确认 UID/GID 为 `65532:65532`，入口 `/jelee`，健康检查为 `/jelee-cli doctor`。（2026-10-04 起改为 `/jelee-cli doctor --checks config,database,migrations`，范围与当时的 doctor 相同；完整 doctor 见[故障排查](troubleshooting.md)。）
- 导出文件系统检查：三个程序均为静态 ELF64，没有 PT_INTERP 或 PT_DYNAMIC；没有 ffmpeg、ffprobe、shell、busybox 或 Go 工具链可执行文件。
- 项目 LICENSE 与源码逐字节一致，Go LICENSE/PATENTS 和 CA 证书存在。
- 使用非 root、只读根文件系统与移除全部 capabilities 运行，连接专用 PostgreSQL 完成 up、doctor、会话创建和测试资源登记。
- NFO 校验成功且原文 SHA256 不变；native 原字节/Range、伪装 UA 的 web 403、转码 409、目录和 healthy 均通过。停止后为 `Running=false ExitCode=0 OOMKilled=false`，迁移 down 成功。

当前证据见[构建与运行日志](evidence/container-current.txt)和[静态镜像检查](evidence/container-current-inspection.txt)。[旧容器日志](evidence/container.txt)保留首轮下载超时、重试和早期镜像的历史记录。静态检查容器已移除；本地测试镜像保留。

未启动 Compose、未创建部署数据库卷、未使用用户媒体目录。HTTP 样本仅为 36 字节传输 fixture，不能证明真实影片可播放或第三方客户端兼容。反向代理、更新/回滚、多架构镜像与完整部署验收仍待完成。正式发布前须补齐媒体探测工具、完整工具清单、完整依赖许可清单及其余部署验证。

**E4（2026-10-04）**：映像另含固定的 mkvtoolnix 102.0（只有 mkvmerge、mkvextract 與 22 個隨附函式庫）、MediaInfo 26.05 與 Debian libstdc++6／zlib1g／libgmp10，建置前需 `make bootstrap-matroska`；`tools/runtime-image` 在建置時逐位元組核對全部 49 個固定檔案。正式映像仍不含 ffmpeg、mkvpropedit 或 shell。擷取預設關閉，以 `JELEE_ENABLE_MATROSKA_EXTRACTION=true` 與私有的 `JELEE_MATROSKA_CACHE_ROOT` 開啟。本地實測（非 root、唯讀根）見[證據](evidence/matroska-runtime-image.txt)與 [mkvtoolnix 與 MediaInfo](matroska-tools.md)。

**字幕 OCR（G15.6，2026-10-05，預設關閉）**：把 Matroska 內的 PGS／VobSub 點陣字幕辨識成額外的 SRT 軌（原點陣軌照舊原樣直投，原檔不改）。需要 OCR 層映像：`make bootstrap-ocr` 後先建預設映像，再 `docker build -f deploy/ocr/Dockerfile --build-arg JELEE_IMAGE=jelee:local -t jelee:ocr .`（建置時 `tools/runtime-image -ocr` 逐位元組核對 110 個檔案；預設映像不含 Tesseract）。設定：

| 環境變數 | 預設 | 說明 |
| --- | --- | --- |
| `JELEE_ENABLE_SUBTITLE_OCR` | `false` | 開啟；需同時 `JELEE_ENABLE_MATROSKA_EXTRACTION=true` 與 `JELEE_MATROSKA_CACHE_ROOT` |
| `JELEE_SUBTITLE_OCR_CACHE_ROOT` | — | 必填；私有（0700）絕對目錄，不可與 Matroska 快取相同或互相包含 |
| `JELEE_SUBTITLE_OCR_CACHE_MAX_BYTES` | 268435456 | 16 MiB–1 TiB |
| `JELEE_SUBTITLE_OCR_LANGUAGES` | `eng` | 逗號分隔：`eng`、`chi_tra`、`chi_sim`、`jpn` |
| `JELEE_SUBTITLE_OCR_PICTURES_PER_MINUTE` | 60 | 1–6000，任一滾動 60 秒內的上限 |
| `JELEE_SUBTITLE_OCR_CONCURRENCY` | 1 | 1–4 個同時的 Tesseract 行程（每個單執行緒、峰值約 100–175 MiB） |
| `JELEE_SUBTITLE_OCR_QUEUE_SIZE` | 16 | 等待中的來源數上限 |

原生用戶端讀播放資訊時排入背景辨識，完成後自有 API 的字幕軌多一個 `ocr` 物件、相容層多一條標題加註「(OCR)」的外掛 SRT。工具缺席或被改時 OCR 停用並記 `subtitle_ocr_runtime_unavailable`，`jelee-cli doctor --checks subtitle_ocr` 回報狀態。準確率、資源開銷與限制見 [字幕 OCR](subtitle-ocr.md)，容器實測見[證據](evidence/ocr-runtime-image.txt)。

## 探索埠與防火牆

現有 Go 容器僅需發布設定的 HTTP 埠，PostgreSQL 保持內部網路；不發布 UDP 1900／7359，不需 SSDP 多播或路由器自動開埠。反向代理連至設定的 HTTP listener，客戶端自行輸入服務網址。防火牆僅允許實際使用的 HTTP／HTTPS 入口；不要為服務新增探索埠規則。

上游 C# 樹已於 2026-10-04 整體移出工作樹（`21a8600bd3`，最後完整提交以標籤 `upstream-csharp-final` 標記），伺服器 UDP 7359 探索、DLNA／SSDP／UPnP 與直播／調諧器的 UDP socket 都不在交付程式碼中；Go 執行時只建立一個 HTTP listener（`internal/platform/runtime`），`go.mod` 沒有相關依賴，見[探索裁剪](server-discovery-removal.md)與[移除記錄](legacy-removed-features.md)。尚未做的是區域網路上的 SSDP 探測無回應實測（G05.3）。

## 網路隱私與公開入口

公開位址、代理、Host、登入限流與HSTS的現況見[網路隱私](network-privacy.md)。客戶端直接連線所使用的公網IP無法對該客戶端隱藏；完整可信代理與公網部署驗收仍待完成。

第21版新增[人工元資料與欄位鎖](item-metadata.md)，保留已有001–020遷移。第21版有人工欄位狀態時降版拒刪；當前binary要求乾淨schema29。第24版新增項目NFO確認觀察，保留紀錄時也拒絕降版；001–023保持，先遷移再啟動。

第25版新增[獨立NFO欄位鎖](nfo-field-lock-intent.md)，缺值欄位亦受保護；001–024保持不變，保留任何獨立鎖時拒絕25→24降版。啟動新binary前先遷移。

第26版擴充[lock-only NFO投影](nfo-lock-only.md)；001–025保持，保留新投影鎖定證明時拒絕26→25降版，既有四文字鎖保持。

第27版新增[排序標題](nfo-sort-title.md)的文字、來源與鎖；001–026保持。含排序標題欄位或新版投影證明時拒絕27→26，人工清空也不能藉降版刪除。

第28版新增[四種文字欄位](nfo-text-fields.md)，九欄來源／獨立鎖／人工patch與同交易套用；001–027保持。保留新欄位或新版投影證明時拒絕28→27，人工空值也保護。

第29版新增[年份有型別保存](nfo-year-fact.md)，年份來源／鎖／人工null清除與文字同交易。001–028保持；保留年份資料或新版proof時拒絕29→28。

## 响应压缩（G11.7）

Jelee 用标准库 gzip 压缩非媒体响应（JSON、NDJSON、HTML、CSS、JavaScript、纯文本、CSV），只在客户端带 `Accept-Encoding: gzip` 且响应体达到门槛时压缩；原文件直投、轨道、附件、字幕、图片、带 `Range` 的请求与 206 一律原样发送。规则与 `ETag` 的处理见 [API 参考](api-reference.md#响应约定)。

| 配置（`compression`） | 环境变量 | 默认 | 说明 |
| --- | --- | --- | --- |
| `mode` | `JELEE_HTTP_COMPRESSION` | `gzip` | `gzip` 或 `off`；关闭后不压缩也不加 `Vary: Accept-Encoding` |
| `level` | `JELEE_HTTP_COMPRESSION_LEVEL` | 5 | gzip 级别 1（最快）～9（最小） |
| `minBytes` | `JELEE_HTTP_COMPRESSION_MIN_BYTES` | 1024 | 小于此大小的响应体原样发送（1～1048576） |

代价：50 条条目的列表页（约 5 KiB）在默认级别下的编码时间约为 JSON 编码本身的 1 倍（`BenchmarkWriteJSONItemPageGzip`），门槛以下的小响应只多一次缓冲（`BenchmarkWriteJSONErrorCompressionPassthrough`）。反向代理若已统一压缩，可设 `JELEE_HTTP_COMPRESSION=off` 避免重复工作；无论哪边压缩，代理都不得压缩直投与 Range 响应（见下节）。HTTP/2 只由反向代理在 TLS 上提供，Jelee 本身只监听明文 HTTP/1.1；WebSocket 尚未实现。

## API 限流、处理时限与请求体上限（G08.7）

Jelee 对 `/api/` 与 `/compat` 的请求套用每客户端令牌桶限流、整体处理时限与请求体上限；直投、轨道、字幕、附件、图片与播放信息一律豁免，播放不会被打断。图片（含变体与章节图）不计入主桶，只受 `images.maxConcurrent` 并发准入与 `images.timeoutSeconds` 约束。行为细节见 [API 参考](api-reference.md#通用限流处理时限与请求体上限g087)。

| 配置（`api`） | 环境变量 | 默认 | 说明 |
| --- | --- | --- | --- |
| `rateLimit.mode` | `JELEE_API_RATE_LIMIT` | `on` | `on` 或 `off`；关闭后不限流、不发 `RateLimit-*` 标头（登录限速与客户端管控规则不受影响） |
| `rateLimit.requestsPerSecond` | `JELEE_API_RATE_LIMIT_RPS` | 50 | 每个客户端每秒补充的请求数（1～10000） |
| `rateLimit.burst` | `JELEE_API_RATE_LIMIT_BURST` | 300 | 桶容量，即可连续突发的请求数（1～100000） |
| `rateLimit.maxClients` | `JELEE_API_RATE_LIMIT_MAX_CLIENTS` | 65536 | 内存中最多保留的桶数，超过时淘汰最久未用者（16～1048576） |
| `timeoutSeconds` | `JELEE_API_TIMEOUT_SECONDS` | `max(30, requestTimeoutSeconds)` | 非串流请求的整体处理时限（秒，不得小于 `requestTimeoutSeconds`，至多 600） |
| `maxBodyBytes` | `JELEE_API_MAX_BODY_BYTES` | 8388608 | 请求体上限（2 MiB～256 MiB） |

限流状态只在每个实例的内存中，多实例各算各的，重启后清空；需要全局配额时在反向代理或负载均衡层另行限制。反向代理后部署时务必设定 `trustedProxies`，否则所有匿名请求都会记在代理地址上而互相拖累。被拒请求与逾时次数见指标 `jelee_http_rate_limited_total`、`jelee_http_timeouts_total`（[指标](metrics.md)）。

## 反向代理（G37.3）

参考配置：[`deploy/nginx/jelee.conf`](../deploy/nginx/jelee.conf)（nginx ≥ 1.25.1）与 [`deploy/caddy/Caddyfile`](../deploy/caddy/Caddyfile)（Caddy 2.7+）。**两份配置都只是参考，尚未在真实公网部署、真实客户端或真实影片上验收**；上线前必须在自己的环境按本节末尾的核对清单验证。

两份配置共同遵守的约定：

| 项目 | 做法 | 对应 Jelee 行为 |
| --- | --- | --- |
| Host | 只为配置的公开域名转发，并把该域名作为 `Host` 传给 Jelee；其他 Host／裸 IP 直接断开（nginx `444`、`ssl_reject_handshake`；Caddy `abort`、无证书） | `JELEE_ALLOWED_HOSTS` 必须包含该域名，否则返回 `invalid_host`（400） |
| 客户端地址 | 边缘代理用真实对端覆盖 `X-Forwarded-For`，并删除客户端带来的 `Forwarded`、`X-Real-IP`、`X-Forwarded-Host`、`X-Forwarded-Proto` | 只有命中 `JELEE_TRUSTED_PROXIES` 的对端才采用 XFF，见[可信代理](trusted-proxies.md) |
| Range／直投 | 原样转发 `Range`、`If-Range`；关闭响应缓冲（nginx `proxy_buffering off`、`proxy_max_temp_file_size 0`；Caddy `flush_interval -1`）；不缓存、不压缩 | Jelee 自己处理单段／多段 Range 与条件请求 |
| 超时 | 连接 5 秒；上游读取／客户端发送超过 Jelee 的 30 秒单次写入超时 | 暂停播放的客户端由 Jelee 断开后以 Range 续传 |
| 请求体 | 上限 4 MiB，略高于 Jelee 最大 JSON 请求体 2 MiB | 精确上限由 Jelee 各路由执行，超限返回 `body_too_large` |
| TLS／HSTS | TLS 1.2/1.3、HTTP/2，代理端加 `Strict-Transport-Security` | Jelee 只在直接 TLS 时发 HSTS |
| 隐私 | 隐藏代理版本与 `Server`／`Via`／`X-Powered-By`；`/metrics` 只允许本机访问；访问日志含客户端地址，需缩短保留期并限制读取权限 | Jelee 使用相对 URL，不依据转发头生成公开地址 |

兼容层（`/compat`）的直投与图片网址在查询串里带 12–48 小时有效的会话票据（`tag`，[ADR 0015](adr/0015-compat-delivery-tickets.md)），播放器把令牌放进 `api_key` 时也一样在查询串里：参考配置的访问日志（nginx `combined`、Caddy 默认格式）会记录完整的请求网址，建议改成不记查询串的格式（例如 nginx 的 `log_format` 用 `$request_method $uri` 而不是 `$request`），或缩短保留期并限制读取权限，与上游对 `ApiKey` 的建议相同。

`JELEE_TRUSTED_PROXIES` 必须与代理**连到 Jelee 时的源地址**一致：代理与 Jelee 同机且 Jelee 监听 `127.0.0.1:8097` 时为 `127.0.0.1/32,::1/128`；使用随附 Compose 时，Jelee 看到的通常是 Docker 网桥网关地址而不是 `127.0.0.1`，应填能匹配它的最小 CIDR。不要把客户端可以直连的网段列为可信。代理前面还有 CDN／负载均衡时，nginx 改用 `$proxy_add_x_forwarded_for` 并配置 `set_real_ip_from`，Caddy 配置全局 `trusted_proxies`。

本仓库内只做过以下离线检查：nginx 1.29.8 容器 `nginx -t` 与 Caddy 2.11.6 容器 `caddy validate`／`caddy fmt` 通过；在本机用替身上游（非 Jelee）确认 206 Range 透传、伪造 XFF 被替换、`Forwarded`／`X-Real-IP` 被删除、未知 Host 被断开。这不能代替真实部署验收。

上线核对清单：

1. 从外网请求 `https://域名/healthz` 返回 200；用错误 Host、裸 IP 请求不会到达 Jelee。
2. 对直投地址发送 `Range: bytes=0-1023` 与末尾区段请求，确认 206、`Content-Range` 正确；在真实客户端拖动进度条与长时间暂停后续播。
3. 播放大文件时观察代理所在主机的磁盘：不应出现代理临时文件增长。
4. 登录限流与帐号稽核记录的是客户端地址而不是代理地址；Jelee 日志没有 `untrusted_peer`／`invalid_chain` 告警。
5. 检查响应头、错误页与重定向中没有内网地址、上游端口或版本号；外网无法绕过代理直连 Jelee 端口。

## 升级、滚动升级与回滚（G37.4、G37.5）

每个 Jelee 版本只接受一个确切的 schema 版本（`internal/adapter/postgres` 的 `SchemaVersion`），新旧版本不能同时对同一数据库提供服务。因此：

- **需要迁移的升级不能零停机滚动。** 步骤：备份 PostgreSQL → 停止旧服务（Compose `stop_grace_period: 20s`，服务先停止接受连接，再排空请求与工作程序）→ 运行 `jelee-migrate up` → 启动新版本 → 等待 `/readyz` 返回 200 后再开放流量。
- **不改变 schema 的版本**可以蓝绿切换：在另一端口启动新实例，`/readyz` 为 200 后把代理上游改到新端口并平滑重载（`nginx -s reload` 或 `caddy reload`），再停止旧实例。旧实例上的长时间直投连接会在排空期限后断开，客户端需以 Range 续传。
- **回滚**：先停服务；如果升级执行过迁移，用旧版本对应的 `jelee-migrate down --i-understand` 逐级回退，或直接恢复升级前的备份。多个版本在保留新增数据时会拒绝降版（见上文各版本说明），此时只能恢复备份。
- `/healthz` 只表示进程存活；`/readyz` 会检查数据库等依赖（`data.checks` 列出各依赖状态，见「啟動自檢與就緒檢查」），代理健康检查与切换判断应使用 `/readyz` 的状态码。容器内置健康检查使用 `jelee-cli doctor`。

以上步骤由现有关闭与迁移行为推导，尚未做过完整的升级／回滚演练（G37 验收项仍待完成）。

## 故障排查（G37.5）

先运行 `make diag`（Windows：`scripts/make.ps1 diag`）。该入口依次执行 `jelee-cli doctor tools`、`doctor probe` 与 `doctor`，并在全部输出后汇总失败；要收集完整诊断包用 `jelee-cli diag export --out jelee-diag.zip`（G50.2，见[故障排查](troubleshooting.md#diag-export)）。

| 现象 | 优先检查 |
| --- | --- |
| 播放卡顿、无法拖动 | 代理是否关闭了响应缓冲、是否原样转发 `Range`；代理或 CDN 是否压缩／缓存媒体；`JELEE_MAX_STREAMS` 是否过小（返回 `stream_limit`，429）；是否触及每用户／每设备播放上限（`user_stream_limit`／`device_stream_limit`，429）或该用户被设置了带宽上限，见[直投限制](direct-delivery.md#撤销即断流并发播放与带宽上限g074g454)；客户端是否为 native 会话（web 会话播放返回 `web_playback_disabled`，403）。Jelee 不转码，客户端不支持的编码无法靠服务端解决 |
| 所有请求 400 | `invalid_host`：把代理传入的公开域名加入 `JELEE_ALLOWED_HOSTS` |
| 登录限流把所有用户算作同一人 | `JELEE_TRUSTED_PROXIES` 未覆盖代理实际源地址；日志出现 `untrusted_peer` 即为此原因 |
| 代理 502／504 | Jelee 是否在运行、代理连接的地址与 `JELEE_LISTEN` 是否一致；Compose 只向宿主环回发布 8097 |
| 扫描异常 | 用 `jelee-cli jobs` 查看任务状态与错误码；媒体卷需要 UID 65532 可读、父目录可遍历；详见[任务 API](jobs-api.md)与[文件清单扫描](scanning-filesystem.md) |
| 数据库连接失败 | `jelee-cli doctor` 与 `jelee-migrate status`；服务在 schema 不匹配时拒绝启动，先执行迁移；远程数据库使用证书验证的 `sslmode` |
| NFO 权限或读取失败 | 未开启写回（`JELEE_ENABLE_NFO_WRITE`）时 NFO 只读、不需要写权限，开启后媒体目录须可写；用 `make nfo NFO_ROOT=<绝对根目录> NFO_FILE=<相对路径>` 离线验证单个文件；详见 [NFO 工作流程](nfo-worker.md) |
| 图片取得失败 | 本地图片见[本地海报](local-images.md)；外部抓取受 SSRF 策略限制，私网／环回地址会被拦截，见[出站请求盘点](outbound-request-audit.md)与 [TMDB 重试](tmdb-retry.md) |
| 告警触发 | 依告警名称查 [Runbook](runbook.md) 对应小节：每条告警都写明意义、确认、处置与回复验证 |
| 目录与文件对不上 | `jelee-cli consistency check --library 名称` 检查孤儿条目／文件、版本计数、播放统计漂移、图片／NFO／外挂轨与实际文件、探测与图片快取、约束状态，见[资料一致性检查](consistency.md) |
| 需要修复数据 | `jelee-cli repair <动作> --dry-run` 预演，确认后 `--yes` 执行：重建条目、图片变体、探测快取，重算统计，清理孤儿记录，重新同步 NFO，修复计数，见[自愈动作](repair.md) |
| 服务拒绝启动并记录 `startup self-check failed` | 日志中 `component=selfcheck` 那一行的 `code` 指出哪项不变量不满足，见下文「启动自检与就绪检查」 |

## 維運：監控、告警與一致性檢查（G50.3、G50.6）

**監控與告警。** 啟用 `JELEE_ENABLE_ACCOUNTS=true` 與 `JELEE_ENABLE_METRICS=true`，以管理員工作階段權杖讓 Prometheus 抓取 `GET /metrics`。[`deploy/prometheus/prometheus.example.yml`](../deploy/prometheus/prometheus.example.yml) 是抓取設定範例（job 名稱必須是 `jelee`，權杖放 0600 憑證檔並在工作階段到期前更換），[`deploy/prometheus/jelee-alerts.yml`](../deploy/prometheus/jelee-alerts.yml) 是預設告警規則：

| 告警 | 嚴重度 | 依據 |
| --- | --- | --- |
| `JeleeScrapeFailed` | critical | `up` 為 0：服務停止或資料庫不可達（`/metrics` 每次向資料庫驗證） |
| `JeleeDatabasePoolSaturated` | warning | 連線池用滿且有取得被取消 |
| `JeleeDiskSpaceLow`／`JeleeDiskSpaceCritical`／`JeleeDiskWillFillIn24h` | warning／critical／warning | 暫存、圖片存放區與日誌目錄所在檔案系統的可用空間與趨勢 |
| `JeleeMemoryNearLimit` | warning | heap 超過 `GOMEMLIMIT` 的 90% |
| `JeleeScanConsecutiveFailures` | warning | 任一媒體庫連續 3 次掃描失敗 |
| `JeleeJobLeasesExpired` | warning | 工作租約過期而無 worker 接手 |
| `JeleeBackgroundJobFailing` | warning | Webhook 投遞、觀看統計彙總、播放進度 flush 或字幕 OCR 的背景工作 30 分鐘內只有失敗 |
| `JeleeWebhookDeadLetters`／`JeleeWebhookDeadLettersHigh` | warning／critical | Webhook 死信增加／累積達 100 |
| `JeleeClientBlockBurst` | warning | 客戶端控制每分鐘拒絕超過 100 個請求（G47.8） |
| `JeleeDevModeActive`／`JeleeDevModeLongRunning` | warning／critical | 開發者模式開啟 30 分鐘／超過 8 小時 |
| `JeleeConsistencyFindings`／`JeleeConsistencyCheckStale` | warning／info | 一致性檢查有發現／超過 8 天沒有完成的檢查 |

每條告警的處置步驟見 [Runbook](runbook.md)，指標定義見[指標契約](metrics.md#維運告警指標g506)。版本內沒有固定 `promtool`；規則語法與指標存在性由 `internal/platform/telemetry/alerts_test.go` 檢查，部署端有 `promtool` 時可再跑 `promtool check rules`。

**資料一致性檢查。** `jelee-cli consistency check [--library 名稱]` 在服務主機上直接檢查（預設只報告，結束碼 3 表示有發現）；`--fix` 只修正可逆的參照與統計計數，寫入修正日誌與稽核，`jelee-cli consistency revert --run RUN_ID` 還原。定期檢查以 `JELEE_JOB_CONSISTENCY_INTERVAL_HOURS`（例如 `168`＝每週）啟用，任務在任務清單中可觀察與取消。備份提醒以 `JELEE_JOB_BACKUP_REMINDER_DAYS`（例如 `7`，預設 0 關閉）每天檢查最後一次元資料匯出（也可改用 `POST /api/v1/schedules` 建立 `backup_reminder` 排程，可設時區與窗口，見[任務排程](job-schedules.md)）；字幕擷取快取清理與按媒體庫移除外部元資料為手動任務，見[維護任務](maintenance-jobs.md)。完整說明、報告格式與限制見[資料一致性檢查](consistency.md)。

**自愈動作（G50.4）。** `jelee-cli repair <動作> --dry-run` 列出會受影響的對象與數量（不寫任何東西），確認後 `--yes` 執行並寫稽核，再跑一次影響為 0；`stats`、`counts` 可以 `jelee-cli repair revert --run RUN_ID --yes` 回滾。`image-variants` 與 `nfo` 由執行中的服務完成（`--token-stdin` 或 `POST /api/v1/admin/repairs`）。完整說明見[自愈動作](repair.md)。

## 啟動自檢與就緒檢查（G50.5）

**啟動自檢。** 服務組好 HTTP 處理器之後、開始監聽之前，對自己送幾個程序內請求並檢查環境；每項結果以 `component=selfcheck` 記一行日誌（`check`、`status`、`code`，都是固定值）：

| 檢查 | 通過 | 不通過 |
| --- | --- | --- |
| `access_filter` 權限過濾器已裝配 | 不帶憑證的 `GET /api/v1/users/me`、`/api/v1/items`、`/api/v1/jobs`（依啟用的模組）都被拒絕：401、403，或引導前的 503 `setup_required` | 任一個回 2xx／3xx／404：**拒絕啟動**（`access_filter_missing`） |
| `transcode_unreachable` 轉碼路徑不可達 | `/transcode` 與 HLS 路徑回 409 `transcode_disabled` | 其他狀態：**拒絕啟動**（`transcode_guard_missing`）。程式碼層面另由 `TestDeliveryPackagesCannotRunEncoders` 保證投遞套件無法啟動任何程序 |
| `encoder_absent` | PATH 上沒有 `ffmpeg` | 有：**告警**（`encoder_on_path`）。Jelee 從不執行它，但正式映像不含任何編碼器，出現代表主機或映像不是發行版本 |
| `dev_mode` 開發者模式狀態 | 未啟用（`dev_disabled`） | 實例具備開發者模式能力（`dev_capable`）或有進行中的工作階段（`dev_session_active`）：**告警** |

設定錯誤、schema 版本不符（`jelee-migrate up`）、資源與建構依賴問題原本就在這一步之前拒絕啟動。拒絕啟動時程序以結束碼 1 結束，標準錯誤提示查看日誌。

**就緒檢查。** `/readyz` 的狀態碼語意不變：資料庫可連且 schema 版本正確就回 200（引導未完成也是 200，`data.setup` 為 `required`），否則 503 `not_ready`。回應另含依賴狀態，200 時在 `data.checks`、503 時在 `error.details.checks`：

| 鍵 | 值 |
| --- | --- |
| `database` | `ok`、`unavailable` |
| `schema` | `current`、`migration_required`、`newer`、`dirty`、`unknown` |
| `jobs` | `idle`、`busy`（有排隊或執行中的任務）、`stalled`（有執行中任務的租約過期超過一分鐘，worker 可能已死）、`disabled`、`unknown` |
| `probe` | `available`、`unavailable`（已啟用但隔離執行環境不可用）、`disabled` |
| `images` | `ok`、`no_store`（沒有設定持久存放區）、`disabled` |
| `devMode` | `off`、`active` |
| `startup` | 啟動自檢結果：`ok`、`warn` |

只有 `database` 與 `schema` 決定狀態碼；其他是給維運判讀的資訊，例如 `jobs=stalled` 對照告警 `JeleeJobLeasesExpired`。所有值都是固定代碼，不含版本號、數量、位址、路徑或錯誤文字，所以 `/readyz` 可以照舊公開給負載平衡器與探針；細節（實際版本、錯誤碼）用主機上的 `jelee-cli doctor` 看。

**建議的例行作業。** 每週一致性檢查；每次升級前 `jelee-cli doctor` 與備份；告警觸發時先依 Runbook 確認，再視需要以 `jelee-cli diag export --out …` 收集診斷包。
