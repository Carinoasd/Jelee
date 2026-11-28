// Package i18n provides the four supported server error-message locales.
package i18n

import "strings"

// Message translates a public error code. fallback must be a static, safe
// public message, never an underlying database or filesystem error string.
// This function performs no interpolation of request-controlled values.
func Message(code, acceptLanguage, fallback string) string {
	if message, ok := messages[Locale(acceptLanguage)][code]; ok {
		return message
	}
	return fallback
}

// The catalog is package-private and is never modified after initialization.
// Keep complete phrases together so their grammar is not assembled at runtime.
var messages = map[string]map[string]string{
	"en-US": { //nolint:gosec // G101: translated messages, not credentials
		"image_busy":                 "Image processing is busy. Try again later.",
		"image_unavailable":          "Image is unavailable.",
		"image_too_large":            "Image exceeds the processing limit.",
		"image_unsupported":          "Image format is not supported.",
		"metadata_unavailable":       "Metadata provider is unavailable. Try again later.",
		"feature_removed":            "Discovery, live TV, recordings and channels are not supported.",
		"nfo_disabled":               "NFO validation is disabled for this library.",
		"ignore_unavailable":         "Ignore scanning is unavailable.",
		"nfo_reader_unavailable":     "NFO validation is unavailable.",
		"nfo_write_disabled":         "NFO writing is not enabled for this library.",
		"nfo_cache_capacity":         "NFO cache capacity reached.",
		"nfo_identity_mismatch":      "NFO validation version changed. Retry the job.",
		"nfo_invalidated":            "NFO validation scope changed. Retry the job.",
		"probe_disabled":             "Media probing is disabled.",
		"probe_runtime_unavailable":  "Media probing is unavailable. Check the isolated runtime.",
		"probe_cache_capacity":       "Probe cache capacity reached.",
		"probe_identity_mismatch":    "Probe tool identity changed. Retry the job.",
		"probe_invalidated":          "Probe scope changed. Retry the job.",
		"scan_unavailable":           "Scan root is unavailable.",
		"subtitle_cache_unavailable": "The subtitle extraction cache is not configured on this server.",
		"schedule_kind_not_allowed":  "This job kind cannot be scheduled.",
		"scan_limit":                 "Scan resource limit reached.",
		"job_queue_full":             "Job queue capacity reached. Try again later.",
		"job_busy":                   "This library already has an active job.",
		"jobs_busy":                  "Job service is busy. Try again later.",
		"metrics_busy":               "Metrics service is busy. Try again later.",
		"account_busy":               "Account service is busy. Try again later.",
		"forbidden":                  "Operation is not permitted.",
		"client_blocked":             "This client is not allowed to access the server.",
		"devmode_inactive":           "Developer mode is not active.",
		"devmode_toggle_unavailable": "This developer mode option is not available in this build.",
		"log_component_mandatory":    "The audit and security logs cannot be lowered or disabled.",
		"confirmation_required":      "This operation is dangerous and needs an explicit confirmation.",
		"client_pending_approval":    "This client is waiting for administrator approval.",
		"client_read_only":           "This client may only read.",
		"share_forbidden":            "A share link does not allow this operation.",
		"share_playback_disabled":    "This share link does not allow playback.",
		"share_read_only":            "This share link is read-only.",
		"share_unavailable":          "This share link is unknown, revoked or expired.",
		"client_rate_limited":        "Too many requests from this client. Try again later.",
		"conflict":                   "Resource conflicts with existing state.",
		"last_admin":                 "An active administrator must remain.",
		"user_group_in_use":          "A client control rule is scoped to this user group. Change or delete the rule first.",
		"session_limit":              "Active session limit reached.",
		"native_login_disabled":      "Native device login is not enabled for this account.",
		"app_password_required":      "Two-factor authentication is enabled for this account. Sign in on this device with an application password created in the web interface.",
		"invalid_two_factor_code":    "The verification code or recovery code is incorrect or was already used.",
		"login_challenge_invalid":    "The sign-in step expired or was already used. Sign in again with your password.",
		"two_factor_unavailable":     "Two-factor authentication is unavailable: the server has no master key configured.",
		"invalid_password":           "Current password is incorrect.",
		"custom_css_rejected":        "Custom CSS was refused: it contains markup, escapes, control characters or unbalanced blocks, or is too long.",
		"version_identity_conflict":  "Items name different works: their external IDs or episode numbers disagree.",
		"version_merge_incompatible": "Items cannot be combined: they differ in kind, library or series, hold other items, or the version is the only one.",
		"version_undo_unavailable":   "This operation can no longer be undone, or a later one must be undone first.",
		"version_item_busy":          "The item is being played or processed. Try again later.",
		"auth_rate_limited":          "Too many authentication attempts. Try again later.",
		"request_timeout":            "Request was cancelled or timed out.",
		"processing_timeout":         "Request processing exceeded the server time limit.",
		"rate_limited":               "Too many requests. Try again later.",
		"not_ready":                  "Service is not ready.",
		"setup_required":             "Initial setup has not been completed.",
		"setup_completed":            "Initial setup is already complete.",
		"setup_token_invalid":        "Setup token is missing or invalid.",
		"setup_validation_failed":    "Setup input needs correction.",
		"setup_step_order":           "This setup step is not the current step.",
		"playback_busy":              "Playback reporting is busy. Try again later.",
		"stats_export_limit":         "Export exceeds the row limit. Narrow the range.",
		"internal_error":             "Request could not be completed.",
		"invalid_host":               "Host is not allowed.",
		"not_found":                  "Resource was not found.",
		"authentication_required":    "Authentication is required.",
		"invalid_request":            "Request is invalid.",
		"web_playback_disabled":      "This session cannot play media.",
		"webhook_target_denied":      "Webhook URL must be HTTPS to an allowed public host.",
		"csrf_failed":                "Security token is missing or invalid. Reload the page and try again.",
		"transcode_disabled":         "Only original direct delivery is supported.",
		"stream_limit":               "Stream concurrency limit reached.",
		"user_stream_limit":          "Concurrent playback limit for this account reached.",
		"device_stream_limit":        "Concurrent playback limit for this device reached.",
		"lookup_timeout":             "Media lookup timed out.",
		"method_not_allowed":         "Method is not supported.",
		"invalid_range":              "Range cannot be satisfied.",
		"precondition_failed":        "Precondition failed.",
		"body_too_large":             "Request body exceeds the limit.",
		"unsupported_media_type":     "Request content type is not supported.",
	},
	"zh-CN": { //nolint:gosec // G101: translated messages, not credentials
		"image_busy":                 "图片处理繁忙，请稍后重试。",
		"image_unavailable":          "图片暂时不可用。",
		"image_too_large":            "图片超过处理上限。",
		"image_unsupported":          "不支持此图片格式。",
		"metadata_unavailable":       "元数据来源暂时不可用，请稍后重试。",
		"feature_removed":            "不支持设备发现、直播电视、录制和频道。",
		"nfo_disabled":               "此媒体库尚未启用NFO校验。",
		"ignore_unavailable":         "忽略规则扫描暂时不可用。",
		"nfo_reader_unavailable":     "NFO校验暂时不可用。",
		"nfo_write_disabled":         "此媒体库未启用NFO写回。",
		"nfo_cache_capacity":         "NFO缓存容量已达上限。",
		"nfo_identity_mismatch":      "NFO校验版本已改变，请重试任务。",
		"nfo_invalidated":            "NFO校验范围已改变，请重试任务。",
		"probe_disabled":             "媒体探测尚未启用。",
		"probe_runtime_unavailable":  "媒体探测不可用，请检查隔离运行环境。",
		"probe_cache_capacity":       "探测缓存容量已达上限。",
		"probe_identity_mismatch":    "探测工具身份已改变，请重试任务。",
		"probe_invalidated":          "探测范围已改变，请重试任务。",
		"scan_unavailable":           "无法访问扫描根目录。",
		"subtitle_cache_unavailable": "此服务器没有配置字幕提取缓存。",
		"schedule_kind_not_allowed":  "此任务类型不能排程。",
		"scan_limit":                 "扫描资源数量已达上限。",
		"job_queue_full":             "任务队列已满，请稍后重试。",
		"job_busy":                   "此媒体库已有正在等待或执行的任务。",
		"jobs_busy":                  "任务服务繁忙，请稍后重试。",
		"metrics_busy":               "指标服务繁忙，请稍后重试。",
		"account_busy":               "账户服务繁忙，请稍后重试。",
		"forbidden":                  "不允许执行此操作。",
		"client_blocked":             "此客户端不允许访问服务器。",
		"devmode_inactive":           "开发者模式未开启。",
		"devmode_toggle_unavailable": "此构建不提供该开发者模式选项。",
		"log_component_mandatory":    "审计日志与安全日志不能调低或关闭。",
		"confirmation_required":      "这是危险操作，需要明确确认。",
		"client_pending_approval":    "此客户端正在等待管理员批准。",
		"client_read_only":           "此客户端只能读取。",
		"share_forbidden":            "分享链接不允许此操作。",
		"share_playback_disabled":    "此分享链接不允许播放。",
		"share_read_only":            "此分享链接为只读。",
		"share_unavailable":          "此分享链接不存在、已撤销或已过期。",
		"client_rate_limited":        "此客户端的请求过于频繁，请稍后重试。",
		"conflict":                   "资源与现有状态冲突。",
		"last_admin":                 "必须保留一名启用的管理员。",
		"user_group_in_use":          "有客户端管控规则以此用户组为作用范围。请先修改或删除该规则。",
		"session_limit":              "有效会话数量已达上限。",
		"native_login_disabled":      "此账户未启用原生设备登录。",
		"app_password_required":      "此账户已启用双因素验证。请在此设备上使用在网页端创建的应用专用密码登录。",
		"invalid_two_factor_code":    "验证码或恢复码不正确，或已被使用。",
		"login_challenge_invalid":    "登录步骤已过期或已被使用，请重新输入密码登录。",
		"two_factor_unavailable":     "双因素验证不可用：服务器未配置主密钥。",
		"invalid_password":           "当前密码不正确。",
		"custom_css_rejected":        "自定义 CSS 被拒绝：其中含有标记、转义、控制字符或未闭合的区块，或超出长度上限。",
		"version_identity_conflict":  "条目指向不同作品：外部 ID 或集数不一致。",
		"version_merge_incompatible": "条目无法合并：类型、媒体库或剧集不同，含有子条目，或该版本是唯一版本。",
		"version_undo_unavailable":   "此操作已无法撤销，或须先撤销之后的操作。",
		"version_item_busy":          "条目正在播放或处理中，请稍后再试。",
		"auth_rate_limited":          "身份验证尝试过于频繁，请稍后重试。",
		"request_timeout":            "请求已取消或超时。",
		"processing_timeout":         "请求处理超过服务器时限。",
		"rate_limited":               "请求过于频繁，请稍后重试。",
		"not_ready":                  "服务尚未就绪。",
		"setup_required":             "尚未完成初始引导。",
		"setup_completed":            "初始引导已完成。",
		"setup_token_invalid":        "引导令牌缺失或无效。",
		"setup_validation_failed":    "引导输入需要修正。",
		"setup_step_order":           "该引导步骤不是当前步骤。",
		"playback_busy":              "播放进度上报繁忙，请稍后再试。",
		"stats_export_limit":         "导出超过行数上限，请缩小范围。",
		"internal_error":             "无法完成请求。",
		"invalid_host":               "不允许使用此主机名。",
		"not_found":                  "找不到该资源。",
		"authentication_required":    "请先登录。",
		"invalid_request":            "请求无效。",
		"web_playback_disabled":      "此会话不能播放媒体。",
		"webhook_target_denied":      "Webhook 地址必须是指向允许的公网主机的 HTTPS 地址。",
		"csrf_failed":                "安全令牌缺失或无效，请重新加载页面后再试。",
		"transcode_disabled":         "仅支持原始文件直投。",
		"stream_limit":               "同时播放数量已达上限。",
		"user_stream_limit":          "此账户的同时播放数量已达上限。",
		"device_stream_limit":        "此设备的同时播放数量已达上限。",
		"lookup_timeout":             "媒体查询超时。",
		"method_not_allowed":         "不支持此请求方法。",
		"invalid_range":              "无法提供请求的字节范围。",
		"precondition_failed":        "请求的前置条件未满足。",
		"body_too_large":             "请求正文超出大小限制。",
		"unsupported_media_type":     "不支持此请求内容类型。",
	},
	"zh-TW": { //nolint:gosec // G101: translated messages, not credentials
		"image_busy":                 "圖片處理繁忙，請稍後重試。",
		"image_unavailable":          "圖片暫時無法使用。",
		"image_too_large":            "圖片超過處理上限。",
		"image_unsupported":          "不支援此圖片格式。",
		"metadata_unavailable":       "中繼資料來源暫時無法使用，請稍後重試。",
		"feature_removed":            "不支援裝置探索、直播電視、錄製與頻道。",
		"nfo_disabled":               "此媒體庫尚未啟用NFO驗證。",
		"ignore_unavailable":         "忽略規則掃描暫時無法使用。",
		"nfo_reader_unavailable":     "NFO驗證暫時無法使用。",
		"nfo_write_disabled":         "此媒體庫未啟用NFO寫回。",
		"nfo_cache_capacity":         "NFO快取容量已達上限。",
		"nfo_identity_mismatch":      "NFO驗證版本已改變，請重試工作。",
		"nfo_invalidated":            "NFO驗證範圍已改變，請重試工作。",
		"probe_disabled":             "媒體探測尚未啟用。",
		"probe_runtime_unavailable":  "媒體探測無法使用，請檢查隔離執行環境。",
		"probe_cache_capacity":       "探測快取容量已達上限。",
		"probe_identity_mismatch":    "探測工具身分已變更，請重試任務。",
		"probe_invalidated":          "探測範圍已變更，請重試任務。",
		"scan_unavailable":           "無法存取掃描根目錄。",
		"subtitle_cache_unavailable": "此伺服器沒有設定字幕擷取快取。",
		"schedule_kind_not_allowed":  "此任務種類不能排程。",
		"scan_limit":                 "掃描資源數量已達上限。",
		"job_queue_full":             "任務佇列已滿，請稍後再試。",
		"job_busy":                   "此媒體庫已有正在等待或執行的任務。",
		"jobs_busy":                  "任務服務忙碌，請稍後再試。",
		"metrics_busy":               "指標服務忙碌，請稍後再試。",
		"account_busy":               "帳戶服務忙碌，請稍後再試。",
		"forbidden":                  "不允許執行此操作。",
		"client_blocked":             "此用戶端不允許存取伺服器。",
		"devmode_inactive":           "開發者模式未開啟。",
		"devmode_toggle_unavailable": "此建置不提供這個開發者模式選項。",
		"log_component_mandatory":    "稽核日誌與安全日誌不能調低或關閉。",
		"confirmation_required":      "這是危險操作，需要明確確認。",
		"client_pending_approval":    "此用戶端正在等待管理員核准。",
		"client_read_only":           "此用戶端僅能讀取。",
		"share_forbidden":            "分享連結不允許此操作。",
		"share_playback_disabled":    "此分享連結不允許播放。",
		"share_read_only":            "此分享連結為唯讀。",
		"share_unavailable":          "此分享連結不存在、已撤銷或已過期。",
		"client_rate_limited":        "此用戶端的請求過於頻繁，請稍後再試。",
		"conflict":                   "資源與現有狀態衝突。",
		"last_admin":                 "必須保留一名啟用的管理員。",
		"user_group_in_use":          "有用戶端管控規則以此使用者群組為作用範圍。請先修改或刪除該規則。",
		"session_limit":              "有效工作階段數量已達上限。",
		"native_login_disabled":      "此帳戶未啟用原生裝置登入。",
		"app_password_required":      "此帳戶已啟用雙因素驗證。請在此裝置上使用在網頁端建立的應用程式密碼登入。",
		"invalid_two_factor_code":    "驗證碼或復原碼不正確，或已被使用。",
		"login_challenge_invalid":    "登入步驟已逾期或已被使用，請重新輸入密碼登入。",
		"two_factor_unavailable":     "雙因素驗證無法使用：伺服器未設定主金鑰。",
		"invalid_password":           "目前密碼不正確。",
		"custom_css_rejected":        "自訂 CSS 遭拒：其中含有標記、跳脫、控制字元或未閉合的區塊，或超出長度上限。",
		"version_identity_conflict":  "條目指向不同作品：外部 ID 或集數不一致。",
		"version_merge_incompatible": "條目無法合併：類型、媒體庫或劇集不同，含有子條目，或該版本是唯一版本。",
		"version_undo_unavailable":   "此操作已無法撤銷，或須先撤銷之後的操作。",
		"version_item_busy":          "條目正在播放或處理中，請稍後再試。",
		"auth_rate_limited":          "身分驗證嘗試過於頻繁，請稍後再試。",
		"request_timeout":            "請求已取消或逾時。",
		"processing_timeout":         "請求處理超過伺服器時限。",
		"rate_limited":               "請求過於頻繁，請稍後再試。",
		"not_ready":                  "服務尚未就緒。",
		"setup_required":             "尚未完成初始引導。",
		"setup_completed":            "初始引導已完成。",
		"setup_token_invalid":        "引導權杖缺少或無效。",
		"setup_validation_failed":    "引導輸入需要修正。",
		"setup_step_order":           "此引導步驟不是目前步驟。",
		"playback_busy":              "播放進度回報忙碌中，請稍後再試。",
		"stats_export_limit":         "匯出超過列數上限，請縮小範圍。",
		"internal_error":             "無法完成請求。",
		"invalid_host":               "不允許使用此主機名稱。",
		"not_found":                  "找不到該資源。",
		"authentication_required":    "請先登入。",
		"invalid_request":            "請求無效。",
		"web_playback_disabled":      "此工作階段不能播放媒體。",
		"webhook_target_denied":      "Webhook 網址必須是指向允許的公開主機的 HTTPS 網址。",
		"csrf_failed":                "安全權杖缺少或無效，請重新載入頁面後再試。",
		"transcode_disabled":         "僅支援原始檔案直投。",
		"stream_limit":               "同時播放數量已達上限。",
		"user_stream_limit":          "此帳號的同時播放數量已達上限。",
		"device_stream_limit":        "此裝置的同時播放數量已達上限。",
		"lookup_timeout":             "媒體查詢逾時。",
		"method_not_allowed":         "不支援此請求方法。",
		"invalid_range":              "無法提供請求的位元組範圍。",
		"precondition_failed":        "請求的前置條件未滿足。",
		"body_too_large":             "請求本文超出大小限制。",
		"unsupported_media_type":     "不支援此請求內容類型。",
	},
	"ja-JP": { //nolint:gosec // G101: translated messages, not credentials
		"image_busy":                 "画像処理が混み合っています。しばらくしてから再試行してください。",
		"image_unavailable":          "画像を利用できません。",
		"image_too_large":            "画像が処理上限を超えています。",
		"image_unsupported":          "この画像形式には対応していません。",
		"metadata_unavailable":       "メタデータの提供元を利用できません。後でもう一度お試しください。",
		"feature_removed":            "デバイス検出、ライブテレビ、録画、チャンネルには対応していません。",
		"nfo_disabled":               "このライブラリではNFO検証が無効です。",
		"ignore_unavailable":         "除外ルールを使ったスキャンを利用できません。",
		"nfo_reader_unavailable":     "NFO検証を利用できません。",
		"nfo_write_disabled":         "このライブラリではNFOの書き込みが有効ではありません。",
		"nfo_cache_capacity":         "NFOキャッシュの容量上限に達しました。",
		"nfo_identity_mismatch":      "NFO検証のバージョンが変更されました。ジョブを再試行してください。",
		"nfo_invalidated":            "NFO検証の範囲が変更されました。ジョブを再試行してください。",
		"probe_disabled":             "メディア解析は無効です。",
		"probe_runtime_unavailable":  "メディア解析を利用できません。隔離実行環境を確認してください。",
		"probe_cache_capacity":       "解析キャッシュの容量が上限に達しました。",
		"probe_identity_mismatch":    "解析ツールが変更されました。タスクを再試行してください。",
		"probe_invalidated":          "解析対象が変更されました。タスクを再試行してください。",
		"scan_unavailable":           "スキャンのルートディレクトリにアクセスできません。",
		"subtitle_cache_unavailable": "このサーバーには字幕抽出キャッシュが設定されていません。",
		"schedule_kind_not_allowed":  "このジョブの種類はスケジュールできません。",
		"scan_limit":                 "スキャンのリソース数が上限に達しました。",
		"job_queue_full":             "ジョブキューが上限に達しました。しばらくしてから再試行してください。",
		"job_busy":                   "このライブラリには待機中または実行中のジョブがあります。",
		"jobs_busy":                  "ジョブサービスが混雑しています。しばらくしてから再試行してください。",
		"metrics_busy":               "メトリクスサービスが混雑しています。しばらくしてから再試行してください。",
		"account_busy":               "アカウントサービスが混雑しています。しばらくしてから再試行してください。",
		"forbidden":                  "この操作は許可されていません。",
		"client_blocked":             "このクライアントはサーバーへのアクセスを許可されていません。",
		"devmode_inactive":           "開発者モードは有効になっていません。",
		"devmode_toggle_unavailable": "この開発者モードのオプションはこのビルドでは利用できません。",
		"log_component_mandatory":    "監査ログとセキュリティログのレベルは下げることも無効にすることもできません。",
		"confirmation_required":      "危険な操作のため、明示的な確認が必要です。",
		"client_pending_approval":    "このクライアントは管理者の承認を待っています。",
		"client_read_only":           "このクライアントは読み取りのみ可能です。",
		"share_forbidden":            "共有リンクではこの操作はできません。",
		"share_playback_disabled":    "この共有リンクでは再生できません。",
		"share_read_only":            "この共有リンクは読み取り専用です。",
		"share_unavailable":          "この共有リンクは存在しないか、取り消されたか、期限切れです。",
		"client_rate_limited":        "このクライアントからのリクエストが多すぎます。しばらくしてから再試行してください。",
		"conflict":                   "リソースが現在の状態と競合しています。",
		"last_admin":                 "有効な管理者を少なくとも一人残す必要があります。",
		"user_group_in_use":          "このユーザーグループを適用範囲とするクライアント制御ルールがあります。先にルールを変更または削除してください。",
		"session_limit":              "有効なセッション数が上限に達しました。",
		"native_login_disabled":      "このアカウントではネイティブデバイスからのログインが有効になっていません。",
		"app_password_required":      "このアカウントでは二要素認証が有効です。このデバイスでは、Web 画面で作成したアプリパスワードでサインインしてください。",
		"invalid_two_factor_code":    "確認コードまたはリカバリーコードが正しくないか、すでに使用されています。",
		"login_challenge_invalid":    "サインインの手順が期限切れか、すでに使用されています。パスワードからやり直してください。",
		"two_factor_unavailable":     "二要素認証は利用できません。サーバーにマスターキーが設定されていません。",
		"invalid_password":           "現在のパスワードが正しくありません。",
		"custom_css_rejected":        "カスタム CSS は拒否されました。マークアップ、エスケープ、制御文字、閉じていないブロックが含まれているか、長さの上限を超えています。",
		"version_identity_conflict":  "項目は別の作品を指しています。外部 ID または話数が一致しません。",
		"version_merge_incompatible": "項目を結合できません。種類、ライブラリ、シリーズが異なるか、子項目を含むか、唯一のバージョンです。",
		"version_undo_unavailable":   "この操作はもう元に戻せないか、先に後の操作を元に戻す必要があります。",
		"version_item_busy":          "項目は再生中または処理中です。しばらくしてから再試行してください。",
		"auth_rate_limited":          "認証の試行が多すぎます。しばらくしてから再試行してください。",
		"request_timeout":            "リクエストはキャンセルされたか、タイムアウトしました。",
		"processing_timeout":         "リクエストの処理がサーバーの制限時間を超えました。",
		"rate_limited":               "リクエストが多すぎます。しばらくしてから再試行してください。",
		"not_ready":                  "サービスの準備ができていません。",
		"setup_required":             "初期セットアップが完了していません。",
		"setup_completed":            "初期セットアップは既に完了しています。",
		"setup_token_invalid":        "セットアップトークンがないか無効です。",
		"setup_validation_failed":    "セットアップの入力を修正してください。",
		"setup_step_order":           "このセットアップ手順は現在の手順ではありません。",
		"playback_busy":              "再生状況の報告が混み合っています。しばらくしてからもう一度お試しください。",
		"stats_export_limit":         "エクスポートが行数の上限を超えています。範囲を狭めてください。",
		"internal_error":             "リクエストを完了できませんでした。",
		"invalid_host":               "このホスト名は許可されていません。",
		"not_found":                  "リソースが見つかりません。",
		"authentication_required":    "ログインしてください。",
		"invalid_request":            "リクエストが無効です。",
		"web_playback_disabled":      "このセッションではメディアを再生できません。",
		"webhook_target_denied":      "Webhook の URL は、許可された公開ホストへの HTTPS である必要があります。",
		"csrf_failed":                "セキュリティトークンがないか無効です。ページを再読み込みしてもう一度お試しください。",
		"transcode_disabled":         "元のファイルの直接配信のみ対応しています。",
		"stream_limit":               "同時再生数の上限に達しました。",
		"user_stream_limit":          "このアカウントの同時再生数の上限に達しました。",
		"device_stream_limit":        "このデバイスの同時再生数の上限に達しました。",
		"lookup_timeout":             "メディアの検索がタイムアウトしました。",
		"method_not_allowed":         "このリクエストメソッドには対応していません。",
		"invalid_range":              "指定されたバイト範囲を提供できません。",
		"precondition_failed":        "リクエストの前提条件が満たされていません。",
		"body_too_large":             "リクエスト本文がサイズの上限を超えています。",
		"unsupported_media_type":     "このリクエストのコンテンツタイプには対応していません。",
	},
}

