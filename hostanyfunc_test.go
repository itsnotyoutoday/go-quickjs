package quickjs_test

import (
	"errors"
	"strings"
	"testing"

	quickjs "github.com/go-quickjs/go-quickjs"
)

// The func(...any) (any, error) fast path must convert exactly as the reflective one.
func TestHostAnyFuncFastPath(t *testing.T) {
	t.Parallel()
	rt := quickjs.New()
	defer rt.Close()
	var got []any
	_ = rt.Set("echo", func(args ...any) (any, error) { got = args; return args, nil })
	_ = rt.Set("fail", func(args ...any) (any, error) { return nil, errors.New("boom") })
	_ = rt.Set("nilret", func(args ...any) (any, error) { return nil, nil })
	_ = rt.Set("str", func(args ...any) (any, error) { return "s:" + args[0].(string), nil })
	v, err := rt.Eval(`JSON.stringify(echo(1, "a", null, undefined, true, [1,{x:2}], {k:"v"}))`)
	if err != nil {
		t.Fatal(err)
	}
	s := v.String()
	if s != `[1,"a",null,null,true,[1,{"x":2}],{"k":"v"}]` {
		t.Fatalf("echo: %s", s)
	}
	if len(got) != 7 || got[0] != float64(1) || got[3] != nil {
		t.Fatalf("args %#v", got)
	}
	v, err = rt.Eval(`try { fail() } catch (e) { e.message }`)
	if err != nil {
		t.Fatal(err)
	}
	if s := v.String(); !strings.Contains(s, "boom") {
		t.Fatalf("fail: %s", s)
	}
	v, _ = rt.Eval(`nilret() === null`)
	if b := v.Bool(); !b {
		t.Fatal("nil result should be null")
	}
	v, _ = rt.Eval(`str("q")`)
	if s := v.String(); s != "s:q" {
		t.Fatalf("str %q", s)
	}
}
