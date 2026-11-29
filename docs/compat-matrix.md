# 客戶端探測與已移除能力

本表描述目前 Go 入口的實際合同。尚未驗收完整第三方客戶端握手與 UI 行為，不能將本表當成全部舊協定相容。

| 探測表面 | Go 回應 | 行為 |
| --- | --- | --- |
| `/LiveTv` 及其子路徑 | HTTP 501，`feature_removed` | 直播、EPG、調諧器、錄製、計時器均不啟用 |
| `/Channels` 及其子路徑 | HTTP 501，`feature_removed` | 頻道功能不啟用 |
| `/Dlna` 及其子路徑 | HTTP 501，`feature_removed` | 不提供 DLNA HTTP 功能 |
| `/api/v1/system` | HTTP 200 | dlna、discovery、liveTv、epg、tuners、recordings、channels 全為 false |
| 伺服器 UDP 7359 探索 | 舊 C# 探索 host 已刪除 | 客戶端輸入服務網址連線；LAN 封包驗收仍待完成 |
| `/compat/LiveTv`、`/compat/Channels`、`/compat/Dlna` 及子路徑 | HTTP 501，`feature_removed` | 相容前綴下同樣拒絕；前綴與根段都大小寫不敏感；相容層關閉時亦同 |

三類 HTTP 根路徑大小寫不敏感；只比對完整第一段，不影響相似名稱或其他根路徑。所有方法及子路徑都拒絕啟用。既有 Host 驗證仍先回400，轉換／HLS／DASH路徑仍先回409，debug路徑仍回404。

這些是公開的能力拒絕探測，不查驗帳號、不查資料庫、不開啟媒體、不建立工作。錯誤 envelope 包含 code/message/details/traceId，依 Accept-Language 提供四語、預設簡中／未知英文。HEAD 回應仍為501；HTTP傳輸層依HEAD規則不傳送正文。持久化使用者語系優先仍由已驗證的正式驗證流程處理，此公開探測不查詢使用者設定。

OpenAPI 的 `x-jelee-removed-features` 擴充欄位列出三個根路徑、狀態與錯誤碼；其值另有HTTP一致性回歸。17條路徑×6方法×4語系×2開關狀態，共816請求通過，沒有後端／媒體呼叫。另驗證Host／轉碼／debug優先、相似與不同根路徑404、HEAD與OpenAPI；證據見[探測驗證](evidence/removed-feature-http.json)。

G05仍部分完成：舊C#的直播與Channel控制器已刪除並提供[明確拒絕入口](legacy-removed-features.md)；其餘調諧器、EPG、錄製、Channel服務與排程仍待移除，相關資料、設定、翻譯鍵與圖示也未全部清理。沒有將舊C#內部全部功能與排程宣稱為已關閉。防火牆與探索裁剪詳[部署](deployment.md)、[探索裁剪](server-discovery-removal.md)。

另外以真正loopback TCP/HTTP驗證HEAD：501、正文長度0、未知語系回en-US，沒有後端／媒體呼叫；Windows與Linux race回歸通過。

## 舊 C# HTTP 入口

直播／頻道控制器與專用 DTO 已刪除，三類根路徑回501／feature_removed，四語／HEAD／設定不變／OpenAPI已驗證。直播設定仍先驗證授權，受限IP先回既有503；[完整合同與證據](legacy-removed-features.md)。內部服務與排程仍待移除。

## 第三方客戶端相容層（`/compat`，G24.1～G24.4、G10.4）

目前有骨架、系統模組、使用者／登入模組、媒體庫瀏覽模組（只讀）、播放模組（播放資訊含 DeviceProfile 完整評估、原檔直投串流、外掛字幕與 Jelee 擴充路由上的外掛音軌原樣直投、擷取的內嵌字幕與字型、OCR 衍生字幕；不提供 Remux，見 [ADR 0013](adr/0013-no-remux-no-keyframe-table.md)）、播放狀態模組（含收藏）、圖片模組（條目海報／背景圖與列表圖片 tag）、劇集模組（季、集、接著看）與最新加入，以及合集／播放清單模組；下表以外的路由一律回 404。尚未做真實客戶端驗收（G24.5），不能宣稱任何客戶端已可使用。

### 掛載與開關

- 設定 `JELEE_COMPAT_ENABLED=true`（設定檔 `enableCompat`）才掛載，**預設關閉**。關閉時 `/compat` 底下一律回自有 API 的 404 `not_found`，不會落到前端頁面；三類已移除功能仍回 501。
- 客戶端的伺服器網址填 `https://host/compat`。
- 伺服器 ID：`JELEE_COMPAT_SERVER_ID`（`compatServerId`，32 位小寫 hex、不可全 0）。未設定時由 `allowedHosts` 經 SHA-256 單向推導，主機清單變動 ID 就會變，客戶端會把它當成另一台伺服器；正式部署建議固定設定。
- 短效直投票據：`JELEE_COMPAT_DELIVERY_TICKETS`（設定檔 `compatDeliveryTickets`），**預設開啟**，規則見下方「驗證」與 [ADR 0015](adr/0015-compat-delivery-tickets.md)。設為 `false` 時不簽發也不接受票據，回應與行為和引入票據之前逐位元組相同；非布林值是啟動錯誤（見[部署](deployment.md)）。

### 請求處理順序

1. 伺服器既有邊界（不因相容層改變）：Host 驗證 400 → 路徑型轉換／HLS／DASH 409 `transcode_disabled` → debug 404 → 已移除功能 501 `feature_removed`。這幾項沿用自有 API 的錯誤 envelope。
2. 相容層邊界：帶 `Origin` 標頭（任何值，包括空字串與 `null`）一律 403、空主體，且從不送出任何 `Access-Control-*` 標頭，所以 CORS 預檢也被拒絕。任何瀏覽器頁面（含同源）都無法經相容層取得原生能力。
3. 轉碼守衛：`GuardProduction` 檢查**所有**相容路由的路徑、query 與 JSON／表單主體；轉換參數回 409 `transcode_disabled`（自有 envelope，全域統一，G10.3）。例外有二：`/Items/{itemId}/PlaybackInfo` 改用 `GuardPlaybackInfo`，只把上游 PlaybackInfo 文件化的能力聲明成員（見下方「播放模組」）當資料讀，其餘所有參數（query、表單、JSON 任何層級）照 `GuardProduction` 的規則檢查；`POST /Sessions/Playing`、`/Sessions/Playing/Progress`、`/Sessions/Playing/Stopped` 三個播放回報改用 `GuardPlaybackReport`：JSON 主體是客戶端的播放狀態描述（位置、暫停、它顯示的條目、佇列、它以為的播放方式），不決定伺服器送出什麼，所以只檢查語法、深度與大小；路徑、query 與表單主體仍照 `GuardProduction`（見下方「播放狀態模組」）；`GET`／`HEAD /Items/{itemId}/Images/{imageType}[/{imageIndex}]` 改用 `GuardImage`：只把上游圖片 API 文件化的成員（`MaxWidth`、`MaxHeight`、`Width`、`Height`、`FillWidth`、`FillHeight`、`Quality`、`Format`、`Tag`、`ImageIndex`、`PercentPlayed`、`UnplayedCount`、`Blur`、`BackgroundColor`、`ForegroundLayer`）當圖片參數，其餘一切（`VideoCodec`、`MaxStreamingBitrate`、`Static=false`、`SegmentContainer`…）與路徑仍照 `GuardProduction` 回 409（見下方「圖片模組」）。`GuardProduction` 本身沒有任何放寬：串流路由、PlaybackInfo、單一條目路由與圖片路徑上的非 GET／HEAD 請求帶 `Width`／`MaxWidth` 仍是 409。
4. 路由比對：前綴與路徑的字面段都大小寫不敏感，忽略一個結尾斜線；字面段優先於參數段；空段、`%2F` 編碼斜線、多一段或少一段都回 404。

### 驗證

- 用 `ParseClientAuth` 從參數化 Authorization 標頭、兩個舊 token 標頭、`ApiKey`／`api_key` query 取得 token，再交給伺服器既有的工作階段查詢（同一個 `Authenticate`，到期、撤銷、停用與刪除規則相同，沒有另一套）。
- **只接受 native 工作階段**。web 工作階段、未知或格式錯誤的 token、`Bearer` 標頭、session cookie 一律 401、空主體。選 401 而不是 403 的理由：上游對無法使用的憑證一律回驗證挑戰（401），而且 web token 與未知 token 回應完全相同，相容層不會替攻擊者確認某個 token 是有效的 web 工作階段。cookie 完全不讀取。
- **短效直投票據**（[ADR 0015](adr/0015-compat-delivery-tickets.md)）：以真實憑證（標頭或 `ApiKey`／`api_key`）認證的 `PlaybackInfo`、`Items/{itemId}` 與 `AdditionalParts`，每個 `MediaSource` 帶 `ETag`，值是呼叫者 native 工作階段簽發的來源票據（`jt1.` 開頭、75 字元）；同一來源的外掛字幕、擷取的內嵌字幕、OCR 字幕、外掛音軌與字型附件 `DeliveryUrl` 末尾帶 `?tag=<同一票據>`；所有列表的 `ImageTags`／`BackdropImageTags` 是 `<64 位 hex>.<圖片票據>`（圖片票據 54 字元）。串流、字幕、音軌、附件與條目圖片路由收到**完全沒有憑證**的請求時讀唯一的 `tag`（Jellyfin Android TV 把 `ETag` 原樣放進串流網址的 `tag`；圖片取第一個點號之後）：先離線檢查格式、到期與路由綁定（條目；來源路由的路徑 `{mediaSourceId}` 或串流的 `MediaSourceId`），再以票據的工作階段 ID 重新查詢（與權杖查詢共用同一條件：撤銷、到期、停用、刪除、web 工作階段、分享訪客一律 401），以該工作階段的權杖摘要驗證簽章，之後才記錄最後使用、套用客戶端管控（登記的標籤與同一個 `api_key_fingerprint`）與統一權限過濾；以來源票據認證時只能取票據的來源，省略 `MediaSourceId` 時的預設版本也必須是它。帶任何憑證時一律以憑證為準（憑證無效不退回票據）。其他路由（含 `/Audio/{itemId}/stream`、PlaybackInfo、`Items`、`Users`、`Sessions`）不接受票據，一律 401，票據也不能換取新票據。有效期：串流與附屬檔 12～24 小時、圖片 24～48 小時（依週期對齊，同一週期內相同），皆不超過工作階段本身；已開始的回應不因到期中斷，撤銷仍在數秒內切斷。所有票據失敗都是空主體 401；查詢失敗與客戶端管控同權杖查詢（503、403、429＋`Retry-After`）。
- 資料庫不可用回 503，其他內部錯誤回 500，主體只有 `Error processing request.`。

### 錯誤格式

比照上游正式環境：401／403／404／405／413／415／503 為空主體；400 與 500 為 `text/plain`、固定文字 `Error processing request.`。不回傳例外訊息、路徑、SQL 或位址。轉換請求（409）與已移除功能（501）沿用自有 envelope，因為 G10.3 要求全域統一的錯誤碼。

### 已支援路由

