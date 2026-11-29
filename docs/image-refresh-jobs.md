# 圖片刷新任務（G40.9、G40.10）

`image_refresh` 任務把一個媒體庫中**尚未有內容**的圖片列補齊：遠端圖片（`item_images.source_kind='remote'`，來自 NFO 掃描入庫或元資料匯入）抓下來，驗證後放進持久存放區，並回填該列的 `content_sha256`、寬高、格式、大小、平均色、主色調與抓取時間，之後 `/images` 與相容層才能使用這些圖片；本地與 NFO 圖片列（掃描入庫時不讀檔）則在原處讀取檔案，回填同樣的內容欄（G40.7，見[本地與 NFO 圖片的內容補填](#本地與-nfo-圖片的內容補填g407)）。這是[擁有者任務二](owner-dev-tasks.md)的第 2 項；掃描入庫見[圖片掃描入庫](image-ingest.md)，管理 API 見[圖片資產](image-assets.md#管理接口g4010g4011)。

## 啟用與「僅本地圖片」模式

| 設定 | 環境變數 | 預設 | 說明 |
| --- | --- | --- | --- |
| `enableImageFetch` | `JELEE_ENABLE_IMAGE_FETCH` | `false` | 允許刷新任務對外抓取圖片。需要同時啟用 jobs、images 與 `JELEE_IMAGE_STORE_ROOT`，否則設定驗證失敗 |

預設關閉，也就是 G40.9 的「僅本地圖片」模式：伺服器不發出任何圖片請求，刷新任務只讀本地與 NFO 圖片檔、不碰遠端列。只要啟用圖片功能（`JELEE_ENABLE_IMAGES`）就能送件；圖片功能關閉時送件為 404 `image_unavailable`。已排入的刷新任務在任何設定下都會被 runner 領取；既不能抓取也不能讀檔（圖片功能關閉）的 runner 會讓它以 `image_refresh_failed` 明確失敗，而不是永遠留在佇列裡占住媒體庫。歷史任務的進度在關閉後仍可查詢。

## 送件與觀察

```http
POST /api/v1/libraries/LIBRARY_ID/images/refresh
Authorization: Bearer SESSION_TOKEN
Idempotency-Key: unique-key
Content-Type: application/json

{"priority":"manual"}
```

- 僅管理員；`priority` 為 `manual`（預設）或 `background`，body 為 `{}` 亦可。
- 進度總數（`jobs.progress_total`）是送件時兩類候選的合計；僅本地模式下遠端列不處理，任務會在總數之前完成。
- 新任務 202 與 `Location`；相同 key、相同庫與優先級回 200 與 `Idempotency-Replayed: true`；同 key 不同庫、優先級或任務種類為 409 `conflict`。庫已有活動任務為 409 `job_busy`，全域佇列滿為 429 `job_queue_full`，庫不存在為 404。
- 稽核事件 `image.refresh_submitted`（庫、優先級）。
- 取消用既有 `POST /api/v1/jobs/JOB_ID/cancel`。

`GET /api/v1/jobs/JOB_ID/image-refresh`（僅管理員）：

```json
{"jobId":"…","libraryId":"…","cursorImageId":"…","fetched":6,"failed":1,"deferred":0,"skipped":0,"updatedAt":"…"}
```

`cursorImageId` 在第一個檢查點前為 `null`；其他種類的任務回 404。既有 `GET /api/v1/jobs/JOB_ID` 的 `kind` 為 `image_refresh`，`files` 為 fetched，`skipped` 為 failed＋deferred＋skipped。沒有 CLI 命令。

| 計數 | 條件 |
| --- | --- |
| fetched | 取得內容並寫入該列（下載，或讀取本地檔） |
| failed | 抓取、讀取或驗證失敗，失敗原因與下次重試時間記在該列 |
| deferred | 同一網址或同一檔案版本先前失敗、重試時間未到，這次不試 |
| skipped | 處理期間該列被鎖定、改成手動、換了網址或檔案版本、已有內容或被刪除，或檔案已不是掃描記錄的版本，這次結果不寫入 |

## 哪些列會被抓

只選「沒有內容、未鎖定、非手動」的列（`NOT locked AND NOT manual`）：`remote` 列（需要抓取能力），以及帶有掃描記錄之檔案大小與 mtime 的 `local`／`nfo` 列（需要圖片功能）。兩類依列 ID 遞增合成同一序列、共用同一個游標，每次讀 32 列，各自走自己的部分索引。

- **鎖定與手動列從不被選取、從不被寫入。** G40.10 要求使用者鎖定的圖片不被刷新覆蓋；`manual` 列（管理員寫的、元資料匯入或遷移 000094 標成手動的）是人的選擇，刷新不接手。這代表沒有內容的手動遠端列刷新後仍然沒有內容；要讓它可用，請上傳圖片或改用掃描來源。
- **已有內容的列不再抓。** 重跑任務不會重新下載；網址改變時，掃描入庫會清掉舊內容，這列就會再次成為候選。
- **寫入時再確認一次。** 每筆結果在受租約保護的交易內，先鎖條目（與所有圖片寫入者相同的順序：條目 → 圖片列），再以 `id`、條目、媒體庫、**相同網址**以及上述條件做條件式 `UPDATE`。抓取期間管理員鎖定、上傳、改成手動或刪除，條件不成立，內容不寫入，計為 skipped；下載的位元組只留在內容定址的存放區，由存放區依資料庫引用回收（沒有存放區供圖的列引用、24 小時內沒有寫入的原圖移入 `released/`，再過 7 天刪除，見[圖片資產](image-assets.md#清理与修复g4011g363g504)）。

## 抓取

每列透過 `internal/adapter/images/fetch.go` 的 `RemoteFetcher` 下載，外連規則全部沿用：

- **受控傳輸。** 只用 `internal/platform/outbound` 的 client：僅 HTTPS、預設埠、不帶帳密、每次重新導向都檢查目標、DNS 結果固定，私有、迴環與其他非公網位址一律拒絕（SSRF）。開發者模式的 `relax_ssrf_strict`（G45.4）開啟時與 Webhook 一樣允許私有目標。
- **來源規則。** `https://image.tmdb.org/` 的網址走 TMDB 規則（只接受官方圖片主機上的標準路徑，不跟隨重新導向）；其他網址走 NFO 規則（最多 3 次重新導向）。
- **限流與退避。** 全域同時 4 個、每主機同時 2 個、同一主機請求間隔 250ms；429／503 依 `Retry-After` 冷卻該主機，暫時性錯誤指數退避重試，單張總時限 2 分鐘、單次 45 秒。單一任務本身一次只抓一列。
- **大小上限。** 回應主體上限等於上傳上限（`JELEE_IMAGE_MAX_SOURCE_BYTES`，且不超過單圖處理預算），宣告或實際超過即拒絕。
- **內容不被信任。** `Content-Type` 必須是圖片且與魔數一致；讀完主體後交給與上傳相同的驗證：頭部尺寸預檢、記憶體估算（像素炸彈 413）、完整解碼一次，通過後才寫入內容定址的存放區。AVIF 等無法解碼的格式記為 `unsupported`。驗證在圖片處理槽內執行；槽被觀看請求占滿時等待（每 250ms 重試，在單次時限內），不會失敗。
- **工作預算。** 刷新用的 outbound client 不帶共享 I/O 預算：存放是在回應仍開著時於處理器的准入內進行，下載若同時持有 I/O 許可再等另一個許可，預算飽和時會等自己。網路端由抓取器自身的併發與每主機間隔限制。
- **不記錄網址。** 錯誤、計數、稽核與失敗紀錄都只有穩定的原因代碼與 HTTP 狀態碼，不含網址、主機、標頭或回應內容。

## 本地與 NFO 圖片的內容補填（G40.7）

掃描入庫只寫路徑與檔案屬性，不開檔，所以 `local`／`nfo` 列原本沒有寬高、格式、位元組數、內容 SHA-256、平均色與主色調。刷新任務順便把它們補上。

**為什麼擴充 `image_refresh`，而不是新任務種類。** 兩者做的是同一件事——「讓沒有內容的圖片列有內容」——只差位元組從哪裡來。擴充後：管理員與排程只面對一個「刷新圖片」動作（[任務排程](job-schedules.md)的 `image_refresh` 種類、`POST …/images/refresh`、`GET /api/v1/jobs/{id}/image-refresh` 與任務指標都原樣沿用）；游標、每列檢查點、租約圍欄、取消續跑與逐列失敗表全部共用；不必新增 `jobs.kind`、錯誤碼、指標維度、排程種類與系統來源的 CHECK，也不必新增 API。新種類則要改這些約束、加兩個端點與前端型別，維運還得記得排兩個任務。代價是「僅本地模式」的語意從「刷新不能送件」改成「刷新只讀本地檔」，見上文。

**讀取。** 每列透過 `images.ItemImageFileDescriber` 呼叫處理器的 `DescribeItemImageFile`：
- 以與 `/images` 取圖相同的受限開檔（`os.OpenRoot`，每一層以 `Lstat` 檢查，不跟隨任何符號連結，不能離開 root）把檔案複製到私有暫存，大小上限同上傳（`JELEE_IMAGE_MAX_SOURCE_BYTES`，且不超過單圖處理預算）。
- 開檔前先以同樣逐層 `Lstat` 的方式取檔案屬性：大小或 mtime 不是該列記錄的版本時不讀檔、不占處理槽，直接計為 skipped（下一次掃描會更新該列並清掉舊內容，之後的刷新再讀），所以掃描尚未跟上的列每次執行只多一次屬性查詢；空檔直接記為 `unsupported`。暫存後再比對一次版本，防止查詢與開檔之間檔案被換掉。
- 用與上傳相同的檢查：魔數識別、頭部尺寸預檢、記憶體估算、完整解碼一次；平均色與主色調用同一個取樣函式（`imageColors`），所以同一張圖不論來自上傳、抓取或本地檔，顏色都相同。解碼後再次重開檔案比對雜湊，檔案在讀取途中被改寫就不採用。
- 內容 SHA-256 是檔案位元組的雜湊（與 `/images` 回應的原圖 tag 相同）；**不複製到持久存放區**，不需要 `JELEE_IMAGE_STORE_ROOT`；暫存檔用完即刪。使用者的檔案從不寫入、移動或刪除。
- 在處理器的准入與共享工作預算內執行；處理槽被觀看請求占滿時每 250ms 重試，單檔最多等 2 分鐘，之後記為 `busy`。期限若剛好在一次等待結束與下一次准入之間到期，因為從未取得處理槽、也沒有開始讀取，同樣記為 `busy`；只有取得處理槽後讀取本身逾時才是 `timeout`（`TestItemImageFileDescriberDeadlineWhileWaitingIsBusy`）。

**寫入。** 在受租約保護的交易內先鎖條目，再以條件式 `UPDATE` 只寫內容欄（`content_sha256`、寬高、格式、`byte_size`、平均色、主色調、`fetched_at`），條件是同一列、同一 root 與路徑、**同一檔案大小與 mtime**、仍是候選（未鎖定、非手動、沒有內容）。來源欄、鎖定與手動狀態從不改變；內容欄一次寫齊，遵守 `item_images_content` 的全有或全無約束。讀本地檔不發 `images.fetched` Webhook（沒有下載任何東西）。

**失敗。** 與抓取共用 `item_image_fetch_failures`，只是釘住檔案版本（`source_size`、`source_mtime_unix_nano`，`remote_url` 為空，遷移 000116）；檔案一變就立即重新成為候選。原因代碼沿用既有的穩定集合，不含路徑：

| 情形 | 原因 | 種類 |
| --- | --- | --- |
| 檔案不存在、不是一般檔案、路徑中有符號連結 | `not_found` | 永久性 |
| 不是可解碼的圖片（含 AVIF）、空檔 | `unsupported` | 永久性 |
| 超過大小上限或單圖記憶體預算 | `too_large` | 永久性 |
| 處理槽一直被占滿 | `busy` | 暫時性 |
| 單檔逾時 | `timeout` | 暫時性 |
| root 無法開啟（例如磁碟未掛載）、其他讀取錯誤、讀取途中檔案被改寫 | `unavailable` | 暫時性 |

## 失敗隔離與重試

單列失敗只影響該列：原因寫進 `item_image_fetch_failures`（每列一筆），任務繼續下一列。本地檔的讀取失敗見上一節。

| 原因 | 種類 | 首次延遲 |
| --- | --- | --- |
| `url_rejected`、`target_denied`、`redirect_denied`、`too_large`、`content_type_rejected`、`format_rejected`、`not_found`、`status_rejected`、`unsupported` | 永久性（來源回答了並拒絕，或內容不是可用圖片） | 1 天，每次再失敗加倍，最多 30 天 |
| `rate_limited`、`unavailable`、`timeout`、`store_failed`、`busy`、`local_only` | 暫時性 | 1 小時，每次再失敗加倍，最多 7 天 |

- 紀錄綁定失敗時的網址（本地檔則是檔案大小與 mtime）：網址或檔案版本改了就不算同一個失敗，立即成為候選，次數從 1 重新計算。
- 重試時間未到的列計為 deferred，不發出請求。成功後刪除該列的失敗紀錄；圖片列刪除時紀錄一併刪除。
- 沒有「立即重試」的開關；需要時刪除該列的失敗紀錄或等延遲結束。
- 只有與單列無關的錯誤會讓任務停止：資料庫、租約、取消、執行時限，以及抓取器回報的非單列錯誤。失敗碼為 `image_refresh_failed`，逾時為 `job_timeout`。

## 取消與續跑

- 每抓完一列就提交一個檢查點（該列結果、游標、計數與 `jobs.files`／`jobs.skipped` 同一交易）；重試時間未到的列併入下一個檢查點。取消或執行時限會中斷進行中的請求，已提交的列保留，中斷的那列沒有寫入任何東西，任務為 `cancelled`。
- 服務停止、租約到期或程序當機後重新領取，從 `cursor_image_id` 之後繼續；已記錄的列不會再抓。被中斷而沒記錄的那一列會再抓一次，結果相同（內容定址）。
- 失去租約的舊 worker 無法再提交任何結果（租約圍欄）。

## 遷移 000096（暫定編號）

- `jobs.kind` 新增 `image_refresh`、錯誤碼 `image_refresh_failed`（只能用於該種類）；工作指標維度增為 16 組（`image_refresh` × background／manual）。
- `image_refresh_job_state`：每任務一列，游標與 fetched／failed／deferred／skipped，隨任務歷史清理。
- `item_image_fetch_failures`：每個遠端列最後一次失敗的網址、次數、原因、HTTP 狀態、嘗試與重試時間；隨圖片列刪除。
- 部分索引 `item_images_refresh_idx (library_id,id) WHERE source_kind='remote' AND content_sha256 IS NULL`：只有等待內容的列負擔這個索引。
- 降級：仍有 `image_refresh` 任務、狀態列或該種類的非零指標時拒絕；否則移除兩張表、索引與約束。失敗紀錄只是重試延遲，直接丟棄；已抓到的內容留在 `item_images`。
- 兩張新表都不進中繼資料備份（任務狀態與可重建的衍生資料）。

## 遷移 000116（暫定編號，115 保留給另一分支）

- `item_image_fetch_failures.remote_url` 改為可空，新增 `source_size`、`source_mtime_unix_nano`；CHECK `item_image_fetch_failures_pin` 要求網址與檔案版本恰有一種。
- 部分索引 `item_images_file_content_idx (library_id,id) WHERE root_id IS NOT NULL AND source_kind IN ('local','nfo') AND content_sha256 IS NULL`。
- 同一遷移也讓 Profile 成為圖庫類型（演員頭像，見[圖片掃描入庫](image-ingest.md#演員頭像g401)）。
- 降級：丟棄本地檔的失敗紀錄（只是重試延遲），保留已讀到的內容；刪除掃描寫入（未鎖定、非手動的 local／nfo／remote）的所有 Profile 列，序號 0 也刪（舊版會把殘留的 Profile/0 當成條目本身的圖，遠端列還會被抓取）；序號大於 0 的手動或鎖定頭像存在時拒絕降級，手動或鎖定的 Profile/0 在本遷移之前就合法，保留。

## 驗證

真 PG（`internal/adapter/postgres/image_refresh_jobs_test.go`，抓取全部走本機 `httptest`，以測試傳輸層取代 outbound client，不連外網；處理器與存放區是正式實作）：

- `TestImageRefreshJobFetchesOnlyUnlockedRemoteRows`：6 個可抓列、1 個 404、鎖定列、手動列、已有內容列與本地列；可抓列各只請求一次、內容與寬高格式正確、原圖在存放區；404 列記 `not_found`／404／延遲 1 天，其他列不受影響；鎖定、手動、已有內容與本地列整列（`to_jsonb`）不變且從未被請求。第二次執行不發任何請求、所有列不變（冪等），404 列計為 deferred；重試時間過後再抓、延遲加倍；網址改變後立即重抓並清除失敗紀錄。
- `TestImageRefreshJobLockWinsDuringFetch`：下載途中把列鎖定並改為手動，內容不寫入、計為 skipped，前後兩列照常寫入。
- `TestImageRefreshJobCancelAndResume`：第四列請求阻塞時取消任務，任務 `cancelled`、恰好三列有內容；新任務由手動領取的 worker 跑兩列後中斷並讓租約過期，runner 重新領取後從游標繼續，所有列有內容，只有被中斷的兩列各多請求一次；舊租約無法再提交。
- `TestImageRefreshJobAdmission`：重播、同 key 改優先級 409、庫忙碌、庫不存在、初始狀態、稽核、取消排隊中的任務。
- 遷移：`TestImageRefreshMigrationRoundTrip`（降級移除兩張表、拒絕新種類，升級後可送件）、`TestImageRefreshMigrationRefusesRetainedJobs`。
- 單元：`internal/app/image_refresh_worker_test.go`（失敗隔離、延遲計算、每抓一列一個檢查點、取消後續跑不重抓、非單列錯誤停止、未設定抓取時失敗）、`internal/adapter/images/refresh_test.go`（驗證後存放、TMDB 與 NFO 規則、各失敗原因與永久／暫時分類、錯誤不含網址、處理槽滿時等待、未設存放區與僅本地模式）、`internal/domain/image_refresh_jobs_test.go`。
- 本地補填（G40.7，真 PG，處理器為正式實作、讀真實檔案）：`TestImageRefreshJobReadsLibraryFiles`——僅本地模式（沒有抓取器）下讀 local、NFO 與 Profile 列，內容 SHA-256 等於檔案雜湊、寬高格式位元組數正確、平均色與主色調與上傳路徑對同一位元組的取樣相同、來源欄不變、存放區沒有複本；不是圖片的檔記 `unsupported`（永久、1 天、釘住檔案版本），不存在的檔記 `not_found`，掃描版本不符的檔計為 skipped 且不記失敗；鎖定且手動、只鎖定不手動（`SetItemImageLock` 對掃描列的效果）、只手動與遠端列整列不變、沒有發出任何請求、所有圖片檔雜湊不變；第二次執行不讀任何檔（2 deferred、版本不符的列只憑屬性判定、計 1 skipped，`TestDescribeItemImageFileReadsInPlace` 驗證這種判定不占處理槽、不解碼）；掃描看到新版本後兩列立即被讀、失敗紀錄刪除；有抓取器時同一任務也抓遠端列。`TestImageRefreshFileResultLosesToConcurrentChange`：讀取期間鎖定並改成手動、只鎖定（非手動）、只改成手動或檔案版本改變，四列都不寫入、計為 skipped；空範圍被拒、遠端範圍不回傳檔案列。`TestItemImageFilesAndProfilesMigrationRoundTrip`：釘住約束、降級與升級往返（序號 0 與非零的掃描頭像都刪除，手動 NFO 與上傳的 Profile/0 保留）、有序號非零的手動頭像時拒絕降級。
- 單元：`TestImageRefreshWorkerReadsLibraryFiles`（檔案列交給讀取器、遠端列交給抓取器、`Changed` 計為 skipped、單檔失敗不中斷、非單檔錯誤停止、只依能力要求候選）、`TestDescribeItemImageFileReadsInPlace`、`TestItemImageFileDescriberFailureReasons`、`TestItemImageFileDescriberWaitsForASlot`、`TestValidImageRefreshFileCandidate`。
- 反向驗證（本地補填）：檔案候選條件只拿掉 `NOT g.locked`，`TestImageRefreshJobReadsLibraryFiles` 與 `TestImageRefreshFileResultLosesToConcurrentChange` 都失敗；寫入條件拿掉檔案大小與 mtime，後者失敗；開檔前不比對屬性，`TestDescribeItemImageFileReadsInPlace`（占了處理槽）與空檔案例（記成 `too_large`）失敗；降級只刪序號大於 0 的列，遷移往返測試失敗。
- 反向驗證：拿掉候選條件中的 `NOT g.locked AND NOT g.manual`，`TestImageRefreshJobFetchesOnlyUnlockedRemoteRows`（鎖定與手動列被抓、被改寫）與 `TestImageRefreshJobLockWinsDuringFetch` 失敗。

## 限制

- 手動或鎖定、但沒有內容的遠端列不會被抓（見上）。
- 只抓沒有內容的列；不會定期重新驗證已抓內容是否在來源端更新。
- 單一任務逐列抓取；大量遠端圖片的媒體庫需要較長時間，數量級與長時間行為尚未量測（見[擁有者驗證清單](owner-verification-queue.md) C25）。
- 可用[任務排程](job-schedules.md)的 `image_refresh` 種類定期執行，或由管理員送件；沒有 CLI 命令。
- 本地檔只在沒有內容時讀一次；檔案改變由下一次掃描發現（清掉內容），再由之後的刷新重讀。十萬張本地圖片的補填時間與 RSS 尚未量測。
- 對真實外部主機（TMDB、任意 NFO 網址）的抓取沒有在開發端執行過（D26）。
