# 品質門禁：golangci-lint、覆蓋率棘輪與基準回歸

對應需求 G30.1（gofmt、go vet、golangci-lint 指定 linter、`go test -race`、核心包 ≥70%／關鍵包 ≥85% 覆蓋率）、G30.5（不得以關閉 lint、跳過測試或降低安全設定換取 CI 通過）、G30.6（工具固定版本與來源）、G38.1（CI 流程）與 G26.4（效能回歸門禁）。工具引導見 [工具鏈](toolchain.md)，CI 定義見 [`.github/workflows/jelee.yml`](../.github/workflows/jelee.yml)。

| 門禁 | 入口 | CI 位置 | 失敗條件 |
| --- | --- | --- | --- |
| golangci-lint | `make lint`（含 `golangci-lint`）／`scripts/make.ps1 lint` | foundation（Linux、Windows） | 基線外的新問題（已修復但仍留在基線的條目只警告；`LINTGATE_FLAGS=-strict` 時也失敗） |
| 覆蓋率棘輪 | `make coverage-check` | foundation（Linux） | 任一受管包低於最低值，或該包沒有覆蓋率資料 |
| 基準回歸 | `make bench-compare BENCH_BASE_REF=<提交>` | `bench-regression` 獨立 job（Linux） | 中位數 ns/op +25%、allocs/op +20%、B/op +20%，或基準被移除 |
| 記憶體證據 | `make memory-contract-test`、`make runtime-memory-worker-test` | PR／push：`postgres-integration`（不擋，照常上傳製品）；每日與手動：[`jelee-memory.yml`](../.github/workflows/jelee-memory.yml)（擋） | 記憶體契約或固定 RSS／heap 預算失敗 |
| 依賴漏洞審計 | `make vuln-check`（`vuln-check-go`、`vuln-check-npm`） | [`dependency-audit.yml`](../.github/workflows/dependency-audit.yml)：push、PR、每日 UTC 04:41、手動 | 程式實際呼叫到的 Go 漏洞（govulncheck 符號層級），或正式 npm 依賴的 high／critical，且不在有效的接受清單內；接受條目過期也失敗 |
| 門禁工具自身 | `make quality-gates-test`／`scripts/make.ps1 quality-gates-test` | foundation（Linux、Windows） | lintgate、covergate、benchgate、bench-compare、vulngate 單元測試失敗（Windows 的 `make.ps1` 不含 vulngate） |

## golangci-lint