type preference struct {
	tag     string
	quality int
	order   int
}

// Locale negotiates a supported locale. No header selects zh-CN; an unknown,
// malformed, or wholly excluded selection falls back silently to en-US.
// Applications with a persisted user preference should pass that locale ahead
// of the header; this package never trusts an unsigned user preference field.
func Locale(header string) string {
	if strings.TrimSpace(header) == "" {
		return "zh-CN"
	}
	if len(header) > 8192 {
		return "en-US"
	}
	preferences := parsePreferences(header)
	bestLocale, bestQuality, bestOrder := "en-US", -1, len(preferences)+8192
	for _, locale := range []string{"zh-CN", "zh-TW", "ja-JP", "en-US"} {
		quality, order, specificity := -1, 8192, -1
		for _, preference := range preferences {
			match := languageMatch(preference.tag, locale)
			if match < 0 {
				continue
			}
			if match > specificity || (match == specificity && preference.quality > quality) {
				quality, order, specificity = preference.quality, preference.order, match
			}
		}
		if quality > 0 && (quality > bestQuality || (quality == bestQuality && order < bestOrder)) {
			bestLocale, bestQuality, bestOrder = locale, quality, order
		}
	}
	return bestLocale
}

func parsePreferences(header string) []preference {
	var result []preference
	for order, entry := range strings.Split(header, ",") {
		parts := strings.Split(strings.TrimSpace(entry), ";")
		tag := strings.ToLower(strings.TrimSpace(parts[0]))
		if !validTag(tag) || len(parts) > 2 {
			continue
		}
		quality := 1000
		if len(parts) == 2 {
			key, value, ok := strings.Cut(strings.TrimSpace(parts[1]), "=")
			if !ok || !strings.EqualFold(strings.TrimSpace(key), "q") {
				continue
			}
			quality = parseQuality(strings.TrimSpace(value))
			if quality < 0 {
				continue
			}
		}
		result = append(result, preference{tag: tag, quality: quality, order: order})
	}
	return result
}

