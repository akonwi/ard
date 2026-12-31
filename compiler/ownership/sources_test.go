package ownership

import (
	"testing"

	"github.com/akonwi/ard/compiler/air"
)

// Every expression kind says where its value comes from: a kind added to
// AIR fails here until flowOf classes it.
func TestEveryExpressionKindHasAFlow(t *testing.T) {
	for kind := air.ExprKind(0); kind <= air.LastExprKind; kind++ {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%v", r)
				}
			}()
			flowOf(kind)
		}()
	}
}

// Every expression and statement kind says what it does with a pointer
// parameter read in its operands, for the fields a function may write: a
// kind added to AIR fails here until scanWrites decides.
func TestEveryKindHasAWriteUse(t *testing.T) {
	for kind := air.ExprKind(0); kind <= air.LastExprKind; kind++ {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%v", r)
				}
			}()
			writeUseOf(kind)
		}()
	}
	none := func() *fieldWrites { return nil }
	for kind := air.StmtKind(0); kind <= air.LastStmtKind; kind++ {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%v", r)
				}
			}()
			scanStmtUse(&air.Stmt{Kind: kind}, nil, func(int) *fieldWrites { return nil }, none)
		}()
	}
}

// Every expression kind says where its value lies, for the rules that ask
// whether it outlives its statement (storage): a kind added to AIR fails
// here until storageOf places it. A kind whose value is an operand's is
// exactly one eachSource follows.
func TestEveryExpressionKindHasAStorage(t *testing.T) {
	for kind := air.ExprKind(0); kind <= air.LastExprKind; kind++ {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%v", r)
				}
			}()
			s := storageOf(kind)
			if (s == storedHandedOn) != (flowOf(kind) != flowOwn) {
				t.Errorf("expression kind %d: storage %d, but flow %d", kind, s, flowOf(kind))
			}
		}()
	}
}
