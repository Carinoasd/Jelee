package domain

import (
	"errors"
	"time"
)

// Probe cache errors. Each is a fixed code safe to log and compare.
var (
	ErrProbeBusy             = errors.New("probe_busy")
	ErrProbeCacheCapacity    = errors.New("probe_cache_capacity")
	ErrProbeLeaseLost        = errors.New("probe_lease_lost")
	ErrProbeInvalidated      = errors.New("probe_invalidated")
	ErrProbeIdentityMismatch = errors.New("probe_identity_mismatch")
)

// probeParserVersionStage10 is the one parser identity of stage 10. Bumping
// the parser version invalidates every stored probe result, so the owner pays
// for one full re-probe per bump. All stage 10 changes to the stored probe
// shape therefore share this single bump:
//
//   - B3 (embedded track labels): stream title, SDH/captions, commentary and
//     visual-impaired dispositions (G15.2, G16.3).
//   - B4 (on-demand sidecar probing) must reuse this identity: its results
//     are stored per sidecar, not in the item probe, so it needs no bump of
//     its own. If B4 ever has to change the stored item probe shape, add the
//     change under this same version instead of introducing media-metadata-v6
//     before v5 has been released.
//
// History: v3 merged attached_pic (G40.4) and the Matroska supplement; v4
// added MediaInfo stream details (G19.1); v5 adds B3 track labels. The stored
// metadata schema stays 2 because every new field is optional.
const probeParserVersionStage10 = "media-metadata-v5"

// Probe cache versions, limits and the fixed string values of scopes, phase
// states, lookup kinds and completion kinds.
const (
	ProbeFingerprintVersion    = "edge-sha256-v1"
	ProbeParserVersion         = probeParserVersionStage10
	ProbeMetadataSchemaVersion = 2
	ProbeMetadataMaxBytes      = 128 << 10
	ProbeRowAllowanceBytes     = 2048
	ProbePageMax               = 32
	ProbeBatchMax              = 16
	ProbeSweepMax              = 128
	ProbeScopeIncremental      = "incremental"
	ProbeScopeLibraryRebuild   = "library_rebuild"
	ProbeScopeItemRebuild      = "item_rebuild"
	ProbePhaseRunning          = "running"
	ProbePhaseDone             = "done"
	ProbePhaseAborted          = "aborted"
	ProbeLookupHit             = "hit"
	ProbeLookupNegativeHit     = "negative_hit"
	ProbeLookupMiss            = "miss"
	ProbeLookupBusy            = "busy"
	ProbeCompletionHit         = "hit"
	ProbeCompletionNegativeHit = "negative_hit"
	ProbeCompletionSucceeded   = "succeeded"
	ProbeCompletionFailed      = "failed"
	ProbeCompletionChanged     = "changed"
	ProbeCompletionUnavailable = "unavailable"
)

// ProbeCachePolicy is established once per database, not supplied on each
// acquire. A second instance must match every field of the stored policy.
type ProbeCachePolicy struct {
	MaxRows         int64
	MaxBytes        int64
	LibraryMaxRows  int64
	LibraryMaxBytes int64
	MaxLibraries    int
	MaxToolVersions int
	MaxLeases       int
	PositiveTTL     time.Duration
	NegativeTTL     time.Duration
	LeaseDuration   time.Duration
}

// DefaultProbeCachePolicy returns the policy a new database is initialized
// with; it satisfies ValidateProbeCachePolicy.
func DefaultProbeCachePolicy() ProbeCachePolicy {
	return ProbeCachePolicy{MaxRows: 100000, MaxBytes: 1 << 30, LibraryMaxRows: 50000, LibraryMaxBytes: 256 << 20, MaxLibraries: 1024, MaxToolVersions: 16, MaxLeases: 2, PositiveTTL: 30 * 24 * time.Hour, NegativeTTL: 15 * time.Minute, LeaseDuration: 30 * time.Second}
}

// ProbeIdentity is a record of trusted registration, never authority to execute
// a database-selected binary. Digests are canonical lowercase SHA256 hex.
type ProbeIdentity struct {
	Platform              string
	VendorVersion         string
	UpstreamVersion       string
	SourceRevision        string
	ExecutableSHA256      string
	RuntimeSHA256         string
	ParserVersion         string
	MetadataSchemaVersion int
	ArgumentsSHA256       string
	SandboxVersion        string
	FingerprintVersion    string
}

// ProbeIdentityRef names a registered ProbeIdentity by its row ID and its
// ProbeIdentityDigest.
type ProbeIdentityRef struct{ ID, Digest string }

// ProbeStamp describes a bounded observation, not an immutable content snapshot.
type ProbeStamp struct {
	Size               int64
	ModifiedUnixNano   int64
	Fingerprint        string
	FingerprintVersion string
}

