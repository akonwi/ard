package native

import (
	"fmt"

	"github.com/akonwi/ard/compiler/air"
)

// A function that returns a value can stand where one that returns nothing is
// expected. The function value used there is an adapter the compiler makes:
// its code calls the original and throws the result away, and its environment
// holds the original function value.

// Adapter environments share one layout, after the header word that every
// environment starts with.
const adapterOriginal = envCaptures

// adapter identifies the code that adapts one function type to another.
type adapter struct {
	from, to air.TypeID
}

// adapterEnvType is the environment of every adapter.
func (l *lowerer) adapterEnvType() *Type {
	if l.adapterEnvT == nil {
		l.adapterEnvT = l.declare(&Type{Kind: KindStruct, Name: l.symbol("ard_env", "adapter"), Fields: []Field{
			{Name: "drop", Type: l.ptr},
			{Name: "original", Type: l.closureT},
		}})
	}
	return l.adapterEnvT
}

// discardResult builds the function value that adapts e.Target to a function
// type returning nothing.
func (c *fnCtx) discardResult(e *air.Expr) (Temp, error) {
	if e.Target == nil {
		return NoTemp, fmt.Errorf("native: adapted function is missing")
	}
	original, err := c.expr(e.Target)
	if err != nil {
		return NoTemp, err
	}
	from, err := c.cty(e.Target.Type)
	if err != nil {
		return NoTemp, err
	}
	to, err := c.cty(e.Type)
	if err != nil {
		return NoTemp, err
	}
	code, err := c.l.adapterFn(adapter{from: from, to: to})
	if err != nil {
		return NoTemp, err
	}
	envT := c.l.adapterEnvType()
	env := c.alloc(envT)
	c.store(c.fieldAddr(env, envT, envDrop), c.null())
	c.store(c.fieldAddr(env, envT, adapterOriginal), original)
	if c.drops != nil && c.drops.OwningClosures[e] {
		// The adapter holds the only copy of the original, so it frees it.
		c.store(c.fieldAddr(env, envT, envDrop), c.funcAddr(c.l.adapterDropFn()))
	}
	return c.closureValue(c.funcAddr(code), env), nil
}

// adapterFn names the code of the adapter between two function types.
func (l *lowerer) adapterFn(key adapter) (string, error) {
	if name, ok := l.adapterByType[key]; ok {
		return name, nil
	}
	from, err := l.tt.info(key.from)
	if err != nil {
		return "", err
	}
	to, err := l.tt.info(key.to)
	if err != nil {
		return "", err
	}
	name := l.symbol("ard_adapt", from.Name, to.Name)
	f := &Func{Name: name, Comment: fmt.Sprintf("calls a %s as a %s", from.Name, to.Name)}
	c := newFnCtx(l, &instance{fn: &air.Function{}}, f)
	inner, err := c.closureSig(from)
	if err != nil {
		return "", err
	}
	outer, err := c.closureSig(to)
	if err != nil {
		return "", err
	}
	f.Sig = *outer
	for _, t := range outer.Params {
		f.Params = append(f.Params, c.temp(t))
	}
	l.adapterByType[key] = name
	l.out.Funcs = append(l.out.Funcs, f)

	envT := l.adapterEnvType()
	original := c.load(c.fieldAddr(f.Params[0], envT, adapterOriginal), l.closureT)
	result, err := c.invoke(original, inner, f.Params[1:])
	if err != nil {
		return "", err
	}
	if l.drops != nil {
		// Nothing else can reach the result, so it is freed here.
		if err := c.dropAt(from.Return, c.addrOf(result)); err != nil {
			return "", err
		}
	}
	c.ret(c.zero(outer.Ret))
	return name, nil
}

// adapterDropFn names the function that frees an adapter's environment along
// with the function it adapts.
func (l *lowerer) adapterDropFn() string {
	if l.adapterDrop != "" {
		return l.adapterDrop
	}
	l.adapterDrop = l.symbol("ard_env_drop", "adapter")
	c, f := l.derived(l.adapterDrop, "frees an adapter and the function it adapts", 1, nil)
	env := f.Params[0]
	original := c.load(c.fieldAddr(env, l.adapterEnvType(), adapterOriginal), l.closureT)
	c.rt("ard_env_free", c.getField(original, closureEnv))
	c.rt("ard_free", env)
	c.emit(Instr{Op: OpReturn, A: NoTemp})
	return l.adapterDrop
}
