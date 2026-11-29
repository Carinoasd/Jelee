# 開發者模式（G45）

> **警告：開發者模式只供開發與除錯，絕對不可在生產環境啟用。** 開啟後可以放寬登入限速、權限嚴格模式、Host 校驗、SSRF 攔截等保護，並把額外資料寫進日誌。生產部署請設定 `JELEE_ENV=production`（官方容器映像預設如此），此時所有開發者設定一律被忽略並告警。

本文列出 Jelee 開發者模式的開啟方式、可見標記、每一個開關（預設值、風險、恢復方式）、危險操作的二次確認、自動降級，以及刻意不接線的項目與理由。

- 狀態機與門檻：`internal/platform/devmode/`（`gate.go` 門檻、`state.go` 狀態機、`toggles.go` 開關與危險操作目錄、`controller.go` 共用工作階段與到期、`record.go`）。
- 儲存：`internal/adapter/postgres/devmode.go`，遷移 `000072_dev_mode`（`dev_mode_state` 單列、`dev_mode_tokens`）。
- HTTP：`internal/adapter/http/devmode.go`（路由、pprof）、`devbody.go`（請求／回應體日誌）、`devdebug.go`（錯誤堆疊）、`client_simulate.go`（模擬客戶端）、`devmode_openapi.go`；邊界中介層 `server.go` 的 `boundary`。
- 其他接點：`internal/adapter/postgres/devmode.go` 的 `devToggleSQL`（圖片鎖定、客戶端命中位址在 SQL 內判斷）、`internal/platform/logging`（`Router.SetDeveloperClientIP`）、`internal/adapter/metadata/devmock.go`（TMDB mock）、`internal/adapter/images/devmock.go`（圖片 mock）。
- 執行期：`internal/platform/runtime/devmode.go`（控制器、日誌層級、SQL 日誌、背景重新整理）。
- CLI：`jelee-cli devmode enable|disable|status`（`cmd/jelee-cli/devmode.go`）。
- 前端：`web/src/features/devmode/`（頂部常駐橫幅，四語）；`web/src/features/devconsole/`（API 控制台，G49.4，見下文）。
- 相關文件：各角色在開發者模式下的差異見[權限矩陣](permission-matrix.md)；日誌開關見[日誌](logging.md)；開發者路由的契約見 [API 參考](api-reference.md)。

## 開啟流程（G45.1、G45.2）

開發者模式需要**同時**滿足下列門檻，缺任何一項都不會開啟：

1. 伺服器與 CLI 的環境變數 `JELEE_DEV_MODE=true`（只接受 `true`／`false`／空值，其他值拒絕啟動）。
2. 設定檔（`JELEE_CONFIG`）中 `"dev": {"enabled": true}`。
3. 一次性權杖：只有伺服器能產生，且只從**環回入口**取得：

   ```sh
   curl -sS -X POST -H 'Content-Type: application/json' -d '{}' http://127.0.0.1:8097/api/v1/dev/token
   ```

   傳輸層來源必須是環回位址，而且請求不得帶任何轉送標頭（`Forwarded`、`X-Forwarded-*`、`X-Real-IP`），否則一律回 404——同主機上的反向代理不會把遠端用戶端變成「環回」。權杖 5 分鐘內有效，只能兌換一次；資料庫只存 SHA-256 摘要；簽發寫稽核 `devmode.token_issued`。
4. 用 CLI 兌換權杖：

   ```sh
   JELEE_DEV_MODE=true JELEE_CONFIG=/path/dev.json jelee-cli devmode enable --token jdm_… [--ttl 2h]
   ```

   CLI 自己也要滿足 1、2 且不在生產環境；權杖一經提交就作廢（即使這次因其他原因被拒）。成功寫稽核 `devmode.enabled`（時間、來源 `cli`、設定差異 `configDiff`、開始與到期時間），被拒寫 `devmode.denied`（含缺少的門檻；生產環境拒絕標記 `alert`）。

HTTP **永遠不能**開啟開發者模式：沒有任何網址能直接開啟，只有環回入口能拿到權杖，權杖只有 CLI 兌換。

生產環境：`JELEE_ENV=production`（不分大小寫、可含前後空白）時，伺服器與 CLI 都忽略全部開發者設定；伺服器啟動時寫 ERROR 日誌（`devmode_production_denied`），`jelee-cli doctor` 回報 `devmode_production_ignored`。官方 `Dockerfile` 設定 `ENV JELEE_ENV=production` 與標籤 `org.jelee.channel=production`，所以容器映像預設禁用；要在容器裡開發，必須刻意覆寫 `JELEE_ENV`。