func validTag(tag string) bool {
	if tag == "*" {
		return true
	}
	parts := strings.Split(tag, "-")
	for i, part := range parts {
		if len(part) < 1 || len(part) > 8 {
			return false
		}
		for _, char := range part {
			if (char < 'a' || char > 'z') && (i == 0 || char < '0' || char > '9') {
				return false
			}
		}
	}
	return true
}

func parseQuality(value string) int {
	whole, fraction, decimal := strings.Cut(value, ".")
	if whole != "0" && whole != "1" {
		return -1
	}
	if decimal && len(fraction) > 3 {
		return -1
	}
	quality := 0
	if whole == "1" {
		quality = 1000
	}
	weight := 100
	for _, digit := range fraction {
		if digit < '0' || digit > '9' || (whole == "1" && digit != '0') {
			return -1
		}
		quality += int(digit-'0') * weight
		weight /= 10
	}
	return quality
}

func languageMatch(tag, locale string) int {
	if tag == "*" {
		return 0
	}
	if tag == strings.ToLower(locale) {
		return 3
	}
	parts := strings.Split(tag, "-")
	switch parts[0] {
	case "en":
		if locale == "en-US" {
			return 1
		}
	case "ja":
		if locale == "ja-JP" {
			return 1
		}
	case "zh":
		if !strings.HasPrefix(locale, "zh-") {
			return -1
		}
		variant := ""
		for _, part := range parts[1:] {
			switch part {
			case "hant", "tw", "hk", "mo":
				variant = "zh-TW"
			case "hans", "cn", "sg":
				variant = "zh-CN"
			}
		}
		if variant == "" {
			return 1
		}
		if locale == variant {
			return 2
		}
	}
	return -1
}
