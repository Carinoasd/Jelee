package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// AuditEntry is one audit row to append. TargetID must be a UUID; TargetRef
// carries any other target. At most one of them may be set.
type AuditEntry struct {
	Event     string
	Actor     domain.Actor
	TargetID  string
	TargetRef string
	RequestID string
	Before    any
	After     any
}

// auditEvents is the closed set of events that may be recorded, mapped to the
// category that decides their retention. Unknown events are rejected so a
// typo cannot create an unqueryable or wrongly retained stream.
var auditEvents = map[string]string{
	"access.policy_changed":                domain.AuditCategoryAudit,
	"access.rating_codes_changed":          domain.AuditCategoryAudit,
	"access.grants_bulk_applied":           domain.AuditCategoryAudit,
	"access.template_created":              domain.AuditCategoryAudit,
	"access.template_updated":              domain.AuditCategoryAudit,
	"access.template_deleted":              domain.AuditCategoryAudit,
	"access.template_applied":              domain.AuditCategoryAudit,
	"user.access_windows_changed":          domain.AuditCategoryAudit,
	"access.network_rule_created":          domain.AuditCategoryAudit,
	"access.network_rule_deleted":          domain.AuditCategoryAudit,
	"access.network_rule_updated":          domain.AuditCategoryAudit,
	"share.accessed":                       domain.AuditCategorySecurity,
	"share.access_refused":                 domain.AuditCategorySecurity,
	"share.created":                        domain.AuditCategoryAudit,
	"share.redeem_refused":                 domain.AuditCategorySecurity,
	"share.redeemed":                       domain.AuditCategorySecurity,
	"share.revoked":                        domain.AuditCategoryAudit,
	"audit.retention_changed":              domain.AuditCategoryAudit,
	"collection.created":                   domain.AuditCategoryAudit,
	"collection.deleted":                   domain.AuditCategoryAudit,
	"collection.item_removed":              domain.AuditCategoryAudit,
	"collection.items_added":               domain.AuditCategoryAudit,
	"collection.nfo_synced":                domain.AuditCategoryAudit,
	"collection.updated":                   domain.AuditCategoryAudit,
	"audit.retention_purged":               domain.AuditCategoryAudit,
	"catalog_import.finished":              domain.AuditCategoryAudit,
	"catalog_import.submitted":             domain.AuditCategoryAudit,
	"devmode.dangerous_confirmed":          domain.AuditCategorySecurity,
	"devmode.denied":                       domain.AuditCategorySecurity,
	"devmode.disabled":                     domain.AuditCategorySecurity,
	"devmode.enabled":                      domain.AuditCategorySecurity,
	"devmode.expired":                      domain.AuditCategorySecurity,
	"devmode.toggle_changed":               domain.AuditCategorySecurity,
	"devmode.token_issued":                 domain.AuditCategorySecurity,
	"directory.registered":                 domain.AuditCategoryAudit,
	"inventory.imported":                   domain.AuditCategoryAudit,
	"image.added":                          domain.AuditCategoryAudit,
	"image.deleted":                        domain.AuditCategoryAudit,
	"image.locked":                         domain.AuditCategoryAudit,
	"image.refresh_submitted":              domain.AuditCategoryAudit,
	"metadata_refresh.submitted":           domain.AuditCategoryAudit,
	"subtitle_cache_cleanup.submitted":     domain.AuditCategoryAudit,
	"backup_reminder.submitted":            domain.AuditCategoryAudit,
	"backup.reminder":                      domain.AuditCategoryAudit,
	"external_metadata_removal.submitted":  domain.AuditCategoryAudit,
	"external_metadata_removal.finished":   domain.AuditCategoryAudit,
	"metadata_refresh.deferred":            domain.AuditCategoryAudit,
	"metadata_refresh.review_accepted":     domain.AuditCategoryAudit,
	"metadata_refresh.review_rejected":     domain.AuditCategoryAudit,
	"library.metadata_refresh_changed":     domain.AuditCategoryAudit,
	"image.replaced":                       domain.AuditCategoryAudit,
	"image.unlocked":                       domain.AuditCategoryAudit,
	"item.external_metadata_removed":       domain.AuditCategoryAudit,
	"job.recovered":                        domain.AuditCategoryAudit,
	"nfo.write_submitted":                  domain.AuditCategoryAudit,
	"nfo.apply_submitted":                  domain.AuditCategoryAudit,
	"nfo.export_submitted":                 domain.AuditCategoryAudit,
	"job.missing_accepted":                 domain.AuditCategoryAudit,
	"inventory.baseline_accepted":          domain.AuditCategoryAudit,
	"catalog_sync.submitted":               domain.AuditCategoryAudit,
	"consistency.submitted":                domain.AuditCategoryAudit,
	"consistency.finished":                 domain.AuditCategoryAudit,
	"consistency.fixed":                    domain.AuditCategoryAudit,
	"consistency.reverted":                 domain.AuditCategoryAudit,
	"repair.applied":                       domain.AuditCategoryAudit,
	"repair.finished":                      domain.AuditCategoryAudit,
	"repair.reverted":                      domain.AuditCategoryAudit,
	"client_control.client_blocked":        domain.AuditCategoryAudit,
	"client_control.client_kicked":         domain.AuditCategoryAudit,
	"client_control.client_updated":        domain.AuditCategoryAudit,
	"client_control.hits_exported":         domain.AuditCategoryAudit,
	"client_control.policies_reset":        domain.AuditCategorySecurity,
	"client_control.policy_changed":        domain.AuditCategoryAudit,
	"client_control.rule_created":          domain.AuditCategoryAudit,
	"client_control.rule_deleted":          domain.AuditCategoryAudit,
	"client_control.rule_mode_changed":     domain.AuditCategoryAudit,
	"client_control.rule_updated":          domain.AuditCategoryAudit,
	"client_control.session_revoked":       domain.AuditCategorySecurity,
	"user_group.created":                   domain.AuditCategoryAudit,
	"user_group.renamed":                   domain.AuditCategoryAudit,
	"user_group.deleted":                   domain.AuditCategoryAudit,
	"user_group.member_added":              domain.AuditCategoryAudit,
	"user_group.member_removed":            domain.AuditCategoryAudit,
	"library.catalog_sync_changed":         domain.AuditCategoryAudit,
	"library.catalog_naming_changed":       domain.AuditCategoryAudit,
	"catalog_sync.batch":                   domain.AuditCategoryAudit,
	"catalog_sync.removed":                 domain.AuditCategoryAudit,
	"catalog_sync.finished":                domain.AuditCategoryAudit,
	"catalog_sync.deferred":                domain.AuditCategoryAudit,
	"catalog_sync.pending_accepted":        domain.AuditCategoryAudit,
	"catalog_sync.pending_rejected":        domain.AuditCategoryAudit,
	"item.identity_changed":                domain.AuditCategoryAudit,
	"item.metadata_changed":                domain.AuditCategoryAudit,
	"item.version_split":                   domain.AuditCategoryAudit,
	"item.versions_merged":                 domain.AuditCategoryAudit,
	"item.primary_version_changed":         domain.AuditCategoryAudit,
	"item.version_exclusion_removed":       domain.AuditCategoryAudit,
	"item.version_operation_undone":        domain.AuditCategoryAudit,
	"item.nfo_metadata_applied":            domain.AuditCategoryAudit,
	"item.tmdb_metadata_applied":           domain.AuditCategoryAudit,
	"job.cancel_requested":                 domain.AuditCategoryAudit,
	"job.finished":                         domain.AuditCategoryAudit,
	"job.submitted":                        domain.AuditCategoryAudit,
	"legacy.import_started":                domain.AuditCategorySecurity,
	"legacy.imported":                      domain.AuditCategorySecurity,
	"library.metadata_preferences_changed": domain.AuditCategoryAudit,
	"library.registered":                   domain.AuditCategoryAudit,
	"logging.level_changed":                domain.AuditCategoryAudit,
	"logging.level_change_refused":         domain.AuditCategorySecurity,
	"logging.retention_changed":            domain.AuditCategoryAudit,
	"login.failed":                         domain.AuditCategorySecurity,
	"login.native_denied":                  domain.AuditCategorySecurity,
	"login.app_password_required":          domain.AuditCategorySecurity,
	"login.app_password_used":              domain.AuditCategorySecurity,
	"login.second_factor_challenged":       domain.AuditCategorySecurity,
	"login.second_factor_failed":           domain.AuditCategorySecurity,
	"login.recovery_code_used":             domain.AuditCategorySecurity,
	"media.registered":                     domain.AuditCategoryAudit,
	"metadata.exported":                    domain.AuditCategorySecurity,
	"metadata.imported":                    domain.AuditCategorySecurity,
	"media.sidecars_changed":               domain.AuditCategoryAudit,
	"nfo.policy_changed":                   domain.AuditCategoryAudit,
	"nfo.write_policy_changed":             domain.AuditCategoryAudit,
	"nfo.write_prepared":                   domain.AuditCategoryAudit,
	"playback.history_cleared":             domain.AuditCategoryAudit,
	"probe.item_invalidated":               domain.AuditCategoryAudit,
	"probe.library_invalidated":            domain.AuditCategoryAudit,
	"schedule.created":                     domain.AuditCategoryAudit,
	"schedule.deleted":                     domain.AuditCategoryAudit,
	"schedule.updated":                     domain.AuditCategoryAudit,
	"session.created":                      domain.AuditCategoryAudit,
	"setup.admin_created":                  domain.AuditCategoryAudit,
	"site.appearance_changed":              domain.AuditCategorySecurity,
	"site.plugins_changed":                 domain.AuditCategoryAudit,
	"setup.completed":                      domain.AuditCategoryAudit,
	"setup.step_saved":                     domain.AuditCategoryAudit,
	"session.revoked":                      domain.AuditCategoryAudit,
	"session.rotated":                      domain.AuditCategoryAudit,
	"sessions.revoked":                     domain.AuditCategoryAudit,
	"user.bootstrapped":                    domain.AuditCategoryAudit,
	"user.content_access_changed":          domain.AuditCategoryAudit,
	"user.created":                         domain.AuditCategoryAudit,
	"user.data_exported":                   domain.AuditCategorySecurity,
	"user.deleted":                         domain.AuditCategoryAudit,
	"user.purged":                          domain.AuditCategoryAudit,
	"user.item_access_rule_removed":        domain.AuditCategoryAudit,
	"user.item_access_rule_set":            domain.AuditCategoryAudit,
	"user.library_access_replaced":         domain.AuditCategoryAudit,
	"user.native_access_changed":           domain.AuditCategoryAudit,
	"user.delivery_limits_changed":         domain.AuditCategoryAudit,
	"user.password_changed":                domain.AuditCategoryAudit,
	"user.password_reset_local":            domain.AuditCategoryAudit,
	"user.profile_changed":                 domain.AuditCategoryAudit,
	"user.provisioned":                     domain.AuditCategoryAudit,
	"user.restored":                        domain.AuditCategoryAudit,
	"user.unlocked":                        domain.AuditCategoryAudit,
	"user.updated":                         domain.AuditCategoryAudit,
	"user.two_factor_enabled":              domain.AuditCategorySecurity,
	"user.two_factor_disabled":             domain.AuditCategorySecurity,
	"user.two_factor_reset":                domain.AuditCategorySecurity,
	"user.recovery_codes_regenerated":      domain.AuditCategorySecurity,
	"user.app_password_created":            domain.AuditCategorySecurity,
	"user.app_password_revoked":            domain.AuditCategorySecurity,
	"watch_stats.exported":                 domain.AuditCategoryAudit,
	"webhook.created":                      domain.AuditCategoryAudit,
	"webhook.deleted":                      domain.AuditCategoryAudit,
	"webhook.delivery_replayed":            domain.AuditCategoryAudit,
	"webhook.secret_rotated":               domain.AuditCategoryAudit,
	"webhook.updated":                      domain.AuditCategoryAudit,
}

