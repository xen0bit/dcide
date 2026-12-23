package gui

import (
	"reflect"
	"testing"

	"github.com/xen0bit/dcide/internal/flow"
)

func TestSetLines(t *testing.T) {
	set, add, let, err := parseSetLines("a = 1\nb += 2\nc := vars.a == 1 ? \"x\" : \"y\"\nd = x := y")
	if err != nil {
		t.Fatal(err)
	}
	n := flow.Node{Set: map[string]any{"a": 1.0, "d": "x := y"}, Add: map[string]float64{"b": 2}, Let: map[string]string{"c": `vars.a == 1 ? "x" : "y"`}}
	if !reflect.DeepEqual(set, n.Set) || !reflect.DeepEqual(add, n.Add) || !reflect.DeepEqual(let, n.Let) {
		t.Errorf("read %v %v %v", set, add, let)
	}
	if s, a, l, err := parseSetLines(setLines(n)); err != nil || !reflect.DeepEqual(s, set) || !reflect.DeepEqual(a, add) || !reflect.DeepEqual(l, let) {
		t.Errorf("written and read again: %v %v %v %v", s, a, l, err)
	}
	if _, _, _, err := parseSetLines("c :="); err == nil {
		t.Error("an empty expression was read")
	}
	m, err := parseExprLines("a = b == 2\n\nc = 1")
	if err != nil || !reflect.DeepEqual(m, map[string]string{"a": "b == 2", "c": "1"}) {
		t.Errorf("%v %v", m, err)
	}
	for _, bad := range []string{"a == 2", "a", "= 2"} {
		if _, err := parseExprLines(bad); err == nil {
			t.Errorf("%q was read", bad)
		}
	}
}

func TestMatchCond(t *testing.T) {
	yes := true
	for _, c := range []struct {
		cond flow.Cond
		typ  string
		want int
	}{
		{flow.Cond{Ref: "a", Answered: &yes}, "ran", 0},
		{flow.Cond{Ref: "a.q", Answered: &yes, Is: "x"}, "text", -1},
		{flow.Cond{Expr: "true"}, "var", -1},
		{flow.Cond{Ref: "vars.x"}, "var", 4},
		{flow.Cond{Ref: "scan.failed", Above: f64p(0)}, "count", 0},
	} {
		if got, _ := matchCond(c.cond, c.typ, nil); got != c.want {
			t.Errorf("%s: test %d, want %d", c.cond, got, c.want)
		}
	}
	if c := defaultCond([]refChoice{{typ: "expr"}}); c.Expr == "" || c.Ref != "" {
		t.Errorf("a new expression: %+v", c)
	}
}