在 1、2 都成立的實例（「可開發實例」）上才會註冊開發者路由；其他實例完全沒有這些路由（404），也不套用任何放寬。初始引導（G18）完成前，引導閘門會擋下權杖路由（503 `setup_required`），請先完成引導。

## 狀態保存與多實例

- 工作階段存在 PostgreSQL 的單列 `dev_mode_state`（是否啟用、開始與到期時間、來源、已開啟的開關、版本號），所有實例與 CLI 共用。每個實例每 2 秒重新讀取（不可開發的實例每 10 秒），變更也會立即更新發出變更的那個實例。
- 每個實例**用自己的時鐘**判斷到期：到期那一刻起，標頭、系統資訊與所有放寬立刻失效，不必等資料庫。
- 任何**不滿足門檻**（缺開關或在生產環境）的實例只要看到資料庫中有啟用中的工作階段，就立刻把它關掉並寫稽核 `devmode.disabled`（原因 `instance does not meet the developer mode thresholds`）：混合部署時以最嚴格的實例為準。
- **重啟預設不繼承**（G45.7）：每個實例啟動時會把資料庫中的工作階段關掉（稽核 `devmode.disabled`，原因 `process restart`）。多實例滾動重啟時，開發者模式也會因此結束，需要重新開啟。若確實要跨重啟保留，設定 `"dev": {"persistAcrossRestart": true}`；每次因此保留都會寫 WARN 日誌 `devmode_persisted`。到期時間不因重啟延長。

## 持續可見（G45.3）

開發者模式啟用期間：

- 每個 HTTP 回應帶 `X-Jelee-Dev-Mode: true`（關閉時一律 `false`，包括 404、錯誤與相容層回應）。
- `GET /api/v1/system` 回 `"devMode": true` 與 `"devModeExpiresAt"`（RFC 3339）；這兩個欄位公開，讓任何用戶端都能警告使用者。開關清單只給管理員。
- 啟動時：可開發實例寫 WARN（`never run this configuration in production`）；生產環境卻帶開發設定寫 ERROR。
- 每 5 分鐘一次 WARN 提醒（`devmode_active`，含到期時間與已開啟的開關）；每次開啟、關閉、到期、開關變更與拒絕也各寫一行 WARN（生產環境拒絕為 ERROR）。
- 網頁前端每一頁頂部顯示常駐紅色橫幅（`role="alert"`，含自動關閉時間），每分鐘重新確認；四語（zh-CN、zh-TW、ja-JP、en-US）。

## 開關一覽（G45.4、G45.5）

所有開關預設關閉，只在工作階段有效期間生效，工作階段結束（到期、`jelee-cli devmode disable`、`POST /api/v1/dev/disable`、重啟、被不可開發實例關閉）時全部恢復生產預設。標示「危險」的開關開啟時必須帶 `"iUnderstand": true`（G45.6），關閉時不需要。開關以管理員 API `PUT /api/v1/dev/toggles/{toggle}` 切換，每次切換寫稽核 `devmode.toggle_changed`，被拒寫 `devmode.denied`。

「未接線」的開關在 API 中顯示 `available: false`，開啟時回 409 `devmode_toggle_unavailable`（不會假裝生效）。部分開關只在對應子系統啟用時接線（表中「接線」欄的條件），條件不成立時同樣是 `available: false`。

### 可放寬的限制（G45.4）

