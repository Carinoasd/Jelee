package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"runtime/debug"

	"github.com/MoYuanCN/Jelee/internal/platform/logging"
)

// Developer mode debug_error_stacks (G45.5). While the toggle is effective,
// an internal_error envelope (an unclassified error or a recovered panic)
// carries a "developer" member in its details: the Go types of the error
// chain, the error text with secrets and absolute paths masked, and the
// masked stack of the place that wrote the error (or of the panic). Only a
// loopback caller without forwarding headers or an authenticated
// administrator receives it; every other caller, and every instance outside
// an active session, gets the production envelope. Production instances
// never register a controller, so the member cannot appear there (G45.8).

// devErrorMax bounds the masked error text of one envelope.
const devErrorMax = 1024

// devAbsolutePath matches absolute Unix and Windows paths in error text.
var devAbsolutePath = regexp.MustCompile(`(?:[A-Za-z]:\\|\\\\|/)[^\s"':;,()\[\]{}<>]*[/\\][^\s"':;,()\[\]{}<>]*`)

// markDevStacks records in the request record that this request may receive
// developer error details: the toggle is effective and the caller is on
// loopback. Authentication adds administrators later (noteAdministrator).
func (rec *requestRecord) markDevStacks(loopback bool) {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.devStacks, rec.devLoopback = true, loopback
}

func (rec *requestRecord) noteAdministrator(admin bool) {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.admin = admin
}

func (rec *requestRecord) devStacksAllowed() bool {
	if rec == nil {
		return false
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.devStacks && (rec.devLoopback || rec.admin)
}

// developerErrorDetails returns the developer member of an internal_error
// envelope, or nil when the request may not receive it. stack is the raw
// stack to mask; nil captures the caller's.
func developerErrorDetails(r *http.Request, err error, stack []byte) map[string]any {
	if r == nil || !requestRecordFrom(r.Context()).devStacksAllowed() {
		return nil
	}
	if stack == nil {
		stack = debug.Stack()
	}
	details := map[string]any{"errorTypes": errorTypes(err), "stack": logging.MaskStack(string(stack))}
	if err != nil {
		details["error"] = maskDeveloperText(err.Error())
	}
	return details
}

// maskDeveloperText masks secrets (connection strings, credentials) and
// replaces absolute paths, then bounds the text.
func maskDeveloperText(text string) string {
	text = devAbsolutePath.ReplaceAllString(logging.MaskSecretText(text), "[path]")
	if len(text) > devErrorMax {
		text = text[:devErrorMax] + "..."
	}
	return text
}

// errorTypes lists the dynamic types of err and everything it wraps, depth
// first, at most 16 entries.
func errorTypes(err error) []string {
	out := []string{}
	var walk func(error)
	walk = func(e error) {
		if e == nil || len(out) == 16 {
			return
		}
		if p, ok := e.(panicError); ok {
			out = append(out, fmt.Sprintf("panic(%T)", p.value))
			return
		}
		out = append(out, fmt.Sprintf("%T", e))
		switch u := e.(type) {
		case interface{ Unwrap() []error }:
			for _, inner := range u.Unwrap() {
				walk(inner)
			}
		default:
			walk(errors.Unwrap(e))
		}
	}
	walk(err)
	return out
}

// panicError describes a recovered panic for errorTypes without its value,
// which may hold request data.
type panicError struct{ value any }

func (p panicError) Error() string { return fmt.Sprintf("panic: %T", p.value) }
