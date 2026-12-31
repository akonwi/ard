package cli

import (
	"reflect"
	"testing"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/ownership"
)

// dropPlan hands every fact of the ownership plan to the native lowering:
// one it left out would leave the lowering disagreeing with the plan.
func TestDropPlanCarriesEveryFact(t *testing.T) {
	facts := &ownership.FunctionPlan{}
	v := reflect.ValueOf(facts).Elem()
	for i := 0; i < v.NumField(); i++ {
		f := v.Field(i)
		switch f.Kind() {
		case reflect.Map:
			f.Set(reflect.MakeMap(f.Type()))
		default:
			t.Fatalf("ownership.FunctionPlan.%s is not a map; teach this test about it", v.Type().Field(i).Name)
		}
	}
	fn := &air.Function{}
	drops := dropPlan(&ownership.Plan{Functions: map[*air.Function]*ownership.FunctionPlan{fn: facts}}).Functions[fn]
	got := reflect.ValueOf(drops).Elem()
	for i := 0; i < v.NumField(); i++ {
		name := v.Type().Field(i).Name
		field := got.FieldByName(name)
		if !field.IsValid() || field.IsNil() {
			t.Errorf("dropPlan does not carry %s", name)
		}
	}
}
