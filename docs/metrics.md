# 執行時、連線池與共享工作指標

設定 `JELEE_ENABLE_ACCOUNTS=true` 及 `JELEE_ENABLE_METRICS=true` 後，管理員可用有效 Bearer session 讀取 `GET /metrics`。兩者預設關閉；JSON 設定對應 `enableAccounts` 與 `enableMetrics`。啟用指標但沒有帳戶功能或 exporter 時，服務拒絕啟動。

端點回傳 Prometheus exposition，沿用 no-store 與安全標頭。每次重新查驗 session 及管理員身分，撤銷、過期、停用或降權立即生效；不接受 query 參數或 query token。認證與收集合計最多兩個並行請求，滿載回 503／Retry-After: 1，context 與 write deadline 最多三秒。認證依賴資料庫，資料庫不可用時會回錯誤，這個端點不能代替獨立的存活檢查。

## 指標契約

指標由正式 OTel instruments／SDK 與私有 Prometheus exporter 產生。每個服務實例獨立註冊，不使用全域 registry，不增加背景輪詢。每次通過認證及收集閘門的請求先用單一 SQL 讀取工作快照，context 最多兩秒，包含等候連線；不取得 jobs 寫入鎖。之後 SDK callback 各取一次 runtime 與本機 pgxpool 快照，Producer 只讀本輪已準備的工作數據，兩者不執行 SQL。

下表 15 個指標都是目前程序的值，沒有 labels。Counter 是程序或連線池建立後的累計值；讀取多次不會重複加總，重啟可歸零。多副本以各自的 scrape target 區分，不能當作共享資料庫工作計數。

| Prometheus 名稱 | 型別 | 意義 |
| --- | --- | --- |
| `jelee_runtime_heap_bytes` | gauge | 目前配置中的 heap bytes |
| `jelee_runtime_goroutines` | gauge | 目前 goroutine 數 |
| `jelee_runtime_allocated_bytes_total` | counter | 程序累計配置 bytes，使用 `rate(...[5m])` 計算配置速率 |
| `jelee_runtime_gc_cycles_total` | counter | 已完成 GC 次數 |
| `jelee_runtime_gc_pause_seconds_total` | counter | 累計 GC 暫停秒數；尚非 histogram／P99 |
| `jelee_db_pool_connections_acquired` | gauge | 已借出的連線 |
| `jelee_db_pool_connections_idle` | gauge | 閒置連線 |
| `jelee_db_pool_connections_constructing` | gauge | 建立中的連線 |
| `jelee_db_pool_connections_total` | gauge | 連線總數，含建立中 |
| `jelee_db_pool_connections_max` | gauge | 設定上限；使用率由 acquired/max 求得 |
| `jelee_db_pool_acquire_success_total` | counter | 成功取得連線次數 |
| `jelee_db_pool_acquire_duration_seconds_total` | counter | 成功取得連線的累計耗時 |
| `jelee_db_pool_acquire_canceled_total` | counter | 因 context 取消而失敗的取得次數 |
| `jelee_db_pool_acquire_empty_total` | counter | 曾等待空池且最後成功的次數 |
| `jelee_db_pool_acquire_empty_wait_seconds_total` | counter | 上述成功等待的累計秒數，不含取消的等待 |

## 共享工作指標