| 開關 | 危險 | 接線 | 開啟時的效果 | 風險 | 恢復 |
| --- | --- | --- | --- | --- | --- |
| `relax_login_rate_limit` | 否 | 已接 | 網頁、原生與相容層登入不再計入 IP／帳號的登入限速桶（`LoginLimiter`） | 可被暴力嘗試密碼 | 關閉後下一次嘗試起恢復計數；**帳號連續失敗鎖定（`accounts.lockAfter`）仍然生效** |
| `relax_api_rate_limit` | 否 | 已接 | 客戶端管控（G47）的 `rate_limit` 規則不再回 429；命中仍會記錄 | 單一客戶端可耗盡資源 | 下一個請求起恢復 |
| `relax_playback_concurrency` | 否 | 已接 | 新的播放不受每使用者／每裝置並發上限（含使用者覆寫）限制 | 使用者可同時開大量串流 | 之後的新播放恢復限制；已放行的播放跑完為止。程序層級的 `maxStreams` 資源上限**不放寬** |
| `relax_bandwidth_limit` | 否 | 已接 | 新的播放不受頻寬上限限制 | 單一使用者可佔滿頻寬 | 之後的新播放恢復；已放行的播放維持放行時的速率 |
| `relax_ignore_rules` | 否 | **刻意不接** | — | — | 理由見「刻意不接的開關」 |
| `relax_nfo_read_only` | 是 | **刻意不接** | — | — | 理由見「刻意不接的開關」 |
| `relax_image_lock` | 否 | 已接（需啟用圖片 `enableImages`） | 選擇要提供哪一張圖時，鎖定不再優先：同一個槽位只依來源（本機 > NFO > 遠端 > 內嵌 > 上傳）挑選。適用 `/images` 讀取、來源備援清單與列表的圖片標籤（相容層 ImageTags）。**只改變讀取，不寫入任何資料**：鎖定旗標原樣保存，圖片重新整理、掃描匯入、上傳與鎖定變更照舊尊重鎖定 | 使用者看到被鎖定以外的圖片 | 關閉或工作階段結束後下一次讀取起恢復；判斷在 SQL 內以 `dev_mode_state` 與資料庫時鐘進行（同 G48.9） |
| `relax_permission_strict` | 是 | 已接 | 暫停 `access_policy.restrict_admins`：**只有管理員**恢復看見全部內容（見下節 G48.9） | 管理員看到原本對自己隱藏的內容 | 關閉或工作階段結束後下一個查詢起恢復 |
| `relax_host_strict` | 是 | 已接 | 任何語法合法的 `Host` 都接受（不再比對 `allowedHosts`）；格式錯誤仍回 400 | DNS rebinding、Host 標頭攻擊 | 下一個請求起恢復 |
| `relax_ssrf_strict` | 是 | 已接（需啟用 Webhook） | Webhook 出站客戶端額外允許私網（RFC 1918、ULA）、CGNAT 與環回目標，便於本機測試接收端；連結本地位址（含雲端中繼資料 169.254.169.254）、未指定與多播位址**永遠拒絕**；TMDB／圖片抓取仍受主機白名單限制 | 透過 Webhook 探測內網 | 下一次連線起恢復；已存的私網目標之後投遞會被拒絕 |
| `relax_public_ip_hiding` | 是 | 已接（需正式日誌路由，`jelee` 主程式即是；沒有日誌路由的程序整個開關 `available: false`，命中清單的放寬也一併不可用） | 公網 IP 隱藏的兩個執行期約束暫停：運行日誌的 `clientIp` 不再依 `ipMode` 刪除或遮罩，寫出完整地址；客戶端管控命中清單與匯出（G47.9）的 `network` 由 /24、/48 改為完整位址 /32、/128。帳號稽核與已知客戶端清單本來就保存完整位址給管理員，不受影響 | 日誌與命中清單含可識別個人的位址 | 下一行日誌、下一次讀取起恢復；已寫出的日誌行不會改寫（`logs`、`diag export` 重新脫敏時仍依 `ipMode` 處理），資料庫中的命中列本來就是完整位址，只有讀取時遮罩 |
| `relax_client_ua_block` | 否 | 已接 | 客戶端管控的拒絕（`client_blocked`）與待核准（`client_pending_approval`）判定暫停，適用所有維度（不只 User-Agent）；唯讀、強制重新登入、限速照常 | 被封鎖的客戶端可存取 | 下一個請求起恢復 |

#### G48.9：`relax_permission_strict` 的定義

嚴格權限的放寬**只作用在管理員**：統一可見性述詞（`internal/adapter/postgres/visibility.go`）在 `restrict_admins` 開啟時，若 `dev_mode_state` 中有未到期且開啟此開關的工作階段，管理員就回到「看得到一切」的預設；媒體庫授權本來就不限制管理員。**非管理員的媒體庫授權、條目規則、分級上限與標籤封鎖完全不受影響，所以不可能洩漏任何內容給非管理員**（`TestDevModePermissionRelaxPostgres` 斷言檢視者與其他使用者的可見集合不變）。此判斷在 SQL 內以資料庫時鐘比對 `expires_at`，到期即失效；不可開發的實例會主動關閉共用工作階段，所以混合部署也不會殘留。

### 調試選項（G45.5）

