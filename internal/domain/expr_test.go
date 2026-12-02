package domain

import (
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestExprOperatorsAndShortCircuit(t *testing.T) {
	env := map[string]any{"n": json.Number("3"), "nan": math.NaN()}
	for _, tt := range []struct {
		src  string
		want any
	}{
		{"!true", false}, {"--2", float64(2)}, {"-n", float64(-3)},
		{"false && unknown_call()", false}, {"true || unknown_call()", true},
		{"false || true && !false", true}, {"(false || true) && false", false},
		{"n == 3", true}, {"n != 3", false}, {"null == null", true}, {"0 == null", false},
		{"'3' == 3", false}, {"3 == 2 < 4", false}, {"3 > 2 == true", true}, {"1 == 1 == true", true},
		{"1 < 2", true}, {"2 <= 2", true}, {"2 > 1", true}, {"1 >= 2", false},
		{"'a' < 'b'", true}, {"'a' >= 'a'", true}, {"'2' <= 3", false},
		{"nan >= 0", false}, {"0 <= nan", false}, {"nan == nan", false},
	} {
		t.Run(tt.src, func(t *testing.T) {
			got, err := EvalExpr(tt.src, env)
			if err != nil || got != tt.want {
				t.Fatalf("EvalExpr = %v, %v; want %v", got, err, tt.want)
			}
		})
	}
	for _, src := range []string{"true && unknown_call()", "false || unknown_call()", "-'x'"} {
		if _, err := EvalExpr(src, nil); err == nil {
			t.Errorf("%q should fail when evaluated", src)
		}
	}
}

func TestExprBuiltins(t *testing.T) {
	type key string
	env := map[string]any{
		"nums": [3]int{0, 2, 4}, "m": map[key]string{"found": ""},
		"item": "outer", "itemIndex": 17,
	}
	for _, tt := range []struct {
		src  string
		want any
	}{
		{"length(nums)", 3}, {"length(m)", 1}, {"length('abc')", 3}, {"length(null)", 0},
		{"contains('蓝绿色', '绿')", true}, {"contains('123', 2)", false},
		{"contains(nums, 2)", true}, {"contains(nums, 8)", false},
		{"contains(m, 'found')", true}, {"contains(m, 'missing')", false}, {"contains(null, 2)", false},
		{"any(nums)", true}, {"all(nums)", false}, {"any(null)", false}, {"all(null)", true},
		{"any(nums, item > 3)", true}, {"all(nums, item >= 0)", true},
		{"filter(nums, itemIndex >= 1 && item <= 2)", []any{2}}, {"filter(null, true)", []any{}},
	} {
		t.Run(tt.src, func(t *testing.T) {
			got, err := EvalExpr(tt.src, env)
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("EvalExpr = %#v, %v; want %#v", got, err, tt.want)
			}
		})
	}
	if env["item"] != "outer" || env["itemIndex"] != 17 {
		t.Fatal("predicate altered outer environment")
	}
	for _, src := range []string{"length()", "length(1,2)", "contains(1)", "contains(1,2,3)",
		"any()", "any(1,2,3)", "all()", "all(1,2,3)", "filter(1)", "filter(1,2,3)"} {
		if _, err := ParseExpr(src); err == nil || !strings.Contains(err.Error(), "参数") {
			t.Errorf("%q: expected arity error, got %v", src, err)
		}
	}
}

func TestExprDepth(t *testing.T) {
	for _, tt := range []struct{ name, prefix, value, suffix string }{
		{"group", "(", "1", ")"}, {"negation", "!", "true", ""},
		{"minus", "-", "1", ""}, {"field", "", "a", ".key"},
		{"index", "", "a", "[0]"}, {"nested index", "a[", "0", "]"},
		{"call", "length(", "a", ")"}, {"binary", "", "true", " && true"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			src := func(n int) string { return strings.Repeat(tt.prefix, n) + tt.value + strings.Repeat(tt.suffix, n) }
			if _, err := EvalExpr(src(64), nil); err != nil {
				t.Fatalf("64 layers: %v", err)
			}
			if _, err := ParseExpr(src(65)); err == nil || !strings.Contains(err.Error(), "深度") {
				t.Fatalf("65 layers: want depth error, got %v", err)
			}
		})
	}
	mixed := strings.Repeat("(", 32) + "a" + strings.Repeat(")", 32) + strings.Repeat(".b", 33)
	if _, err := ExtractReferencedNodeIDs(mixed); err == nil || !strings.Contains(err.Error(), "深度") {
		t.Fatalf("mixed nesting: %v", err)
	}
}