// auditStateLimit bounds each encoded before/after state. Larger states are
// replaced by a size and digest marker instead of failing the audited change.
// The database enforces a looser backstop on its own text rendering.
const auditStateLimit = 32 << 10

const auditRedacted = "[redacted]"

// Normalized (lower case, separators removed) keys whose values are never stored.
var auditSecretKeys = map[string]bool{
	"authorization": true, "cookie": true, "setcookie": true, "dsn": true,
	"databaseurl": true, "connectionstring": true, "privatekey": true,
	"passwd": true, "credential": true, "credentials": true,
}

// Normalized key suffixes whose values are never stored, e.g. newPassword,
// refresh_token, webhookSecret, apiKey, tokenHash.
var auditSecretSuffixes = []string{"password", "passwordhash", "token", "tokenhash", "secret", "apikey"}

func auditCategory(event string) (string, bool) {
	category, ok := auditEvents[event]
	return category, ok
}

func auditSecretKey(key string) bool {
	normalized := strings.Map(func(r rune) rune {
		switch r {
		case '_', '-', '.', ' ':
			return -1
		}
		return r
	}, strings.ToLower(key))
	if auditSecretKeys[normalized] {
		return true
	}
	for _, suffix := range auditSecretSuffixes {
		if strings.HasSuffix(normalized, suffix) {
			return true
		}
	}
	return false
}