// ProbeSource is private resolver data; no local path may be serialized.
type ProbeSource struct {
	RootPath     string `json:"-"`
	RelativePath string `json:"-"`
}

// String redacts the source paths.
func (ProbeSource) String() string { return "probe source (path redacted)" }

// GoString redacts the source paths for %#v as well.
func (ProbeSource) GoString() string { return "probe source (path redacted)" }

// ProbePhaseStart begins a probe phase for one tool identity: an incremental
// or library rebuild scope, or an item rebuild of TargetItemID.
type ProbePhaseStart struct {
	Identity     ProbeIdentityRef
	Scope        string
	TargetItemID string
}

// ProbePageToken resumes a phase's inventory walk after AfterID at the
// given phase Revision.
type ProbePageToken struct {
	Revision int64
	AfterID  string
}

// ProbeProgress counts a phase's processed candidates by outcome.
type ProbeProgress struct {
	Processed    int64
	Hits         int64
	NegativeHits int64
	Succeeded    int64
	Failed       int64
	Changed      int64
	Unavailable  int64
}

// ProbePhaseError is the fixed reason recorded when a phase aborts.
type ProbePhaseError string

// Phase abort reasons; ValidProbePhaseError accepts exactly these.
const (
	ProbePhaseRuntimeUnavailable ProbePhaseError = "probe_runtime_unavailable"
	ProbePhaseCapacity           ProbePhaseError = "probe_cache_capacity"
	ProbePhaseInvalidated        ProbePhaseError = "probe_invalidated"
	ProbePhaseIdentityMismatch   ProbePhaseError = "probe_identity_mismatch"
)

// ProbePhase is the persisted state of one job's probe phase for a library.
type ProbePhase struct {
	JobID                string
	LibraryID            string
	State                string
	Start                ProbePhaseStart
	LibraryGeneration    int64
	TargetItemGeneration int64
	Token                ProbePageToken
	Progress             ProbeProgress
	ErrorCode            ProbePhaseError
}

// ProbeEntry is one inventory entry of a page with its private source paths.
type ProbeEntry struct {
	Inventory InventoryEntry
	Source    ProbeSource
}

// ProbePage is one page of a phase's walk and the token of the next page.
type ProbePage struct {
	Token   ProbePageToken
	Entries []ProbeEntry
}

// ProbeCandidate is an inventory entry with the stamp observed for it.
type ProbeCandidate struct {
	InventoryID string
	Stamp       ProbeStamp
}

// ProbeLookup is the cache verdict for one candidate. It carries no metadata body: a worker only needs to know whether it can
// checkpoint a hit. Commit rechecks the full key and TTL under the same fence.
type ProbeLookup struct {
	InventoryID string
	Kind        string
}

// ProbeLease grants one worker the right to probe and complete one candidate.
// All fields are internal worker data. Generation comes from a NO CYCLE DB
// sequence so eviction/reinsertion cannot revive an old lease (ABA).
type ProbeLease struct {
	InventoryID       string
	RootID            string
	Path              string
	LibraryID         string
	ItemID            string
	LibraryGeneration int64
	RootGeneration    int64
	ItemGeneration    int64
	Identity          ProbeIdentityRef
	Stamp             ProbeStamp
	Owner             string
	Generation        int64
	JobID             string
	JobGeneration     int64
	ExpiresAt         time.Time
}

// ProbeFailureCode is the media failure cached as a negative result.
type ProbeFailureCode string

// Media failure codes; ValidProbeFailureCode accepts exactly these.
const (
	ProbeFailureMedia           ProbeFailureCode = "probe_failed"
	ProbeFailureMetadataInvalid ProbeFailureCode = "probe_metadata_invalid"
	ProbeFailureMetadataLimit   ProbeFailureCode = "probe_metadata_limit"
	ProbeFailureOutputLimit     ProbeFailureCode = "probe_output_limit"
	ProbeFailureTimeout         ProbeFailureCode = "probe_timeout"
)

// ProbeCompletion reports one candidate's outcome. A completion batch is either a hit prefix (up to 16), or one terminal miss. Success
// requires Lease and Metadata; failed requires Lease and a media FailureCode.
// Runtime errors, cancellation and database failures are never media failures.
type ProbeCompletion struct {
	Candidate   ProbeCandidate
	Kind        string
	Lease       *ProbeLease
	Metadata    *MediaMetadata
	FailureCode ProbeFailureCode
}

// ProbeSweepResult counts what one expiry sweep removed or released.
type ProbeSweepResult struct {
	Deleted        int64
	ReleasedLeases int64
	FreedBytes     int64
}