| 開關 | 危險 | 接線 | 開啟時的效果 | 風險 | 恢復 |
| --- | --- | --- | --- | --- | --- |
| `debug_verbose_logging` | 否 | 已接 | 全域日誌層級改為 DEBUG（`jelee` 主程式經 `runtime.NewWithLogs` 接上日誌路由） | 日誌量大增 | 回到設定的層級 |
| `debug_sql_logging` | 否 | 已接 | 每條 SQL 寫一行 INFO（元件 `db`，代碼 `devmode_sql_log`）：語句文字（壓成一行、最多 512 位元組）、耗時微秒、影響列數、是否失敗。**不記錄參數**。追蹤器只掛在可開發實例的連線池上，生產環境零成本 | 日誌量大增；語句結構外露 | 下一條語句起停止 |
| `debug_body_logging` | 是 | 已接 | 每個請求寫一行 INFO（代碼 `devmode_body_log`）：方法、路由樣式（不含實際 ID）、狀態碼、JSON 請求體與回應體各最多 4 KiB。鍵名含 password、token、secret、apiKey、key、authorization、cookie、csrf、credential、otp／totp、recoveryCode 等的值，數字形式的 `code`（一次性驗證碼）與 `$argon2`、`otpauth:`、`Bearer ` 開頭的值一律換成 `[redacted]`；超過上限、非 JSON（媒體、HTML、圖片）只記大小 | 日誌含使用者輸入與中繼資料 | 下一個請求起停止 |
| `debug_pprof` | 是 | 已接 | `GET /debug/pprof/*`、`POST /debug/pprof/symbol`（net/http/pprof）；只給環回（無轉送標頭）或管理員，其他人 404 | 洩漏記憶體內容、CPU 負載 | 關閉後立即 404 |
| `debug_openapi_internal` | 否 | **不接（已有等價功能）** | — | — | 可開發實例的 `/api/v1/openapi.json` 已包含開發者路由（標 `x-jelee-dev-only`）；Jelee 沒有另外的內部 API 可以暴露 |
| `debug_error_stacks` | 是 | 已接 | 未分類的內部錯誤（`internal_error`，含被攔下的 panic）回應的 `error.details.developer` 附上：錯誤鏈各層的 Go 型別 `errorTypes`、錯誤文字 `error`（密碼、權杖、連線字串遮罩，絕對路徑換成 `[path]`，最多 1 KiB）、`stack`（與 panic 日誌相同的遮罩：只留模組相對路徑與行號、函式名不含參數，最多 64 層、8 KiB）。**只給環回且無轉送標頭的呼叫者，或已驗證的管理員**；其他人與其他錯誤碼照舊是生產信封 | 洩漏程式結構與錯誤內容 | 下一個請求起恢復 |
| `debug_simulated_clients` | 否 | 已接 | 客戶端管控（G47）的判定改用請求標頭 `X-Jelee-Dev-Client-App`、`-Version`、`-Device-Id`、`-Device-Name`、`-User-Agent`、`-Ip` 給出的值（各最多 256 位元組可列印文字；位址須合法），蓋過登入時記錄的標籤、實際標頭與位址，用來測試規則與待核准流程。**只給環回且無轉送標頭的呼叫者，或已驗證的管理員**；模擬只作用於這一次判定，傳輸位址、登入限速、稽核主體等一律用真實值；模擬的請求**不記成已知客戶端**（不留下假客戶端），規則命中照常記錄。裝置能力（DeviceProfile、編解碼器）不需要模擬：客戶端本來就在每個 PlaybackInfo 請求體自行宣告 | 可繞過依客戶端標籤的封鎖（限環回或管理員） | 下一個請求起恢復，標頭被忽略 |
| `dev-transcode` | 是 | **刻意不接** | — | — | G10 鐵律：二進位內沒有任何編碼器路徑（`TestDeliveryPackagesCannotRunEncoders`），不為開發者模式加入 |
| `debug_mock_external` | 否 | 已接（需設定 TMDB 金鑰或啟用遠端圖片 `enableImageFetch`） | TMDB 的所有查詢（搜尋、電影、影集、季、集、外部 ID、圖片清單）改由內建固定回應作答（「Jelee Mock …」，ID 原樣帶回，圖片為 `/jelee-mock-<kind>.png`）；遠端圖片抓取一律得到內建 64×96 PNG。**不開任何連線、不耗用 TMDB 配額**；回應仍經過與真實回應相同的驗證。mock 有自己的快取，關閉後真實轉接器不會回傳任何 mock 結果 | mock 期間經正式流程寫入的結果會保留（見下） | 下一次查詢與抓取起恢復；**mock 期間由中繼資料套用／重新整理寫進目錄的欄位、圖片重新整理存下的佔位圖不會自動撤回**（它們與真實結果走同一條寫入路徑），請只在測試媒體庫使用，事後以重新整理中繼資料、刪除圖片（`DELETE /api/v1/items/{id}/images/{type}`）覆寫。啟動時的 TMDB 金鑰驗證**永遠走真實連線**，即使以 `persistAcrossRestart` 保留的工作階段開著本開關也一樣，所以錯誤的金鑰照樣擋下啟動 |
| `debug_seed_data` | 否 | **不接（已有等價功能）** | — | — | 理由見「刻意不接的開關」 |
| `debug_force_jobs` | 否 | **不接（已有等價功能）** | — | — | 管理員本來就能用 `POST /api/v1/libraries/{id}/schedule/run` 立即執行排程，也能直接提交掃描、探測、中繼資料與圖片工作 |

