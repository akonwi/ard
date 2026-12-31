package native

import (
	"reflect"
	"testing"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/ownership"
)

// Every plan the tests make is checked against itself.
func init() { ownership.VerifyPlans = true }

// dropsOf hands every fact of an ownership plan to the native lowering, by
// name, the way cli's dropPlan does field by field.
func dropsOf(plan *ownership.FunctionPlan) *FunctionDrops {
	drops := &FunctionDrops{}
	from := reflect.ValueOf(plan).Elem()
	to := reflect.ValueOf(drops).Elem()
	for i := 0; i < from.NumField(); i++ {
		to.FieldByName(from.Type().Field(i).Name).Set(from.Field(i))
	}
	return drops
}

// dropPlanOf hands an ownership plan to the native lowering, as cli's
// dropPlan does.
func dropPlanOf(plan *ownership.Plan) *DropPlan {
	drops := &DropPlan{Functions: map[*air.Function]*FunctionDrops{}, Globals: plan.Globals}
	for fn, facts := range plan.Functions {
		drops.Functions[fn] = dropsOf(facts)
	}
	return drops
}

// A fact the ownership plan has is one the lowering reads: the two have the
// same fields, so a fact added to one cannot be left out of the other.
func TestDropsHaveEveryPlanFact(t *testing.T) {
	plan := reflect.TypeOf(ownership.FunctionPlan{})
	drops := reflect.TypeOf(FunctionDrops{})
	for i := 0; i < plan.NumField(); i++ {
		f := plan.Field(i)
		if g, ok := drops.FieldByName(f.Name); !ok || g.Type != f.Type {
			t.Errorf("FunctionDrops has no field %s %v", f.Name, f.Type)
		}
	}
	for i := 0; i < drops.NumField(); i++ {
		if _, ok := plan.FieldByName(drops.Field(i).Name); !ok {
			t.Errorf("ownership.FunctionPlan has no field %s", drops.Field(i).Name)
		}
	}
}