func auditSecretValue(s string) bool {
	return strings.HasPrefix(strings.ToLower(s), "$argon2")
}

func redactAuditValue(v any) any {
	switch value := v.(type) {
	case map[string]any:
		for key, child := range value {
			if auditSecretKey(key) {
				value[key] = auditRedacted
			} else {
				value[key] = redactAuditValue(child)
			}
		}
		return value
	case []any:
		for i, child := range value {
			value[i] = redactAuditValue(child)
		}
		return value
	case string:
		if auditSecretValue(value) {
			return auditRedacted
		}
	}
	return v
}

// auditState encodes one before/after value with secrets removed and the size
// bounded. A nil value is stored as an empty object, as before.
func auditState(v any) ([]byte, error) {
	if v == nil {
		return []byte("{}"), nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, domain.ErrDatabase
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var decoded any
	if err = decoder.Decode(&decoded); err != nil {
		return nil, domain.ErrDatabase
	}
	clean, err := json.Marshal(redactAuditValue(decoded))
	if err != nil {
		return nil, domain.ErrDatabase
	}
	if len(clean) > auditStateLimit {
		digest := sha256.Sum256(clean)
		return json.Marshal(map[string]any{"truncated": true, "bytes": len(clean), "sha256": hex.EncodeToString(digest[:])})
	}
	return clean, nil
}

func validAuditRequestID(id string) bool {
	if len(id) < 1 || len(id) > 128 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == ':' || c == '-') {
			return false
		}
	}
	return true
}

