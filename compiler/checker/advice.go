package checker

import "github.com/akonwi/ard/compiler/parse"

// Some advice holds only while a binding is not used again: removing a
// `move` a built-in method does not need, walking a list with `for own`, or
// declaring a parameter `own` of a function that is never used as a value.
// The checker reports such advice where it is found, and replaces it with
// advice that holds anyway, a copy, at the first use it comes to later
// (noteUse). Advice that depends on nothing the checker has still to see is
// decided where it is given.

// pendingAdvice is a diagnostic whose advice a later use of what it watches
// makes untrue, and what to report instead.
type pendingAdvice struct {
	// after is where a use starts to count; a zero point counts every use.
	after parse.Point
	given Diagnostic
	plain Diagnostic
}

// adviseUnlessUsed reports given, and plain in its place once key is used
// after the point after.
func (c *Checker) adviseUnlessUsed(key any, after parse.Point, given, plain Diagnostic) {
	c.addDiagnostic(given)
	if c.pendingAdvice == nil {
		c.pendingAdvice = map[any][]pendingAdvice{}
	}
	c.pendingAdvice[key] = append(c.pendingAdvice[key], pendingAdvice{after: after, given: given, plain: plain})
}

// noteUse records a use of key at the point at, and takes back the advice
// the use makes untrue.
func (c *Checker) noteUse(key any, at parse.Point) {
	pending, ok := c.pendingAdvice[key]
	if !ok {
		return
	}
	kept := pending[:0]
	for _, p := range pending {
		if !after(at, p.after) {
			kept = append(kept, p)
			continue
		}
		for i := range c.diagnostics {
			d := &c.diagnostics[i]
			if d.Code == p.given.Code && d.Message == p.given.Message && d.Primary == p.given.Primary {
				*d = p.plain
				break
			}
		}
	}
	if len(kept) == 0 {
		delete(c.pendingAdvice, key)
		return
	}
	c.pendingAdvice[key] = kept
}

// after reports whether at comes after the point p, or p is zero.
func after(at, p parse.Point) bool {
	if p == (parse.Point{}) {
		return true
	}
	return at.Row > p.Row || at.Row == p.Row && at.Col > p.Col
}

// functionValueKey is what a named function's uses as a value are noted
// under.
type functionValueKey string

// noteFunctionValue records that the named function is used as a value, as
// `apply(g)` uses `g`: its parameters' types are then fixed by where it is
// used, and declaring one `own` would not match.
func (c *Checker) noteFunctionValue(name string, at parse.Point) {
	if c.functionValues == nil {
		c.functionValues = map[string]bool{}
	}
	c.functionValues[name] = true
	c.noteUse(functionValueKey(name), at)
}

// loopSince reports whether the scope the checker is in is inside a loop
// that the scope declaring name is not: a binding declared outside a loop
// and given up in it would be given up again on the next pass.
func (c *Checker) loopSince(name string) bool {
	for scope := c.scope; scope != nil; scope = scope.parent {
		if _, declared := scope.symbols[name]; declared {
			return false
		}
		if scope.inLoop {
			return true
		}
	}
	return false
}
