# NFO 跨程序檔案鎖基礎

`lockNFOFile`在已持有的父目錄`os.Root`中取得固定旁檔的獨占鎖。支援的POSIX平台使用`flock(LOCK_EX|LOCK_NB)`；Windows使用`LockFileEx`的立即嘗試獨占模式。等待每25毫秒重新嘗試，context取消或逾時即停止，無額外goroutine。錯誤只傳固定原因碼或context錯誤，不包含路徑。其他平台拒絕取得鎖。

旁檔名為`.jelee-nfo-<檔名SHA-256>.lock`，Windows先對檔名轉小寫。檔案保持零長度，POSIX建立權限0600。取得前與取得後檢查普通零長度檔案、旁檔目前身分與開啟的檔案相同；Windows拒絕reparse point。鎖旁檔不能在釋放時刪除：刪除再建立會讓既有等待者與新寫入者鎖住不同inode。NFO本身的原子替換不會更換鎖旁檔。

POSIX不經`os.Root.OpenFile`開啟旁檔：該方法對根內符號連結一律跟隨（傳入`O_NOFOLLOW`無效），配合`O_CREATE`還會建立連結指向的檔案。改由已持有目錄重新開啟的handle以`openat(O_RDWR|O_CREAT|O_NOFOLLOW|O_NONBLOCK|O_NOCTTY|O_CLOEXEC)`開啟；旁檔名是符號連結時直接失敗（Linux為`ELOOP`、FreeBSD為`EMLINK`），不開啟也不建立任何物件。Windows先`Lstat`：不存在才以`O_EXCL`建立（不經連結；並行建立而撞名時改開既有旁檔），存在則必須是普通、零長度、非reparse point才不帶`O_CREATE`以`O_RDWR`開啟。其他平台在任何檔案效果之前就拒絕。取得前後的身分核對不變。

Windows測試及vet通過，[Linux race](evidence/nfo-file-lock-race-linux.txt)通過。測試包括同程序互斥與取消恢復、獨立目標、重複Close、100個並行磁碟計數臨界區、子程序等待逾時與釋放後成功、非法輸入、非空旁檔與目錄拒絕；Windows另核檔名大小寫別名，POSIX另核符號連結拒絕且目標不變。100次臨界區測試不是完整NFO並發寫入驗收。

S15-4另核根內的相對符號連結（S15-4之前的測試只用絕對路徑連結，`os.Root`把它當作逃逸直接拒絕，從未測到根內跟隨）：旁檔名分別是指向不存在的`movie.nfo`、子目錄內不存在的檔案、既有零長度檔案、FIFO與子目錄的連結，鎖一律以`ErrFileLock`失敗，不存在的名稱仍不存在，目錄項目數與連結本身不變（`TestNFOFileLockRefusesInRootSymlinkSidecar`）；Linux以inotify確認連結目標從未被開啟（`TestNFOFileLockDoesNotOpenSymlinkTarget`），並確認缺失NFO的create在預置懸空連結時被拒且沒有建立目標、移除連結後同一create成功（`TestNFOCreateFilesPlantedLockSymlinkCreatesNothing`）。修正前兩個不存在的名稱會被建立成0600空檔、既有目標會被以讀寫模式開啟。Windows的連結拒絕與並行建立只經`GOOS=windows go vet`與閱讀Go標準庫原始碼，尚待實機驗證。

G39.9仍部分完成。這個鎖已接入私有[目錄內替換基礎](nfo-replace-document.md)，其實際XML修改已有100次同程序及跨程序讀改寫驗證；正式read-write jobs仍缺。進程內singleflight必須以完整寫入意圖去重，不能合併不同內容的寫入。正式writer仍須安全來源與父目錄/項目身分複核、恢復稽核與完整寫回授權；實際上游客戶端互操作尚未驗證。旁檔不保護不遵守同一鎖協議的外部編輯器，也不構成檔案系統快照。