func validAuditTargetRef(ref string) bool {
	return validText(ref, 256, false)
}

// appendAudit is the only writer of audit_logs. It runs inside the caller's
// transaction so the audit row commits or rolls back with the change itself.
// auditExecer is a transaction, or the pool for an entry that is a change
// of its own (a share access record).
type auditExecer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func appendAudit(ctx context.Context, tx auditExecer, e AuditEntry) error {
	category, ok := auditCategory(e.Event)
	if !ok || e.TargetID != "" && e.TargetRef != "" || e.TargetRef != "" && !validAuditTargetRef(e.TargetRef) {
		return domain.ErrDatabase
	}
	if category == domain.AuditCategorySecurity {
		// Security rows (failed logins, denied native logins, developer
		// mode changes...) force their trace to be kept (G46.6).
		domain.ForceTraceSampling(ctx)
	}
	before, err := auditState(e.Before)
	if err != nil {
		return err
	}
	after, err := auditState(e.After)
	if err != nil {
		return err
	}
	ip := ""
	if addr, parseErr := netip.ParseAddr(e.Actor.IP); parseErr == nil {
		ip = addr.Unmap().String()
	}
	// A malformed correlation id is dropped rather than failing the change.
	request := ""
	if validAuditRequestID(e.RequestID) {
		request = e.RequestID
	}
	// The system actor has no actor_id; its source ("system:schedule:<id>"
	// or "system:catalog_sync:<job>") is the row's request ID.
	if e.Actor.IsSystem() {
		request = e.Actor.System
	}
	// Columns added with the append-only schema are named only when they carry
	// a non-default value, so an ordinary entry is the same statement the
	// account schema has always accepted.
	columns := `event,target_id,actor_id,actor_ip,before_state,after_state`
	values := `$1,NULLIF($2,'')::uuid,NULLIF($3,'')::uuid,NULLIF($4,'')::inet,$5::jsonb,$6::jsonb`
	args := []any{e.Event, e.TargetID, e.Actor.UserID, ip, before, after}
	for _, extra := range []struct{ column, value string }{{"category", category}, {"target_ref", e.TargetRef}, {"request_id", request}} {
		if extra.value == "" || extra.column == "category" && extra.value == domain.AuditCategoryAudit {
			continue
		}
		args = append(args, extra.value)
		columns += "," + extra.column
		values += ",$" + strconv.Itoa(len(args))
	}
	_, err = tx.Exec(ctx, `INSERT INTO audit_logs(`+columns+`) VALUES(`+values+`)`, args...)
	return storageError(err)
}

