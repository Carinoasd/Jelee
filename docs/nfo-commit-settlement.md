# NFO 寫回的結算、收尾與 worker（schema59）

接續 [恢復租約](nfo-commit-recovery-lease.md)。Stage 只準備檔案；本批把「改名替換目標、備份、回滾」接成持久的結算協議，並加上 nfo_write worker 與恢復迴圈，讓 NFO 寫回可以端到端執行。對應需求 G39.8（原子寫入、寫前備份、失敗回滾）、G13.3（可取消、可恢復、可觀測）。

## 結算紀錄 `nfo_write_commit_settlements`

每個 token 只追加、不改不刪，主鍵 (token, phase)：

| phase | 意義 | 寫入時機 |
| ---: | --- | --- |
| 1 backed_up | 備份已輪替並落盤，**之後才可能 Rename** | 目標 Rename 前 |
| 2 replaced | 目標已是準備好的 output，目錄已落盤（終態） | Rename 並核對後 |
| 3 rolled_back | 目標保有原文：從未被這個 token 改名，或已用 rollback 物件還原（終態） | 回滾或放棄時 |

規則（BEFORE 觸發器 `guard_nfo_commit_settlement`）：

- 只有 ready 已存在才可寫：attempt 0 要有 legacy ready 且沒有 attempt ready；attempt n 要有該 attempt 的 ready。同一 token 所有 phase 的 attempt 必須相同。
- 只能往前：2 需要已有 1 且沒有 3；1 在終態後拒絕；3 在 2 之後拒絕。重放同一 phase 是 no-op，首次時間不變。
- 租約：與 plan／ready 相同，經 `nfo_commit_live_lease`（原租約或恢復租約）；deferred 觸發器在 commit 時再查一次。actor 必須仍是有效管理員。
- catalog：phase 1、2 走 `guard_nfo_commit_catalog`（含實體 claim 檢查）；phase 3 **不**檢查 catalog。理由：回滾只把準備好的原文放回去，catalog 已漂移（例如 item revision 變了）時更需要能回滾；若回滾也被 catalog 擋住，目標會停在 output 而永遠無法收尾。
- 取消：job 已停止且 `cancel_requested` 時，只能寫 phase 3。設計理由：取消必須成立，不能完成被取消的寫入；phase 1 會開放 Rename，phase 2 會確認替換，所以兩者都拒絕。若取消前 phase 2 已經 commit，該 token 已完成，取消不會把它倒回去。
- `jobs.files`／`jobs.skipped` 由結算列推導（已替換數／已回滾數），重放不會重算。

「沒有 phase 1 ⇒ 目標從未被這個 token 改名」是整個協議的不變式：Writer 一定先 commit phase 1，失敗就撤回備份輪替、不 Rename。

## 收尾 `nfo_write_commit_resolutions`

每個 job 一列，不可改刪。插入條件：

- 由原租約持有者（epoch 0，job running、owner 相符、租約未過期）或恢復租約持有者（epoch=恢復 epoch，job 已停止、恢復租約有效）寫入。
- job 內沒有任何 token 停在 phase 1（有 1 但沒有 2／3）。

收尾後：

- `nfo_commit_live_lease` 一律回 NULL：原租約與恢復租約都不能再寫任何 evidence 或結算。
- 觸發器刪除該 job 所有 token 的實體 claims（`guard_nfo_native_claim` 改為只允許刪除已收尾 job 的 claim），同一 NFO／媒體之後可以再寫。
- 不需要 actor 仍有效：收尾不授予任何檔案權限，避免 actor 停用後 job 永遠卡住。

有準備檔但沒有 ready、或有 ready 但沒有 phase 1 的 token 可以直接收尾：依不變式，目標未被改名，留下的準備檔屬於之後的清理協議。

## job 結束出口（`retain_nfo_write_commit_job`）

有 journal 的 job：

