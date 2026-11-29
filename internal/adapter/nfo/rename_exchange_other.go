//go:build !linux

package nfo

import "os"

// No atomic exchange here (macOS has renamex_np(RENAME_SWAP), but the native
// identity the protocol needs is not implemented there): settlement uses the
// plain rename, re-observing the target right before it.
var nativeNFOExchange func(*os.Root, string, string) error

// No rename that refuses an existing name either: a create rollback removes
// the target name, re-observing it right before the removal.
var nativeNFONoReplaceRename func(*os.Root, string, string) error
