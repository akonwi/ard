// Package ownership reports which constructs of a checked Ard program a
// single-owner memory model would reject or require rewriting.
//
// It is a read-only measurement tool for the proposal in ADR 0090: it changes
// nothing about how programs compile. Each rule is a syntactic or
// flow-insensitive approximation, documented on its Rule constant.
package ownership

import (
	"fmt"
	"io"
	"sort"
	"strings"
)

// Rule names one kind of construct the report counts.
type Rule string

const (
	// RuleStoredBorrow is a struct field, union member, or module binding
	// whose type holds a pointer. Borrows may not be stored.
	RuleStoredBorrow Rule = "stored-borrow"
	// RuleCollectionBorrow is a parameter, result, or local whose type is a
	// list, map, or fixed array of pointers.
	RuleCollectionBorrow Rule = "collection-borrow"
	// RuleReturnLocal is a function that returns the address of one of its
	// own bindings.
	RuleReturnLocal Rule = "return-local"
	// RuleClosureBorrow is a closure that outlives the call that created it
	// and captures a pointer.
	RuleClosureBorrow Rule = "closure-borrow"
	// RuleClosureSharedSlot is a closure that outlives its creator and
	// captures a `mut` binding the creator, or another closure, still uses.
	RuleClosureSharedSlot Rule = "closure-shared-slot"
	// RuleFiberBorrow is a fiber body that captures a pointer.
	RuleFiberBorrow Rule = "fiber-borrow"
	// RuleFiberSlot is a fiber body that captures a `mut` binding.
	RuleFiberSlot Rule = "fiber-slot"
	// RuleAnyBorrow is a pointer converted to Any.
	RuleAnyBorrow Rule = "any-borrow"

	// RuleReturnFresh is a function that returns a pointer to a value it
	// just created. It would return the value itself.
	RuleReturnFresh Rule = "return-fresh"
	// RuleCopyDeref is `pointer.*` used where a list, map, or a value
	// holding one is taken by value.
	RuleCopyDeref Rule = "copy-deref"
	// RuleCopyField is a field or module binding holding a list, map, or a
	// value holding one, read where the value is taken.
	RuleCopyField Rule = "copy-field"
	// RuleParamConsumed is a by-value parameter holding a list or map that
	// the function stores or returns, so it needs ownership of it.
	RuleParamConsumed Rule = "param-consumed"
	// RuleClosureCopy is a function value read from a field or module
	// binding where the value is taken.
	RuleClosureCopy Rule = "closure-copy"
)

// Severity groups rules by what they would ask of the programmer.
type Severity uint8

const (
	// Rejected constructs have no direct equivalent under the model.
	Rejected Severity = iota
	// Rewrite constructs keep their meaning after a local edit, such as an
	// explicit copy or a changed return type.
	Rewrite
)

func (s Severity) String() string {
	if s == Rejected {
		return "rejected"
	}
	return "rewrite"
}

var ruleOrder = []Rule{
	RuleStoredBorrow, RuleCollectionBorrow, RuleReturnLocal,
	RuleClosureBorrow, RuleClosureSharedSlot, RuleFiberBorrow, RuleFiberSlot, RuleAnyBorrow,
	RuleReturnFresh, RuleCopyDeref, RuleCopyField, RuleParamConsumed, RuleClosureCopy,
}

// SeverityOf reports how a rule's findings are grouped.
func SeverityOf(rule Rule) Severity {
	switch rule {
	case RuleReturnFresh, RuleCopyDeref, RuleCopyField, RuleParamConsumed, RuleClosureCopy:
		return Rewrite
	default:
		return Rejected
	}
}

// Finding is one construct the report counts.
type Finding struct {
	Rule   Rule
	Module string
	File   string
	// Line is 1-based, or 0 when AIR records no position for the construct.
	Line     int
	Function string
	Detail   string
	// Assumed marks a finding that depends on a callee the analysis cannot
	// see into, such as a function value or a trait method.
	Assumed bool
	// Foreign marks a finding whose pointer refers to a Go type.
	Foreign bool
}