- running → failed／cancelled（清 owner、lease）：照舊永遠允許。停止後由恢復處理。
- → succeeded：只允許 running → succeeded，或 failed → succeeded（未取消），而且必須已有收尾，且**每個 entry** 都有 phase 2 的 token。
- 其他狀態轉換、換 owner／generation、重排、刪除：照舊拒絕。

Store 方法：

- `FinishNFOWriteJob(lease, state, code)`：只用原租約。succeeded 要求全部替換（即使取消在最後一筆替換 commit 之後才到，也回報成功，因為寫入已在取消生效前完成）。沒有 token 停在 phase 1 就在同一交易收尾，回傳 resolved=true；否則只停止，交給恢復。停成 cancelled 時同時設 `cancel_requested`，讓 SQL 保證恢復只回滾。
- `CompleteNFOWriteCommitRecovery(recovery lease)`：寫收尾；job 是 failed、未取消、且每個 entry 都已替換時改成 succeeded，否則保持停止狀態。同一持有者重放回傳目前狀態。
- 注意：failed → succeeded 會讓 job 指標同時計入一次 failed 與一次 succeeded（指標觸發器在每次狀態變化時計數）。

## Writer

`Writer.SettleCommitFiles(ctx, source, lease, record, repo)`：

1. 讀 job-owned intent、legacy plan／ready、結算紀錄（含選定 ready；這幾個讀取都不經 catalog 守衛，回滾因此不受 catalog 漂移影響）。
2. 終態直接回報（replaced → nil；rolled_back → `ErrRolledBack`），不碰檔案。
3. 觀察目標實體：
   - 仍是原文物件：以 `rebuildPrepared` 重建並比對，再做 Stage 相同的 `boundCommitCheck`（native scope、root、每個路徑元件、parent、目標 bytes）。
   - 已是 output 或 rollback 物件：必須已有 phase 1，source bytes 必須等於 replacement／original，native scope 以目前物件身分重核。
   - 其他物件：`ErrChanged`。
4. 呼叫 `settleNFOCommitFiles`，progress 在 BackedUp／Replaced 寫 phase 1／2；primitive 回 RolledBack 時寫 phase 3。
5. 租約屬於已取消 job 時改走 abort。

`Writer.AbortCommitFiles`：沒有 ready → 回 phase 0，不寫；有 ready 但沒有 phase 1 → 直接寫 phase 3、不碰檔案；有 phase 1 → 持鎖觀察目標：原文就寫 phase 3、output 就用 rollback 物件還原再寫 phase 3、已還原就補目錄落盤；外來物件拒絕（`ErrChanged`，需人工）。abort 不做任何前進 Rename，也不還原已輪替的備份（最新備份此時是未變動原文的 hardlink）。

`Writer.CommitNFOWriteEntry`：重新 `ReadSource`，未進入結算才跑 Stage，接著 Settle。無法靠重試修好的錯誤（目標或 scope 變了、文件不可用、attempt 用完、已回滾、catalog 衝突）包成 `domain.ErrNFOWriteRejected`。

## 目標替換的原子交換（S15-4）

一般 `rename(2)` 無條件取代「那一瞬間」目標名稱上的物件：最後一次核對（`verifyNFOCommitFiles`，要完整讀六個名稱）與 rename 之間，不遵守 native 鎖的外部程式（Sonarr／Radarr 以「暫存＋rename」更新、Kodi 原地改寫等）寫入的物件會被取代而遺失，結算仍回報 replaced。Linux 上結算因此以 `renameat2(RENAME_EXCHANGE)` 替換與回滾：

| 步驟 | 交換 | 交換後 | 換出物件的期望 | 之後 |
| --- | --- | --- | --- | --- |
| 前進替換（phase 1 之後） | `-output` ↔ 目標 | 目標＝輸出，`-output`＝原文物件 | 身分＝計畫的目標身分，位元組＝原文 | 移除 `-output`（原文物件仍由 `-original-pin` 與最新 `.jelee.bak` 連結）→ 目錄 sync → 核對 → phase 2 |
| 回滾（替換後失敗與 abort 共用） | `-rollback` ↔ 目標 | 目標＝回滾物件，`-rollback`＝輸出 | 身分＝輸出身分，位元組＝替換內容 | 移除 `-rollback`（輸出仍由 `-output-pin` 連結）→ 目錄 sync → 核對 → phase 3 |