| 路由 | 驗證 | 回應 |
| --- | --- | --- |
| `GET /compat/System/Info/Public` | 免驗證，不查資料庫 | `ServerName`=`Jelee`、`Version`=`10.11.0`、`ProductName`=`Jellyfin Server`（上游協定常數，不是品牌：Kotlin SDK 加入伺服器時要求這個值，見 [ADR 0014](adr/0014-compat-wire-identity-and-sdk-contract.md)；客戶端顯示的是 `ServerName`）、`OperatingSystem`=`""`、`Id`、`StartupWizardCompleted`=`true` |
| `GET /compat/System/Info` | native 工作階段 | 上列欄位＋`HasPendingRestart`、`IsShuttingDown`、`SupportsLibraryMonitor`、`CanSelfRestart`、`CanLaunchWebBrowser`、`HasUpdateAvailable` 全為 false，`WebSocketPortNumber`=0，`CompletedInstallations`／`CastReceiverApplications` 為空陣列，`EncoderLocation`=`NotFound`，`JeleeCapabilities` 的 Transcoding／Remux／Hls／Dash／LiveTv／Channels／Dlna／Downloads 全為 false |
| `GET`、`POST /compat/System/Ping` | 免驗證 | JSON 字串 `"Jellyfin Server"`（與 `ProductName` 相同） |
| `POST /compat/Users/AuthenticateByName` | 免驗證（帳號服務開啟時才掛載） | 見下方「使用者／登入模組」；成功回 `AuthenticationResult` |
| `GET /compat/Users/Public` | 免驗證，不查資料庫 | 固定空陣列 `[]` |
| `GET /compat/Users/Me` | native 工作階段 | 目前使用者的 `UserDto` |
| `GET /compat/Users/{id}` | native 工作階段；自己或管理員 | `UserDto`；`{id}` 接受 32 位 hex 或帶連字號 UUID（大小寫皆可） |
| `POST /compat/Sessions/Logout` | native 工作階段 | 撤銷目前這一個工作階段，204 空主體 |
| `GET /compat/UserViews`、`GET /compat/Users/{userId}/Views` | native 工作階段（目錄開啟時才掛載） | 可見媒體庫的 `QueryResult`（`CollectionFolder`） |
| `GET /compat/Items`、`GET /compat/Users/{userId}/Items` | 同上 | 篩選／排序／分頁後的 `QueryResult<BaseItemDto>` |
| `GET /compat/Items/{itemId}`、`GET /compat/Users/{userId}/Items/{itemId}` | 同上 | 單一條目或媒體庫的 `BaseItemDto`；可播放條目附直投 `MediaSources` |
| `GET /compat/Shows/{seriesId}/Seasons` | 同上；`userId` 自己或管理員 | 影集的季，依季號排序（特別篇 0 在前、無季號在後），`QueryResult<BaseItemDto>`；見「劇集模組與最新加入」 |
| `GET /compat/Shows/{seriesId}/Episodes` | 同上 | 整部影集或一季的單集，依季號、集號排序；`season`、`seasonId`、`startItemId`、`adjacentTo`、分頁 |
| `GET /compat/Shows/NextUp` | 同上 | 每部影集的下一集（最近觀看的影集在前） |
| `GET /compat/Items/Latest`、`GET /compat/Users/{userId}/Items/Latest` | 同上 | 最新加入的 `BaseItemDto` **陣列**（不是 QueryResult），同一影集的單集合併成影集 |
| `GET`、`POST /compat/Items/{itemId}/PlaybackInfo` | 同上 | `PlaybackInfoResponse`：只列客戶端可直投的來源（開啟直投票據時每個來源帶 `ETag`）；沒有則 `ErrorCode`=`NoCompatibleStream` |
| `GET /compat/Videos/{itemId}/AdditionalParts` | native 工作階段 | `QueryResult<BaseItemDto>`：預設版本的第 2..n 片（G21.1），每片一個條目、唯一的 `MediaSource` 就是該片；單檔條目為空列表 |
| `GET`、`HEAD /compat/Videos/{itemId}/stream`、`…/stream.{container}` | native 工作階段，或不帶憑證時同一工作階段的短效來源票據（`tag`，見「驗證」；直投開啟時才掛載） | 原檔位元組（交給伺服器的直投模組，Range／HEAD／限流／撤銷斷流同自有 API） |
| `GET`、`HEAD /compat/Videos/{itemId}/{mediaSourceId}/Subtitles/{index}/Stream.{format}`、`…/{index}/{startPositionTicks}/Stream.{format}` | 同上 | 外掛字幕原檔位元組（`format` 必須是原檔格式）；擷取開啟且可用時，Matroska 內嵌文字字幕為擷取快取的原樣副本（E4） |
| `GET /compat/Items/{itemId}`、`POST /compat/Items/{itemId}/PlaybackInfo` 的章節與 HDR 欄位 | native 工作階段（不接受票據） | `Items/{id}` 的 `Chapters` 與每個 `MediaSources[].Chapters`：`StartPositionTicks`、`Name`（無標題為 `Chapter N`）、`ImageDateModified`（SDK 必填，固定 `0001-01-01T00:00:00.0000000Z`），不送 `ImageTag`；`MediaStreams` 的視訊軌帶 `VideoRange`（`HDR`）、`VideoRangeType`（`DOVI`／`HDR10Plus`／`HLG`／`HDR10`，取最強者）、`DvProfile`、`DvLevel`，音軌帶 `AudioSpatialFormat`（`DolbyAtmos`／`DTSX`）；SDR 與未知不送這些欄（G09.1、G19.1，見 [媒體中繼資料](media-metadata.md#章節與-mediainfo-編碼細節g091g191)） |
| `GET`、`HEAD /compat/Videos/{itemId}/{mediaSourceId}/Audio/{index}/Stream.{format}` | 同串流（native 工作階段或來源票據） | 外掛音軌原檔位元組（Jelee 擴充路由，上游沒有；`format` 必須是原檔副檔名，見下方「外掛音軌」） |
| `GET`、`HEAD /compat/Videos/{itemId}/{mediaSourceId}/Attachments/{index}` | 同上（只在擷取開啟時掛載） | Matroska 字型附件的原樣副本，`index` 為附件的探測串流索引（G15.7，見 [mkvtoolnix 與 MediaInfo](matroska-tools.md)） |
| `GET`、`HEAD /compat/Audio/{itemId}/stream`、`…/stream.{container}` | native 工作階段（不接受票據） | 目錄沒有音訊條目，驗證後一律回隱藏狀態（預設 404） |
| `POST /compat/Sessions/Playing`、`…/Playing/Progress`、`…/Playing/Stopped` | native 工作階段（目錄開啟時才掛載） | 播放開始／進度／停止回報，一律 204 空主體（見「播放狀態模組」） |
| `POST /compat/Sessions/Playing/Ping?playSessionId=` | 同上 | 讓播放工作階段保持活著；204 |
| `POST`、`DELETE /compat/UserPlayedItems/{itemId}`、`/compat/Users/{userId}/PlayedItems/{itemId}` | 同上；自己或管理員 | 標記已播放／未播放，回 `UserItemDataDto` |
| `POST`、`DELETE /compat/UserFavoriteItems/{itemId}`、`/compat/Users/{userId}/FavoriteItems/{itemId}` | 同上；自己或管理員 | 加入／移出收藏（G24.2），回 `UserItemDataDto` |
| `GET /compat/UserItems/{itemId}/UserData`、`/compat/Users/{userId}/Items/{itemId}/UserData` | 同上；自己或管理員 | `UserItemDataDto` |
| `GET /compat/UserItems/Resume`、`/compat/Users/{userId}/Items/Resume` | 同上；自己或管理員 | 繼續觀看的 `QueryResult<BaseItemDto>` |
| `GET`、`HEAD /compat/Items/{itemId}/Images/{imageType}`、`…/{imageType}/{imageIndex}` | native 工作階段，或不帶憑證時同一工作階段的短效圖片票據（列表圖片 tag 點號之後，見「驗證」；目錄與圖片功能都開啟時才掛載；上游允許匿名，見「圖片模組」） | 經 `/images` 同一條管線產生的 JPEG 或 WebP；隱藏狀態同其他條目路由 |
| `GET /compat/Playlists/{playlistId}/Items` | native 工作階段（目錄開啟且合集服務接上時才掛載） | 自己或公開清單中看得到的項目，`QueryResult<BaseItemDto>`，每項帶 `PlaylistItemId`（見「合集與播放清單模組」） |
| `POST /compat/Playlists` | 同上 | 建立自己的清單，回 `{"Id":…}` |
| `POST /compat/Playlists/{playlistId}/Items?Ids=`、`DELETE /compat/Playlists/{playlistId}/Items?EntryIds=`、`POST /compat/Playlists/{playlistId}/Items/{itemId}/Move/{newIndex}` | 同上；只限清單擁有者 | 加入／移除／移動，204 空主體 |

- JSON 為上游預設格式：PascalCase、null 成員省略（但 Jellyfin Kotlin SDK 1.8.12 模型中不可為 null 又沒有預設值的成員一律輸出，見「SDK 必填成員與伺服器探索」）、`application/json; charset=utf-8`。尚未支援 `profile="CamelCase"` 的 Accept 協商。
- `Version` 是相容層模擬的上游協定版本線，不是 Jelee 建置版本；客戶端依它判斷功能。是否需要調整待真實客戶端驗收確認。
- `StartupWizardCompleted` 固定 true：HTTP 伺服器沒有初始引導閘門，能連到這裡就代表可用。
- `CanSelfRestart` 依實際能力回 false（沒有重新啟動路由），不照抄上游常數。
- G11.6：不回傳 `LocalAddress`、各種資料夾路徑、`PackageName`、`SystemArchitecture`，也不回傳監聽位址、主機名稱或連接埠；測試會掃描主體與標頭中的 IPv4／IPv6／絕對路徑與設定值。

### 使用者／登入模組（G24.2）

只在帳號服務開啟（`JELEE_ENABLE_ACCOUNTS`）時掛載；否則這些路由回 404。

**登入（`POST /Users/AuthenticateByName`）**：主體 `{"Username":"…","Pw":"…"}`（成員名大小寫不敏感、未知成員忽略，與上游綁定一致），`Content-Type` 必須是 `application/json`。客戶端身分 `Client`、`Device`、`DeviceId`、`Version` 取自參數化 `Authorization`（或其為空時的舊標頭 `X-Emby-Authorization`），與驗證共用同一個解析器；登入請求上若帶有過期或外來的 token 一律忽略。

- **決策 (c)**：相容登入直接呼叫伺服器的原生登入 `LoginNative`，簽發 native 工作階段，需要帳號已由管理員開啟 `allowNative`。限速（同一張 IP／名稱限速表）、密碼驗證與虛擬驗證、失敗計數與鎖定、同時工作階段上限、審計（`login.failed`、`login.native_denied`、`session.created`）、帳號名額（密碼並發 ×4、不排隊）全部共用原生登入那一套，相容層沒有自己的帳號邏輯；換入口不會多出嘗試次數。
- **回應**：帳號不存在、密碼錯、停用、軟刪除、鎖定一律 401 空主體（無法分辨帳號是否存在）；密碼正確但未開 `allowNative` 回 403 空主體——上游對被拒帳號（停用）同樣在密碼驗證後回 403，且此判斷只在密碼正確後發生，不會向未持有密碼者洩漏設定；缺少 `Client`／`DeviceId`、欄位超長或含控制字元、主體缺 `Username`／`Pw` 或非 JSON 回 400；限速回 429 空主體與 `Retry-After`；工作階段數已滿回 429 空主體；帳號名額滿回 503 空主體與 `Retry-After: 1`；資料庫不可用回 503。
- **雙因素（G07.8）**：上游客戶端無法輸入第二因素。啟用雙因素的帳號以**帳號密碼**登入時，在密碼驗證通過後回 403、標頭 `X-Jelee-Error: app_password_required`、純文字主體說明改用應用程式密碼（稽核 `login.app_password_required`，不計失敗）；在密碼欄改填網頁上建立的**應用程式密碼**即可照常登入，簽發的 native 工作階段隨該應用程式密碼撤銷而撤銷。流程見 [two-factor.md](two-factor.md#第三方客戶端無-2fa-裝置權杖流程應用程式密碼)。
- 帶 `Origin`（層邊界）、`Sec-Fetch-Site` 或 `Sec-Fetch-Mode` 的登入一律 403，在讀密碼前拒絕，與原生登入的「拒絕瀏覽器」規則一致。token 只在主體 `AccessToken` 回傳，不設 Cookie。
- `AuthenticationResult`：`User`（同下方 UserDto）、`SessionInfo`（精簡）、`AccessToken`、`ServerId`。`SessionInfo` 只含新工作階段的 `Id`、`UserId`、`UserName`、`Client`、`DeviceName`、`DeviceId`、`ApplicationVersion`、`LastActivityDate`（建立時間，UTC 七位小數）、`ServerId`，以及上游不可為 null 的成員（`PlayableMediaTypes`／`SupportedCommands` 空陣列、`LastPlaybackCheckIn` 為最小時間、`IsActive`=true、`SupportsMediaControl`／`SupportsRemoteControl`／`HasCustomDeviceName`=false）。**不回傳 `RemoteEndPoint`**（用戶端位址）及播放狀態、佇列、能力等成員。

**UserDto**：只放 Jelee 有的資料。

| 欄位 | 值 |
| --- | --- |
| `Id` | 使用者 UUID 轉 32 位小寫 hex（`id.go`） |
| `Name` | 登入名稱（不是顯示名稱），客戶端可直接拿來重新登入 |
| `ServerId` | 同系統資訊 |
| `HasPassword`、`HasConfiguredPassword` | 固定 true：沒有密碼的帳號根本無法登入 |
| `HasConfiguredEasyPassword`、`EnableAutoLogin` | 固定 false：沒有 PIN 與自動登入 |
| `Policy.IsAdministrator`／`IsHidden`／`IsDisabled` | 帳號的 admin／hidden／disabled |
| `Policy.EnableMediaPlayback` | 帳號的 `allowNative`（只有開啟者能持有可播放的工作階段） |
| `Policy.EnableAllFolders` | 管理員為 true；一般使用者受媒體庫授權限制，為 false |
| `Policy.EnableRemoteAccess`、`EnableAllDevices` | true |
| `Policy` 其餘功能開關 | 全部 false：轉碼（音訊／影片／同步）、remux、媒體轉換、下載、刪除、直播存取與管理、遠端控制、共用裝置控制、公開分享、收藏集／字幕／歌詞管理、偏好設定存取；`SyncPlayAccess`=`None` |
| `Policy.AuthenticationProviderId`／`PasswordResetProviderId` | `Jelee.LocalPassword`／`Jelee.NoPasswordReset`（上游要求非空；客戶端只會原樣送回） |
| `Policy.InvalidLoginAttemptCount`／`LoginAttemptsBeforeLockout`／`MaxActiveSessions`／`RemoteClientBitrateLimit` | 固定 0／-1／0／0：上游對未設定值的表示，SDK 必填。不反映伺服器實際的登入失敗計數、鎖定門檻、工作階段與位元率上限；這些仍由伺服器執行，不在相容層公開 |
| `Configuration` | 上游預設值的不可為 null 成員（`PlayDefaultAudioTrack`、`SubtitleMode`=`Default`、`HidePlayedInLatest`、`RememberAudioSelections`、`RememberSubtitleSelections`、`EnableNextEpisodeAutoPlay` 為 true，其餘 false，資料夾清單為空陣列）。Jelee 不保存客戶端偏好，相容層也沒有修改路由，所以是固定值 |

省略（等同上游的 null）：`ServerName`、`PrimaryImageTag`、`PrimaryImageAspectRatio`、`LastLoginDate`、`LastActivityDate`、語言偏好、資料夾／裝置／頻道清單、家長分級、存取排程。計數與上限屬於伺服器設定，不在相容層公開（SDK 必填的四個成員是上表的固定值）；`Locale`、`DisplayName`、`CreatedAt`、`allowNative` 原值也不回傳。

**`GET /Users/{id}`**：一般使用者只能讀自己；讀其他帳號時由帳號儲存層依即時工作階段在查詢前判定，一律 403（不論該帳號是否存在）。管理員讀不存在或已軟刪除的帳號回 404。`{id}` 格式錯誤（含全 0、括號、長度不符、`AuthenticateByName` 這類字面值）比照上游模型綁定回 400。上游允許任何已登入者讀任何使用者；這裡沿用 Jelee 的「自己或管理員」規則（普通使用者沒有全體使用者發現接口）。

**`GET /Users/Public` 回空陣列的理由**：上游用它在登入畫面列出可見帳號。在這裡回傳帳號清單，等於把登入流程刻意不確認的帳號名稱交給任何未驗證的呼叫者，與「帳號不存在／密碼錯統一 401」的原則衝突。空陣列時客戶端會改為讓使用者手動輸入名稱。此路由不查工作階段、不查資料庫。

**`POST /Sessions/Logout`**：撤銷驗證本次請求的那一個工作階段（`Accounts.Revoke`，寫 `session.revoked` 審計），同帳號其他工作階段不受影響；回 204 空主體。撤銷後舊 token 在相容層與自有 API 都是 401，進行中的直投串流依撤銷即斷流規則中止。

### 媒體庫瀏覽模組（G24.2，只讀）

只在目錄（`enableCatalog`）開啟且目錄服務接上瀏覽查詢時掛載；否則這些路由回 404。

**資料來源與權限**：相容層不 import postgres，只呼叫目錄服務 `app.Catalog` 的 `LibraryViews`／`Browse`／`BrowseItem`／`PlaybackSources`。儲存層每一條查詢都在同一個 SQL 裡解析即時使用者（停用、軟刪除即看不到任何東西）並套用媒體庫授權；授權判斷是與自有 API `GET /api/v1/items/{id}` 共用的同一個片段 `libraryVisibleSQL`（管理員全部可見，其他人只看 `library_acl` 授權的庫）。授權即時生效，收回後下一個請求就看不到。

**讀取身分（`{userId}`）**：路徑 `{userId}` 或 query `userId` 必須等於目前使用者，或呼叫者是管理員，否則 403 空主體（在任何目錄查詢前判定，不論該帳號是否存在）。省略或全 0 代表目前使用者（上游同樣把空 ID 視為自己）。格式錯誤 400。管理員指定其他使用者時，以該使用者的授權讀取（看到的就是對方看到的）；直投來源仍以管理員自己的工作階段查詢。

**`GET /UserViews`**：依名稱排序的可見媒體庫，`Type`=`CollectionFolder`、`IsFolder`=true；合集服務接上時，其後依序附加虛擬資料夾「Collections」（`CollectionType`=`boxsets`，至少有一個看得到成員的合集時才出現）與「Playlists」（`CollectionType`=`playlists`，至少有一個可讀清單時才出現），見「合集與播放清單模組」。`CollectionType` 依內容推得：只有電影 `movies`、只有劇集／單集 `tvshows`、只有家庭影片 `homevideos`；混合或空庫省略（上游的 null，代表混合內容）。上限 1000 個庫。`includeExternalContent`、`presetViews`、`includeHidden` 忽略。

**`GET /Items`** 支援的參數（名稱大小寫不敏感；未列出的參數忽略，結果可能比上游多）：

| 參數 | 行為 |
| --- | --- |
| `ParentId` | 媒體庫：非遞迴為頂層條目（沒有上層連結者），遞迴為全庫；影集／季：非遞迴為直接子項，遞迴含孫項（季底下的單集）。不存在與無權限的 parent 一律回空結果（`TotalRecordCount`=0），兩者無法分辨；合集、播放清單與兩個虛擬資料夾也可當 parent（見「合集與播放清單模組」） |
| 無 `ParentId` | 非遞迴：上游列使用者根資料夾的子項，即媒體庫資料夾（依名稱排序，可用 `SearchTerm` 過濾）；遞迴：所有可見條目 |
| `Recursive` | `true`／`false`（大小寫不敏感），其他值 400。未指定且 `ParentId` 是媒體庫並有 `IncludeItemTypes` 時，比照上游預設遞迴 |
| `IncludeItemTypes`、`ExcludeItemTypes` | `Movie`、`Series`、`Season`、`Episode`、`Video`（Jelee 的 HomeVideo）、`CollectionFolder`；合集服務接上時另有 `BoxSet`（合集）與 `Playlist`（播放清單），只在類型篩選**只有**這兩者時列出（見「合集與播放清單模組」），與其他類型混用時忽略；其他合法名稱（`Audio`、`Folder`…）不匹配任何條目；非英數字 400 |
| `SortBy` | `SortName`、`IndexNumber`、`ParentIndexNumber`：季依季號、單集依季號再集號（上游季與集的 SortName 就是編號），其他條目與沒有編號者在後、依排序標題（否則標題；不分大小寫）；`Name`：只依排序標題；`PremiereDate`；`ProductionYear`（年份事實，否則上映日期的年）；`DateCreated`：加入時間（NFO `dateadded`，否則同步記錄的檔案修改時間，影集與季取讀取身分看得到的單集中最早者；都沒有者升冪在前、降冪在後）。可多個，ID 為最後的穩定排序。`Random` 等其他鍵忽略。未指定時同 `SortName` 升冪 |
| `SortOrder` | `Ascending`／`Descending`，逐鍵對應；不足者沿用第一個（上游 `GetOrderBy` 規則）。升冪時無值者在前、降冪時在後 |
| `StartIndex` | ≥0，上限 1,000,000；超出結尾回空 `Items` 但保留 `TotalRecordCount` |
| `Limit` | 未指定或大於 500 一律以 500 計（上游無上限）；`0` 只回 `TotalRecordCount` |
| `SearchTerm` | 標題不分大小寫的子字串比對，`%`、`_`、`\` 按字面比對；最多 128 字元，否則 400 |
| `Fields` | `Overview`、`SortName`、`ParentId`、`DateCreated`（有加入時間時）依上游只在要求時輸出；其他值忽略。列表不輸出 `MediaSources` |
| `Ids` | 最多 100 個；只回可見者（依要求順序，仍套用類型過濾），不存在與無權限者同樣略過；合集與播放清單的 ID 也可查（受 `BoxSet`／`Playlist` 類型過濾） |
| `IsFavorite`、`Filters` | 收藏篩選（G24.2）：`IsFavorite=true` 或 `Filters` 含 `IsFavorite`／`IsFavoriteOrLikes`（Jelee 沒有「喜歡」，兩者相同）只列讀取身分的收藏；`IsFavorite=false` 只列非收藏；兩者矛盾（`IsFavorite=false` 加 `Filters=IsFavorite`）回空結果。`IsFavorite` 只接受 `true`／`false`，其他值 400。媒體庫資料夾、合集與播放清單不會是收藏，所以要求收藏時不列它們；篩選同樣套用到 `Ids` 查詢與合集／清單的成員。`Filters` 的其他值（`IsPlayed`、`IsResumable`…）與 `IsPlayed` 參數在 `/Items` 仍忽略（只有最新加入讀 `isPlayed`，見「劇集模組與最新加入」） |

回應 `QueryResult`：`Items`、`TotalRecordCount`（符合條件的總數，不受分頁影響）、`StartIndex`。

**`GET /Items/{itemId}`**：比照上游單一條目回傳全部欄位：`Name`、`ServerId`、`Id`、`Type`（Movie／Series／Season／Episode／Video，或媒體庫的 `CollectionFolder`）、`IsFolder`、`ParentId`（上層影集／季，否則所在媒體庫）、`SortName`、`Overview`、`PremiereDate`（UTC 七位小數）、`ProductionYear`、`RunTimeTicks`（最佳來源的探測時長）、`UserData`、`MediaType`（`Video`／`Unknown`）、`LocationType`=`FileSystem`。不存在與無權限一律回設定的隱藏狀態（預設 404，`access.hiddenStatus=403` 時 403），空主體，兩者無法分辨。

**`MediaSources`（只限直投）**：只有可播放條目（電影、單集、家庭影片）才有，來源與自有 API 播放資訊相同（`PlaybackSources`，同樣要求 native 工作階段與授權，最佳版本在前）。`Protocol`=`File`、`Type`=`Default`、`Id`、`Container`、`Size`、`Bitrate`、`RunTimeTicks`、`DefaultAudioStreamIndex`（使用者音軌偏好選到的內嵌音軌，否則預設音軌，否則第一條）、`DefaultSubtitleStreamIndex`（偏好選到的字幕：內嵌索引或外掛字幕的上游編號，-1 為不顯示；見[多版本與偏好](item-versions.md)）、`MediaStreams`（已探測的內嵌影像／音訊／字幕軌；直投開啟時另列外掛字幕，見「播放模組」）。**`SupportsTranscoding` 一律 false**；`SupportsDirectStream` 一律 false（上游客戶端以 DirectStream 要求重新封裝容器，Jelee 不做）；`SupportsDirectPlay` 等於伺服器是否開啟直投（`enableDirect`）。`TranscodingSubProtocol` 固定為上游預設 `http`（SDK 必填；上游每個來源都帶這個預設值，沒有 `TranscodingUrl` 時不描述任何轉換）；不輸出 `Path`、檔名與其他轉碼欄位（`TranscodingUrl`、`TranscodingContainer`、`TranscodeReasons`；結構體根本沒有這些欄位）。`Bitrate` 超出 32 位元整數時省略（上游與 SDK 都是 32 位元，超出會讓整個回應無法解碼）。

**`UserData`** 是讀取身分（自己，或管理員指定的使用者）對該條目的真實進度：`PlaybackPositionTicks`（續播點）、`PlayCount`、`Played`、`LastPlayedDate`（有播放過才有）、`PlayedPercentage`（續播點／`RunTimeTicks`，兩者皆有才有）、`IsFavorite`（讀取身分是否收藏了它，見「收藏」）、`Key`／`ItemId`=條目 ID。列表一頁只多一次批次查詢；影集與季沒有位置，維持未播放，但同樣帶 `IsFavorite`。看不到的條目沒有 UserData（列表本來就不含它）。見[播放進度](playback-progress.md)。

**圖片欄位**：`ImageTags`、`BackdropImageTags`、`PrimaryImageAspectRatio`（`Fields` 要求時；單一條目一律），見「圖片模組」。圖片功能未開啟時 `ImageTags` 為空物件、`BackdropImageTags` 為空陣列。

**季與單集的成員**：季帶 `IndexNumber`（季號，特別篇為 0）、`SeriesId`、`SeriesName`；單集帶 `IndexNumber`（集號）、`IndexNumberEnd`（多集檔的最後一集）、`ParentIndexNumber`（季號；單集本身沒有時取所連季）、`SeasonId`、`SeasonName`、`SeriesId`、`SeriesName`。編號依[目錄同步](catalog-sync.md)記載的讀取優先序（G21.2）：鎖定的校正，否則 NFO 事實，否則檔名；不知道的編號省略。影集與季只有在讀取身分看得到它們時才出現（單集可能因條目規則單獨可見）。與上游相同，這些成員不受 `Fields` 控制；合集成員與播放清單項目中的季與單集也帶這些成員（見「合集與播放清單模組」）。`DateCreated` 在 `Fields` 要求（或單一條目）且有加入時間時才有。

**省略**（上游的 null）：`ChildCount`（合集、清單與最新加入的影集分組除外）、`SeriesPrimaryImageTag`、`ParentBackdropImageTags`、`UserData.UnplayedItemCount`、人物、類型、片商、外部 ID、評分、`Path`。列表不提供 `RunTimeTicks`。

### 劇集模組與最新加入（G24.2）

隨媒體庫模組掛載。相容層只呼叫目錄服務的 `Browse`／`BrowseItem`／`Episodes`／`NextUp`；每一列（季、單集、影集）都在同一條 SQL 以統一權限過濾器綁定讀取身分（含客戶端管控限制的媒體庫）。這些列表語句在關閉 JIT 的唯讀交易中執行（見[存取控制](access-control.md)的「已知成本」）。讀取身分（`userId` 或舊路由的 `{userId}`）規則同媒體庫模組；`Fields`、`EnableImages`／`ImageTypeLimit`／`EnableImageTypes`、`UserData` 與圖片 tag 也與 `/Items` 相同。

- **`/Shows/{seriesId}/Seasons`**：影集看不到或不存在回隱藏狀態（預設 404、空主體）；看得到但不是影集回空列表（上游 404）。`isSpecialSeason=true` 只列季號 0、`false` 去掉；`isMissing=true` 為空（Jelee 沒有缺集）；`adjacentTo` 只留該季與前後各一（找不到時全部保留）。沒有分頁，最多 500 季，`TotalRecordCount` 為列出的季數。
- **`/Shows/{seriesId}/Episodes`**：有 `seasonId` 時只看該季（季看不到、不存在或不是季回隱藏狀態，與上游「找不到季」相同），包含直接掛在影集下且季號相符的單集；否則整部影集，`season` 依季號過濾（大於任何可能季號時為空）。`startItemId` 從該集開始（找不到時為空），`adjacentTo` 只留該集與前後各一（找不到時全部保留），兩者之後才分頁；`TotalRecordCount` 為過濾後總數。`Limit` 未指定或大於 500 以 500 計，`Limit=0` 只回總數。`isMissing=true` 為空；`sortBy` 忽略（上游只有 `Random` 有作用）。
- **`/Shows/NextUp`**：候選影集是讀取身分有任何單集播放紀錄的影集（最多最近 1000 部），依最近觀看降冪；指定 `seriesId` 時只看該影集，沒看過也會給第一集。候選影集本身必須看得到。每部影集取「最後看完的那一集」之後第一個未播放的單集（依季號、集號；多集檔以最後一集計；季號 0 的特別篇與沒有編號的單集不參與），沒有看完的就取第一個未播放的。`enableResumable=false` 時下一集有續播點的影集不列（不往後找）。`parentId` 可以是媒體庫、影集或季（取其影集；與 `seriesId` 不同時為空），其他類型或看不到時為空；`nextUpDateCutoff`（ISO 8601 或 `yyyyMMddHHmmss`）剔除更早觀看的影集；`enableRewatching` 不支援（視為 false），`disableFirstEpisode` 忽略（上游已廢止），`enableTotalRecordCount`、`enableUserData` 只檢查格式。
- **`/Items/Latest`**：回應是陣列。預設只列未播放的電影、單集與家庭影片（`UserConfiguration.HidePlayedInLatest`=true；`isPlayed` 可覆寫）；`includeItemTypes` 可改類型（只有不支援的類型時為空陣列）；`parentId` 可以是媒體庫、影集或季，其他（合集、播放清單、虛擬資料夾、單一條目）或看不到時回空陣列。依加入時間（NFO `dateadded`，否則同步記錄的檔案修改時間）、編號、年份降冪，先讀 `limit`×5 筆（最多 500）；`groupItems`（預設 true）時同一影集（讀取身分看得到的）的單集合併為一組，組的位置是最新那一集，組裡多於一集時回影集條目並帶 `ChildCount`，只有一集時回該集；與上游相同，湊滿 `limit` 組就停，之後的單集不再併入已有的組。`limit` 預設 20、最多 100，`0` 回空陣列。沒有任何加入時間證據的條目（明確匯入且無 NFO）排在最後。

刻意與上游不同之處：可見但不是影集的 `seriesId` 回空列表；季集列表最多 500 項（`TotalRecordCount` 會告知，可分頁）；`NextUp` 不支援重看；沒有「直接掛在影集下的單集」的虛擬季；以檔案修改時間代表加入時間（保留時間戳的複製會讓新檔看起來較舊，NFO `<dateadded>` 永遠優先）；`SeriesPrimaryImageTag`、`ParentBackdropImageTags`、`UserData.UnplayedItemCount`、季的 `ChildCount` 與列表的 `RunTimeTicks` 仍不提供。

### 合集與播放清單模組（G24.2、G02.1、G48.3）

隨媒體庫模組掛載，且需要伺服器的合集服務（`app.Catalog.WithCollections`，目錄開啟時預設接上）；否則 `BoxSet`／`Playlist` 類型不匹配任何條目、沒有虛擬資料夾、`/Playlists` 路由回 404。相容層不 import postgres，只呼叫原生的 `ListCollections`／`Collection`／`ListPlaylists`／`Playlist` 與清單寫入方法（同 `/api/v1/collections`、`/api/v1/playlists`，見[合集與播放清單](collections-playlists.md)），所以：每次讀取都在同一條 SQL 內以統一權限過濾器（`itemVisibleSQL`，含客戶端管控限制的媒體庫）綁定呼叫者的工作階段；看不到的條目不出現、不計入 `ChildCount`；寫入規則與原生完全相同。

**讀取身分**：原生服務只以工作階段本人讀取，沒有「代他人讀」。因此 `{userId}`／`userId` 指向他人（只有管理員能通過「自己或管理員」檢查）時，合集與清單一律當作沒有：列表為空、單筆回隱藏狀態、`/UserViews` 不列虛擬資料夾。不會用管理員自己的權限代替對方讀取。

**合集＝`BoxSet`**

- `GET /Items?IncludeItemTypes=BoxSet`（`Recursive` 不影響）：至少有一個看得到成員的合集，依名稱排序（`SortBy=SortName`／`Name` 的 `SortOrder=Descending` 反向；其他排序鍵忽略），支援 `SearchTerm`（名稱不分大小寫子字串）、`StartIndex`、`Limit`、`Fields`。比照上游 `ItemsController`，類型只有 `BoxSet` 時忽略 `ParentId`（網頁版電影庫「合集」分頁就是這樣查）。原生對管理員也會列出沒有成員的合集，相容層一律不列（「合集全部成員都看不到時不出現」）。最多讀 10000 個合集，`TotalRecordCount` 為過濾後的總數。
- `GET /Items?ParentId={boxSetId}`：看得到的成員，依標題排序（`SortName` 降冪時反向），套用 `IncludeItemTypes`／`ExcludeItemTypes`、`SearchTerm`、分頁、`Fields`、`UserData`、圖片 tag；原生單次最多讀 2000 個成員（超過時只列前 2000 個）。
- `GET /Items/{boxSetId}`：`Type`=`BoxSet`、`IsFolder`=true、`ChildCount`（看得到的成員數）、`Overview`、`SortName`、`ParentId`（虛擬資料夾）、`DateCreated`、`MediaType`=`Unknown`。合集不存在、沒有看得到的成員（管理員面對空合集亦同）一律回隱藏狀態，與不存在的條目回應相同。
- 成員只有 Jelee 清單層的資料（名稱、類型、上層連結）；季與單集另帶「季與單集的成員」所列的編號、影集與季（每頁看得到的季與單集以一次批次讀取瀏覽模型，同樣在 SQL 內經統一權限過濾器綁定讀取身分；讀取當下已看不到的成員維持清單層資料）；`PremiereDate`、`ProductionYear`、`Overview` 不出現（列表需要時請改查 `/Items/{id}`）。成員的 `ParentId` 是所屬影集／季，否則媒體庫。

**播放清單＝`Playlist`**

- `GET /Items?IncludeItemTypes=Playlist`（不帶 `ParentId` 或 `ParentId` 為 Playlists 虛擬資料夾）：自己的清單（含空清單）與他人至少有一個看得到項目的公開清單，依名稱排序；`ParentId` 是其他東西時為空。
- `GET /Playlists/{playlistId}/Items` 與 `GET /Items?ParentId={playlistId}`：看得到的項目，依清單順序（不重新排序），可重複；每項帶 `PlaylistItemId`（清單項目 ID，32 位 hex），移除與移動時送回；項目資料同合集成員（單集帶編號、影集與季）。支援 `StartIndex`、`Limit`、`Fields` 與圖片參數。他人的私人清單、不存在的清單、只有看不到項目的他人公開清單都回隱藏狀態；管理員也讀不到他人的私人清單。
- `GET /Items/{playlistId}`：`Type`=`Playlist`、`IsFolder`=true、`ChildCount`、`MediaType`=`Video`（清單只收可播放的影片）、`DateCreated`。
- `POST /Playlists`：主體為上游 `CreatePlaylistDto`（`Name`、`Ids`、`UserId`、`IsPublic`；成員名稱大小寫不敏感），或舊客戶端的 query `name`、`ids`、`userId`。回 200 `{"Id":"…"}`。`MediaType` 忽略。**`IsPublic` 未給時為私人**（上游預設公開）；**`Users`（指定分享對象）忽略**：Jelee 的清單只有「公開給所有人」或「只有自己」，不會依請求擴大授權。初始項目以原生加入規則寫入，失敗（例如含看不到的條目）時刪除剛建立的清單後回錯誤。主體非 JSON 415、格式錯誤 400、超過 32 KiB 413、名稱空白 400。
- `POST /Playlists/{playlistId}/Items?Ids=`：依序附加（1～100 個，可重複）；只收看得到的電影、單集、家庭影片——看不到或不存在的條目讓整個請求回隱藏狀態，影集／季等其他類型 400（上游會展開影集為單集，Jelee 不展開）。
- `DELETE /Playlists/{playlistId}/Items?EntryIds=`：每個值可以是 `PlaylistItemId`，或（部分客戶端送的）條目 ID，後者移除該條目的所有看得到的項目；沒對應到任何看得到項目的值比照上游忽略。逐一移除，不是單一交易。
- `POST /Playlists/{playlistId}/Items/{itemId}/Move/{newIndex}`：`itemId` 為 `PlaylistItemId`（或條目 ID，取其第一個項目）；`newIndex` 是在**看得到的項目**中的新位置，超過結尾即移到最後；看不到的項目維持原生「保持相對位置」的規則。找不到項目回隱藏狀態，`newIndex` 非非負整數 400。
- 三個寫入與建立：`UserId`／`userId` 只能是自己（管理員也一樣），否則 403 且不讀取；他人的公開清單 403（唯讀）、他人的私人清單與不存在回隱藏狀態，與原生相同；超過上限（每人 1000 個清單、每清單 5000 項）400。成功一律 204 空主體（建立除外）。

**虛擬資料夾**：「Collections」與「Playlists」的 ID 由伺服器 ID 經 SHA-256 單向推導（固定、不對應任何資料列），`GET /Items/{id}` 回 `CollectionFolder`，`GET /Items?ParentId={id}` 分別列出合集與清單。`GET /Items`（不帶 `ParentId` 且非遞迴）目前仍只列媒體庫，不含這兩個資料夾。

**圖片**：合集與清單沒有自己的圖片；`ImageTags` 為空物件（`EnableImages=false` 時省略），客戶端顯示預設圖示。成員條目的圖片 tag 照常。

### 播放模組（G24.2、G10.4）

PlaybackInfo 隨媒體庫模組掛載；串流、字幕與音訊路由只在直投（`enableDirect`）開啟時掛載，否則回 404。相容層不自己串流：先以呼叫者的工作階段向目錄查出條目的來源（授權在 SQL 內），再把來源 ID 交給伺服器唯一的直投模組 `media.Handler`（`ServeSource`／`ServeTrack`），所以 Range、HEAD、條件請求、`Content-Security-Policy: sandbox`、sendfile 零拷貝、並發與頻寬上限、撤銷即斷流（G07.4）都與自有 API 的 `/api/v1/sources/{id}/stream` 完全相同，也共用同一組額度。直投模組進入前會再跑一次 `GuardProduction`（縱深防禦）。

**`GET`／`POST /Items/{itemId}/PlaybackInfo`**

- 讀取身分：query `UserId`，否則主體 `UserId`；規則同瀏覽模組（自己或管理員，否則 403）。條目以該身分的授權查詢，不存在與無權限一律回隱藏狀態（預設 404、空主體）；來源以呼叫者自己的工作階段查詢。
- 請求主體（POST，可省略或空白）必須是 `application/json`，否則 415；型別錯誤 400。上游同名 query 成員優先於主體。
- **能力聲明與轉換請求分開解析**：`GuardPlaybackInfo` 把以下上游文件化的 PlaybackInfo 成員當成客戶端聲明，不當轉換參數檢查：`UserId`、`MediaSourceId`、`LiveStreamId`、`AutoOpenLiveStream`、`StartTimeTicks`、`AudioStreamIndex`、`SubtitleStreamIndex`、`MaxStreamingBitrate`、`MaxAudioChannels`、`EnableDirectPlay`、`EnableDirectStream`、`EnableTranscoding`、`AllowVideoStreamCopy`、`AllowAudioStreamCopy`、`AlwaysBurnInSubtitleWhenTranscoding`、`DeviceProfile`（整棵子樹只做語法、深度 32、64 KiB 檢查）。清單固定，`TestPlaybackInfoDeclarationsAreFixed` 鎖住。其他參數仍是轉換請求：例如 query 的 `VideoCodec`、`AudioCodec`、`SegmentContainer`、`TranscodingProtocol`、`TranscodingContainer`、`Static=false`、`Width`、`h264-profile`、`SubtitleMethod=Encode`、`Container=m3u8`，或主體頂層／任何非 DeviceProfile 巢狀處的同類成員，一律 409 `transcode_disabled`，且在查目錄之前。
- **直投判定**（只決定要不要列出來源，不改變任何位元組）：
  - 沒有 `DeviceProfile`（GET 或主體未帶）：直投開啟就列出全部來源。
  - 有 `DeviceProfile`：至少一個 `Type`=`Video`（名稱或數值 1）的 `DirectPlayProfiles` 同時接受容器、主視訊流編碼與預設音軌編碼；空清單代表不限。標記不分大小寫並接受常見別名（同自有 API：`matroska`→`mkv`、`h265`→`hevc`、`ac-3`→`ac3`…；`pcm` 涵蓋所有 PCM）。每個清單去重、正規化別名後最多讀取 64 個不同標記（`domain.DeviceProfileListMax`；重複與別名不佔名額），其餘略過並以 info 日誌 `device profile list truncated` 記錄（`code`=`device_profile_list_truncated`、`count`＝略過的項數、`itemId`，不記任何標記），不再讓整個 profile 失效；只宣告在略過部分的編碼視為不接受。含非法字元或超過 32 字元標記（在讀取範圍內）的 profile 視為不接受。自有 API 的 `ClientCapabilities` 仍是每個清單 32 項的上限，超過回 400。
  - 位元率上限：query `MaxStreamingBitrate`，否則主體 `MaxStreamingBitrate`，否則 `DeviceProfile.MaxStreamingBitrate`；來源已知位元率嚴格大於上限時不列出。
  - `EnableDirectPlay=false`（query 優先）：不列出任何來源。
  - `MediaSourceId`：只考慮該來源。指向多分片版本的後續片（`AdditionalParts` 列出的 ID）時，回應只含那一片的 `MediaSource`；該版本仍需每一片都可直投才列出（G21.1）。
  - 伺服器不知道的值（未探測來源的編碼、未知位元率、未知容器）不據以拒絕；客戶端可以嘗試，拿到的永遠是原檔。
  - **`CodecProfiles`**（G24.2、G10.5）：`Type`=`Video` 套用到主視訊流、`VideoAudio` 套用到預設音軌（使用者偏好選的，否則預設旗標，否則第一條）；`Audio` 只描述純音訊條目，目錄沒有，不套用。`Codec`、`Container` 為空代表全部，否則需包含該流編碼與來源容器（同上別名）；`ApplyConditions` 全部成立時才套用，之後 `Conditions` 每一條都必須成立。運算：`Equals`、`NotEquals`、`LessThanEqual`、`GreaterThanEqual`、`EqualsAny`（以 `|` 分隔），名稱或數值（0–4）皆可、不分大小寫；文字比較不分大小寫，文字只有相等比較有意義；無法解析的值或運算視為不成立。`IsRequired` 省略時為 true（同上游）；**伺服器不知道的值**在 `IsRequired=false` 時放行、`true` 時不成立。評估的屬性與來源：`VideoProfile`、`VideoLevel`、`Width`、`Height`、`VideoFramerate`、`VideoBitrate`（主視訊流探測值）；`VideoBitDepth`（由 profile 推得：`Main 10`／`High 10`→10、`Main 12`→12、H.264 `High`／`Main`／`Baseline`、HEVC `Main`、VP9 `Profile 0/1`→8；其他有 HDR／DV 的流→10；其餘未知）；`VideoRangeType`（`SDR`、`HDR10`、`HDR10Plus`、`HLG`、`DOVI`、`DOVIWithHDR10`、`DOVIWithHDR10Plus`、`DOVIWithHLG`、`DOVIWithSDR`、`DOVIWithEL`、`DOVIWithELHDR10Plus`；有相容基底層的 DV 與 HDR10+ 也滿足宣告其基底類型的 `Equals`／`EqualsAny`，例如 DV 8.1 滿足 `SDR|HDR10`，DV 5 不滿足——位元組完全不變，客戶端播放基底層）；`NumVideoStreams`、`NumAudioStreams`；`AudioChannels`、`AudioSampleRate`、`AudioBitDepth`（探測 bits_per_raw_sample，否則 bits_per_sample；有損編碼通常未知）、`AudioProfile`、`AudioBitrate`、`IsSecondaryAudio`（評估的是預設音軌，恆為 false）。**探測不記錄、一律不評估**（不論 `IsRequired`）：`RefFrames`、`IsInterlaced`、`IsAnamorphic`、`VideoCodecTag`、`IsAvc`、`Has64BitOffsets`、`PacketLength`、`VideoTimestamp`——若以未知值處理，宣告 `IsRequired=true` 的客戶端會把所有檔案都排除；其他不認得的屬性名也忽略。屬性以數值傳送時不認得、忽略。
  - **`ContainerProfiles`**：`Type`=`Video` 且 `Container` 為空或包含來源容器時，`Conditions` 依上面同一套規則評估。
  - 條件只會**排除**來源：`DirectPlayProfiles` 不接受的來源不會因條件成立而列出；未探測來源不評估條件（值全部未知）。
  - **`SubtitleProfiles`**：逐條字幕決定原樣投遞方式：伺服器能把它當獨立檔案原樣提供（外掛檔、已擷取的內嵌文字軌與 PGS）且有 `Method`=`External` 的 profile 接受該格式時為 External；內嵌 PGS 只有在這種情況下才實際改為 External 並帶指向原始 `.sup` 的 `DeliveryUrl`（`…/Stream.sup`，G15.5），其他時候（含沒有 DeviceProfile 的 GET）維持 Embed；VobSub 需要 `.idx`＋`.sub` 兩檔、一個 `DeliveryUrl` 表達不了，一律 Embed（自有 API 才提供兩條擷取路由）；DVB 與 `mov_text` 不擷取，一律 Embed；否則內嵌軌有 `Embed` profile 接受時為 Embed；`Encode`、`Hls`、`Drop` 從不採用（那是轉換或不顯示）。`Format` 接受上游拼法（`pgssub`、`dvdsub`、`dvbsub`、`subrip`、`vtt`…），`Container`、`Language` 有填時需符合。字幕**不影響**來源是否列出；沒有可用方式的字幕目前只在 info 日誌 `subtitle unsupported by client` 記 `subtitle_format_unsupported`（來源 ID 與串流索引），清單與 `DeliveryUrl` 維持原樣——改清單會讓帶真實客戶端 DeviceProfile 的 PlaybackInfo 與 GET 不再一致，牴觸守衛回歸測試 `TestPlaybackInfoAcceptsCapabilityDeclarations` 的固定期望，是否改為不給 `DeliveryUrl` 待擁有者決定。
  - `TranscodingProfiles`、`ResponseProfiles`、`MaxAudioChannels`（伺服器不降混，客戶端自行處理）、串流索引、`StartTimeTicks`、`LiveStreamId` 等只關乎轉換或回應的成員接受但忽略，從不影響列出與否。純量成員接受字串、數字或布林（客戶端常以數值送列舉）；物件或陣列放在純量位置、`IsRequired` 不是布林值時 400。
  - **預設版本**（G20.2）：目錄已依使用者的版本偏好排序來源（頻寬上限、解析度上限、SDR／HDR、偏好較小檔案，之後才是主版本、品質分數、來源 ID），上述聲明只負責排除不能直投的來源，所以 `MediaSources` 的第一個就是預設版本；聲明永遠不會讓轉換變成可接受，排除到沒有來源時照舊 `NoCompatibleStream`。選擇理由碼（`only_version`、`only_playable`、`bandwidth_preference`、`resolution_preference`、`dynamic_range_preference`、`size_preference`、`primary_version`、`quality_score`、`stable_order`、`none_playable`）與被排除數量寫在 debug 日誌 `default version chosen`（只有來源 ID 與固定代碼），回應本身維持上游形狀。詳見 [多版本](item-versions.md)。
- **回應**：`MediaSources` 只含可直投的來源（開啟直投票據時每個帶 `ETag`＝呼叫者工作階段的來源票據，見「驗證」；`SupportsDirectPlay`=true，`SupportsTranscoding`／`SupportsDirectStream`=false，除固定的 `TranscodingSubProtocol`=`http` 外沒有任何轉碼欄位），`PlaySessionId` 為 32 位 hex 隨機值；客戶端在播放回報中帶回它，伺服器以（使用者，`PlaySessionId`）識別同一個播放工作階段並去重。**沒有可直投來源時**（條目沒有來源、不是可播放條目、客戶端聲明無法解碼、超出位元率、直投關閉或 `EnableDirectPlay=false`）回 200、`{"MediaSources":[],"ErrorCode":"NoCompatibleStream"}`，不提供任何轉碼替代；上游只在沒有來源時這樣回答，其他情況會改給轉碼網址，這裡刻意不做（G10）。
- **不相容原因**（G10.5）：來源因客戶端聲明被排除到一個不剩時，回應多一個擴充成員 `JeleeUnsupportedReasons`，值是上游 `TranscodeReason` 列舉名稱（依該列舉順序、去重），例如 `{"MediaSources":[],"ErrorCode":"NoCompatibleStream","JeleeUnsupportedReasons":["VideoRangeTypeNotSupported"]}`。成員名刻意不用 `TranscodeReasons`：伺服器只報告、從不轉碼，回應不得出現任何轉碼欄位（`assertNoTranscoding`）。直投關閉、`EnableDirectPlay=false`、指定其他 `MediaSourceId`、條目沒有來源時不帶此成員。同時以 **info** 日誌 `direct play unsupported` 逐來源記錄內部原因碼（只有來源 ID 與代碼）；仍有來源可列時被排除者只進 debug 日誌。對照：

  | 內部原因碼 | `JeleeUnsupportedReasons` |
  |---|---|
  | `container_unsupported` | `ContainerNotSupported` |
  | `video_codec_unsupported` | `VideoCodecNotSupported` |
  | `audio_codec_unsupported` | `AudioCodecNotSupported` |
  | `bitrate_exceeds_client` | `ContainerBitrateExceedsLimit` |
  | `codec_condition_unmet:<屬性>`、`container_condition_unmet:<屬性>` | 依屬性：`VideoProfileNotSupported`、`VideoLevelNotSupported`、`VideoResolutionNotSupported`（Width／Height）、`VideoBitDepthNotSupported`、`VideoFramerateNotSupported`、`VideoBitrateNotSupported`、`VideoRangeTypeNotSupported`、`StreamCountExceedsLimit`（NumVideoStreams／NumAudioStreams）、`AudioChannelsNotSupported`、`AudioSampleRateNotSupported`、`AudioBitDepthNotSupported`、`AudioProfileNotSupported`、`AudioBitrateNotSupported`、`SecondaryAudioNotSupported` |
  | `direct_play_disabled`、`media_source_not_requested` | （不回報，只進日誌） |

  `DirectPlayProfiles` 沒有一個接受時，原因取「失敗項目最少的那個 video profile」（同數取第一個）：容器、視訊編碼、音訊編碼依序；完全沒有 video profile 時為 `container_unsupported`。原因順序固定：直投 profile → 容器條件 → 編碼條件（依上列屬性順序）→ 位元率；多分片版本為各片聯集。判定在 `domain.DeviceProfileReasons`（純函式，與自有 API 共用原因碼、編碼比對與位元率判定）。

**`GET`／`HEAD /Videos/{itemId}/stream`、`/Videos/{itemId}/stream.{container}`**

- `MediaSourceId` 選來源（32 位 hex 或帶連字號），也可以是多分片版本的後續片（G21.1），省略則最佳版本（多分片版本即其第一片）；來源不屬於該條目、條目不存在或無權限一律回隱藏狀態、空主體。格式錯誤 400。
- `Static=true`：原檔直投，上游同樣忽略的定位成員（`AudioStreamIndex`、`SubtitleStreamIndex`、`StartTimeTicks`…）一併忽略。沒有 `Static` 時上游會走編碼器，所以只允許 `MediaSourceId`、`DeviceId`、`PlaySessionId`、`Tag`、`Container`、`api_key`／`ApiKey`；多帶任何其他成員（例如 `AudioStreamIndex`、`StartTimeTicks`、`Context`）視為要求不同的串流，409。
- 轉換參數（`VideoCodec`、`AudioCodec`——含與原始相同的值與 `copy`、`MaxStreamingBitrate`、`TranscodingMaxAudioChannels`、`SegmentContainer`、`Width`、`Static=false` 或空值、`<codec>-level`…）不論有無 `Static` 都由 `GuardProduction` 回 409，連直投模組都不會進入。Kotlin SDK 1.8.12 的 `getVideoStreamUrl`（Jellyfin Android TV 直投用）在每個網址附上預設的 `streamOptions={}` 與 `enableAudioVbrEncoding=true`，兩者都不是轉換要求，搭配 `Static=true` 照常直投；`enableAudioVbrEncoding` 的其他值（`false`、`0`…）仍 409。
- 路徑的 `.{container}` 或 query `Container` 必須等於原檔容器（接受 `matroska`、`ts`、`m2ts`、`m4v` 別名），否則是 remux 要求，409；原檔容器未知時帶容器一律 409。
- 驗證：與其他路由相同，只接受 native 工作階段；播放器常把 token 放在 `api_key`／`ApiKey` query，照樣接受，但 web 工作階段一律 401。完全不帶憑證時接受 `Tag`＝該來源的短效直投票據（`MediaSource.ETag`，見「驗證」）：Jellyfin Android TV 的直投網址就是 `container=…&static=true&tag=<ETag>&mediaSourceId=…&streamOptions=%7B%7D&enableAudioVbrEncoding=true`，`Range` 由播放器另送。
- 查詢目錄失敗依瀏覽模組的錯誤格式（空主體 404／403／503）；進入直投模組後的錯誤（429 並發上限、416 Range、412…）沿用自有 envelope，與 409 一致。成功回應不受相容層請求逾時限制，由直投模組的寫入期限控制。

**內嵌軌標籤（B3）**

- `MediaSources[].MediaStreams` 的內嵌字幕填 `IsHearingImpaired`（探測的 `hearing_impaired` 或 `captions` 旗標），內嵌音軌填 `Title`（ffprobe 的串流標題，沒有才取 Matroska 補充的軌道名稱）；未寫入的欄位維持省略，但 SDK 必填的 `IsHearingImpaired`、`IsTextSubtitleStream`、`SupportsExternalStream`、`IsInterlaced` 一律輸出（沒有旗標時為 false）。上游沒有「評論音軌」欄位，評論與口述影像旗標只在自有 API，相容層不另編碼。需要重探（`media-metadata-v5`）才有值。

**MediaStream 補充欄位與 DisplayTitle（第 10 階段 B8，G24.2）**

- 每個列出的串流（內嵌、外掛字幕、外掛音軌、OCR 字幕）都帶 `DisplayTitle`，多數客戶端的選軌選單只顯示這一欄。組字依上游 `MediaStream.DisplayTitle`：
  - 視訊：解析度名稱（依寬高對上游表：`480p`、`720p`、`1080p`、`4K`、`8K`…，探測不記交錯掃描所以一律 `p`）、編碼大寫（`HEVC`）、HDR 格式（`HDR10`、`HDR10+`、`HLG`、`Dolby Vision`；SDR 不寫），以空白連接。
  - 音軌：語言名稱 - 編碼（有 `Profile` 且不是 `LC` 時用 Profile，例如 `DTS-HD MA`；否則上游友善名：`ac3`→`Dolby Digital`、`eac3`→`Dolby Digital+`、`dts`→`DTS`、`truehd`→`Dolby TrueHD`，其餘大寫）- 聲道配置（`5.1(side)`、`Stereo`；沒有配置時 `N ch`）- 評論（Jelee 擴充，上游沒有評論旗標）- 預設 - 外掛，以 ` - ` 連接。
  - 字幕：語言名稱（沒有語言時「未知語言」）- 聽障（SDH）- 預設 - 強制 - 格式大寫（`SRT`、`ASS`、`PGSSUB`）- 外掛。
  - 串流有自己的 `Title` 時以標題開頭，只附加標題裡沒有出現的部分（不分大小寫比對），例如 `Signs - 中文 - 默认 - ASS - 外挂`。
  - 語言名稱與「預設／強制／外掛／聽障／評論／未知語言」依請求的 `Accept-Language` 協商（與錯誤訊息相同的 `i18n.Locale`：zh-CN、zh-TW、ja-JP、en-US，沒帶時 zh-CN）；語言代碼先正規化（`eng`→`en`、`chi`→`zh`、`zh-TW`→繁體中文），名稱表外的語言保留檔案宣告的代碼（首字大寫），`und`／`mul`／`zxx`／`mis` 視為沒有語言。編碼、解析度、聲道字樣不翻譯。
- 補充欄位（探測有值才送）：音軌 `ChannelLayout`、`BitDepth`（探測的每樣本位元數）；視訊 `Level`（探測原值，例如 HEVC 150、H.264 41）、`BitDepth`（由 Profile／HDR 推得，與 DeviceProfile 評估用的 `VideoBitDepth` 同一函式）、`AverageFrameRate`（`avg_frame_rate`）、`RealFrameRate`（`r_frame_rate`），四捨五入到小數三位。探測不記交錯掃描、像素格式與顯示長寬比：`IsInterlaced` 是 SDK 必填成員，一律為 false（上游未知時的預設）；`PixelFormat`、`AspectRatio` 不送（要送需探測升版，本階段不做）。字幕的 `IsTextSubtitleStream` 由格式決定，不論是否開啟直投；各軌 `BitRate` 超出 32 位元整數時省略。內嵌音軌 `Title`、字幕 `IsHearingImpaired` 見上節（B3）。

**外掛音軌（第 10 階段 B8，G16.4、G16.5）**

- 直投開啟時，外掛音軌列在 `MediaStreams`：`Type`=`Audio`、`IsExternal`=true、`SupportsExternalStream`=true、`Codec`（按需探測完成時為探測的編碼，否則為副檔名）、`Language`、`Title`、`IsDefault`、`Profile`、`ChannelLayout`、`Channels`、`SampleRate`、`BitRate`（探測完成才有）、Atmos 時 `AudioSpatialFormat`=`DolbyAtmos`，`DeliveryUrl`=`/Videos/{itemId}/{mediaSourceId}/Audio/{index}/Stream.{副檔名}`（相對網址，不含長期 token；開啟直投票據時末尾附 `?tag=<來源票據>`）。不設 `DeliveryMethod`（上游只為字幕定義）。
- 索引：接在所有內嵌流與外掛字幕之後，並在每個可 OCR 的點陣字幕（OCR 衍生 SRT 的編號：先內嵌 PGS／VobSub，再外掛 `.sup` 與已配對的 `.idx`，`domain.UpstreamOCRSlots`）之後，按儲存層固定順序（`domain.UpstreamExternalTracks`）；所以加入外掛音軌不會改變任何字幕的編號，OCR 結果出現與否也不會移動音軌編號。外掛點陣字幕的 OCR 位置（第 10 階段 B10）排在內嵌 OCR 位置之後，沒有外掛 `.sup`／`.idx` 的來源所有編號都與之前相同；有的來源只有外掛音軌的編號順延。外掛點陣字幕的 OCR 結果（標題「… (OCR)」、`Codec`=`srt`、`IsExternal`）只在完成後列出，`…/Subtitles/{index}/0/Stream.srt` 經 `ServeSidecarOCR` 投遞；外掛 `.sup`／`.idx` 本身照舊以原編號原樣直投。
- 上游本身只能經轉碼把外掛音軌合流，**這裡不合流、不 remux、不轉碼**：路由經 `ServeTrack` 原樣直投（Range、HEAD、限流、撤銷斷流同其他直投）。`format` 必須等於原檔副檔名（不分大小寫，不接受別名），`StartTimeTicks`／`StartPositionTicks` 非 0、指向內嵌音軌的索引（需要從容器分離）一律 409；轉換參數由 `GuardProduction` 先 409；不存在的索引、字幕索引回隱藏狀態；web 工作階段 401。多數上游客戶端可能不會使用音軌的 `DeliveryUrl`；會使用的客戶端選了外掛音軌，需自行與影片同步（擁有者驗證 D44）。
- `DefaultAudioStreamIndex`：使用者偏好或會話選軌指向外掛音軌時為它的編號；否則同前（偏好的內嵌音軌、預設旗標、第一條）。播放回報的 `AudioStreamIndex` 指向外掛音軌編號時記為該檔（`x:<軌 ID>`）的會話選軌（G20.4）。
- DeviceProfile：外掛音軌不影響來源是否列出。探測完成的外掛音軌會用 B7 同一個評估函式（`domain.DeviceProfileReasons`，把該檔當成來源唯一的音軌）判斷，客戶端宣告解不了（`DirectPlayProfiles` 的 `AudioCodec` 或 `VideoAudio` CodecProfiles 的音訊條件）時只在 info 日誌 `external audio unsupported by client` 記 `audio_codec_unsupported`（來源 ID 與串流編號），清單與 `DeliveryUrl` 不變，與字幕的處理相同；未探測的檔編碼未知，不判斷。
- 字幕預設選軌：其他條件都相同時外掛字幕優先於內嵌字幕（見[多版本](item-versions.md#音軌字幕偏好g165g204)的選軌規則），`DefaultSubtitleStreamIndex` 隨之改變。

**外掛字幕**

- 直投開啟時，`MediaSources[].MediaStreams` 列出外掛字幕：`Type`=`Subtitle`、`IsExternal`=true、`DeliveryMethod`=`External`、`SupportsExternalStream`=true、`Codec`（與自有 API、內嵌字幕相同的規範格式名：`srt`、`ass`、`ssa`、`webvtt`、`ttml`、`sami`、`microdvd`、`vobsub`、`pgs`，不是副檔名 `vtt`／`dfxp`／`smi`／`sub`／`idx`／`sup`；內容種類未判別的 `.sub` 才保留副檔名）、`Language`、`Title`、`IsDefault`、`IsForced`、`IsHearingImpaired`（SDH）、`IsTextSubtitleStream`（點陣的 `vobsub`／`pgs` 以外皆為 true，含 MicroDVD），`DeliveryUrl` 為上游格式 `/Videos/{itemId}/{mediaSourceId}/Subtitles/{index}/0/Stream.{副檔名}`（相對於客戶端設定的伺服器網址，**不含長期 token**；開啟直投票據時末尾附 `?tag=<來源票據>`，不帶憑證的播放器原樣使用即可，見「驗證」）。`Index` 依上游接在所有內嵌流之後，按儲存層固定順序編號。內嵌字幕標 `DeliveryMethod`=`Embed`。外掛音軌接在外掛字幕之後列出（見上節）。
- `GET`／`HEAD …/Subtitles/{index}/Stream.{format}`（及含 `{startPositionTicks}` 的形式）經 `ServeTrack` 原樣直投。`format`（或上游已過時的 query `format`）必須等於原檔副檔名或同一格式的別名（`vtt`／`webvtt`、`srt`／`subrip`），否則 409，不轉換字幕格式。`startPositionTicks` 或 query `StartPositionTicks` 非 0、`EndPositionTicks`、`AddVttTimeMap=true`（皆需改寫字幕時間）409；`index` 指向內嵌字幕時 409，除非擷取開啟且可用、該軌為 Matroska 內嵌 SubRip／ASS／SSA／WebVTT 且 `format` 是其自身格式，此時經 `ServeExtracted` 直投擷取快取的原樣副本（PlaybackInfo 對這些軌標 `DeliveryMethod`=`External` 並給 `DeliveryUrl`；`MediaAttachments` 列出附件與字型 `DeliveryUrl`）；不存在的索引回隱藏狀態。
- 非 UTF-8 文字字幕（G15.4，B5）：外掛 SubRip／ASS／SSA／WebVTT／SAMI／MicroDVD 的掃描字元集有把握且不是 UTF-8 時，同一個 `…/Subtitles/{index}/Stream.{format}` 改投 UTF-8 衍生副本（`Content-Type` 帶 `charset=UTF-8`），因為上游客戶端預期 UTF-8，給原檔多半亂碼；`Codec`、`DeliveryUrl` 與索引都不變。字元集無法判定、重新偵測不一致或替換字元超過 1% 時回退原檔並記日誌（只含軌 ID 與原因碼）；已是 UTF-8、TTML／DFXP 照舊原樣直投。這是字幕文字的字元集轉換、不是轉碼，原檔不動，副本在可重建快取（見[直投](direct-delivery.md#外挂文本字幕的-utf-8-衍生副本g154第-10-阶段-b5)）。真實客戶端顯示待擁有者驗證 D44。

**多分片版本（G21.1，上游 Jellyfin 模型）**

- 條目詳情（`GET /Items/{itemId}`）：預設版本是多分片版本時帶 `PartCount`（片數），`RunTimeTicks` 為各片總時長（與播放進度相同的合計時間軸）；單檔時省略 `PartCount`，與上游相同。`MediaSources` 只列版本（第一片），後續片不是版本。
- PlaybackInfo 指向第一片：版本的 `MediaSource` 就是第一片（`Id`、`RunTimeTicks`、串流描述都是第一片的）。
- **`GET /Videos/{itemId}/AdditionalParts`**：讀取身分同 PlaybackInfo（query `UserId`，自己或管理員）；條目以該身分授權查詢、來源以呼叫者的工作階段查詢，與 PlaybackInfo 完全相同，所以不存在與無權限一律回隱藏狀態（預設 404，回應相同）。回應是預設版本（與 PlaybackInfo 的第一個來源相同的排序）的第 2..n 片，每片一個 `BaseItemDto`：`Id` 與主條目相同（Jelee 的分片不是獨立條目），`MediaSources` 只有該片（可直投描述，`SupportsTranscoding`=false），`RunTimeTicks` 為該片時長。預設版本是單檔、或條目不是影片時回空列表。上游的分片是獨立條目；Jelee 以 `MediaSourceId`＝分片 ID 區分，客戶端以 `/Videos/{itemId}/stream?static=true&MediaSourceId=…` 或 PlaybackInfo 帶 `MediaSourceId` 播放各片。
- 播放回報：開始回報的 `MediaSourceId` 是後續片時，進度記在版本上、位置加上前面各片總時長（見[多版本](item-versions.md#多分片版本g211schema-106)）。
- 尚未用真實客戶端驗證（擁有者驗證 D39）：只用 `Id` 取 PlaybackInfo 的客戶端會再播一次第一片；把 `PlaybackPositionTicks` 當第一片位置的客戶端在第二片以後續播可能跳到片尾。

**音訊**：`/Audio/{itemId}/stream` 與 `.{container}` 已註冊，但目錄沒有音訊條目，驗證身分後一律回隱藏狀態（預設 404）；轉換參數仍先回 409。

### 播放狀態模組（G24.2、G23.2、G48.3）

隨媒體庫模組掛載。回報交給伺服器自己的進度緩衝（`app.Progress`，詳見[播放進度](playback-progress.md)）：不是每次回報寫一次資料庫，而是同一工作階段在兩次 flush 之間只保留最新狀態，每個 flush 間隔一個批次語句寫完。

- **`POST /Sessions/Playing`**（`PlaybackStartInfo`）、**`/Sessions/Playing/Progress`**（`PlaybackProgressInfo`）、**`/Sessions/Playing/Stopped`**（`PlaybackStopInfo`）：讀 `ItemId`、`MediaSourceId`（只在開始時、且是 ID 形態才用來選版本）、`PositionTicks`、`IsPaused`、`PlaySessionId`、`Failed`（停止時）、`AudioStreamIndex`／`SubtitleStreamIndex`（G20.4：客戶端目前播放的音軌／字幕，`-1` 為關閉字幕；與上次不同時記為該條目的會話選軌，只對這個版本、30 天內有效；之後同一使用者續播或再取 PlaybackInfo 時 `DefaultAudioStreamIndex`／`DefaultSubtitleStreamIndex` 先套用它。索引超出範圍或版本沒有該軌只略過選軌，不影響回報本身，也不改變投遞）；其他成員（音量、佇列、`Item`、`PlayMethod`、`MaxStreamingBitrate`…）忽略，投遞方式一律記為 direct。工作階段鍵是（使用者，`PlaySessionId`）；沒帶或格式不合時改用（目前 native 工作階段，`ItemId`）。重複的開始回報併入同一工作階段，重複的停止不再寫入。主體必須是 `application/json`（否則 415），`ItemId` 格式錯誤 400。**看不到的條目、不存在的條目、已結束的工作階段一律回 204 且不記錄**，所以這三條路由無法用來探測條目是否存在。緩衝已滿（`playback.maxSessions`）或資料庫不可用回 503。
- **`POST /Sessions/Playing/Ping?playSessionId=`**：更新最後回報時間，避免逾時關閉；缺 `playSessionId` 400，未知工作階段 204 不動作。
- **`POST`／`DELETE /UserPlayedItems/{itemId}`**（及舊式 `/Users/{userId}/PlayedItems/{itemId}`）：比照上游：標記已播放＝播放次數 +1、清除續播點、`LastPlayedDate`＝`datePlayed`（ISO 8601 或舊式 `yyyyMMddHHmmss`，UTC）或現在；標記未播放＝播放次數歸零、清除續播點。`userId` 規則同媒體庫模組（自己，或管理員代他人）。看不到或不存在回隱藏狀態。
- **`GET /UserItems/{itemId}/UserData`**（及 `/Users/{userId}/Items/{itemId}/UserData`）：單一條目的 `UserItemDataDto`；看不到回隱藏狀態。
- **收藏**：見下節。
- **`GET /UserItems/Resume`**（及 `/Users/{userId}/Items/Resume`）：有續播點且未播完的電影、劇集、家庭影片，最近播放的在前；支援 `StartIndex`、`Limit`（上限 500）、`IncludeItemTypes`／`ExcludeItemTypes`、`Fields`；`ParentId`、`MediaTypes`、`SearchTerm` 等其他篩選目前忽略。`RunTimeTicks` 取該使用者最近一次播放版本的時長（未探測則省略），`UserData.PlayedPercentage` 據此計算。**收回媒體庫授權後該條目立刻不再出現**（SQL 內套用授權，G48.3），恢復授權後續播點仍在。
- 播放中的進度最多延遲一個 flush 間隔才寫入資料庫；同一實例上的 `UserData` 讀取會疊加尚未 flush 的位置（只疊加到 SQL 判定可見的條目上），繼續觀看清單則在下次 flush 後更新。

#### 收藏（G24.2）

隨播放狀態模組掛載，與自有 API 的收藏（`PUT`／`DELETE /api/v1/items/{id}/favorite`、`GET /api/v1/users/me/favorites`，見[播放進度](playback-progress.md#收藏g242)）是同一份資料：網頁端收藏的條目在相容客戶端也顯示為收藏，反之亦然。

- **`POST`／`DELETE /UserFavoriteItems/{itemId}`**（及舊式 `/Users/{userId}/FavoriteItems/{itemId}`）：加入或移出收藏，回該條目的 `UserItemDataDto`（`IsFavorite` 為新狀態）。重複加入保留第一次的時間，移出不在收藏中的條目照樣回 200。任何條目類型（電影、劇集、季、單集、家庭影片）都可收藏；合集與播放清單不是目錄條目，回隱藏狀態。`userId` 規則同媒體庫模組。**看不到或不存在的條目回隱藏狀態且不寫入**，無法用來探測條目是否存在。
- 收藏屬於邏輯條目，所有版本共用；版本合併時任一邊的收藏都會成為合併結果的收藏，撤銷合併時還原。
- `UserData.IsFavorite` 出現在單一條目、列表、`Ids` 查詢、合集／清單成員與繼續觀看清單中。
- 收藏篩選見「媒體庫瀏覽模組」的 `IsFavorite`、`Filters`。**收回授權或隱藏條目後，收藏立刻不再出現在任何列表、也不再被報告為收藏**（SQL 內套用統一權限過濾），收藏列本身保留，恢復授權後回來。
- 沒有收藏的 Webhook 事件。

### 圖片模組（G24.2、G40.8、G48.3）

隨媒體庫模組掛載，且需要圖片功能（`JELEE_ENABLE_IMAGES`）；否則圖片路由回 404、所有條目的圖片 tag 為空。相容層不自己解碼、縮放或快取：解析參數後交給伺服器的圖片管線（`app.Images.Get`，與 `GET /images/{type}/{id}` 共用），處理上限、准入槽（滿載 503＋`Retry-After`）、逾時、處理前後兩次權限查驗、ETag、`If-None-Match` 304 都與 `/images` 相同，詳見[本地圖片](local-images.md#相容層圖片路由g242g408)。

**`GET`／`HEAD /Items/{itemId}/Images/{imageType}`、`/Items/{itemId}/Images/{imageType}/{imageIndex}`**

- `imageType`：上游 `ImageType` 名稱，大小寫不敏感。`Primary`、`Backdrop`、`Banner`、`Disc`、`Box`、`BoxRear`、`Menu`、`Chapter`、`Profile` 直接對應同名的 Jelee 圖片槽；`Logo`、`Art`、`Thumb` 先找同名槽，沒有可用圖片再找 `ClearLogo`、`ClearArt`、`Landscape`（上游把這三種存成前者，Jelee 依 G40.1 分開存）。`Screenshot` 沒有對應，視同沒有該圖。未知名稱（含 Jelee 的 `Fanart` 別名、數字）400。
- `imageIndex`：路徑或 query `ImageIndex`，非負十進位整數，否則 400；只有 `Backdrop`／`Chapter` 有非 0 的槽，其他類型帶非 0 或超過 9999 視同沒有該圖。
- 參數（名稱大小寫不敏感）：`Width`、`MaxWidth` 取其中最小的正值為寬度上限（高度同理），保持比例、不放大，超過 2048 降為 2048，之後仍受設定的輸出上限（預設 1024）約束；0 或空值視同未給，負數或非整數 400。`FillWidth` 與 `FillHeight` **同時**給時是填滿裁切（G40.6）：輸出就是這個框（比例不變地縮到其他寬高上限內），只取原圖中該比例的最大區域，位置依 `JELEE_IMAGE_CROP`（預設 `smart` 取細節最多處，`center` 置中，`off` 改回等比縮放）；只給其中一個時與 `Width` 一樣只當上限。`Quality` 0 為預設、超過 100 以 100 計。`Format` 必須是上游 `ImageFormat`（`Bmp`、`Gif`、`Jpg`、`Png`、`Webp`、`Svg`）否則 400：`Webp` 輸出 WebP（無損）、`Jpg` 輸出 JPEG，其餘與未給時用設定的預設格式（預設 JPEG）；伺服器沒開放的格式（`JELEE_IMAGE_OUTPUT_FORMATS` 不含 `webp`）也退回預設格式而不是失敗，以 `Content-Type` 為準。`PercentPlayed`、`UnplayedCount`、`Blur`、`BackgroundColor`、`ForegroundLayer` 只檢查數值格式後忽略（不疊加播放進度、不模糊）。`Tag` 為 1–128 位 hex 時交給管線比對，其他形式忽略；開啟直投票據時先取第一個點號之前的部分（列表的 tag 是 `<hex>.<圖片票據>`），關閉時照引入票據之前的方式整個比對，含點號的複合 tag 屬於其他形式。未列出的參數比照上游忽略，但轉換參數在邊界就是 409。
- 回應：與 `/images` 相同的 `image/jpeg` 或 `image/webp`、`Content-Length`、強 `ETag`、`Accept-Ranges: none`；`Tag` 等於原圖內容 SHA-256（即列表給出的 tag 的 hex 部分）時 `Cache-Control: private, max-age=31536000, immutable`，否則 `private, no-cache, must-revalidate`。上游為 `public`；這裡因為圖片需要驗證，一律 `private`，共用快取不得保存。`Vary` 列出相容層讀取憑證的四個標頭（`Authorization` 與三個舊標頭）；`api_key` 在 URL 裡，本身就是快取鍵的一部分。
- 錯誤：條目不存在、看不到、或可見但沒有該圖片，一律回隱藏狀態（預設 404，設定 403 時 403），空主體且標頭相同；管線無法使用的圖片 404、超過處理預算 413、格式不支援 415、滿載 503＋`Retry-After: 1`、資料庫或逾時 503。
- **驗證的取捨**：上游 `GetItemImage` 不要求登入，任何知道條目 ID 的人都能取圖。Jelee 要求 native 工作階段（標頭或 `api_key`／`ApiKey` query 皆可），或——請求完全不帶憑證時——同一工作階段簽發、放在列表圖片 tag 點號之後的短效圖片票據，並以該工作階段自己的媒體庫授權讀取。理由：G48.3 要求不可見條目的圖片不得外洩，而條目 ID 會出現在日誌、分享連結與客戶端快取裡，不能當成存取憑證；海報本身也可能透露受限媒體庫的內容。票據只出現在已過濾的列表裡，簽章綁定條目與工作階段，每次使用都重查授權，收回授權或撤銷工作階段立即失效，所以沒有放寬成匿名。Jellyfin Android TV 的 Coil 不帶驗證標頭，原本會 401、海報空白，現以票據解決（[ADR 0015](adr/0015-compat-delivery-tickets.md)）。

**列表的圖片 tag**

- `ImageTags`：每個上游類型（`Backdrop`、`Chapter` 除外）若有可用圖片，給一個 tag；`Logo`／`Art`／`Thumb` 依上面的回退順序取。`BackdropImageTags`：從 index 0 起連續存在的背景圖（遇到缺號即停，上限 32 張），客戶端以位置當 index，與 Jelee 的 index 一致。只列 Jelee 的 G40.1 類型中上游也有名稱者，不會出現上游客戶端無法解析的鍵。
- tag 取自 G40.10 選出的那一列：已讀取內容時是原圖 SHA-256（64 位小寫 hex，也是 `Tag` 長快取的條件）；尚未讀取內容的本地檔，是該列 ID、更新時間與檔案大小／修改時間的摘要。兩者都不含路徑或 URL，內容或來源一變 tag 就變。
- 開啟直投票據時，每個 tag 後面再接 `.` 與讀取身分所屬請求的工作階段為該條目簽發的圖片票據：`<64 位 hex>.<54 字元票據>`，共 119 字元，同一條目的所有 tag 共用一張票據。hex 部分的含義與長快取條件不變；票據部分每 24 小時換一次（有效 24～48 小時）。**取捨（擁有者決定 E23，待確認）**：所有相容客戶端（包括會帶標頭的）的圖片網址每天變一次，以網址為鍵的客戶端圖片快取壽命從一年降為一到兩天，每台裝置每天最多重新下載一次可見的海報；列表 JSON 每個 tag 多 55 字元（每頁 100 個條目約多 30 KB 未壓縮）。不接受時可關閉直投票據（見「掛載與開關」），代價是不帶憑證的客戶端又看不到海報。
- `PrimaryImageAspectRatio`：`Fields` 含 `PrimaryImageAspectRatio` 時（單一條目一律），以 Primary 圖已知的寬高計算；寬高未知時省略。
- `EnableImages=false` 時省略 `ImageTags`；`ImageTypeLimit`（每類型張數，0 代表都不要）與 `EnableImageTypes`（限定類型）比照上游 `DtoOptions.GetImageLimit`，背景圖張數為 0 時省略 `BackdropImageTags`。格式錯誤 400。
- **不會 N+1**：每次列表（`/Items`、`Ids`、`/UserItems/Resume`、單一條目）只對當頁的條目做一次批次讀取 `ItemImageSummaries`：一條 SQL 以 `DISTINCT ON` 選出每個槽的勝出列，授權（讀取身分的媒體庫授權、停用帳號）在同一條 SQL 內。媒體庫資料夾不查。
- **限制**：tag 只來自 `item_images` 資料表。目前掃描尚未把同目錄海報寫入 `item_images`（見 [本地圖片](local-images.md#尚未涵蓋)），只靠「媒體檔旁海報」回退的條目不會有 `Primary` tag，客戶端因此不會去要圖；直接要求 `Primary` 仍會經回退取得。

### 傳輸（G25.2）

- 相容層的 JSON 回應與自有 API 一樣經伺服器邊界的 gzip 壓縮（G11.7，`Accept-Encoding` 允許且回應達 1 KiB 門檻時）；上游 Jellyfin 也對 JSON 開回應壓縮，客戶端本來就會送 `Accept-Encoding: gzip`。原檔直投、外掛／內嵌／OCR 字幕、外掛音軌與圖片照舊不壓縮（內容型別白名單與 `Range`／`Accept-Ranges: bytes` 判斷都在邊界，相容層沒有另外的路徑）。
- **相容層的 JSON 不加 `ETag`、不處理 `If-None-Match`，維持 `Cache-Control: no-store`**（自有 API 的 JSON 驗證器見 [API 參考](api-reference.md#传输g252)）。理由：上游 JSON API 不送 `ETag`、不回 304，只有圖片與靜態檔案有條件請求，已知客戶端（jellyfin-web、Android、Swiftfin、Infuse、Kodi 外掛）都不依賴 JSON 驗證器，加上去只會讓少數 HTTP 堆疊在 304 時走沒測過的分支；相容層回應大多帶使用者狀態（`UserData`、續播點）或每次重算的 `PlaybackInfo`，驗證器命中率也低。圖片路由的 `ETag`／304 不受影響（見「圖片模組」）。
- 欄位選擇沿用上游的 `Fields` 參數（見「媒體庫瀏覽模組」），不接受自有 API 的 `fields`。

### 對客戶端的已知影響（G10.4）

能力宣告明確表示不轉碼、不提供 HLS／DASH、不提供 remux，`EncoderLocation`=`NotFound`。依賴伺服器轉碼的客戶端在無法直投的格式上會失敗，而不是降級；這是 G10 鐵律的預期結果。

### SDK 必填成員與伺服器探索（第 15 階段，G24.3、G24.5）

- Jellyfin Kotlin SDK（`org.jellyfin.sdk`，Jellyfin Android TV、官方 Android 與 Findroid 使用）以 kotlinx.serialization 解碼（`explicitNulls=false`、`coerceInputValues=true`、`ignoreUnknownKeys=true`）：不可為 null 又沒有預設值的成員是必填，缺少或為 null 時整個回應解碼失敗；必填列舉成員的未知值同樣失敗；`Int` 成員是 32 位元。相容層輸出的每個 DTO 都滿足 SDK 1.8.12（API 10.11.11）的必填成員，逐成員表見 `internal/adapter/compat/sdk_contract_test.go`，決定見 [ADR 0014](adr/0014-compat-wire-identity-and-sdk-contract.md)。
- 加入伺服器時 SDK 的 `RecommendedServerDiscovery` 讀 `/System/Info/Public`：`ProductName` 不是 `Jellyfin Server` 評為 BAD，`Version` 無法解析評為 BAD、低於 10.11.0 評為 OK；Android TV、官方 Android 與 Findroid 都只接受 GREAT／GOOD。相容層回 `Jellyfin Server` 與 `10.11.0`，評為 GOOD（`OutdatedServerVersion`，SDK 以 10.11.11 產生）。Swiftfin 不檢查 `ProductName`，只要求 `ServerName` 與 `Id`。
- 使用 SDK 1.9 以上（Jellyfin 12 API，例如 Findroid 主線）的客戶端要求伺服器 ≥ 12.0，並多一個必填成員 `MediaStream.IsOriginal`；相容層目前模擬 10.11 協定，這類客戶端會以 `UnsupportedServerVersion` 拒絕，不在本階段範圍。

### 契約與測試

- 黃金檔：`internal/adapter/compat/testdata/golden/`（`system_info_public.json`、`system_info.json`、`system_ping.json`、`users_authenticate_by_name.json`、`users_me.json`、`users_by_id_admin.json`、`library_user_views.json`、`library_user_views_admin.json`、`library_items.json`、`library_items_root.json`、`library_item_detail.json`、`library_item_folder.json`、`playback_info.json`、`playback_info_no_compatible.json`、`playback_info_codec_conditions.json`、`device_profile_matrix.json`、`library_items_images.json`、`library_item_detail_images.json`、`collections_user_views.json`、`collections_view_detail.json`、`collections_boxsets.json`、`collections_boxset_detail.json`、`collections_boxset_members.json`、`playlists_items.json`、`playlists_detail.json`、`shows_seasons.json`、`shows_episodes.json`、`shows_next_up.json`、`items_latest.json`、`playback_info_tickets.json`），以 `go test ./internal/adapter/compat -run 'TestGoldenResponses|TestAuthenticateByName$|TestCurrentUser|TestUserByID|TestUserViews|TestItems|TestItemByID|TestItemImageTags|TestPlaybackInfoAcceptsCapabilityDeclarations|TestPlaybackInfoRefusals|TestPlaybackInfoCodecConditions|TestDeviceProfileMatrix|Collection|BoxSet|Playlist|TestSeasons|TestEpisodes$|TestNextUp|TestLatest$|TestPlaybackInfoTicketsGolden' -update` 重產。`playback_info_tickets.json` 是固定時鐘 2026-10-07T10:30:00Z、沒有主金鑰時的直投票據版本，與 `playback_info.json` 只差 `ETag` 與 `DeliveryUrl` 的 `?tag=`（`TestPlaybackInfoTicketsGolden` 比對）。`playback_info.json` 同時是「帶真實客戶端形狀的 DeviceProfile（含 TranscodingProfiles、CodecProfiles、編碼清單）的 POST」、「GET」與「空主體 POST」三種請求的預期回應。`device_profile_matrix.json` 是 `testdata/profiles/` 五個仿客戶端 DeviceProfile（瀏覽器、Android ExoPlayer、Apple 原生播放器、mpv、近乎全收）對六種來源（HEVC 10-bit HDR10、DV 8.1＋TrueHD Atmos、DV 5 MP4、H.264＋PGS、H.264 4K60 Level 5.2、AV1 位元深度未知）的原因碼矩陣；範本依各客戶端公開的 profile 建構方式手寫，驗的是評估規則，不代表真實客戶端（真實客戶端見 D44）。`FuzzDeviceProfileDeclaration` 對 DeviceProfile 解析與評估做模糊測試。
- SDK 契約（`sdk_contract_test.go`）：`TestGoldenResponsesDecodeWithSDK` 依 SDK 1.8.12 模型表逐檔、逐層（陣列與巢狀物件）檢查全部黃金檔：必填成員存在且不為 null、型別正確、必填列舉為已知值、`Int` 成員在 32 位元內、UUID 成員為 32 位小寫 hex；新黃金檔必須登記模型或豁免理由（最新加入的陣列回應登記為 `List<BaseItemDto>`，逐元素檢查，`TestSDKListModel` 鎖住），`checkGolden`／`TestGoldenResponses` 在比對或 `-update` 寫入前先做同樣檢查，有問題即停止。`TestGoldenResponsesCoverSDKModels` 要求每個模型至少出現在一個黃金檔（預設電影因此帶兩個章節），否則須在 `goldenUncovered` 註明由哪些測試涵蓋；`TestSDKRequiredMembersAreUnconditional` 以各 DTO 的零值確認必填成員不會被省略；`TestPublicSystemInfoPassesSDKDiscovery` 重演 SDK 伺服器探索的評分；`TestMediaSourceDropsOutOfRangeBitRates`、`TestKotlinIntRange` 確認超出 32 位元的位元率被省略；`TestTextSubtitleFlagFollowsFormat` 確認 `IsTextSubtitleStream` 不受直投開關影響。
- 播放模組單元測試（`playback_test.go`，用真的 `media.Handler` 與暫存檔）：能力聲明不觸發 409、而同一聲明在串流路由與 `GuardProduction` 上仍是 409；PlaybackInfo 上真正的轉換參數（query、主體頂層、巢狀）409 且不查目錄；直投判定逐項（容器、編碼、別名、數值型別、位元率三個來源與優先順序、`EnableDirectPlay`、`MediaSourceId`、未探測來源）；`Static` 直投 SHA-256 一致、`api_key`、Range 206 精確位元組、HEAD；串流與字幕的每一種轉換要求 409 且沒進直投模組；字幕格式／時間位移／內嵌字幕 409；音訊 404；沒有直投模組時路由不存在。`internal/adapter/media` 的 `TestPlaybackInfoGuardSeparatesDeclarations` 對 `transformParams` 每一項（不在聲明清單者）逐一驗證 query、主體頂層、巢狀與宣告成員底下都仍被拒。
- 圖片模組單元測試（`images_test.go`）：參數解析（最小上限、2048 上限、0 視同未給、品質範圍、`Format` 名稱、`Tag` 形式、效果參數語法）；經管線的請求內容與 actor、大小寫、HEAD、`api_key`、`Logo`→`ClearLogo` 回退、最終錯誤不再嘗試下一槽、各錯誤對應；看不到、不存在、不可能存在的槽三者回應與標頭相同（404 與 403 兩種設定）；**守衛分離**：圖片路由的尺寸參數不觸發 409，但 `VideoCodec`、`MaxStreamingBitrate`、`SegmentContainer`、`Static=false`、`<codec>-level`… 仍 409，而影片／音訊串流、PlaybackInfo、單一條目與圖片路徑的 POST 帶 `Width`／`MaxWidth`／`MaxHeight` 仍 409；列表 tag 的黃金檔、每次列表一次批次讀取、`EnableImages`／`ImageTypeLimit`／`EnableImageTypes`、資料夾不查、讀取身分。`internal/adapter/media` 的 `TestImageGuardReadsOnlyImageMembers` 對每個圖片成員的各種拼法驗證只在 `GuardImage` 放行、`GuardProduction` 仍拒絕尺寸成員，並對 `transformParams` 其餘每一項驗證 `GuardImage` 仍拒絕。
- 真 PG：`TestCompatImagesPostgres` 以真實 `item_images` 與授權驗證：五部電影的列表只執行一條讀 `item_images` 的 SQL（以 pgx tracer 計數）、各自的 `Primary` tag 正確、本地列勝過遠端列、背景圖與 `ClearLogo` 回退、長寬比；B 的系列圖片 tag 不出現在 A 的任何回應；有權限可取圖且尺寸參數送到管線、HEAD＋`api_key`、304；無權限、不存在、可見但無此圖三者回應相同（404 與 403 設定）；匿名與 web 工作階段 401；串流帶 `MaxWidth` 仍 409、圖片帶 `VideoCodec` 409；更新原圖內容後列表 tag 變、ETag 變、舊 ETag 不再 304、舊 tag 失去長快取；收回授權後圖片與 tag 立即消失。`internal/adapter/postgres` 的 `TestItemImageSummariesSelectAndAuthorize` 驗證選列順序（鎖定 > local > NFO > remote、未讀內容的本地檔可用、無內容的 URL 不可用）、`Chapter` 與超過上限的背景圖不列、未授權與停用帳號看不到、輸入檢查。
- 短效直投票據（[ADR 0015](adr/0015-compat-delivery-tickets.md)）：`ticket_test.go` 鎖住格式（長度 75／54、字元集、週期對齊、不含權杖與摘要片段）、逐位元組竄改、換 pepper／權杖／條目、編碼變形與到期窗口（含「未來」票據）；`ticket_delivery_test.go` 以假工作階段查詢重放 Android TV 的無標頭請求（串流＋Range 206、完整 200、HEAD、ass／srt／外掛音軌／擷取字幕／字型附件 200、`Authenticate` 不被呼叫）、`AdditionalParts` 的第 2 分片帶自己的來源票據並以它取得第 2 分片的原檔（分片 1 與分片 2 的票據互不通用，省略 `MediaSourceId` 的預設版本也不接受分片 2 的票據）、逐項拒絕（過期、竄改、跨條目、跨來源、預設版本不符、兩個 `tag`、錯範圍、撤銷、web、分享訪客、其他工作階段，格式與綁定失敗不查詢；503、403、429＋`Retry-After`）、憑證優先、票據不能用在 JSON 路由（`TestDeliveryTicketsOnlyOnDeliveryRoutes` 在所有模組開啟時逐條走訪全部路由：只有直投路由的 GET／HEAD 接受其範圍的票據，其他路由對只帶票據的請求與完全不帶憑證的請求回應相同、不查詢工作階段，公開路由以外一律 401，也不寫入任何資料）、沒有票據設定時線上格式不變（`AdditionalParts` 也不帶 `ETag`；帶憑證送複合圖片 tag 也不取內容 tag），以及圖片複合 tag（無標頭 200、管線收到 hex tag、跨條目與 49 小時後 401、看不到的條目回隱藏狀態）。`playback_test.go` 的 `TestVideoStreamAcceptsKotlinSDKStreamURL` 帶標頭重放 SDK 的直投網址（含 `enableAudioVbrEncoding=true`）。真 PG：`TestCompatDeliveryTicketsPostgres` 以 Android TV 的登入標籤與 DeviceProfile 走完整流程並涵蓋多實例、主金鑰不同、時鐘 +25 小時、偽造簽章不移動 `last_seen_at`、收回授權 404、客戶端管控 403、登出 401、播放中登出斷流與關閉開關的實例；`TestCompatImagesPostgres` 驗證無標頭以複合 tag 取海報仍是長快取、A 的票據取不到 B 的條目，關閉開關的實例列表只有 hex tag、帶憑證送複合 tag 是 `private, no-cache, must-revalidate`、不帶憑證 401；`internal/adapter/postgres` 的 `TestTicketSessionIntegration` 驗證以 ID 查詢的工作階段條件與最後使用紀錄。
- OpenAPI：相容路由不屬於自有 API，在 `openapi_contract_test.go` 的 `undocumentedRoutes` 以理由豁免，不寫入 `api/openapi.json`；`leakRouteTable` 已逐條登記。
- 合集與播放清單單元測試（`collections_test.go`，假服務依原生規則判定可見與擁有者）：`BoxSet` 列表（忽略 `ParentId`、管理員不列空合集、排序／分頁／搜尋／排除、與其他類型混用時忽略）、虛擬資料夾（ID 穩定且依伺服器 ID 而異、無內容時不列）、合集詳情與成員（類型過濾、看不到成員的合集與不存在回應及標頭相同、403 設定）、`Ids` 查合集與清單、清單項目與 `PlaylistItemId`、成員與項目中季與單集的編號、影集與季（每頁一次批次讀取，只有電影的頁面不多讀）、他人私人清單與不存在相同；建立（JSON 與 query 兩種形式、`Users` 忽略、私人預設、代他人 403、各種 400／413／415、看不到的條目回隱藏狀態且刪回清單）、加入／移除／移動的擁有者規則與位置換算；管理員代他人讀取時不呼叫合集服務。
- 真 PG：`TestCompatCollectionsPostgres` 以外洩測試的固定資料（混合合集、只有隱藏條目的合集、含看得到與看不到條目的公開清單）在全部七種隱藏機制下驗證：`BoxSet`／`Playlist` 列表、`ChildCount`、成員、清單項目、`Ids`、單筆與 `/UserViews` 都不含隱藏標記；只有隱藏成員的合集與不存在回應相同；加入看不到的條目與不存在相同、看不到的項目無法移動或移除；分享訪客 401。媒體庫授權機制下另驗證擁有者規則（他人公開清單可讀不可改、私人清單對他人與管理員皆隱藏）、建立（私人、帶看不到條目時不留下清單）、附加、移動（含移到最後）、移除後的實際順序。
- 劇集模組單元測試（`shows_test.go`）：季的編號排序查詢、特別篇與鄰近過濾、可見非影集回空列表、看不到與不存在回應及標頭相同（404 與 403 設定）；單集的成員對應（`seasonId` 優先於 `season`、`startItemId`、`adjacentTo`、分頁與只回總數）與不送出查詢的答覆；接著看的成員對應（`enableResumable` 預設 true、`nextUpDateCutoff` 兩種格式、`parentId` 為庫／影集／季）；最新加入的陣列回應、預設只列未播放、分組與 `ChildCount`、`limit`×5、舊路由、`parentId` 規則、影集查不到時退回單集；`TestLatestGroups`、`TestAdjacentItems` 鎖住分組與鄰近的純函式；`TestItemDtoShowMembers` 鎖住各類型帶哪些成員（`IndexNumber` 0 會輸出、`IndexNumberEnd` 只在大於集號時）。
- 真 PG：`TestCompatShowsPostgres` 以媒體庫測試的兩個使用者驗證：B 的季與單集依編號排序且成員齊全（含直接掛影集的特別篇、季內列表、`startItemId`）、`/Items` 的影集子項也依編號排序、`Fields=DateCreated`；接著看依 B 的播放紀錄給下一集；最新加入把兩集未播放單集合併為影集並帶 `ChildCount`，`groupItems=false`、`isPlayed=true` 與舊路由；A 對 B 的影集一律 404、接著看與最新加入不含 B 的任何標記、讀作 B 為 403；管理員讀作 B 看到 B 的；對 B 的影集加 `hide`、對一集加 `allow` 後，季與單集回隱藏狀態、接著看為空，單獨可見的那一集在最新加入中不帶影集與季。
- 真 PG：`TestCompatSessionKindsPostgres` 驗證 native 可用、web（標頭、query、cookie）與已撤銷的 native 都回 401。
- 真 PG：`TestCompatUsersPostgres` 驗證未開 `allowNative` 時 403 並寫 `login.native_denied`、不簽發；密碼錯與帳號不存在回應相同；開啟後登入簽發 native 工作階段（寫 `session.created`、自有 API 可列出 client 標籤並可直投）；`/Users/Me`、`/Users/{id}` 自己／他人／管理員；`/Users/Public` 為 `[]`；Logout 只撤銷目前工作階段、舊 token 在兩邊皆 401；相容入口五次失敗後兩個入口都被鎖定且失敗審計含用戶端位址。`TestCompatLoginSharesRateLimitPostgres` 驗證相容登入與原生登入雙向共用名稱限速桶。
- 真 PG：`TestCompatLibraryPostgres` 用兩個使用者、兩個不同授權的媒體庫驗證：各自只看到自己的庫；以 parent、Ids、類型、搜尋或單筆查詢都碰不到對方的庫與條目（不存在與無權限回應相同）；分頁串接等於完整排序、超出結尾保留總數；名稱／年份／上映日期排序與空值位置；搜尋萬用字元按字面；影集／季的子項與遞迴；詳情的直投來源（`SupportsTranscoding`／`SupportsDirectStream` 為 false、不含路徑）；收回授權立即生效；設定 403 時隱藏與不存在皆 403。
- 存取外洩：`leakRouteTable` 已登記六條媒體庫路由、劇集模組 5 條路由（季與單集以 ID 查詢模式含管理員對照——可見對照是可見電影，回空列表；最新加入兩條以列表模式；接著看以理由豁免，由 `TestCompatShowsPostgres` 覆蓋）、播放模組全部 19 條路由（PlaybackInfo、`AdditionalParts`、影片串流、字幕、外掛音軌以 ID 查詢模式；音訊條目以無媒體模式）、圖片模組 4 條路由（ID 查詢模式，含管理員對照）與播放清單 5 條路由（項目列表以列表模式含管理員對照，寫入以理由豁免並由 `TestCompatCollectionsPostgres` 覆蓋），三種隱藏狀態都跑，外洩標記同時比對帶連字號與相容層 32 位 hex 兩種 ID 形態。
- 播放狀態：`internal/adapter/media` 的 `TestPlaybackReportGuardReadsBodyAsState` 鎖住回報主體只做語法檢查、而路徑／query／表單與 `GuardProduction` 不變；真 PG `TestProgressHTTPPostgres` 以真實客戶端形狀的主體（含 `MaxStreamingBitrate`、`PlayMethod`、`NowPlayingQueue`）走開始 → 進度 → Ping → `Items/{id}` 的 UserData（含未 flush 的位置）→ 停止 → `UserItems/Resume`、舊式 Resume 與 `Items` 列表的續播點 → 看不到的條目回報 204 但不記錄、UserData 與標記回隱藏狀態 → 標記已播放／未播放；存取外洩表登記全部 12 條播放狀態路由（回報以理由豁免，其餘以 ID 查詢與列表模式跑三種隱藏狀態，續播清單的固定資料同時含看得到與看不到的條目）。
- 真 PG：`TestCompatPlaybackPostgres` 走完整流程：相容登入 → 瀏覽 → 帶 DeviceProfile 的 PlaybackInfo（只列直投、除固定的 `TranscodingSubProtocol`=`http` 外無轉碼欄位、外掛字幕 `DeliveryUrl`）→ 不可直投回 `NoCompatibleStream` → 串流 4 MiB 原檔 SHA-256 一致（標頭與 `api_key` 兩種憑證）、Range、HEAD → 字幕原樣 → 各種轉換要求 409 `transcode_disabled` → web 工作階段（標頭與 `api_key`）401 → 真 TCP 上限速播放中登出，串流在數秒內被切斷且未送完、舊 token 401、另一個工作階段不受影響。

### 需要真實客戶端驗證（G24.5）

Jellyfin Android TV（[D13](owner-verification-queue.md)）：本階段修正 `ProductName`（[ADR 0014](adr/0014-compat-wire-identity-and-sdk-contract.md)）、SDK 預設的 `enableAudioVbrEncoding=true` 與不帶憑證的串流、字幕、海報（短效直投票據，[ADR 0015](adr/0015-compat-delivery-tickets.md)）之後，加入伺服器、起播、拖動、外掛字幕與海報都需以實機（0.19.x）重跑；目前只有逐字重放其請求的自動測試。

以下尚未用真實客戶端驗證，不能宣稱可用：Findroid、Swiftfin、Infuse、官方 Web 與 Android 客戶端能否在 `/compat` 登入後起播、Seek（Range）是否順暢、外掛字幕能否載入（`DeliveryUrl` 帶短效直投票據，原樣使用即可；不回送 `ETag`、自行組字幕網址又不帶憑證的客戶端仍會 401）、各客戶端送的 DeviceProfile 是否被判為可直投（CodecProfiles 已評估，但 `RefFrames`、`IsInterlaced` 等探測不記錄的屬性不評估，仍可能「判可直投但客戶端解不了」，見 D44）、`NoCompatibleStream` 的錯誤呈現、以及 `MaxStreamingBitrate` 低於來源位元率時的行為。官方 Web 在瀏覽器中執行，請求會帶 `Origin`，依層邊界規則一律 403，預期無法使用。

圖片同樣尚未用真實客戶端驗證：各客戶端取圖時是否帶驗證標頭、`api_key`，或原樣使用列表的複合 tag（不帶憑證時靠 tag 內的圖片票據，Jellyfin Android TV 需以實機重跑，見 D13／D16）；是否接受 119 字元、含點號的 `<hex>.<票據>` tag 與 JPEG 回應（即使要求 `Format=Webp`）；圖片網址每天更換後的客戶端快取行為（E23）；`Logo`／`Thumb` 回退後的顯示；以位置取背景圖是否正確；`PrimaryImageAspectRatio` 缺少時的版面；`private` 長快取在客戶端的實際命中；以及只有「媒體檔旁海報」、尚未寫入 `item_images` 的條目在客戶端沒有海報的情況。

播放狀態同樣尚未用真實客戶端驗證：各客戶端是否帶 `PlaySessionId`／`ItemId`、回報頻率、停止後客戶端畫面上的續播點與「已播放」是否立即更新、「繼續觀看」列是否出現且進度條正確（`PlayedPercentage` 依賴已探測的時長）、斷線後重連是否接回同一工作階段、Seek 後的進度是否正確。

收藏同樣尚未用真實客戶端驗證（[D46](owner-verification-queue.md)）：各客戶端用新式或舊式路由、「我的最愛」頁的查詢參數（常帶 `SortBy=DateCreated`，現依加入時間排序）、愛心狀態是否立即更新。

劇集模組與最新加入同樣尚未用真實客戶端驗證：各客戶端的影集頁季列表、季頁單集、自動播下一集（依 `SeriesId` 與 `IndexNumber`）、首頁「接著看」與「最新加入」列，以及 Kodi 外掛的電視同步能否依 `ParentIndexNumber`／`IndexNumber` 正確歸位。

合集與播放清單同樣尚未用真實客戶端驗證：各客戶端是否以 `IncludeItemTypes=BoxSet`、`ParentId=虛擬資料夾` 或 `/UserViews` 的 `boxsets`／`playlists` 資料夾找合集與清單；沒有海報時的顯示；清單畫面是否依 `PlaylistItemId` 移除與排序（部分客戶端可能送條目 ID，已兼容）；建立清單時是否依賴 `IsPublic` 預設公開或 `Users` 分享；加入影集時上游會展開為單集而這裡回 400 的呈現；`ChildCount` 與實際可見數一致時客戶端的計數顯示。