`debug_sql_logging` 與 `debug_body_logging` 的欄位（`statement`、`durationMicros`、`rows`、`failed`、`route`、`requestBody`、`responseBody`）只在對應開關生效時通過正式日誌路由的白名單，放行前依共用規則（密碼、權杖、密鑰、Authorization、Cookie、連線字串、TOTP 驗證碼與 otpauth URI 等）再遮罩一次；開關關閉、工作階段結束或生產環境中一律是 `[redacted]`，且根本不會寫出這兩類日誌。細節與守門測試見[日誌](logging.md)「開發者模式下的日誌」一節。

## 危險操作二次確認（G45.6）

| 目錄中的操作 | Jelee 目前的對應 | 確認方式 | 稽核 |
| --- | --- | --- | --- |
| 重建庫 `rebuild_library` | `POST /api/v1/libraries/{id}/probe/rebuild`（丟棄整個媒體庫的探測結果並重新掃描） | API 本體必須帶 `"iUnderstand": true`，否則 400 `confirmation_required`；CLI `jelee-cli jobs probe-rebuild-library … --i-understand` | `probe.library_invalidated` |
| 關閉鑑權 `disable_auth` | Jelee 沒有關閉驗證的開關。最接近的兩個：開發者開關 `relax_permission_strict`（危險開關確認），以及停用全部客戶端管控規則的 `jelee-cli access reset-policies` | 前者 `"iUnderstand": true`；後者 `--i-understand`（否則結束碼 2、不連資料庫） | `devmode.toggle_changed`／`client_control.policies_reset` |
| 其他危險開關 | 上表標示「危險」者 | `"iUnderstand": true` | `devmode.toggle_changed`，被拒 `devmode.denied` |
| 刪除全部資料 `delete_all_data` | **不存在**：沒有刪除全部資料的 API 或 CLI | — | — |
| 清空快取 `clear_cache` | **不存在**：圖片與探測快取由容量、TTL 與工作流程自行回收，沒有全域清除入口 | — | — |
| 導入不受信 NFO `import_untrusted_nfo` | **不存在**：NFO 一律經安全驗證解析，沒有略過驗證的匯入入口；`relax_nfo_read_only` 刻意不接（理由見下文），所以開發者模式也沒有 | — | — |

單一條目的探測重建（`POST /api/v1/items/{id}/probe/rebuild`）影響範圍有限，不要求確認。日後新增上述「不存在」的操作時，必須沿用相同的 `iUnderstand`／`--i-understand` 與稽核。

## 自動降級與手動關閉（G45.7）

- 有效期：`"dev": {"ttlMinutes": N}`，預設 720（12 小時），上限 1440（24 小時）；`jelee-cli devmode enable --ttl` 可為單次工作階段指定，同樣不得超過 24 小時。資料庫約束也拒絕超過 24 小時的工作階段。
- 到期：各實例在到期那一刻停止套用；背景迴圈隨即把資料庫中的工作階段關閉並寫稽核 `devmode.expired`（含被恢復的開關清單 `restored`，標記 `alert`），只會寫一次。
- 手動關閉：`jelee-cli devmode disable`（任何程序都能關，不需要門檻）或管理員 `POST /api/v1/dev/disable`（本體 `{}`），寫 `devmode.disabled`。
- 查詢：`jelee-cli devmode status`、管理員 `GET /api/v1/dev`。
- 緊急情況：把 `JELEE_DEV_MODE` 拿掉或設 `JELEE_ENV=production` 後重啟任一實例，該實例會立刻把共用工作階段關掉。

## API

只在可開發實例上存在；其他實例 404。可開發實例的 `/api/v1/openapi.json` 會列出這些路徑（標記 `x-jelee-dev-only`）；提交的 `api/openapi.json` 是生產參考部署，**不含**它們。