// Stats counts constructs the model accepts unchanged.
type Stats struct {
	Functions       int
	BorrowParams    int
	ReturnDerived   int
	ClosuresLocal   int
	ClosuresStored  int
	ClosuresAssumed int
	SlotsMoved      int
	// Builders counts `pointer.*` reads of a pointer the function created
	// itself, which become a move of a plain binding.
	Builders int
	Fibers   int
}

// Report is the result of analyzing a program.
type Report struct {
	Findings []Finding
	Stats    Stats
}

// Count returns the number of findings for a rule.
func (r *Report) Count(rule Rule) int {
	n := 0
	for i := range r.Findings {
		if r.Findings[i].Rule == rule {
			n++
		}
	}
	return n
}

func (r *Report) sort() {
	sort.SliceStable(r.Findings, func(i, j int) bool {
		a, b := r.Findings[i], r.Findings[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Rule != b.Rule {
			return a.Rule < b.Rule
		}
		return a.Detail < b.Detail
	})
}

// packageOf groups a module path by its first segment, the project or
// dependency it belongs to.
func packageOf(module string) string {
	if i := strings.IndexByte(module, '/'); i >= 0 {
		return module[:i]
	}
	return module
}

// WriteSummary prints finding counts per rule and package.
func (r *Report) WriteSummary(w io.Writer) {
	packages := map[string]bool{}
	counts := map[Rule]map[string]int{}
	assumed := map[Rule]int{}
	foreign := map[Rule]int{}
	for _, f := range r.Findings {
		pkg := packageOf(f.Module)
		packages[pkg] = true
		if counts[f.Rule] == nil {
			counts[f.Rule] = map[string]int{}
		}
		counts[f.Rule][pkg]++
		if f.Assumed {
			assumed[f.Rule]++
		}
		if f.Foreign {
			foreign[f.Rule]++
		}
	}
	names := make([]string, 0, len(packages))
	for name := range packages {
		names = append(names, name)
	}
	sort.Strings(names)

	fmt.Fprintf(w, "%-9s %-20s %7s %8s %8s", "severity", "rule", "total", "assumed", "go-type")
	for _, name := range names {
		fmt.Fprintf(w, " %*s", columnWidth(name), name)
	}
	fmt.Fprintln(w)
	for _, rule := range ruleOrder {
		total := 0
		for _, n := range counts[rule] {
			total += n
		}
		fmt.Fprintf(w, "%-9s %-20s %7d %8d %8d", SeverityOf(rule), rule, total, assumed[rule], foreign[rule])
		for _, name := range names {
			fmt.Fprintf(w, " %*d", columnWidth(name), counts[rule][name])
		}
		fmt.Fprintln(w)
	}
	s := r.Stats
	fmt.Fprintln(w)
	fmt.Fprintf(w, "accepted unchanged:\n")
	fmt.Fprintf(w, "  functions analyzed            %d\n", s.Functions)
	fmt.Fprintf(w, "  pointer parameters (borrows)  %d\n", s.BorrowParams)
	fmt.Fprintf(w, "  pointer results derived from a parameter  %d\n", s.ReturnDerived)
	fmt.Fprintf(w, "  closures that stay in the call  %d\n", s.ClosuresLocal)
	fmt.Fprintf(w, "  closures that outlive it        %d (plus %d assumed)\n", s.ClosuresStored, s.ClosuresAssumed)
	fmt.Fprintf(w, "  `mut` captures that become moves  %d\n", s.SlotsMoved)
	fmt.Fprintf(w, "  `&mut []` builders that become plain bindings  %d\n", s.Builders)
	fmt.Fprintf(w, "  fibers started                %d\n", s.Fibers)
}

func columnWidth(name string) int {
	if len(name) < 6 {
		return 6
	}
	return len(name)
}

// WriteFindings prints one line per finding, optionally limited to one rule.
func (r *Report) WriteFindings(w io.Writer, only Rule) {
	for _, f := range r.Findings {
		if only != "" && f.Rule != only {
			continue
		}
		location := f.File
		if f.Line > 0 {
			location = fmt.Sprintf("%s:%d", f.File, f.Line)
		}
		flags := ""
		if f.Assumed {
			flags += " [assumed]"
		}
		if f.Foreign {
			flags += " [go-type]"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s%s\n", location, f.Rule, f.Function, f.Detail, flags)
	}
}