`NewWithJobs` 增加以下 7 個指標家族；正式服務使用 `NewWithResources`，另增加[共用資源契約](shared-work-budget.md#共用資源指標)中的八個 gauge。工作功能在本副本關閉時仍可監測同一資料庫中的其他 worker。每次抓取直接輸出資料庫絕對值；不重播歷史事件、不在程序內再次累加。舊 `New` 建構器保留上述 15 個本機系列。

| Prometheus 名稱 | 型別 | 意義 |
| --- | --- | --- |
| `jelee_jobs_shared_queued` | gauge | 目前排隊數 |
| `jelee_jobs_shared_running` | gauge | 租約有效的執行數 |
| `jelee_jobs_shared_expired_running` | gauge | 租約已過期的執行數；收集不接手工作 |
| `jelee_jobs_shared_oldest_queued_age_seconds` | gauge | 最舊排隊工作的年齡，無排隊工作時為零 |
| `jelee_jobs_shared_outcomes_total` | counter | 成功、失敗、取消總數 |
| `jelee_jobs_shared_initial_wait_seconds` | histogram | 提交至首次開始的等待時間 |
| `jelee_jobs_shared_duration_seconds` | histogram | 首次開始至終態的耗時，包含重排間隔 |

固定 labels 為 `kind`（catalog_import／inventory_scan／nfo_write）、`priority`（background／manual）；outcomes 另有 `outcome`（succeeded／failed／cancelled）。所有零值組合也會輸出。Histogram 的上界與計數語意見[持久工作統計](job-metrics.md)。OTel 接收互斥桶並標記 cumulative；官方 exporter 轉成 Prometheus 累積 le 桶。

schema47工作指標固定222個series，連同本機指標共22個families／237個series，classic exposition上限測試維持64KiB。另有八個資源gauge，包含資源的端點共30個families／245個series。沒有job、媒體庫、使用者、路徑、owner、DSN或schema labels。OTel counter／histogram的StartTime使用資料庫epoch；目前classic exporter不輸出`_created`，不能從文字端點讀取該epoch。nfo_write正式准入與worker仍未啟用，驗證見[任務資料契約](nfo-write-jobs.md)。

同一資料庫的多個服務副本共享工作累計，不能把副本數值相加。部署時優先選一個收集目標；若需多目標，先以部署端設定的有限 cluster 維度去重，再計算速率，histogram 的 bucket／sum／count 需使用相同選擇規則。不同副本的抓取時間不同，跨副本取 max 也不等於單一資料庫快照。程序重啟或清理工作歷史不使累計歸零；資料庫還原造成的下降照實輸出，由監控端處理 counter reset。

預讀查詢、取消、逾時或快照驗證失敗時回安全 503，不輸出舊值或只剩本機指標的部分結果。私有 gather guard 核對本輪 Producer 收集及完整工作家族；內部收集不完整時，由官方 HTTP exporter 回安全 500。每次成功重試都重新讀取資料庫。

## 背景工作指標

Webhook 投遞、觀看統計彙總、播放進度 flush、字幕 OCR 派送與圖片原圖回收是任務執行器的背景工作（G41.1，[背景工作](jobs-api.md#背景工作)），每個實例另輸出 4 個家族：

| Prometheus 名稱 | 型別 | 意義 |
| --- | --- | --- |
| `jelee_jobs_background_running` | gauge | 本實例正在執行的次數（每種 0 或 1） |
| `jelee_jobs_background_runs_total` | counter | 執行次數，`outcome`＝succeeded／failed／cancelled／skipped |
| `jelee_jobs_background_wait_seconds` | histogram | 一次執行從到期（間隔、喚醒或整批再跑）到開始的等待，包含取得叢集鎖與共用配額 |
| `jelee_jobs_background_duration_seconds` | histogram | 一次執行從開始到結束的耗時 |

固定 labels：`kind`（image_original_sweep／job_history_trim／playback_progress_flush／subtitle_ocr／watch_stats_aggregation／webhook_delivery）、`priority`（只有 background），runs 另有 `outcome`。六個種類都會輸出，本實例沒有啟用的種類（例如沒開字幕 OCR、沒設圖片存放區，或沒開任務時的 `job_history_trim`）為零。`image_original_sweep` 每個實例每 6 小時執行一次（啟動 6 小時後第一次），一次執行是一輪原圖引用回收；`failed` 是查詢引用的資料庫失敗或存放區無法列出，只會延後回收，不會刪除任何原圖。`job_history_trim` 的一次執行最多刪除 32 個終態任務；`failed` 表示資料庫不可用，單一任務刪除失敗只寫警告並跳過該任務，不算失敗。`subtitle_ocr` 的一次執行是辨識一個來源（佇列空時是一次不做事的成功執行，每 5 秒一次）；`failed` 是該來源辨識失敗（壞檔、工具不可用），與 `jelee_subtitle_ocr_jobs_failed_total` 同步增加；每張圖等共用 CPU 配額的時間算在 `duration` 內。`skipped` 是沒有開始的執行：另一個實例持有叢集鎖，或共用配額滿；服務停止時還沒開始的執行記為 `cancelled`，沒有等待與耗時樣本。兩個 histogram 的上界與共享工作的等待相同（0.1、0.5、1、2.5、5、10、30、60、300、1800、3600、86400 秒、+Inf），因為一次執行通常不到一秒。

這些值在程序記憶體內、隨程序啟動歸零，和 `jelee_jobs_shared_*` 不同：多個副本的數值可以相加。共 4 個家族、210 個系列（6＋24＋90＋90；第 15 階段加入 `image_original_sweep` 與 `job_history_trim` 前為 140 個，第 13 階段加入 `subtitle_ocr` 前為 105 個）；正式端點因此由 55 個家族變為 59 個，之後加入的種類都不增加家族。

## 共用配額等待時長分布（G41.8）

正式服務（`NewWithResources`）另輸出 1 個 histogram 家族，記錄取得共用 CPU／I/O 配額（[共用資源](shared-work-budget.md#共用資源指標)）時等了多久：

| Prometheus 名稱 | 型別 | 意義 |
| --- | --- | --- |
| `jelee_resources_wait_seconds` | histogram | 每次取得配額的等待時間；立即取得記為 0，排隊者記到取得或其 context 結束為止 |

固定 labels：`class`（`cpu`／`io`，配額本身的工作類型維度）與 `outcome`（`granted` 取得、`cancelled` 排隊中被取消或逾時），四個系列都會輸出。上界為 0.001、0.005、0.01、0.025、0.05、0.1、0.25、0.5、1、2.5、5、10、30、60 秒與 +Inf：直投、NFO、圖片等操作的正常等待在毫秒級，超過 60 秒的等待由 +Inf 桶與 `_sum` 呈現。佇列已滿而立即被拒（`domain.ErrResourceBusy`）的請求沒有等待、不計入；這類背壓見各消費者自己的計數（例如 `jelee_jobs_background_runs_total{outcome="skipped"}`）。

計數放在 `resources.Budget` 內，在它原有的鎖下累加（每次取得多一次桶位比較，不增加 goroutine 或 I/O）；收集時以 OTel Producer 一次複製四個系列，與背景工作指標同一種做法，同一份資料經 SDK 轉成 Prometheus 累積 `le` 桶，不取得配額。值在程序記憶體內、隨程序啟動歸零，多個副本可以相加。常用查詢：`histogram_quantile(0.95, sum by (le, class) (rate(jelee_resources_wait_seconds_bucket{outcome="granted"}[5m])))`；`rate(jelee_resources_wait_seconds_count{outcome="cancelled"}[5m])` 是等不到配額而放棄的速率。

共 1 個家族、4 個系列（每系列 15 個桶）；`NewWithResources` 的固定家族由 34 變為 35，正式端點由 59 變為 60 個家族（`TestResourceWaitHistogramExposition`、`TestResourceMetricsSaturatedQueueAndCancellation`、`TestImageMetrics*`，真 PG `TestJobMetricsRuntimePostgresLifecycleAndInstances`）。

## 收集與關閉

Exporter 關閉 target_info、scope_info 及 resource constant labels，也不註冊預設 Go／process collectors。SDK 仍可能讀入 `OTEL_RESOURCE_ATTRIBUTES`；本端點不輸出這些屬性，固定 `service.name=jelee` 不能被解讀為 SDK 內完全沒有環境屬性。OTLP trace 匯出（預設關閉）另有自己的過濾契約：Resource 只有 `service.name` 與 `service.version`、不讀環境屬性，span 屬性只有五個白名單欄位，見[日誌與追蹤串聯](observability.md#otlp-匯出)。

真 gather 每次只允許一個；另一個已通過認證的請求在可取消的閘門等待。正在執行的本機同步快照無法被 request deadline 強制中止，不使用 detached gather goroutine。

Fx 的單一資源擁有者在 HTTP／worker 結束後關閉 metrics，再關閉 pool；圖建構及啟動失敗也走相同清理。Exporter shutdown 先拒絕新抓取，再等待已接納的資料庫預讀及本機快照結束；進入 SDK shutdown 前釋放收集閘門，停止後不再讀 pool。若第一次清理超時，資源擁有者保留 pool 並等待清理完成；停止仍失敗時回報錯誤並保留 pool。

## 相依與驗收範圍

固定 OTel API／SDK `v1.47.0`、Prometheus exporter `v0.69.0`、client_golang `v1.24.1`，組合依上游 exporter 的 go.mod 選定；相依由 go.mod／go.sum 記錄。OTLP trace 匯出另加同版 `otlptrace`／`otlptracehttp` `v1.47.0`（見[日誌與追蹤串聯](observability.md#相依)）。OTel 與 client_golang 採 Apache-2.0，來源見 [OTel release](https://github.com/open-telemetry/opentelemetry-go/releases/tag/v1.47.0)、[exporter go.mod](https://github.com/open-telemetry/opentelemetry-go/blob/exporters/prometheus/v0.69.0/exporters/prometheus/go.mod)、[OTel 授權](https://github.com/open-telemetry/opentelemetry-go/blob/v1.47.0/LICENSE)及 [Prometheus client 授權](https://github.com/prometheus/client_golang/blob/v1.24.1/LICENSE)。原專案 LICENSE 保留。

原本 runtime／pool 段驗證：Windows 576 個通過事件、Linux race 570、真 PostgreSQL race 5。Windows 略過 7 個依賴原生環境／DB 的案例；Linux race 略過 1 個 DB 案例，該案另由真 PG 執行通過。事件數含父測試。vet、三個命令 build、模組 checksum、增量品牌、gitignore 與格式檢查通過；全量品牌仍失敗。見[執行證據與來源雜湊](evidence/metrics.json)。工作系列已接入同一端點；目前等待與耗時只涵蓋兩種工作，其他需求中的任務尚未全部實作及觀測，G41.8 保持部分完成。後續 G42.8 的可覆寫配置與容器 OOM 驗收見[執行時記憶體設定](runtime-memory.md)，G42.9 的固定 RSS 基線、預算及獨立門禁見[常駐記憶體預算](resident-memory.md)。Tracing 及 24h 驗收仍未完成。

## 共享工作端點驗證

本段 Windows 518 個通過事件／9 略過，Linux race 512／3 略過，真 PostgreSQL／HTTP race 10／0 略過；事件包含父測試，分平台列出，不相加。Windows 的原生環境案例未在本段重跑；三個資料庫頂層案例均由真 PG 執行通過。固定 22 家族／163 系列，測得最大 20,353 bytes，小於 64 KiB 限額。

vet、三命令 build、模組 checksum、格式、增量品牌與 gitignore 通過；全量品牌仍有 14,735 項。817 份來源在各輪維持不變，90 份已發布 SQL、五份直播核心、授權及需求原文不變。見[端點驗證證據](evidence/jobs-exporter.json)。

## 現行 runtime 指標契約

正式端點包含15個本機、7個共享工作與8個資源family。共享工作固定6個kind／priority組與18個outcome點；資源指標各為單一無標籤gauge。真PostgreSQL runtime race三根8PASS／零skipfail，涵蓋多實例生命週期、授權與阻塞來源；收集不取得工作配額，失敗回應不洩漏資源指標。Linux telemetry race78PASS。見[現行契約證據](evidence/runtime-metrics-contract.json)。前述歷史驗收數字屬當時來源，不能當現行完整CI通過。

## 圖片快取與存放區指標（G40.13、G42.4）

啟用 `enableImages` 時，正式端點另以 OTel observable instruments 讀取圖片處理器與持久存放區的 `Stats()`。每次收集各取一次快照，只讀程序內計數，不執行 I/O；metrics 關閉後不再讀取。圖片功能關閉時不註冊任何 `jelee_images_*` 指標。Counter 是程序啟動後的累計值，重啟歸零；超過 int64 上限時飽和而不回繞。

處理器指標（13 個 family，無 labels）：

| Prometheus 名稱 | 型別 | 意義 |
| --- | --- | --- |
| `jelee_images_active` | gauge | 佔用處理槽的轉檔數 |
| `jelee_images_reserved_bytes` | gauge | 進行中轉檔保留的解碼記憶體 |
| `jelee_images_requests_admitted_total` | counter | 准入的轉檔請求 |
| `jelee_images_requests_completed_total` | counter | 已備妥回應的轉檔（不代表已送達） |
| `jelee_images_requests_failed_total` | counter | 准入後失敗的轉檔 |
| `jelee_images_requests_rejected_total` | counter | 處理槽全滿而拒絕的請求（503） |
| `jelee_images_decodes_total` | counter | 實際解碼來源圖片次數 |
| `jelee_images_cache_hits_total` | counter | 記憶體變體快取命中 |
| `jelee_images_cache_misses_total` | counter | 記憶體變體快取未命中；命中率 = hits /(hits + misses) |
| `jelee_images_variants_generated_total` | counter | 記憶體與存放區都沒有、由原圖解碼後新產生的變體（G40.13） |
| `jelee_images_cache_evictions_total` | counter | 記憶體快取淘汰數 |
| `jelee_images_cache_entries` | gauge | 記憶體快取項目數 |
| `jelee_images_cache_usage_bytes` | gauge | 記憶體快取佔用 bytes |

持久存放區指標（17 個 family；第 15 階段加入原圖回收的三個計數前為 14 個）只在設定存放區時註冊。未啟用存放區時整組不輸出，而不是輸出零，避免監控把「沒有存放區」誤判成「冷存放區、命中率零」；是否有存放區在啟動後不會改變。`class` 是唯一 label，固定為 `original` 或 `variant`。

| Prometheus 名稱 | 型別 | 意義 |
| --- | --- | --- |
| `jelee_images_store_hits_total{class}` | counter | 存放區查找命中 |
| `jelee_images_store_misses_total{class}` | counter | 存放區查找未命中 |
| `jelee_images_store_entries{class}` | gauge | 存放區物件數；原圖包含 `released/` 中尚未刪除的 |
| `jelee_images_store_usage_bytes{class}` | gauge | 存放區佔用 bytes；原圖包含 `released/` |
| `jelee_images_store_evictions_total` | counter | 變體容量淘汰（原圖從不淘汰） |
| `jelee_images_store_released_total` | counter | 沒有存放區供圖的列引用、移到 `released/` 的原圖 |
| `jelee_images_store_restored_total` | counter | 因為被讀取、再次寫入或重新被引用而移回 `originals/` 的原圖 |
| `jelee_images_store_reclaimed_total` | counter | 在 `released/` 滿 7 天仍無引用而刪除的原圖 |
| `jelee_images_store_corrupt_total` | counter | 偵測到的損壞物件 |
| `jelee_images_store_deduplicated_total` | counter | 內容已存在而略過的寫入 |
| `jelee_images_store_cleared_total` | counter | 清除變體的次數 |
| `jelee_images_store_remove_errors_total` | counter | 刪除失敗 |
| `jelee_images_store_foreign_total` | counter | 存放區內非本程式產生、保留待人工檢查的檔案 |
| `jelee_images_store_served_total` | counter | 由驗證過的已存變體直接回應的請求 |
| `jelee_images_store_failures_total` | counter | 存放區讀寫失敗或內容不合格；請求本身仍成功 |
| `jelee_images_index_failures_total` | counter | 變體索引寫入失敗；請求本身仍成功 |
| `jelee_images_index_evictions_total` | counter | 經索引淘汰的變體 |

沒有路徑、內容摘要、項目、使用者或媒體庫 labels。圖片與存放區全開時正式端點共 57 個 families（原 30 個加 27 個）；只開圖片不開存放區時為 43 個。（以上為圖片指標加入時的數字；之後加上 G41.7 的四個資源家族與 G41.8 的等待分布，測試中 `NewWithResources` 的基數為 35。）

**命中率怎麼算（G40.13）。** `/images` 與相容層的縮放請求共用同一個處理器，每個准入且成功的請求恰好是三者之一：記憶體命中（`cache_hits`）、記憶體未命中但由存放區供應（`store_served`）、兩者皆無而新產生（`variants_generated`）；所以 `cache_misses = store_served + variants_generated + 未命中後失敗的請求`。記憶體命中率 = `cache_hits / (cache_hits + cache_misses)`；整體命中率（不必重新產生）= `(cache_hits + store_served) / (cache_hits + cache_misses)`；沒有存放區時 `store_served` 不輸出，整體即記憶體命中率。PromQL 範例見[圖片資產：快取命中率](image-assets.md#缓存命中率g4013)。`variants_generated` 在解碼與編碼都成功後才加一，所以它不大於 `decodes`（`decodes` 也計入解碼後失敗的請求）。重複請求命中由 `TestImageVariantCountersShowRepeatedRequestsHit` 與真 PG `TestImageResizeRequestsHitCachePostgres`（`/images` 與相容層）驗證。

## 維運告警指標（G50.6）

正式端點另外註冊預設告警（[`deploy/prometheus/jelee-alerts.yml`](../deploy/prometheus/jelee-alerts.yml)，處置見 [Runbook](runbook.md)）所需的指標。

共用資料庫的值與工作指標一起在每次通過認證的抓取時預讀：同一條 SQL、與工作預讀共用兩秒期限；讀取失敗、逾時或數值不合理時整個抓取回 503，不輸出舊值。每個副本輸出相同值，告警規則以 `max()` 彙總。

| Prometheus 名稱 | 型別 | 意義 |
| --- | --- | --- |
| `jelee_webhooks_deliveries_dead` | gauge | 用完重試、等待手動重放的 Webhook 投遞（死信）數 |
| `jelee_webhooks_deliveries_pending` | gauge | 等待下一次嘗試的投遞數 |
| `jelee_scan_consecutive_failures` | gauge | 各媒體庫保留歷史結尾連續失敗的盤點掃描次數之最大值 |
| `jelee_scan_failing_libraries` | gauge | 最近一次完成的掃描為失敗的媒體庫數 |
| `jelee_devmode_active` | gauge | 開發者模式工作階段開啟且未到期時為 1 |
| `jelee_devmode_active_duration_seconds` | gauge | 目前開發者模式工作階段已開啟的秒數；關閉時為 0 |
| `jelee_consistency_findings{check}` | gauge | 每個媒體庫最新一次完成的一致性檢查之發現數總和，`check` 為十個固定檢查名稱之一（見[資料一致性檢查](consistency.md)） |
| `jelee_consistency_last_completed_timestamp_seconds` | gauge | 最新一次完成的一致性檢查的 Unix 時間；從未執行時為 0 |

程序本機的值在收集時從記憶體讀取：

| Prometheus 名稱 | 型別 | 意義 |
| --- | --- | --- |
| `jelee_client_control_blocked_total` | counter | 程序啟動後被強制規則拒絕或擱置待核准的請求數（G47.8） |
| `jelee_http_rate_limited_total` | counter | 程序啟動後被通用 API 限流以 429 `rate_limited` 拒絕的請求數（G08.7；每個實例各自計數） |
| `jelee_http_timeouts_total` | counter | 程序啟動後因處理逾時而回 504 `processing_timeout` 的請求數（G08.7） |
| `jelee_logging_records_dropped_total` | counter | 程序啟動後因日誌佇列已滿或已關閉而丟棄的日誌紀錄數（G46.8 背壓；告警 `JeleeLogRecordsDropped`） |
| `jelee_logging_forward_dropped_total{destination}` | counter | 程序啟動後送往外部目的地（syslog、Loki、OTLP）的日誌紀錄遺失數：該目的地佇列已滿或已關閉、紀錄過大、重試用盡或遭永久拒絕的批次，以及路由器入口佇列為它丟棄的紀錄（G46.1、G46.8；告警 `JeleeLogForwardDropped`） |
| `jelee_logging_forward_failures_total{destination}` | counter | 程序啟動後對該目的地的投遞嘗試失敗次數（含之後重試成功的） |
| `jelee_logging_forward_sent_total{destination}` | counter | 程序啟動後該目的地已接收的日誌紀錄數 |
| `jelee_logging_write_failures_total` | counter | 程序啟動後被日誌輸出（檔案、轉發器）拒絕寫入的紀錄數 |
| `jelee_audit_archive_rows_total` | counter | 程序啟動後在保留期清理前寫入稽核歸檔的列數（G36.3；只在設定 `JELEE_AUDIT_ARCHIVE_DIR` 時輸出） |
| `jelee_audit_archive_failures_total` | counter | 程序啟動後歸檔寫入或歸檔自身保留期清理失敗的次數；寫入失敗時該批不刪（告警 `JeleeAuditArchiveFailed`） |
| `jelee_audit_archive_pruned_files_total` | counter | 程序啟動後因歸檔自身保留期或容量上限而刪除的歸檔檔數 |
| `jelee_tracing_spans_exported_total` | counter | 程序啟動後 OTLP Collector 接受的 span 數（G46.6；只在 `tracing.exporter=otlp` 時出現） |
| `jelee_tracing_spans_dropped_total{reason}` | counter | 程序啟動後被採樣但沒送出的 span 數：`queue_full`（匯出佇列滿）、`export_failed`（重試後仍失敗的批次）、`shutdown`（關機清空逾時或關機後才結束）；告警 `JeleeTraceExportFailing` |
| `jelee_tracing_export_failures_total` | counter | 程序啟動後重試後仍失敗的匯出呼叫（批次）數 |
| `jelee_runtime_memory_limit_bytes` | gauge | Go soft memory limit（`GOMEMLIMIT`）；未設定時為 0 |
| `jelee_storage_available_bytes{volume}` | gauge | 設定目錄所在檔案系統可供服務使用的 bytes |
| `jelee_storage_size_bytes{volume}` | gauge | 該檔案系統總 bytes |

字幕 OCR（G15.6，預設關閉）啟用且 Tesseract 執行環境驗證通過時另有下列指標，同樣從記憶體讀取（見[字幕 OCR](subtitle-ocr.md)）：

| Prometheus 名稱 | 型別 | 意義 |
| --- | --- | --- |
| `jelee_subtitle_ocr_queued` | gauge | 等待 OCR 的來源數 |
| `jelee_subtitle_ocr_running` | gauge | 正在 OCR 的來源數（0 或 1） |
| `jelee_subtitle_ocr_jobs_completed_total` | counter | 完成的 OCR 工作（來源）數 |
| `jelee_subtitle_ocr_jobs_failed_total` | counter | 失敗的 OCR 工作數（同一修訂 10 分鐘內不重排） |
| `jelee_subtitle_ocr_jobs_dropped_total` | counter | 佇列滿而丟棄的請求數（下次查詢會再排） |
| `jelee_subtitle_ocr_pictures_total` | counter | 解碼出的點陣字幕圖片數 |
| `jelee_subtitle_ocr_recognized_total` | counter | 實際交給 Tesseract 辨識的圖片數 |
| `jelee_subtitle_ocr_reused_total` | counter | 與同軌先前圖片完全相同、沿用結果的圖片數 |
| `jelee_subtitle_ocr_rejected_total` | counter | Tesseract 拒絕或逾時的圖片數（該句略過） |
| `jelee_subtitle_ocr_skipped_total` | counter | 解碼器判為損壞而略過的圖片數 |
| `jelee_subtitle_ocr_throttled_total` | counter | 因每分鐘上限而等待的圖片數 |

佇列由背景工作 `subtitle_ocr` 派送（叢集單例），每次執行的結果、等待與耗時見上方[背景工作指標](#背景工作指標)；被另一個實例佔著鎖而跳過的執行只計入 `jelee_jobs_background_runs_total{kind="subtitle_ocr",outcome="skipped"}`，來源留在本實例的 `jelee_subtitle_ocr_queued`。

`volume` 是設定鍵名而非路徑，與 `jelee-cli doctor` 的磁碟檢查一致：`tempdir`、`images.tempRoot`、`images.storeRoot`、`logging.file`、`audit.archiveDir`（只列出已設定者）。檔案系統讀數在收集之外的背景更新，每個目錄最多每 30 秒讀一次、同時只有一個讀取在進行；檔案系統卡住時抓取照常回應、沿用上次讀數，讀不到的目錄不輸出。

工作指標的 `kind` 標籤增加 `consistency_check`（遷移 000074）、`nfo_apply`（遷移 000088）與 `nfo_export`（遷移 000089），共用工作指標固定 14 組 kind／priority、42 個 outcome 點；測試中的工作 exposition 為 22 families／533 series、約 52 KiB，仍在 64 KiB 上限內。匯出任務每次讓出後回到佇列不計入等待或完成，只在首次領取與終止時各記一次。之後 `image_refresh`（遷移 000096）使共用工作指標成為固定 16 組 kind／priority、48 個 outcome 點，測試中的工作 exposition 為 22 families／607 series；最大測試刻度（每個計數 2^40）時約 68 KiB，測試上限因此由 64 KiB 調為 80 KiB。再之後 `metadata_refresh`（遷移 000103，暫定編號）使共用工作指標成為固定 18 組 kind／priority、54 個 outcome 點，測試中的工作 exposition 為 22 families／681 series；最大測試刻度時約 76 KiB，工作與資源 exposition 測試上限調為 96 KiB，執行期整合測試讀取上限同為 96 KiB。再之後 `subtitle_cache_cleanup`、`backup_reminder` 與 `external_metadata_removal`（遷移 000105，暫定編號）使共用工作指標成為固定 24 組 kind／priority、72 個 outcome 點，測試中的工作 exposition 為 22 families／903 series；最大測試刻度時約 88 KiB，工作、資源與圖片 exposition 測試上限與執行期整合測試讀取上限調為 128 KiB（[維護任務](maintenance-jobs.md)）。

`internal/platform/telemetry/alerts_test.go` 以與正式端點相同的註冊組合抓取一次 `/metrics`，確認規則檔中每個指標名稱、`by` 分組標籤與註解中引用的標籤都存在。