func TestExprIndex(t *testing.T) {
	for _, seq := range []any{[]string{"zero", "one"}, [2]string{"zero", "one"}} {
		for _, tt := range []struct{ index, want any }{
			{0, "zero"}, {float32(1), "one"}, {json.Number("1.0"), "one"},
			{nil, nil}, {1.5, nil}, {-0.5, nil}, {-1, nil}, {2, nil},
			{math.NaN(), nil}, {math.Inf(1), nil}, {math.Inf(-1), nil}, {math.MaxFloat64, nil},
			{-float64(math.MinInt), nil}, {math.Nextafter(-float64(math.MinInt), 0), nil},
		} {
			got, err := EvalExpr("seq[index]", map[string]any{"seq": seq, "index": tt.index})
			if err != nil || got != tt.want {
				t.Errorf("%T[%v] = %v, %v; want %v", seq, tt.index, got, err, tt.want)
			}
		}
	}
}

func TestExprLiteralAndSyntax(t *testing.T) {
	got, err := EvalExpr(`"中\"文\\路径\n行\t末😊"`, nil)
	if err != nil || got != "中\"文\\路径\n行\t末😊" {
		t.Fatalf("escaped literal = %q, %v", got, err)
	}
	if ok, err := EvalBoolExpr("'甲'　==　'甲'", nil); err != nil || !ok {
		t.Fatalf("unicode whitespace: %v, %v", ok, err)
	}
	for _, src := range []string{"", "'中文", `"abc\"`, "1 + 2", "a & b", "x | y", "1 = 2",
		"1.2.3", "12tail", "a.b extra", "a[1", "a[1]]", "a.", "(a", "length(1", "all(1,)"} {
		if _, err := ParseExpr(src); err == nil {
			t.Errorf("%q was accepted", src)
		}
	}
}

func TestExprFieldVisibility(t *testing.T) {
	type key string
	type row struct {
		Title   string `json:"显示名,omitempty"`
		Plain   string
		Secret  string `json:"-"`
		private string
	}
	var ptr *row
	var nilMap map[key]int
	env := map[string]any{
		"row": &row{"标题", "公开", "redacted", "private"}, "ptr": ptr,
		"m": map[key]int{"one": 1}, "empty": nilMap, "strings": map[string]string(nil),
	}
	for src, want := range map[string]any{
		"row['显示名']": "标题", "row.plain": "公开", "row.Title": "标题",
		"row.Secret": nil, "row['-']": nil, "row.hidden": nil, "row.private": nil,
		"row['']": nil, "ptr.Title": nil, "empty.key": nil, "strings.key": nil,
		"missing.A.B": nil, "m['one']": 1,
	} {
		got, err := EvalExpr(src, env)
		if err != nil || got != want {
			t.Errorf("%s = %v, %v; want %v", src, got, err, want)
		}
	}
}

func TestExprTemplateAndNodeReferences(t *testing.T) {
	env := map[string]any{"name": "中文", "m": []string{"a"}, "unsupported": make(chan int)}
	tmpl := `{{name}}={{true}}/{{1.5}}/{{m}}|{{}}|{{  }}|{{missing}}|{{a + b}}|{{unsupported}}|{{unclosed`
	if got := RenderExprTemplate(tmpl, env); got != `中文=true/1.5/["a"]||||||{{unclosed` {
		t.Fatalf("rendered %q", got)
	}
	src := `nodes.api.output[nodes["ui"].index] && contains(nodes,"api") && !any(nodes.tests.results,item.passed)`
	refs, err := ExtractReferencedNodeIDs(src)
	if err != nil || !slices.Equal(refs, []string{"api", "tests", "ui"}) {
		t.Fatalf("refs = %v, %v", refs, err)
	}
	for _, src := range []string{"nodes[name]", "nodes['']", "filter(nodes,true)", "true || missing_func()", "a["} {
		if _, err := ExtractReferencedNodeIDs(src); err == nil {
			t.Errorf("accepted unverifiable plan expression %q", src)
		}
	}
}