const auditColumns = `id,category,event,COALESCE(target_id::text,''),COALESCE(target_ref,''),COALESCE(actor_id::text,''),COALESCE(host(actor_ip),''),COALESCE(request_id,''),before_state::text,after_state::text,occurred_at`

func validAuditFilter(f domain.AuditFilter) bool {
	if f.Category != "" && f.Category != domain.AuditCategoryAudit && f.Category != domain.AuditCategorySecurity {
		return false
	}
	if f.Event != "" {
		if _, ok := auditCategory(f.Event); !ok {
			return false
		}
	}
	if f.ActorID != "" && !domain.ValidID(f.ActorID) {
		return false
	}
	if f.Target != "" && !domain.ValidID(f.Target) && !validAuditTargetRef(f.Target) {
		return false
	}
	return f.Since.IsZero() || f.Until.IsZero() || f.Since.Before(f.Until)
}

func parseAuditCursor(cursor string) (int64, bool) {
	if cursor == "" {
		return 0, true
	}
	id, err := strconv.ParseInt(cursor, 10, 64)
	return id, err == nil && id > 0 && strconv.FormatInt(id, 10) == cursor
}

func auditTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// ListAudit returns audit rows newest first for an administrator. The cursor
// is the opaque next value returned by the previous page; an empty next value
// means the listing is complete.
func (s *Store) ListAudit(ctx context.Context, actor domain.Actor, filter domain.AuditFilter, cursor string, limit int) ([]domain.AuditRecord, string, error) {
	before, ok := parseAuditCursor(cursor)
	if !ok || limit < 1 || limit > 100 || !validAuditFilter(filter) {
		return nil, "", domain.ErrInvalid
	}
	tx, _, err := s.authorizedTransaction(ctx, actor, true)
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback(ctx)
	targetID, targetRef := "", ""
	if domain.ValidID(filter.Target) {
		targetID = filter.Target
	} else {
		targetRef = filter.Target
	}
	rows, err := tx.Query(ctx, `SELECT `+auditColumns+` FROM audit_logs
	 WHERE ($1=0 OR id<$1) AND ($2='' OR category=$2) AND ($3='' OR event=$3)
	 AND (NULLIF($4,'')::uuid IS NULL OR actor_id=NULLIF($4,'')::uuid) AND (NULLIF($5,'')::uuid IS NULL OR target_id=NULLIF($5,'')::uuid) AND ($6='' OR target_ref=$6)
	 AND ($7::timestamptz IS NULL OR occurred_at>=$7) AND ($8::timestamptz IS NULL OR occurred_at<$8)
	 ORDER BY id DESC LIMIT $9`,
		before, filter.Category, filter.Event, filter.ActorID, targetID, targetRef, auditTime(filter.Since), auditTime(filter.Until), limit+1)
	if err != nil {
		return nil, "", storageError(err)
	}
	records := make([]domain.AuditRecord, 0, limit)
	for rows.Next() {
		var r domain.AuditRecord
		var b, a string
		if err = rows.Scan(&r.ID, &r.Category, &r.Event, &r.TargetID, &r.TargetRef, &r.ActorID, &r.ActorIP, &r.RequestID, &b, &a, &r.OccurredAt); err != nil {
			rows.Close()
			return nil, "", storageError(err)
		}
		r.Before, r.After = json.RawMessage(b), json.RawMessage(a)
		records = append(records, r)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, "", storageError(err)
	}
	next := ""
	if len(records) > limit {
		records = records[:limit]
		next = strconv.FormatInt(records[limit-1].ID, 10)
	}
	return records, next, storageError(tx.Commit(ctx))
}

