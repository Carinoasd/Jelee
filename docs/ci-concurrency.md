# CI 執行並行控制

連續階段推送時，舊提交的CI仍佔用runner，最新提交處於queued。六份CI父工作流程已新增根層級並行控制，按workflow、event與ref分組；新觸發可取消同組尚未完成的執行，減少被取代的工作占用。各工作流程、事件與分支互相隔離，push與PR驗收均保留。

```yaml
concurrency:
  group: ${{ github.workflow }}-${{ github.event_name }}-${{ github.ref }}
  cancel-in-progress: true
```

GitHub支援根層級concurrency與cancel-in-progress，且建議讓不同workflow使用不同群組；這份設定沿用該機制。[官方文件](https://docs.github.com/en/actions/how-tos/write-workflows/choose-when-workflows-run/control-workflow-concurrency)

修改範圍為Go foundation、三平台C#測試、格式、ABI、CodeQL及OpenAPI PR檢查。六份YAML解析通過，移除新增concurrency欄位後與基底所有欄位逐項相同；觸發條件、權限、jobs、steps、矩陣、門禁與制品保留均未改。可重用或發布工作流程未套用此設定。

## 已執行的清理

以同分支遠端head作保護，盤點19個舊head活動run；逐筆再次核對head、branch、event與status後送出一般取消。17個已確認cancelled，兩個在核對時已自行終止（success／failure各一）。未取消當時最新head、其他分支、人工／排程事件或已完成執行。取消後的記錄是cancelled，不計為成功。

04a80ad9f9舊head的兩平台Go及真PostgreSQL已通過，整份workflow的failure來自完整品牌門禁。新head仍必須核對自己的CI；這項排程改善沒有清除14,735項品牌殘留或實際ABI差異，也不代表全案通過。

[來源與執行證據](evidence/ci-concurrency.json)。

2026-10-04 起 `jelee.yml` 新增 `bench-regression` job（同機比較基準提交與目前提交的熱路徑基準，見[質量門禁](quality-gates.md)）。它屬於同一份 workflow，沿用上述根層級 concurrency 群組：同一分支的新推送會一併取消舊推送尚在執行的基準比較，被取消的執行不計為通過。

## 工具快取鍵版本（2026-11-28）

`.tools` 的 Actions 快取鍵改為 `jelee-tools-v2-<OS>-<架構>-go1.27.1-<manifest 與 go.sum 雜湊>`。原因：PR #112 在 2026-11-28 重跑時命中一份同鍵的舊快取，`make bootstrap-runtime` 在 0.25 秒內被拒（尚未發出任何下載）；同一份 manifest 在本機與全新快取的 CI（PR #131）都完整引導通過，起初判斷是快取內容的問題而換鍵；換鍵後 CI 印出的原因碼是 `HTTPError`，真正原因是某個只有單一來源的釘選檔間歇性回 HTTP 錯誤。`scripts/runtime-tools.py` 因此改為：每次失敗印出檔名、主機、錯誤類別與 HTTP 狀態（不含路徑）；整輪來源都是暫時性失敗（408、425、429、5xx、連線重置與逾時）時，在 5、20 秒後整輪重試，雜湊與大小檢查照舊。換鍵仍保留，讓 `.tools` 快取從乾淨狀態重建。日後若再遇到「同一份程式碼，只有命中快取時失敗」，把 `v2` 遞增即可；其他工作流程（CodeQL、release，之後的 memory 與 dependency-audit）用同一個前綴。

2026-11-29 第 15 階段 S15-5（E22）把工具鏈升到 go1.27.4，五個工作流程的鍵改為 `jelee-tools-v2-<OS>-<架構>-go1.27.4-<manifest 與 go.sum 雜湊>`。字樣只為了可讀：鍵本身已含 manifest 雜湊，清單一改就換鍵，所以 `v2` 不必遞增。日後升級 Go 時同步改字樣，`make toolchain-test` 的 `PinnedGoVersionTest` 會檢查它與 `tools/manifest.json` 一致。