- 交換時兩個物件都以唯讀 handle 持有（身分不會被重用），結果只看觀察到的名稱，不看回傳的錯誤：什麼都沒動（EINVAL、ENOSYS、EOPNOTSUPP、seccomp 的 EPERM 等）就退回一般 rename；換出的是已核對的物件且位元組不變才算完成；換出的是外來物件（任何型別，符號連結也是）或已被原地改寫的物件就立刻再交換一次換回。前進替換時條目以 `ErrChanged` 拒絕：外來物件回到目標，輸出回到 `-output`，備份輪替撤回；回滾交換時同樣換回、不取代外來物件，但回 `ErrRollback`（indeterminate），留給恢復與人工判斷。換回無法證明時回 `ErrRollback`（indeterminate），什麼都不刪，也不撤回備份輪替：目標可能已是輸出，保留備份時最新 `.jelee.bak` 仍連結原文物件。流程從不 unlink 目標上的物件；移除的只有自己的交換留下、而且該物件的 pin 仍在、位元組也等於預期的那個私有名稱，移除前核對 native 鎖。
- 移除殘留名稱後，各名稱的終態與一般 rename 完全相同，所以資料庫 phase、cleanup 與既有恢復路徑都不變，沒有新遷移；不變式延伸為「沒有 phase 1 ⇒ 這個 token 從未 rename 或交換目標」。
- 退回一般 rename（Windows、BSD、macOS，以及 NFS、CIFS/SMB、多數 FUSE 等不支援交換的檔案系統）時，前進替換在 rename 前一刻重核目標身分，回滾在 rename 前要求目標仍是輸出、位元組等於替換內容；窗口縮到幾個系統呼叫，但不能消除。

當機恢復（持鎖、由檔案系統推導，資料庫 phase 不變）新增的狀態：

| 狀態 | 目標 | `-output` | `-rollback` | 怎麼來的 | settle | abort |
| --- | --- | --- | --- | --- | --- | --- |
| S1 | 輸出 | 原文物件 | 回滾物件 | 前進交換後、移除殘留前當機 | 移除 `-output` → 核對 → phase 2 | 移除殘留 → 回滾交換 → phase 3 |
| S2 | 輸出 | 原文物件，但已被原地改寫 | 回滾物件 | 換出交換前被改寫的原文後、換回前當機（或改寫在交換後經仍開著的 handle 寫入） | indeterminate＋`ErrChanged`，改寫後的物件原樣留在 `-output`（與 `-original-pin`、最新 `.jelee.bak` 是同一物件） | 同左，人工 |
| S3 | 輸出 | 外來物件 | 回滾物件 | 換出外來物件後、換回前當機 | indeterminate＋`ErrChanged`，外來物件原樣留在 `-output` | 同左，人工 |
| S4 | 回滾物件 | 無 | 輸出 | 回滾交換後、移除殘留前當機 | 移除 `-rollback` → `ErrRolledBack` | 同左 → phase 3 |
| S5 | 回滾物件 | 無 | 輸出，但已被原地改寫 | 回滾交換換出被改寫的輸出後、換回前當機 | indeterminate＋`ErrChanged`，改寫後的物件原樣留在 `-rollback`（與 `-output-pin` 是同一物件） | 同左，人工 |
| S6 | 回滾物件 | 無 | 外來物件 | 回滾交換換出外來物件後、換回前當機 | indeterminate＋`ErrChanged`，外來物件原樣留在 `-rollback` | 同左，人工 |