版本 2.14.0，由 `tools/manifest.json` 固定（官方 release HTTPS URL 與 SHA256），引導、校驗與環境隔離見 [工具鏈](toolchain.md#golangci-lintg301)。設定檔 [`.golangci.yml`](../.golangci.yml)：

- 只啟用需求列出的七個 linter：errcheck、staticcheck、govet、revive、gosec、bodyclose、contextcheck；沒有任何一個被整體關閉。測試檔一併檢查（`run.tests: true`）。
- `uniq-by-line: false`：預設「每行只留一個問題」會依 linter 排程決定留下哪一個，導致基線比對不穩定，因此每個問題都回報。
- 以 `CGO_ENABLED=0` 執行，各主機型別檢查同一組檔案。Windows 結果以 `GOOS=windows` 交叉檢查產生基線，Windows CI 以原生執行比對同一份基線。

### 設定層排除（每類都是誤報，並寫明理由）

| 範圍 | 排除 | 理由 |
| --- | --- | --- |
| errcheck | `(pgx.Tx).Rollback` | pgx 的「defer Rollback、Commit 後回傳 ErrTxClosed」慣用法；Commit 錯誤仍受檢查 |
| staticcheck | `QF*` | quick-fix 重構建議（如「套用 De Morgan 定律」），不指出缺陷 |
| staticcheck | ST1000、ST1003、ST1016、ST1020、ST1021、ST1022 | golangci-lint 自身預設排除的命名與註解格式規則 |
| gosec | G104 | 與 errcheck 重複（errcheck 已用更嚴格規則啟用） |
| gosec，`_test.go` | G101 G112 G115 G117 G122 G124 G204 G301 G302 G304 G306 G404 G602 G702 G703 G705 G710 | 測試輸入在 `t.TempDir()`、httptest 只聽 loopback、固定假憑證、重新執行本專案 helper 二進位 |
| staticcheck，`_test.go` | SA1012 | 測試刻意傳入 nil context 以驗證參數檢查 |
| gosec，`tools/` | G204 G301 G304 G306 | 開發工具讀寫開發者在命令列指定的儲存庫檔案並執行固定工具鏈，不在伺服器程序中執行 |

其餘無法修正的誤報一律以單行 `//nolint:<linter> // 理由` 標註（只作用於那一行），目前包括：刻意不可取消的清理流程（rename 之後的 NFO 回滾、shutdown 收尾，contextcheck）、header／診斷碼／欄位名稱被誤判為憑證（G101）、已有長度比較或迴圈保證的索引（G602）、命令列或設定指定的檔案路徑（G304/G703/G704）、Linux seccomp／landlock 與 Windows API 必須的 `unsafe` 指標（G103）、`crypto/rand` 已填入的 nonce（G407）、重試抖動用的 `math/rand`（G404），以及測試中刻意呼叫兩次 `Close` 驗證冪等（SA4000）等。

### 本次修正的實際問題

逐項審查 bodyclose（3）、contextcheck（32）、gosec（非 G115 的全部）與 staticcheck SA/S/ST 後，**沒有發現可被利用的正式程式缺陷**：bodyclose 3 項都在測試中由 helper 以 `t.Cleanup` 關閉；contextcheck 全是刻意不可取消的收尾；gosec 非 G115 項目都是誤報。修正的項目如下：

| 檔案 | 檢查 | 問題與修法 |
| --- | --- | --- |
| `internal/domain/sidecar.go` | gosec G116 | 原始碼含雙向文字控制字元字面值（Trojan Source 風險，審查時不可見）；改為 `‎` 等跳脫寫法，比對行為不變 |
| `internal/adapter/postgres/nfo_commit_files_test.go` | staticcheck SA4006 | `tx.Rollback` 的錯誤被賦值後丟棄，回滾失敗時測試仍會通過；改為檢查並 `t.Fatal` |
| `internal/adapter/nfo/commit_files_abrupt_test.go` | staticcheck SA4006 | helper 未在預期崩潰點結束時丟棄回傳錯誤；改為列入失敗訊息 |
| `internal/adapter/http/progress_load_test.go` | errcheck／contextcheck | defer 關閉連線的錯誤被忽略；改為明確忽略並標註收尾使用獨立 context |
| `internal/platform/config/config.go` | gosec G109 | `JELEE_MAX_CONNECTIONS` 以 `Atoi` 解析後轉 `int32`；改為 `ParseInt(…, 10, 32)`，解析即限定 32 位（範圍檢查保留，第 13 階段起為 1–1024） |
| `internal/adapter/postgres/probe_maintenance.go` | staticcheck SA4006 | 被下一次查詢覆寫、從未讀取的 `slot`（死存值）改為 `_` |
| `internal/adapter/postgres/schedules.go` | staticcheck SA4003 | `>= 9223372036854775807` 改寫為 `== math.MaxInt64`，語意相同但可讀 |
| `internal/platform/telemetry/jobs.go` | staticcheck SA4017 | `len(fixedJobDimensions())` 呼叫只為取陣列長度；改用型別別名的編譯期常數長度 |
| `internal/adapter/compat/wire.go` | staticcheck SA9004 | 常數群組只有第一個具型別；把刻意未定型的 `dlnaProfileTypeVideoNumber` 獨立宣告並說明 |
| `cmd/jelee-cli/accounts_test.go`、`internal/app/jobs_test.go` | staticcheck SA1029 | 以空匿名 struct 當 context key；改為具名型別 |
| 其他測試 | SA4006、S1016、S1038、ST1013、ST1023 | 移除未使用的賦值、改用型別轉換、`t.Logf`、`http.Status*` 常數與型別推斷 |

### 既有問題基線（新程式碼嚴格、舊程式碼基線）

未在本次修正或標註的既有問題記在 [`tools/lint-baseline/linux.json`](../tools/lint-baseline/linux.json) 與 [`tools/lint-baseline/windows.json`](../tools/lint-baseline/windows.json)，由 [`tools/lintgate`](../tools/lintgate/main.go) 比對：

- 條目以「linter＋檔案＋訊息＋該行去除空白後的 SHA256 前 12 碼」識別，不含行號：檔案其他位置的修改不影響，但**改到基線內的那一行就會重新回報，必須修掉**。同鍵出現次數超過基線計數的部分也算新問題。
- **基線只減不增**：基線外的新發現一律失敗。基線內但已不再出現的條目（修掉了舊問題）只印成 `warning: fixed but still baselined` 清單並提示 `make lint-baseline-prune`，門禁照常通過，修正不必和刪基線綁在同一個提交；要確認基線已收乾淨時加 `-strict`（`make golangci-lint LINTGATE_FLAGS=-strict`），這些條目就和舊行為一樣讓門禁失敗。`make lint-baseline-prune`（Linux；同時處理 linux 與交叉檢查的 windows）把它們移除；`-prune` 只會降低計數，從不加入新條目；`-init` 只在基線檔不存在時建立；`total` 與條目合計不符的手改基線會被拒絕。審查時基線檔只應出現刪除行。
- 不採用 golangci-lint 的 `new-from-rev`：它依賴完整 git 歷史與 merge-base（淺 clone 與 Windows 易誤判），且舊程式碼一旦不在 diff 中就永遠不檢查、也無法量化是否在減少；計數基線可在每次 CI 精確驗證「只減不增」。

2026-10-04 基線數量（同一份程式碼）：

| 類別 | linux 正式碼 | linux 測試 | windows 正式碼 | windows 測試 |
| --- | ---: | ---: | ---: | ---: |
| revive `exported`（匯出識別字缺註解） | 1254 | 0 | 1254 | 0 |
| revive 其他（unused-parameter、redefines-builtin-id、error-return、context-as-argument、package-comments 等） | 128 | 140 | 129 | 138 |
| errcheck（主要為 CLI 的 `fmt.Fprint*` 與唯讀／錯誤路徑上的 `Close`） | 199 | 259 | 198 | 228 |
| gosec G115（整數轉換溢位，多為雜湊編碼的位元重解讀或已設上限的值，待逐項審查） | 70 | 0 | 63 | 0 |
| 小計 | 1651 | 399 | 1644 | 366 |

合計：linux 2050、windows 2010。

2026-11-28 第 14 階段 S14-7 清理後的基線數量（基準為 linux 2037、windows 1997）：

| 類別 | linux 正式碼 | linux 測試 | windows 正式碼 | windows 測試 |
| --- | ---: | ---: | ---: | ---: |
| revive `exported` | 1123 | 0 | 1123 | 0 |
| revive 其他 | 102 | 127 | 103 | 126 |
| errcheck | 159 | 189 | 160 | 184 |
| gosec G115 | 53 | 0 | 50 | 0 |
| 小計 | 1437 | 316 | 1436 | 310 |

合計：linux 1753（-284）、windows 1746（-251）；其中 `internal/access/rules.go` 的 `ScopeGlobal` 一條是合入第 14 階段 S14-5（客戶端管控作用範圍）後才變成已修正，於合入後再次 `make lint-baseline-prune` 移除。這一批清空了 `internal/platform/{process,sandbox,legacyignore,scratch}`、`internal/adapter/{probe,media}`（含 `media/ignore`）、`internal/domain/medianame`、`internal/domain/probe_cache*.go` 與 `tools/` 的全部基線條目（`internal/platform/{tlstrust,buildinfo}` 原本就沒有）。做法：errcheck 能處理的就檢查錯誤（測試中寫入後的 `Close`），確實可忽略的寫成 `_ =` 並在旁註明理由（唯讀句柄、已決定結果的早退路徑、無處可報的 CLI 輸出）；G115 在轉換前加可證明的範圍檢查，或改用不需轉換的等價寫法（快取雜湊的 `binary.Write`，位元組不變）；遮蔽內建函式的名稱改名、未用參數改為 `_`、匯出識別字補註解。沒有新增 `//nolint` 或設定層排除，也沒有改動匯出 API。

第 14 階段收尾再執行一次 `make lint-baseline-prune`（S14-5 順手修掉的一條）：linux 1753、windows 1746。

第 15 階段收尾再執行一次（S15-2 為 `internal/adapter/postgres/catalog_browse.go` 的 `Store.BrowseItems`、`Store.GetBrowseItem` 補上說明註解，消掉 revive `exported` 兩條）：linux 1751、windows 1744。

優先順序：G115 與正式碼 errcheck 先清，再處理 revive `exported`。每批修正後執行 `make lint-baseline-prune` 並提交縮小後的基線。

## 覆蓋率棘輪

設定在 [`tools/coverage-thresholds.json`](../tools/coverage-thresholds.json)，由 [`tools/covergate`](../tools/covergate/main.go) 讀取 `go test -coverprofile` 結果按包計算語句覆蓋率（與 `go test -cover` 相同算法）：

- **關鍵包（目標 ≥85%）**：存取規則與內容可見性預過濾（`internal/access`）、HTTP 認證／session／存取洩漏防護（`internal/adapter/http`）、相容 API 認證與可見性（`internal/adapter/compat`）、媒體直接交付（`internal/adapter/media`）、決定檔案是否可見的忽略規則（`internal/adapter/media/ignore`、`internal/platform/ignore`），以及密碼雜湊、機密加密、受信任代理位址、對外請求 SSRF 防護、日誌與追蹤收集器的 TLS 信任（`internal/platform/password`、`secretbox`、`netaddr`、`outbound`、`tlstrust`）。
- **核心包（目標 ≥70%）**：`internal/domain`、`internal/domain/medianame`、`internal/app`、`internal/platform/jobs`、掃描／NFO／圖片／字幕／中繼資料／探測 adapter，以及 config、logging、legacyignore、resources。
- **最低值（棘輪）**：取實測值向下取整到整數百分點**再減 2 點**；低於最低值即失敗。2 點的餘裕吸收執行間與主機間雜訊（計時相關分支、只在有選用工具的主機上跑的測試），也讓小幅重構（搬動幾個語句、刪掉死碼）不會被擋，真正的下滑仍然失敗。補測試後執行 `make coverage-ratchet`（`covergate -update`）把最低值提高到新實測值減 2，該模式從不降低最低值，也在任何包失敗時拒絕寫入。`make coverage-rebase`（`covergate -rebase`）用一次量測重算全部最低值，可以降低，只在調整規則時使用並在審查中逐行看差異。最低值比目標低超過 2 點（即實測仍未達標）的包必須在設定中寫明理由。關鍵／核心目標 85／70 不變。
- **測量條件**：不連 PostgreSQL（與 CI foundation job 相同；需資料庫的測試在此跳過），只在 Linux 執行；Windows 覆蓋率不同，不作門禁。

2026-11-01 實測（WSL2 Linux、不連 PostgreSQL，與 CI foundation 相同；`make coverage-rebase` 重算）：

| 包 | 層級 | 實測 | 最低值 | 目標差距 |
| --- | --- | ---: | ---: | --- |
| internal/access | 關鍵 | 96.2% | 94 | 達標 |
| internal/adapter/compat | 關鍵 | 82.5% | 80 | **差 2.5 點** |
| internal/adapter/http | 關鍵 | 83.1%¹ | 81 | **差 1.9 點**¹ |
| internal/adapter/media | 關鍵 | 93.3% | 91 | 達標 |
| internal/adapter/media/ignore | 關鍵 | 86.2% | 84 | 達標 |
| internal/adapter/bitmapsub | 關鍵 | 99.3% | 97 | 達標 |
| internal/adapter/containerlayout | 關鍵 | 89.8% | 87 | 達標 |
| internal/platform/ignore | 關鍵 | 90.6% | 88 | 達標 |
| internal/platform/netaddr | 關鍵 | 100.0% | 98 | 達標 |
| internal/platform/outbound | 關鍵 | 87.1% | 85 | 達標 |
| internal/platform/password | 關鍵 | 95.9% | 93 | 達標 |
| internal/platform/secretbox | 關鍵 | 90.9% | 88 | 達標 |
| internal/platform/tlstrust | 關鍵 | 100.0% | 98 | 達標 |
| internal/adapter/images | 核心 | 86.5% | 84 | 達標 |
| internal/adapter/legacydb | 核心 | 88.3% | 86 | 達標 |
| internal/adapter/metadata | 核心 | 94.1% | 92 | 達標 |
| internal/adapter/nfo | 核心 | 85.1% | 83 | 達標 |
| internal/adapter/probe | 核心 | 93.5% | 91 | 達標 |
| internal/adapter/matroska | 核心 | 87.4% | 85 | 達標 |
| internal/platform/mkvruntime | 核心 | 78.1% | 76 | 達標 |
| internal/adapter/subtitleocr | 核心 | 89.0% | 87 | 達標 |
| internal/platform/ocrruntime | 核心 | 72.9% | 70 | 達標 |
| internal/adapter/scan | 核心 | 80.9% | 78 | 達標 |
| internal/adapter/subtitles | 核心 | 93.3% | 91 | 達標 |
| internal/app | 核心 | 78.3% | 76 | 達標 |
| internal/domain | 核心 | 84.4% | 82 | 達標 |
| internal/domain/medianame | 核心 | 97.6% | 95 | 達標 |
| internal/platform/config | 核心 | 94.4% | 92 | 達標 |
| internal/platform/jobs | 核心 | 75.2% | 73 | 達標 |
| internal/platform/legacyignore | 核心 | 90.0%¹ | 88 | 達標 |
| internal/platform/logging | 核心 | 91.5% | 89 | 達標 |
| internal/platform/resources | 核心 | 97.8% | 95 | 達標 |
| internal/platform/tracing | 核心 | 92.6% | 90 | 達標 |
| internal/platform/tracing/otlpexport | 核心 | 96.9% | 94 | 達標 |

¹ 2026-11-29 第 15 階段 S15-5（E22）升級到 go1.27.4 後重新量測（同樣不連 PostgreSQL）。go1.27.2 起 `cmd/cover` 改為按每個分割區段各自計算語句數，同一組測試下 `internal/adapter/http` 由 85.8% 變為 83.1%（舊值主要被 `*_openapi.go` 的路由規格灌高）、`internal/platform/legacyignore` 由 90.2% 變為 90.0%；依上面的棘輪規則（實測向下取整再減 2 點）把兩者最低值調為 81 與 88，`internal/adapter/http` 在設定中寫明理由。程式與測試沒有因此減少；`internal/adapter/http` 以新的計算方式實際未達關鍵目標 85%，列為後續補測試的工作。其他包在 go1.27.4 下都仍高於原最低值，未調整。

尚未納入門禁：`internal/adapter/postgres`（可見性 SQL 的實際落點，但測試需要真實 PostgreSQL，CI 中分成 4 片 race 執行，需合併分片覆蓋率後才能計算，列為後續工作）、`internal/platform/runtime`／`sandbox`／`process`（原生沙箱與程序管理，覆蓋率高度依賴主機能力）與 `cmd/*`。這些包沒有被宣稱達標。

## 基準回歸（同機比較）

`docs/evidence/bench-baseline.txt` 是開發機參考（同機兩次 ns/op 差約 11%），GitHub 託管 runner 的硬體每次都可能不同，拿它比 CI 數字沒有意義。因此 CI 改用 [`scripts/bench-compare.py`](../scripts/bench-compare.py)：

1. 以 `git worktree` 取出基準提交（PR 的 base；push 的前一個 head；兩者都不可用時退回 `HEAD^`；連 `HEAD^` 都沒有的首個提交則略過比較）。
2. 在同一台 runner 上交替執行 3 輪 base／head（每輪 `-count=2`、`-benchtime=500ms`、`-p 1`，第二輪顛倒順序），每邊得 6 個樣本，抵消執行期間的漂移。
3. 以 [`tools/benchgate`](../tools/benchgate/main.go) 比較中位數。門檻取捨：allocs/op 與 B/op 是確定值，各 +20%（allocs/op 原為 +10%：每請求守衛這類刻意多一兩次配置的改動在小基準上就超過 10%，每次都得進接受清單，2026-11-01 放寬）；ns/op 受共用 runner 雜訊影響，放寬到 +25%，只擋明顯退化，小幅計時退化仍需每個最佳化提交附 benchstat（G26.4）。
4. base 有、head 沒有的基準視為失敗（刪除或改名基準不能讓門禁失效，G30.5）；head 新增的基準只列出不擋。
5. 放在獨立的 `bench-regression` job，不與 PostgreSQL job 同機，避免資料庫負載干擾計時；結果檔上傳為 `bench-compare` 製品。

### 刻意回歸的接受清單

有些改動是刻意用一邊的成本換另一邊（例如 G47 在規則編譯時建立前置篩選，編譯配置數上升、評估時間大幅下降）。這類回歸記在 `tools/bench-accepted.json`，由 `scripts/bench-compare.py` 自動傳給 `benchgate -accept`：

- 每筆必須有 `benchmark`（完整名稱）、`unit`（`ns/op`、`B/op`、`allocs/op` 之一）、`max`（允許的上限，用實測值加少量餘裕）與 `reason`（理由與相關提交）；缺任何一項或有未知欄位，門禁直接以設定錯誤結束。
- 只放行該基準、該單位，而且只到 `max`；之後再漲超過上限仍是回歸，所以一筆紀錄不會讓某個基準永久失去保護。
- 被接受的項目會在報告中以 `accepted` 列出，CI 紀錄看得到。
- 目前的紀錄：`internal/access.BenchmarkCompile10k` 的 allocs/op（CI 實測 36094 → 43565，+20.7%，上限 45000）；`internal/adapter/http.BenchmarkBoundaryRequest` 的 B/op（G08.1、G08.7 的請求守衛：處理期限 context 與計時器、帶期限的請求副本、逾時寫入器與 `Traceparent` 回應標頭。開發機實測 4,434 → 5,890 B/op，+33%，上限 6,100）。同一基準的 allocs/op（58 → 69，+19%）在 allocs/op 門檻改為 +20% 後落回門檻內，紀錄已移除。

## 記憶體證據（不擋 PR，每日嚴格執行）

`postgres-integration` 的兩個記憶體步驟（`scripts/runtime_memory_contracts.py` 與 `make runtime-memory-worker-test`）在每次 push／PR 照常執行並上傳 `runtime-memory-acceptance` 製品，但設為 `continue-on-error`，失敗只留警告註記、不讓 PR 變紅。原因：近期的失敗來自 OOM 探針旗標的競爭（修正在 PR #107，尚待合併），與被審的改動無關，卻讓每個 PR 都卡住。同樣兩個步驟改由 [`jelee-memory.yml`](../.github/workflows/jelee-memory.yml) 每日（UTC 03:17）與手動觸發時嚴格執行，失敗即紅燈並上傳 `runtime-memory-acceptance-strict` 製品；預算與契約本身沒有放寬。PR #107 合併、連續穩定後，可以把 PR 端的 `continue-on-error` 拿掉恢復為擋。

## 依賴漏洞審計（G30.1、G38.1、G35.1）

`scripts/vulngate.py` 包兩個來源，`make vuln-check` 兩個都跑：

- **Go**：固定版本的 govulncheck v1.9.0（BSD-3-Clause，Go Authors）放在獨立模組 `tools/vulncheck/`（`go.mod` 的 `tool` 指令，版本與 `go.sum` 雜湊固定），不會成為 Jelee 模組的依賴，也不進任何執行檔；用 `.bin/go -C tools/vulncheck tool govulncheck` 以原始碼模式掃全部套件。只有**程式實際呼叫到**的漏洞（符號層級的 finding）會擋；只在模組或套件層級出現、程式不會呼叫的照列不擋。
- **npm**：`npm audit --omit=dev` 讀根目錄 `package-lock.json`（不需要 `node_modules`）。正式依賴（打進前端 bundle 的 Vue、vue-router、Pinia、vue-i18n、openapi-fetch 與其傳遞依賴）的 high／critical 會擋；moderate 以下與只在開發期使用的套件（ESLint、Vitest 等）照列不擋，因為它們不進入交付物。

**接受清單** `tools/vulncheck/accepted.json`：無法在同一個改動裡升級修掉的漏洞，逐條寫明生態、ID（Go 另寫模組：同一個 OSV 可能同時屬於標準庫與 `golang.org/x/net`，接受前者不會放過後者）、理由與到期日。到期即失敗，不再被回報的條目印警告提醒刪除；單元測試要求每條到期日在一年內。目前沒有任何接受條目：第 14 階段 S14-2 曾暫掛 15 個已呼叫到的標準庫漏洞（修正在 go1.27.2–go1.27.4，當時固定的工具鏈是 go1.27.1，升級列為擁有者決定 E22，期限 2027-01-31）；第 15 階段 S15-5 把工具鏈升到 go1.27.4 後它們全部不再回報，清單已清空。

**不誤殺離線與既有流程。** 兩個來源都要連網（`vuln.go.dev`、npm registry），所以不放進 `make lint`，離線開發與既有 CI 作業照舊；連不到時以 `vuln_source_unavailable` 結束碼 2，不會當作通過。CI 用獨立 workflow，除了 push 與 PR，每日也跑一次，因為新的公告不需要本倉庫有任何改動就會出現：某天突然變紅時，先看是不是新公告，再決定升級或加一條有期限的接受。

**第 14 階段 S14-2 的處理。** 首次掃描時 `golang.org/x/net v0.59.0`（間接依賴）有 5 個已呼叫到的漏洞（修正在 v0.60.0），升到 v0.62.0 一併修掉另外兩個未呼叫的；`vue-i18n 11.4.13` 的兩則 high（`escapeParameter`）升到同一 minor 的 11.4.24。`golang.org/x/crypto` 有一則只在模組層級、未被呼叫的公告，修正只在尚未發版的偽版本，照列不擋。

**第 15 階段 S15-5（E22）的處理。** 工具鏈由 go1.27.1 升到 go1.27.4：清單四個平台的官方壓縮包、`golang:1.27.4-alpine3.24` 的 index 摘要與其餘釘選一起改（步驟見[項目本地工具鏈](toolchain.md)的「升级 Go」），15 條標準庫接受全部刪除。2026-11-29 實測：go1.27.1 加空接受清單時 `make vuln-check-go` 為 15 個 blocking、結束碼 1；go1.27.4 時 `make vuln-check` 為 `go: 0 called, 0 accepted, 1 not called`、`npm: 0 production high/critical`，沒有「不再回報」的警告。上面那則 `golang.org/x/crypto` 的模組層級公告仍照列不擋。

## 反向驗證（2026-10-04 本機）

- 新增一個含 `os.Remove(...)` 未檢查錯誤的檔案：`make golangci-lint` 失敗，列出 `errcheck: Error return value of os.Remove is not checked`。
- 修改基線內的一行（`defer root.Close()` 加註解）：該行以新問題回報，原條目列為「已修復但仍在基線」，門禁失敗。
- 把 `internal/access` 最低值改成 97（高於實測 96.2%）：covergate 回報 `FAIL: below ratchet minimum`，結束碼 1。
- 在 `medianame.ParsePath` 暫時加入 64 次配置：`make bench-compare` 回報 ns/op +44%、B/op +106%、allocs/op +270% 三項 REGRESSION，結束碼非零；還原後 base 與 head 相同時各項差距在 ±2% 內並通過。

## 反向驗證（2026-11-01 本機，第 13 階段 F1）

- 從實際的 golangci-lint 報告刪掉一條基線內的發現：`lintgate` 印出 `warning: fixed but still baselined` 與 prune 提示，結束碼 0；加 `-strict` 後回報 `FAIL the baseline must shrink with the fixes`，結束碼 1；基線檔未被改動。
- 把 `internal/access` 最低值改成 97（高於實測 96.2%）：covergate 仍回報 `FAIL: below ratchet minimum`；拿掉 `internal/adapter/compat`（最低 80，比目標低 5 點）的理由：設定錯誤，結束碼 2。
- 以 `JELEE_LOG_FORWARD_LOKI_CA_FILE` 指向非 PEM 檔、`JELEE_TRACE_OTLP_CA_FILE` 指向不存在的檔、syslog `udp` 配 `CA_FILE` 啟動 `jelee`：三者都在設定校驗階段結束碼 1，訊息不含路徑。
- 在 `forward_loki.go` 暫時自行設定 `RootCAs`：`TestForwardersNeverDisableCertificateChecks` 與 `TestForwarderTLSRootsComeOnlyFromTheCAFile` 都失敗。
