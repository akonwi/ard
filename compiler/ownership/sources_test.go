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