S2／S3／S5／S6 是「外部競態＋恰好在換回前當機」的雙重故障：恢復時無法證明私有名稱上的物件就是目標該有的那一份，協議不把它放回目標，只保留它，操作者到 token 的 `-output`／`-rollback` 名稱找回。殘留名稱只在原生身分與位元組都等於預期（`-output` 為原文、`-rollback` 為替換內容）而且它的 pin 仍在時才移除；被原地改寫（S2／S5）、不是預期物件（S3／S6）或 pin 不在時一律保留，之後的核對以 `ErrChanged` 拒絕。交換、移除與目錄 sync 之間任何一點當機都落在上表或既有狀態之一，所以交換與移除之間不需要額外的目錄 sync。降回 S15-4 之前的版本時，改寫的狀態中只有 S1／S4 會讓舊版回 `ErrChanged` 需人工；建立目標另有一個舊版不認得的狀態：回滾以 `RENAME_NOREPLACE` 把目標移到 `-rollback` 之後、unlink 之前當機（目標不存在、phase 1 已提交）。舊版 settle 要求 `-rollback` 不存在而回 `ErrChanged`，條目因此被拒、abort，而不是重新建立；舊版 abort 寫 phase 3 但留下 `-rollback`，cleanup 不認領 create 計畫的回滾名稱，只保留並計數，見[缺失檔案的建立](nfo-create-target.md#降級)。不要在 NFO 寫回任務進行中（包括已停止、還在等恢復收尾的任務）降版。

已知殘留：交換後、換回前若外部又原地改寫了剛放上目標的輸出，換回會把那份改寫帶到私有名稱（之後 cleanup 依身分刪除）；換出物件不符而換回時，讀者可能短暫看到新內容又看到舊內容。兩者都只在外部程式同時寫入時發生。

## Worker（`app.NFOWriteWorker`）

- `Run(lease)`：依序處理 entry。每筆 `BeginNFOWriteCommit` → `CommitNFOWriteEntry`。被拒的 entry 立刻 abort 收尾後繼續下一筆（一個檔案被使用者改過，不該擋住整批），結束時回 `ErrNFOWritePartial`，job 以 `nfo_write_failed` 失敗。其他錯誤（資料庫、租約、未知提交結果、回滾失敗）立即停止，由恢復接手。
- `Recover(jobID)`：取得恢復租約，每三分之一 TTL 續約，續約失敗就中止。只處理既有 token：
  - 已取消（state 或 flag）：每個未終結 token 只 abort。
  - 否則：`CommitNFOWriteEntry` 續作（含未完成的 Stage）；資料庫、租約、context 錯誤保留給下一輪；其他錯誤改 abort 收尾。
  - 最後 `CompleteNFOWriteCommitRecovery`。
- `RecoverPending(limit)`：列出已停止、有 journal、未收尾、且沒有有效恢復租約的 job，逐一 Recover。

## 執行期接線與設定

- `jobs.Runner` 的 `NFOWriteOptions`：claim 時多帶 `ScanCapabilities.NFOWrite`；`execute` 分派 nfo_write 到 `Run`；`finishJob` 走 `FinishNFOWriteJob`；另起一個服務生命週期的恢復迴圈（預設每 5 秒、每輪 4 個 job），不受工作時段限制，因為它負責安全收尾。
- 心跳與取消沿用 runner 的 monitor：取消時工作 context 被取消，job 停成 cancelled，必要的回滾由恢復迴圈完成。
- 服務關閉或時段結束時，nfo_write 不走通用的 `ReleaseJob`／`PauseJob`（兩者仍回 `ErrInvalid`），改由 `StopNFOWriteJob` 結束這次領取：沒有 journal（尚未碰檔案）時照 `PauseJob`（關窗使這次執行停下，退還本次 attempt）或 `ReleaseJob`（服務關閉，attempt 照計，用完則 `job_attempts_exhausted`）的規則放回佇列；有 journal 時不能重排，立即停成 failed（`job_timeout`），已要求取消則 cancelled，每個 entry 都已替換且沒有停在 phase 1 的 token 時直接 succeeded；沒有 token 停在 phase 1 就在同一交易收尾，否則交給恢復。已完成（`Run` 回 nil）或每筆都已終結（`ErrNFOWritePartial`）的執行照一般結束處理；關窗時遇到真正的錯誤仍記失敗。停止無法寫入時留給租約到期：恢復迴圈每輪先執行 `StopExpiredNFOWriteJobs`（與 claim sweep 相同規則，只處理 nfo_write），不受工作時段限制，所以關窗期間也會停止並恢復。`job.finished` 稽核帶 `reason`：`paused`、`released` 或 `lease_expired`。
- 設定：`enableNFOWrite`／`JELEE_ENABLE_NFO_WRITE`，預設 false，需要 `enableJobs`，連線數至少 workers+3。
- 送件：`Store.SubmitNFOWriteJob`（同一 actor 的未過期 preparations，1–100 筆，冪等 key）。尚未接 HTTP／CLI。

## 降級

059 down 在有任何結算、收尾或 journal 時拒絕，停在 58 dirty（與 057 同範圍）。空資料時刪除兩表與新函式，並以原文還原 049 的 `retain_nfo_write_commit_job`、054 的 `guard_nfo_native_claim`、057 的 `nfo_commit_live_lease`。

## 驗證（Linux 真 PG、race）

- 結算儲存：只能前進／首次不可變／不可改刪、租約過期／取消／actor 停用／非管理員／外來 owner／catalog 漂移（回滾仍可）／直接 SQL、已取消恢復只回滾、job 結束出口與收尾、恢復完成三種結果、migration 空資料往返與有資料拒絕。
- Writer（nfo 套件假 repository＋真檔案）：成功替換與備份輪替、Rename 後目錄落盤失敗自動回滾、三種中斷點續作、恢復租約續作、取消只回滾、外來目標拒絕與 abort。
- 真 PG＋子程序 `os.Exit`：在 phase 1 commit 後、Rename 後 phase 2 commit 前、phase 2 commit 後退出；以新 Store 走恢復租約（三種）或同一租約（兩種）續作，target 為 replacement、最新備份為原文、job succeeded、已收尾且 claims 釋放。
- worker：runner 端到端兩筆、單筆被拒其餘照寫、取消在 Rename 後生效時回滾、worker 當機後新 runner 的 claim sweep＋恢復迴圈接手。
- 中斷（第 15 階段 S15-3）：第 1 筆替換後關窗 → 不到一個租約就 failed（`job_timeout`）且已收尾，第 2 筆維持原文；尚無 journal 時關窗 → queued、attempt 退還，開窗後 succeeded；`Runner.Stop` → Stop 返回時已 failed（`job_timeout`）並收尾；worker 當機後租約過期且時段關閉 → 恢復迴圈的過期回收＋恢復 → succeeded；`StopNFOWriteJob` 的各種結果（暫停退還、釋放照計、用完、取消、pending token 交給恢復、全部替換即成功、舊租約重放拒絕）；`StopExpiredNFOWriteJobs` 只停止租約過期的 nfo_write。

- 原子交換（S15-4，nfo 套件，linux）：`TestSettleNFOCommitFilesExchangeNeverDisplacesForeignTarget`（正常交換、四種不支援交換的錯誤退回一般 rename、退回後 rename 失敗、交換前一刻外來檔案／原地改寫／符號連結被換回、換回失敗（備份輪替保留）、以交換回滾、回滾退回一般 rename、退回時拒絕覆蓋被改寫的輸出、回滾交換換回外來或被改寫的目標、交換已生效卻回報錯誤時仍依觀察到的名稱判定：前進照常完成、換回照常拒絕、回滾照常還原）、`TestSettleNFOCommitFilesResumesInterruptedExchange`（S1、S4 的續作與 abort；pin 不在、S2／S5 被原地改寫的殘留與 S3／S6 外來物件，settle 與 abort 都保留在私有名稱）、`TestSettleNFOCommitFilesAbruptExchange`（真子程序在交換一返回就 `os.Exit`，新程序續作並正規化），以及原語本身的 `TestNativeNFOExchangeSwapsOnlyPlainEntries`（只交換同目錄的單一元件名稱，其他情況什麼都不動）。修正前以掛在 rename 的競態測試重現：外來寫入者的物件被取代而遺失，結算仍回報 replaced。
- 各道防線單獨成立（S15-4 審查後補）：測試掛勾 `beforeReplace` 在最後一次核對之後、前進替換交換或 rename 之前執行。`TestSettleNFOCommitFilesFallbackRechecksTheTargetBeforeTheRename`（Windows 也跑）在沒有交換時於掛勾換掉目標，rename 前一刻的重核拒絕（`ErrChanged`、phase 0、沒有 rename、備份輪替撤回）；`TestSettleNFOCommitFilesExchangeGuardsHoldAlone` 涵蓋同一情況在 Linux 由持有目標身分拒絕、根本不交換，交換未生效（EINVAL）而目標已被換掉時前進與回滾都不交給一般 rename，以及大小與修改時間都不變的原地改寫只能由位元組比對發現、前進與回滾都換回；`TestExchangeNFOSettleTargetRefusesATargetChangedBeforeAFailedExchange` 在函式層固定「交換未生效但目標已變」回 refused 而不是 unavailable。以變異驗證：單獨拿掉交換內的拒絕、單獨拿掉 rename 前的重核、`holdNFOObject` 不核身分、`holds` 不比位元組，各自都有測試失敗；兩道防線一起拿掉時外來檔案被取代而結算回報 replaced，同樣失敗。

回歸：`^(TestNFOCommit.*|TestNFOWrite.*|TestStage.*|TestJob.*|TestJobs.*|.*Migrat.*|TestSettle.*|TestCommitNFOWrite.*)$` 於 postgres／nfo／app 套件，`-p 1 -parallel 2`，排除寫入 GB 級資料的配額測試（`TestNFOCommitAttemptGlobalQuotaSnapshots`、`TestNFOCommitAttemptMigrationRefusesHistoricalExcess`、`TestNFOWriteNativeReceipt*ExactBytes*`、`TestNFOQuota*`）：828 PASS；唯一失敗 `TestNFOWriteNativeReceiptPlanSQLBinding/deferred/*` 在基底 eaa0b32473 同樣失敗（catalog v53 觸發器先拒絕），與本批無關。

## 還沒做

- ~~清理協議~~：已由 schema86 完成，見 [清理與容量回收](nfo-commit-cleanup.md)。收尾後的 token 由清理程序刪除自己保留的物件並釋放 reservation。
- 外來目標：Linux 上以 `RENAME_EXCHANGE` 替換與回滾，交換那一瞬間目標若是外來物件或已被原地改寫，會被換回目標、條目被拒（見上）；phase 1 之後目標被換成不明物件的取消回收仍只能人工處理，只有「外部競態＋恰好在換回前當機」的雙重故障會把外來物件留在 token 的 `-output`／`-rollback` 名稱。Windows、BSD、macOS 與不支援交換的檔案系統（NFS、CIFS/SMB、多數 FUSE 等）退回一般 rename，rename 前一刻重核目標身分，仍有極短的窗口。actor 停用後恢復租約取不到（057 已知缺口）。
- 恢復只續作既有 token；當機前未開始的 entry 不會被執行，job 最終保持 failed，需要重新送件。關窗或服務關閉而停止的 job 也一樣。
- Windows 目錄落盤仍是 stub；Windows 真 PG、完整分片回歸與大批量長測尚未跑。
- G39.14 三種批次操作見 [requirements-traceability](requirements-traceability.md) G39.14 列與 handoff。