| 路徑 | 權限 | 說明 |
| --- | --- | --- |
| `POST /api/v1/dev/token` | 環回、無轉送標頭 | 本體 `{}`，回 201 `{token, expiresAt, enable}` |
| `GET /api/v1/dev` | 管理員 | 工作階段與 23 個開關（`name`、`kind`、`dangerous`、`available`、`enabled`）、`ttlSeconds`；`available` 反映這個實例實際接上的開關 |
| `PUT /api/v1/dev/toggles/{toggle}` | 管理員 | 本體 `{"enabled": bool, "iUnderstand"?: bool}`；409 `devmode_inactive`、409 `devmode_toggle_unavailable`、400 `confirmation_required`、未知開關 404 |
| `POST /api/v1/dev/disable` | 管理員 | 本體 `{}`；204，沒有工作階段時 409 `devmode_inactive` |
| `GET /debug/pprof/*`、`POST /debug/pprof/symbol` | 環回或管理員 | 未開 `debug_pprof` 時 404 |

錯誤碼（四語訊息）：`devmode_inactive`（409）、`devmode_toggle_unavailable`（409）、`confirmation_required`（400）。

## API 控制台（G49.4）

開發者模式啟用期間，管理員可在網頁前端「管理 → API 控制台」（`/admin/dev-console`）構造請求、檢視回應、複製 cURL 與 traceId。程式在 `web/src/features/devconsole/`（`spec.ts` 純邏輯、`api.ts` 網路、`DevConsoleView.vue` 頁面），測試 `devconsole.test.ts`。

**何時出現（多層檢查）**

1. 導覽：管理頁的分頁列只在 `GET /api/v1/system` 回 `devMode: true` 時才列出「API 控制台」。
2. 路由守衛：路由帶 `meta.devMode`（並繼承管理頁的 `meta.admin`）。非管理員導向 403 頁；管理員在開發者模式未啟用時看到 404 頁——頁面等同不存在。
3. 伺服器檢查：頁面載入後先呼叫 `GET /api/v1/dev`。這條路由只在可開發實例註冊、只給管理員，而且回應必須是 `active: true`；任何其他結果（生產或缺門檻組態的 404、非管理員的 403、未啟用）都只顯示「不可用」，不讀 OpenAPI、不送任何請求。生產態 `GET /api/v1/dev` 回 404 已由 `TestDevModeUnreachableInProduction` 斷言。
4. 控制台送出的每個請求仍由伺服器照常授權。

控制台**沒有新增任何伺服器端點**：操作清單直接讀執行中實例的 `/api/v1/openapi.json`（可開發實例會含開發者路由並標 `x-jelee-dev-only`，頁面以「僅限開發者模式」標示）。

**列出哪些操作**

- 排除播放與直投路由，規則與禁播門禁（`web/scripts/check-no-playback.mjs`）的路徑段一致：任何路徑段為 `play`、`playback`、`stream`、`subtitles`、`audio`、`cast` 等，以及整個 `/api/v1/sources/` 前綴。另外排除只給環回、供 CLI 兌換的 `POST /api/v1/dev/token`。測試以提交的 `api/openapi.json` 斷言：被排除的只有這些路由，其他全部列出。
- 送出前再檢查一次實際路徑；路徑參數以 `encodeURIComponent` 編成單一路徑段，並拒絕 `.` 與 `..`，所以參數值無法把請求移到其他路由。
- 參數表單依 schema 產生（路徑、查詢；標頭只開放 `Idempotency-Key`、`If-None-Match`、`If-Match`，`Cookie`、`Authorization`、CSRF、引導權杖一律不能自行填）；有 `enum` 的參數用下拉選單。JSON 主體預先依請求 schema 產生骨架（`$ref`、`allOf`、`oneOf` 皆解析），可自由編輯，送出前驗證是否為合法 JSON。`iUnderstand` 一律預填 `false`。

**憑證不外露**

- 請求經由網頁前端共用的 API 用戶端送出：瀏覽器自己附 HttpOnly 工作階段 Cookie，用戶端在不安全方法上附 `X-Jelee-CSRF`，401 照常登出。控制台本身拿不到也不保存任何權杖。
- 回應標頭表中 `Set-Cookie`、`Cookie`、`Authorization`、`Proxy-Authorization`、`X-Jelee-CSRF`、`X-Jelee-Setup-Token` 的值一律顯示為 `[redacted]`。
- JSON 回應主體中，鍵名符合伺服器主體日誌規則（`devbody.go`：password、token、secret、apiKey、key、csrf、cookie、authorization、credential 等）以及 `recoveryCodes`、`otpauthUri` 的值換成 `[redacted]`。因此用控制台建立應用程式密碼或 Webhook 時，一次性祕密**不會**顯示，請改用正式頁面。
- 「複製為 cURL」的指令用佔位符 `Cookie: __Host-jelee_session=<SESSION_COOKIE>` 與 `X-Jelee-CSRF: <CSRF_TOKEN>`（只在寫入方法），主體中的憑證欄位同樣換成 `[redacted]`；剪貼簿永遠不會收到真實憑證。

