package checker

import "github.com/akonwi/ard/compiler/platform"

type TargetInfo struct {
	IntBits     int
	UintBits    int
	UintptrBits int
}

type CheckOptions struct {
	// ModulePath overrides the checked module identity while keeping filePath for diagnostics.
	ModulePath string
	Target     TargetInfo
	// Platform selects `#platform` declarations (ADR 0082). When unset, the
	// module resolver's platform is used, or the go tool's default.
	Platform platform.Platform
	// GoResolver overrides the project-aware go/packages resolver created for
	// checked programs that import Go.
	GoResolver GoPackageResolver
	// TargetModules are the `ard/` modules the target implements itself.
	TargetModules *TargetModules
	// inTargetModule is set while one of the target's own modules is checked;
	// it is what lets that module import the target's runtime package.
	inTargetModule bool
	// DisableAsync denies ard/async imports in embedded scripts.
	DisableAsync bool
	// RecordSpans makes the checker record a position-indexed table of
	// resolved source spans for tooling (see SpanIndex). Off for normal
	// compilation.
	RecordSpans bool
	// HasParseErrors tells the checker the tree it received carries parse
	// errors. Recovery leaves nil holes (for example a nil type slot) in
	// such trees; the checker degrades silently instead of reporting an
	// internal parser bug. Tooling that checks error-carrying trees (the
	// LSP) must set this.
	HasParseErrors bool
	// SingleOwnerValues checks the module as part of a project that turns
	// the native collector off (ADR 0090), which a project's ard.toml
	// otherwise decides. A value may then be changed in place through a
	// `mut` binding that holds it.
	SingleOwnerValues bool
}

func normalizeCheckOptions(options []CheckOptions) CheckOptions {
	if len(options) > 0 {
		return options[0]
	}
	return CheckOptions{}
}