func scanAuditRetention(row pgx.Row) (domain.AuditRetention, error) {
	var r domain.AuditRetention
	err := row.Scan(&r.AuditDays, &r.SecurityDays, &r.Revision, &r.UpdatedAt)
	return r, storageError(err)
}

// AuditRetention returns the audit and security retention for an administrator.
func (s *Store) AuditRetention(ctx context.Context, actor domain.Actor) (domain.AuditRetention, error) {
	tx, _, err := s.authorizedTransaction(ctx, actor, true)
	if err != nil {
		return domain.AuditRetention{}, err
	}
	defer tx.Rollback(ctx)
	r, err := scanAuditRetention(tx.QueryRow(ctx, `SELECT audit_days,security_days,revision,updated_at FROM audit_retention WHERE singleton`))
	if err != nil {
		return domain.AuditRetention{}, err
	}
	return r, storageError(tx.Commit(ctx))
}

func validAuditRetentionDays(days int) bool {
	return days >= domain.AuditRetentionMinDays && days <= domain.AuditRetentionMaxDays
}

// SetAuditRetention changes both retention periods and audits the change.
func (s *Store) SetAuditRetention(ctx context.Context, actor domain.Actor, auditDays, securityDays int) (domain.AuditRetention, error) {
	if !validAuditRetentionDays(auditDays) || !validAuditRetentionDays(securityDays) {
		return domain.AuditRetention{}, domain.ErrInvalid
	}
	tx, _, err := s.authorizedTransaction(ctx, actor, true)
	if err != nil {
		return domain.AuditRetention{}, err
	}
	defer tx.Rollback(ctx)
	old, err := scanAuditRetention(tx.QueryRow(ctx, `SELECT audit_days,security_days,revision,updated_at FROM audit_retention WHERE singleton FOR UPDATE`))
	if err != nil {
		return domain.AuditRetention{}, err
	}
	if old.AuditDays == auditDays && old.SecurityDays == securityDays {
		return old, storageError(tx.Commit(ctx))
	}
	r, err := scanAuditRetention(tx.QueryRow(ctx, `UPDATE audit_retention SET audit_days=$1,security_days=$2,revision=revision+1,updated_at=now() WHERE singleton RETURNING audit_days,security_days,revision,updated_at`, auditDays, securityDays))
	if err != nil {
		return domain.AuditRetention{}, err
	}
	if err = appendAudit(ctx, tx, AuditEntry{Event: "audit.retention_changed", Actor: actor, TargetRef: "audit_retention", Before: old, After: r}); err != nil {
		return domain.AuditRetention{}, err
	}
	return r, storageError(tx.Commit(ctx))
}

// PurgeAudit removes at most batch rows older than their category's retention
// through purge_audit_logs, the only deletion path the table accepts, and
// records the purge itself. Callers repeat it until both counts are zero.
func (s *Store) PurgeAudit(ctx context.Context, batch int) (domain.AuditPurgeResult, error) {
	return s.PurgeAuditArchived(ctx, batch, nil)
}

