// Separate module so the pinned vulnerability scanner never becomes a
// dependency of the Jelee module itself (G30.1, G38). Run it through
// `make vuln-check`; see docs/quality-gates.md.
module github.com/MoYuanCN/Jelee/tools/vulncheck

go 1.27.1

tool golang.org/x/vuln/cmd/govulncheck

require (
	golang.org/x/mod v0.42.0 // indirect
	golang.org/x/sync v0.24.0 // indirect
	golang.org/x/sys v0.49.0 // indirect
	golang.org/x/telemetry v0.0.0-20261010193011-f71dc92da45e // indirect
	golang.org/x/tools v0.52.0 // indirect
	golang.org/x/vuln v1.9.0 // indirect
)