**寫入與危險操作**

- 讀取（GET、HEAD）按「送出」或在欄位按 Enter 即送出。
- 寫入（POST、PUT、PATCH、DELETE）一律兩段確認：第一次按「送出 POST」只展開確認，第二次按「確認 POST」才送出；Enter 不會送出寫入。
- 危險操作另外要先勾選「我了解這是危險操作」才能按第一段，每次送出後自動取消勾選。危險的判定：DELETE、所有開發者路由（`/api/v1/dev/…`，包括開關與關閉）、請求主體含 `iUnderstand` 的操作，以及探測重建、站台設定匯入／重設、登出與輪替、改密碼、停用雙重驗證、輪替 Webhook 祕密、客戶端封鎖／踢出、客戶端與內容存取原則。伺服器端原有的 `iUnderstand` 確認（G45.6）不受影響，控制台不替使用者填 `true`。

**回應顯示**：狀態碼、耗時（毫秒，瀏覽器量測）、traceId（即 `X-Request-ID`，可一鍵複製，對應日誌的 `requestId`，見 [observability.md](observability.md)）、遮罩後的回應標頭、格式化後的 JSON 主體（文字主體原樣；二進位只顯示大小；顯示上限 512 KiB）。

**i18n、可及性與體積**：文字在懶載入命名空間 `devconsole`（四語），頁面本身是獨立的懶載入 chunk，不計入首屏預算（G35.4）。表單控制項都有標籤與說明（`aria-describedby`），主體錯誤標 `aria-invalid`，回應區為 `aria-live="polite"`，確認按鈕沿用 `UiConfirmButton`（焦點移到確認鈕，Esc 取消）。

## 測試隔離（G45.8）

所有測試預設在開發者模式關閉態執行（沒有設定 `JELEE_DEV_MODE` 與 `dev.enabled`）。斷言：

- `TestDevModeUnreachableInProduction`：先從可開發實例自動走訪出全部開發者路由，再對預設、生產（含大小寫與空白變形）、只設環境變數、只設設定檔四種組態——即使傳入一個會套用「已開啟、含 `relax_host_strict` 與 `debug_pprof`」共用工作階段的控制器——斷言：不註冊任何開發者路由；每條開發者路由以管理員權杖、從環回請求都回 404；**自動走訪所有已註冊路由**，回應一律 `X-Jelee-Dev-Mode: false` 且外來 Host 一律 400；系統資訊 `devMode:false`；規格不含開發者路徑。
- `TestDevModeOpenAPIMatchesRoutes`：可開發實例的規格與路由一一對應，全部標記 `x-jelee-dev-only`。
- `TestAccessLeakRouteTableIsComplete`／`TestAccessLeakHiddenContentPostgres`：走訪時含開發者路由（可開發但未開啟），每條都已登記。
- 前端 `web/src/features/devconsole/devconsole.test.ts`：非管理員、非開發者模式看不到控制台（路由守衛與伺服器檢查兩層）、直投路由被排除、cURL 不含真實憑證、敏感標頭與欄位遮罩、寫入需兩段確認、危險操作需勾選、traceId 顯示。
- 各開關的接線（開啟生效、到期與關閉恢復、生產態不生效）：`TestDevModeErrorStacks`、`TestDevModeErrorStacksAdministrator`、`TestDevModeSimulatedClients`、`TestDevModeDebugTogglesUnreachableInProduction`（錯誤堆疊）、`TestDevModeSimulatedClientsUnreachableInProduction`（經整個伺服器：模擬標頭只在可開發實例改變客戶端管控判定）（`internal/adapter/http/devdebug_test.go`）；`TestDevTogglesNeverApplyInProduction`（`internal/platform/runtime/`：共用工作階段開著 mock 外部、公網 IP 與開發者日誌時，生產與缺門檻實例接到 TMDB 轉接器、圖片抓取與日誌路由的開關一律為否）；`TestDeveloperClientIP`（`internal/platform/logging/`）；`TestDevMockServesEveryMethodWithoutNetwork`（`internal/adapter/metadata/`，含啟動金鑰驗證不走 mock）、`TestDevMockTransport`（`internal/adapter/images/`）；真 PG `TestDevModeImageLockRelaxPostgres`、`TestDevModePublicIPRelaxPostgres`（`internal/adapter/postgres/devmode_relax_test.go`，含生產實例啟動後立刻失效）；真 PG `TestDevModeRuntimePostgres` 斷言正式組態實際接上的開關與刻意不接的開關。
- 門檻、權杖、到期、重啟、混合部署：`internal/platform/devmode/controller_test.go`、`internal/adapter/postgres/devmode_test.go`、`cmd/jelee-cli/devmode_test.go`、`internal/platform/runtime/devmode_integration_test.go`。