// PurgeAuditArchived is PurgeAudit that first hands the rows it is about to
// delete to sink (G36.3). In one transaction it locks the expired rows (oldest
// first, FOR UPDATE, so nothing can change them), asks the sink to make them
// durable, and only then runs purge_audit_logs, which selects the same rows:
// now() is fixed for the transaction, the retention row is held FOR SHARE and
// both statements order by id. If the sink fails nothing is deleted and the
// transaction rolls back. If the purge removes a different number of rows than
// were archived, the transaction rolls back too; the extra archive file is
// harmless because a later attempt archives the same ids again and readers
// deduplicate by id. A nil sink is the plain purge.
func (s *Store) PurgeAuditArchived(ctx context.Context, batch int, sink domain.AuditArchiveSink) (domain.AuditPurgeResult, error) {
	if batch < 1 || batch > 10000 {
		return domain.AuditPurgeResult{}, domain.ErrInvalid
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return domain.AuditPurgeResult{}, storageError(err)
	}
	defer tx.Rollback(ctx)
	var receipt domain.AuditArchiveReceipt
	var archived domain.AuditPurgeResult
	if sink != nil {
		var records []domain.AuditRecord
		if records, err = expiredAudit(ctx, tx, batch); err != nil {
			return domain.AuditPurgeResult{}, err
		}
		if len(records) == 0 {
			return domain.AuditPurgeResult{}, storageError(tx.Commit(ctx))
		}
		for _, r := range records {
			if r.Category == domain.AuditCategorySecurity {
				archived.Security++
			} else {
				archived.Audit++
			}
		}
		if receipt, err = sink.Archive(ctx, records); err != nil {
			return domain.AuditPurgeResult{}, err
		}
	}
	rows, err := tx.Query(ctx, `SELECT purged_category,purged FROM purge_audit_logs(current_schema(),$1)`, batch)
	if err != nil {
		return domain.AuditPurgeResult{}, storageError(err)
	}
	var result domain.AuditPurgeResult
	for rows.Next() {
		var category string
		var count int64
		if err = rows.Scan(&category, &count); err != nil {
			rows.Close()
			return domain.AuditPurgeResult{}, storageError(err)
		}
		switch category {
		case domain.AuditCategoryAudit:
			result.Audit = count
		case domain.AuditCategorySecurity:
			result.Security = count
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return domain.AuditPurgeResult{}, storageError(err)
	}
	if sink != nil && (result.Audit != archived.Audit || result.Security != archived.Security) {
		return domain.AuditPurgeResult{}, domain.ErrConflict
	}
	result.ArchivedFiles = receipt.Files
	if result.Audit+result.Security > 0 {
		if err = appendAudit(ctx, tx, AuditEntry{Event: "audit.retention_purged", TargetRef: "audit_logs", After: result}); err != nil {
			return domain.AuditPurgeResult{}, err
		}
	}
	return result, storageError(tx.Commit(ctx))
}

// expiredAudit locks and returns the oldest batch of rows purge_audit_logs
// would delete in this transaction. It reads the retention row FOR SHARE, as
// the purge function does, so the two see the same periods.
func expiredAudit(ctx context.Context, tx pgx.Tx, batch int) ([]domain.AuditRecord, error) {
	var auditDays, securityDays int
	if err := tx.QueryRow(ctx, `SELECT audit_days,security_days FROM audit_retention WHERE singleton FOR SHARE`).Scan(&auditDays, &securityDays); err != nil {
		return nil, storageError(err)
	}
	rows, err := tx.Query(ctx, `SELECT `+auditColumns+` FROM audit_logs
	 WHERE (category='audit' AND occurred_at<now()-make_interval(days=>$1)) OR (category='security' AND occurred_at<now()-make_interval(days=>$2))
	 ORDER BY id LIMIT $3 FOR UPDATE`, auditDays, securityDays, batch)
	if err != nil {
		return nil, storageError(err)
	}
	defer rows.Close()
	records := make([]domain.AuditRecord, 0, batch)
	for rows.Next() {
		var r domain.AuditRecord
		var b, a string
		if err = rows.Scan(&r.ID, &r.Category, &r.Event, &r.TargetID, &r.TargetRef, &r.ActorID, &r.ActorIP, &r.RequestID, &b, &a, &r.OccurredAt); err != nil {
			return nil, storageError(err)
		}
		r.Before, r.After = json.RawMessage(b), json.RawMessage(a)
		records = append(records, r)
	}
	return records, storageError(rows.Err())
}