## 刻意不接的開關

下列開關維持 `available: false`，開啟一律 409 `devmode_toggle_unavailable`。判斷標準是「工作階段結束時能否完整恢復生產狀態」與「是否已有等價的正式功能」。

- `relax_ignore_rules`：忽略規則（`.jeleeignore` 與舊 `.ignore`，見[忽略掃描與排除報告](ignore-api.md)）本來就是**每次掃描由管理員選擇**的意圖：掃描請求省略 `ignore` 就是不套用規則的一般掃描，所以「暫時不忽略」已經可以做到，不需要開發者模式。真正的難點在結果：不套用規則掃到的檔案會寫進庫存基準與目錄，而之後再套用規則的掃描依[基準保護合併](ignore-publication.md)只會把它們**保留**為 excluded 舊項（排除從不刪除條目），不會撤回。要做到到期可完全復原，必須在基準與目錄上標記「開發者模式放寬期間新增」並修改已驗收的發布合約（`FinishIgnoreJob` 與保護合併）讓下一次掃描刪除這些項目，風險落在 G22 的核心保證上，因此不接。只想看規則會排除什麼時，報告 API（`GET /api/v1/jobs/{id}/ignore`）已列出每一筆排除與命中的規則行。
- `relax_nfo_read_only`（危險）：NFO 預設唯讀；寫回是正式功能，需要媒體庫 NFO 模式 `read-only` 加上寫回權限 `nfo_write_enabled` 與伺服器 `enableNFOWrite`，並有準備、備份、提交與恢復流程（[NFO 寫回](nfo-write-jobs.md)、[匯出](nfo-export-jobs.md)）。開發者模式若略過這些條件，寫進媒體目錄的檔案在工作階段到期後不會還原，而且繞過了寫回權限的稽核與二次確認；需要寫回時請在測試媒體庫正式開啟寫回權限。「匯入不受信 NFO」（略過 NFO 安全驗證）會讓未驗證的內容永久寫進目錄，且安全驗證本身就是要防的攻擊面（外部實體、超大檔案、惡意 URL），G45.6 要求的二次確認與稽核在略過驗證的情況下也無法保護資料，因此同樣不提供；目前沒有任何略過驗證的入口。
- `debug_seed_data`：目錄內容只來自掃描真實檔案（庫存基準、探測、NFO、圖片匯入都依賴實際檔案身分），直接往資料庫塞條目會繞過這些不變量，產生正式流程永遠不會出現的狀態。等價做法：`make fixtures` 產生固定的小型原創媒體（見[自建測試素材](fixtures.md)），把它登記成媒體庫後掃描；帳號以引導或帳號 API／CLI 建立。這些都是正式流程並各自寫稽核；重掃同一批檔案不會產生重複條目，所以可重複執行。
- `debug_force_jobs`：`POST /api/v1/libraries/{id}/schedule/run` 立即執行排程，掃描、探測、中繼資料與圖片工作也都能直接提交。
- `debug_openapi_internal`：可開發實例的 `/api/v1/openapi.json` 已含開發者路由；沒有其他內部 API。
- `dev-transcode`：依 G10 鐵律不實作，二進位內沒有任何編碼器路徑。

## 擁有者驗證

- C9：在真實時鐘下開啟一次預設 12 小時的工作階段，確認 12 小時後標頭、系統資訊、前端橫幅與所有放寬自動消失，稽核出現一筆 `devmode.expired`，期間每 5 分鐘有 WARN 提醒。自動測試以注入時鐘覆蓋到期邏輯。
- D23：在真實瀏覽器與可開發實例上走一次 API 控制台（讀取與寫入各一次、traceId 對到日誌 `requestId`、標頭遮罩、cURL 只有佔位符），並確認非管理員、未啟用與生產組態下沒有入口、直接輸入網址得到 404 頁面。自動測試以假伺服器覆蓋這些行為。
