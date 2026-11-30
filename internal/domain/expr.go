package domain

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

type exprTokKind int

const (
	tokEOF exprTokKind = iota
	tokIdent
	tokString
	tokNumber
	tokBool
	tokNull
	tokDot
	tokLBracket
	tokRBracket
	tokLParen
	tokRParen
	tokComma
	tokBang
	tokAnd
	tokOr
	tokEq
	tokNeq
	tokLt
	tokLte
	tokGt
	tokGte
	tokMinus
)

type exprToken struct {
	kind exprTokKind
	val  string
	num  float64
	b    bool
	pos  int
}

func tokenizeExpr(src string) ([]exprToken, error) {
	var toks []exprToken
	i := 0
	n := len(src)
	for i < n {
		c := src[i]
		if unicode.IsSpace(rune(c)) {
			i++
			continue
		}
		if i+1 < n {
			two := src[i : i+2]
			switch two {
			case "&&":
				toks = append(toks, exprToken{kind: tokAnd, val: two, pos: i})
				i += 2
				continue
			case "||":
				toks = append(toks, exprToken{kind: tokOr, val: two, pos: i})
				i += 2
				continue
			case "==":
				toks = append(toks, exprToken{kind: tokEq, val: two, pos: i})
				i += 2
				continue
			case "!=":
				toks = append(toks, exprToken{kind: tokNeq, val: two, pos: i})
				i += 2
				continue
			case "<=":
				toks = append(toks, exprToken{kind: tokLte, val: two, pos: i})
				i += 2
				continue
			case ">=":
				toks = append(toks, exprToken{kind: tokGte, val: two, pos: i})
				i += 2
				continue
			}
		}
		switch c {
		case '.':
			toks = append(toks, exprToken{kind: tokDot, val: ".", pos: i})
			i++
		case '[':
			toks = append(toks, exprToken{kind: tokLBracket, val: "[", pos: i})
			i++
		case ']':
			toks = append(toks, exprToken{kind: tokRBracket, val: "]", pos: i})
			i++
		case '(':
			toks = append(toks, exprToken{kind: tokLParen, val: "(", pos: i})
			i++
		case ')':
			toks = append(toks, exprToken{kind: tokRParen, val: ")", pos: i})
			i++
		case ',':
			toks = append(toks, exprToken{kind: tokComma, val: ",", pos: i})
			i++
		case '!':
			toks = append(toks, exprToken{kind: tokBang, val: "!", pos: i})
			i++
		case '<':
			toks = append(toks, exprToken{kind: tokLt, val: "<", pos: i})
			i++
		case '>':
			toks = append(toks, exprToken{kind: tokGt, val: ">", pos: i})
			i++
		case '-':
			toks = append(toks, exprToken{kind: tokMinus, val: "-", pos: i})
			i++
		case '"', '\'':
			quote := c
			start := i
			i++
			var sb strings.Builder
			closed := false
			for i < n {
				ch := src[i]
				if ch == '\\' && i+1 < n {
					next := src[i+1]
					switch next {
					case 'n':
						sb.WriteByte('\n')
					case 't':
						sb.WriteByte('\t')
					case '\\', '"', '\'':
						sb.WriteByte(next)
					default:
						sb.WriteByte(next)
					}
					i += 2
					continue
				}
				if ch == quote {
					closed = true
					i++
					break
				}
				sb.WriteByte(ch)
				i++
			}
			if !closed {
				return nil, fmt.Errorf("表达式字符串未闭合 (位置 %d)", start)
			}
			toks = append(toks, exprToken{kind: tokString, val: sb.String(), pos: start})
		default:
			if c >= '0' && c <= '9' {
				start := i
				seenDot := false
				for i < n && ((src[i] >= '0' && src[i] <= '9') || (src[i] == '.' && !seenDot)) {
					if src[i] == '.' {
						seenDot = true
					}
					i++
				}
				raw := src[start:i]
				num, err := strconv.ParseFloat(raw, 64)
				if err != nil {
					return nil, fmt.Errorf("数字字面量 %q 不合法: %w", raw, err)
				}
				toks = append(toks, exprToken{kind: tokNumber, val: raw, num: num, pos: start})
			} else if isIdentStart(c) {
				start := i
				for i < n && isIdentContinue(src[i]) {
					i++
				}
				ident := src[start:i]
				switch ident {
				case "true":
					toks = append(toks, exprToken{kind: tokBool, val: ident, b: true, pos: start})
				case "false":
					toks = append(toks, exprToken{kind: tokBool, val: ident, b: false, pos: start})
				case "null":
					toks = append(toks, exprToken{kind: tokNull, val: ident, pos: start})
				default:
					toks = append(toks, exprToken{kind: tokIdent, val: ident, pos: start})
				}
			} else {
				return nil, fmt.Errorf("表达式存在不支持的字符 %q (位置 %d)", string(c), i)
			}
		}
	}
	toks = append(toks, exprToken{kind: tokEOF, pos: n})
	return toks, nil
}

func isIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isIdentContinue(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9') || c == '-'
}

type exprNode interface {
	eval(env map[string]any) (any, error)
	collectNodeRefs(out map[string]bool)
}

// Expr is a parsed safe pure-Go expression AST.
type Expr struct {
	root exprNode
}

// Eval evaluates the expression against env safely without panicking.
func (e Expr) Eval(env map[string]any) (any, error) {
	if e.root == nil {
		return nil, fmt.Errorf("empty expression")
	}
	return e.root.eval(env)
}

type literalExpr struct {
	val any
}

func (l literalExpr) eval(_ map[string]any) (any, error) { return l.val, nil }
func (l literalExpr) collectNodeRefs(_ map[string]bool)  {}

type identExpr struct {
	name string
}

func (id identExpr) eval(env map[string]any) (any, error) {
	if env == nil {
		return nil, nil
	}
	return env[id.name], nil
}
func (id identExpr) collectNodeRefs(_ map[string]bool) {}

type memberExpr struct {
	target exprNode
	field  string
}

func (m memberExpr) eval(env map[string]any) (any, error) {
	base, err := m.target.eval(env)
	if err != nil || base == nil {
		return nil, err
	}
	return lookupField(base, m.field), nil
}

func (m memberExpr) collectNodeRefs(out map[string]bool) {
	if id, ok := m.target.(identExpr); ok && id.name == "nodes" && m.field != "" {
		out[m.field] = true
	}
	m.target.collectNodeRefs(out)
}

type indexExpr struct {
	target exprNode
	index  exprNode
}

func (ix indexExpr) eval(env map[string]any) (any, error) {
	base, err := ix.target.eval(env)
	if err != nil || base == nil {
		return nil, err
	}
	keyVal, err := ix.index.eval(env)
	if err != nil || keyVal == nil {
		return nil, err
	}
	switch k := keyVal.(type) {
	case string:
		return lookupField(base, k), nil
	default:
		if num, ok := asFloat(k); ok {
			idx := int(num)
			rv := reflect.ValueOf(base)
			if rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array {
				if idx < 0 || idx >= rv.Len() {
					return nil, nil
				}
				return rv.Index(idx).Interface(), nil
			}
		}
	}
	return nil, nil
}

func (ix indexExpr) collectNodeRefs(out map[string]bool) {
	if id, ok := ix.target.(identExpr); ok && id.name == "nodes" {
		if lit, ok := ix.index.(literalExpr); ok {
			if s, ok := lit.val.(string); ok && s != "" {
				out[s] = true
			}
		}
	}
	ix.target.collectNodeRefs(out)
	ix.index.collectNodeRefs(out)
}

type unaryExpr struct {
	op   exprTokKind
	body exprNode
}

func (u unaryExpr) eval(env map[string]any) (any, error) {
	v, err := u.body.eval(env)
	if err != nil {
		return nil, err
	}
	switch u.op {
	case tokBang:
		return !IsExprTruthy(v), nil
	case tokMinus:
		num, ok := asFloat(v)
		if !ok {
			return nil, fmt.Errorf("一元负号只能作用于数字，实际值=%v", v)
		}
		return -num, nil
	default:
		return nil, fmt.Errorf("未知一元操作符")
	}
}

func (u unaryExpr) collectNodeRefs(out map[string]bool) { u.body.collectNodeRefs(out) }

type binaryExpr struct {
	op    exprTokKind
	left  exprNode
	right exprNode
}

func (b binaryExpr) eval(env map[string]any) (any, error) {
	switch b.op {
	case tokAnd:
		lv, err := b.left.eval(env)
		if err != nil {
			return nil, err
		}
		if !IsExprTruthy(lv) {
			return false, nil
		}
		rv, err := b.right.eval(env)
		if err != nil {
			return nil, err
		}
		return IsExprTruthy(rv), nil
	case tokOr:
		lv, err := b.left.eval(env)
		if err != nil {
			return nil, err
		}
		if IsExprTruthy(lv) {
			return true, nil
		}
		rv, err := b.right.eval(env)
		if err != nil {
			return nil, err
		}
		return IsExprTruthy(rv), nil
	}

	lv, err := b.left.eval(env)
	if err != nil {
		return nil, err
	}
	rv, err := b.right.eval(env)
	if err != nil {
		return nil, err
	}
	switch b.op {
	case tokEq:
		return valuesEqual(lv, rv), nil
	case tokNeq:
		return !valuesEqual(lv, rv), nil
	case tokLt, tokLte, tokGt, tokGte:
		cmp, ok := compareValues(lv, rv)
		if !ok {
			return false, nil
		}
		switch b.op {
		case tokLt:
			return cmp < 0, nil
		case tokLte:
			return cmp <= 0, nil
		case tokGt:
			return cmp > 0, nil
		case tokGte:
			return cmp >= 0, nil
		}
	}
	return nil, fmt.Errorf("未知二元操作符")
}

func (b binaryExpr) collectNodeRefs(out map[string]bool) {
	b.left.collectNodeRefs(out)
	b.right.collectNodeRefs(out)
}

type callExpr struct {
	fn   string
	args []exprNode
}

func (c callExpr) eval(env map[string]any) (any, error) {
	switch c.fn {
	case "length":
		if len(c.args) != 1 {
			return nil, fmt.Errorf("length() 需要 1 个参数")
		}
		v, err := c.args[0].eval(env)
		if err != nil {
			return nil, err
		}
		return exprLength(v), nil
	case "contains":
		if len(c.args) != 2 {
			return nil, fmt.Errorf("contains() 需要 2 个参数")
		}
		container, err := c.args[0].eval(env)
		if err != nil {
			return nil, err
		}
		needle, err := c.args[1].eval(env)
		if err != nil {
			return nil, err
		}
		return exprContains(container, needle), nil
	case "any":
		if len(c.args) < 1 || len(c.args) > 2 {
			return nil, fmt.Errorf("any() 需要 1 或 2 个参数")
		}
		listVal, err := c.args[0].eval(env)
		if err != nil {
			return nil, err
		}
		items := toAnySlice(listVal)
		for idx, item := range items {
			if len(c.args) == 1 {
				if IsExprTruthy(item) {
					return true, nil
				}
				continue
			}
			predEnv := withItemEnv(env, item, idx)
			pv, err := c.args[1].eval(predEnv)
			if err != nil {
				return nil, err
			}
			if IsExprTruthy(pv) {
				return true, nil
			}
		}
		return false, nil
	case "all":
		if len(c.args) < 1 || len(c.args) > 2 {
			return nil, fmt.Errorf("all() 需要 1 或 2 个参数")
		}
		listVal, err := c.args[0].eval(env)
		if err != nil {
			return nil, err
		}
		items := toAnySlice(listVal)
		for idx, item := range items {
			if len(c.args) == 1 {
				if !IsExprTruthy(item) {
					return false, nil
				}
				continue
			}
			predEnv := withItemEnv(env, item, idx)
			pv, err := c.args[1].eval(predEnv)
			if err != nil {
				return nil, err
			}
			if !IsExprTruthy(pv) {
				return false, nil
			}
		}
		return true, nil
	case "filter":
		if len(c.args) != 2 {
			return nil, fmt.Errorf("filter() 需要 2 个参数")
		}
		listVal, err := c.args[0].eval(env)
		if err != nil {
			return nil, err
		}
		items := toAnySlice(listVal)
		out := make([]any, 0, len(items))
		for idx, item := range items {
			predEnv := withItemEnv(env, item, idx)
			pv, err := c.args[1].eval(predEnv)
			if err != nil {
				return nil, err
			}
			if IsExprTruthy(pv) {
				out = append(out, item)
			}
		}
		return out, nil
	default:
		return nil, fmt.Errorf("不支持的函数 %q", c.fn)
	}
}

func (c callExpr) collectNodeRefs(out map[string]bool) {
	for _, a := range c.args {
		a.collectNodeRefs(out)
	}
}

type exprParser struct {
	toks []exprToken
	pos  int
}

func (p *exprParser) peek() exprToken {
	if p.pos >= len(p.toks) {
		return exprToken{kind: tokEOF}
	}
	return p.toks[p.pos]
}

func (p *exprParser) next() exprToken {
	t := p.peek()
	if p.pos < len(p.toks) {
		p.pos++
	}
	return t
}

func (p *exprParser) parseOr() (exprNode, error) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == tokOr {
		op := p.next().kind
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		left = binaryExpr{op: op, left: left, right: right}
	}
	return left, nil
}

func (p *exprParser) parseAnd() (exprNode, error) {
	left, err := p.parseEq()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == tokAnd {
		op := p.next().kind
		right, err := p.parseEq()
		if err != nil {
			return nil, err
		}
		left = binaryExpr{op: op, left: left, right: right}
	}
	return left, nil
}

func (p *exprParser) parseEq() (exprNode, error) {
	left, err := p.parseCmp()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == tokEq || p.peek().kind == tokNeq {
		op := p.next().kind
		right, err := p.parseCmp()
		if err != nil {
			return nil, err
		}
		left = binaryExpr{op: op, left: left, right: right}
	}
	return left, nil
}

func (p *exprParser) parseCmp() (exprNode, error) {
	left, err := p.parseUnary()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == tokLt || p.peek().kind == tokLte || p.peek().kind == tokGt || p.peek().kind == tokGte {
		op := p.next().kind
		right, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		left = binaryExpr{op: op, left: left, right: right}
	}
	return left, nil
}

func (p *exprParser) parseUnary() (exprNode, error) {
	if p.peek().kind == tokBang || p.peek().kind == tokMinus {
		op := p.next().kind
		body, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return unaryExpr{op: op, body: body}, nil
	}
	return p.parsePostfix()
}

func (p *exprParser) parsePostfix() (exprNode, error) {
	base, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}
	for {
		switch p.peek().kind {
		case tokDot:
			p.next()
			fieldTok := p.peek()
			if fieldTok.kind != tokIdent && fieldTok.kind != tokBool && fieldTok.kind != tokNull {
				return nil, fmt.Errorf("'.' 后期望字段名，实际为 %q", fieldTok.val)
			}
			p.next()
			base = memberExpr{target: base, field: fieldTok.val}
		case tokLBracket:
			p.next()
			idx, err := p.parseOr()
			if err != nil {
				return nil, err
			}
			if p.peek().kind != tokRBracket {
				return nil, fmt.Errorf("缺少右括号 ']'")
			}
			p.next()
			base = indexExpr{target: base, index: idx}
		default:
			return base, nil
		}
	}
}

func (p *exprParser) parsePrimary() (exprNode, error) {
	t := p.peek()
	switch t.kind {
	case tokLParen:
		p.next()
		inner, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		if p.peek().kind != tokRParen {
			return nil, fmt.Errorf("缺少右括号 ')'")
		}
		p.next()
		return inner, nil
	case tokString:
		p.next()
		return literalExpr{val: t.val}, nil
	case tokNumber:
		p.next()
		return literalExpr{val: t.num}, nil
	case tokBool:
		p.next()
		return literalExpr{val: t.b}, nil
	case tokNull:
		p.next()
		return literalExpr{val: nil}, nil
	case tokIdent:
		p.next()
		if p.peek().kind == tokLParen {
			p.next()
			var args []exprNode
			if p.peek().kind != tokRParen {
				for {
					arg, err := p.parseOr()
					if err != nil {
						return nil, err
					}
					args = append(args, arg)
					if p.peek().kind == tokComma {
						p.next()
						continue
					}
					break
				}
			}
			if p.peek().kind != tokRParen {
				return nil, fmt.Errorf("函数调用 %s 缺少右括号 ')'", t.val)
			}
			p.next()
			switch t.val {
			case "length", "contains", "any", "all", "filter":
			default:
				return nil, fmt.Errorf("不支持的函数 %q", t.val)
			}
			if (t.val == "length" && len(args) != 1) ||
				(t.val == "contains" && len(args) != 2) ||
				((t.val == "any" || t.val == "all") && (len(args) < 1 || len(args) > 2)) ||
				(t.val == "filter" && len(args) != 2) {
				return nil, fmt.Errorf("函数 %s() 参数数量不合法", t.val)
			}
			return callExpr{fn: t.val, args: args}, nil
		}
		return identExpr{name: t.val}, nil
	default:
		return nil, fmt.Errorf("表达式语法错误，意外标记 %q (位置 %d)", t.val, t.pos)
	}
}

// ParseExpr parses a pure-Go condition or item-selection expression into a reusable AST.
func ParseExpr(src string) (Expr, error) {
	trimmed := strings.TrimSpace(src)
	if trimmed == "" {
		return Expr{}, fmt.Errorf("表达式不能为空")
	}
	toks, err := tokenizeExpr(trimmed)
	if err != nil {
		return Expr{}, err
	}
	p := &exprParser{toks: toks}
	root, err := p.parseOr()
	if err != nil {
		return Expr{}, err
	}
	if p.peek().kind != tokEOF {
		return Expr{}, fmt.Errorf("表达式末尾存在多余标记 %q", p.peek().val)
	}
	return Expr{root: root}, nil
}

// EvalExpr parses and evaluates src against env.
func EvalExpr(src string, env map[string]any) (any, error) {
	e, err := ParseExpr(src)
	if err != nil {
		return nil, err
	}
	return e.Eval(env)
}

// EvalBoolExpr evaluates src and converts the result to a boolean using JS-like truthiness.
func EvalBoolExpr(src string, env map[string]any) (bool, error) {
	v, err := EvalExpr(src, env)
	if err != nil {
		return false, err
	}
	return IsExprTruthy(v), nil
}

// ExtractReferencedNodeIDs returns all distinct <id> tokens referenced via nodes.<id> or nodes["<id>"].
func ExtractReferencedNodeIDs(src string) ([]string, error) {
	e, err := ParseExpr(src)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	e.root.collectNodeRefs(seen)
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	return out, nil
}

var templateExprPattern = regexp.MustCompile(`\{\{([^{}]+)\}\}`)

// RenderExprTemplate replaces {{expr}} placeholders in tmpl safely using env.
func RenderExprTemplate(tmpl string, env map[string]any) string {
	return templateExprPattern.ReplaceAllStringFunc(tmpl, func(match string) string {
		inner := strings.TrimSpace(match[2 : len(match)-2])
		if inner == "" {
			return ""
		}
		v, err := EvalExpr(inner, env)
		if err != nil || v == nil {
			return ""
		}
		switch typed := v.(type) {
		case string:
			return typed
		case bool:
			if typed {
				return "true"
			}
			return "false"
		case float64:
			if typed == float64(int64(typed)) {
				return strconv.FormatInt(int64(typed), 10)
			}
			return strconv.FormatFloat(typed, 'f', -1, 64)
		case int:
			return strconv.Itoa(typed)
		case int64:
			return strconv.FormatInt(typed, 10)
		default:
			b, err := json.Marshal(typed)
			if err != nil {
				return fmt.Sprint(typed)
			}
			return string(b)
		}
	})
}

// IsExprTruthy coerces arbitrary JSON/Go values to boolean cleanly.
func IsExprTruthy(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	case float32:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case json.Number:
		f, err := x.Float64()
		return err == nil && f != 0
	default:
		rv := reflect.ValueOf(v)
		switch rv.Kind() {
		case reflect.Slice, reflect.Array, reflect.Map:
			return rv.Len() > 0
		}
		return true
	}
}

func withItemEnv(base map[string]any, item any, idx int) map[string]any {
	out := make(map[string]any, len(base)+2)
	for k, v := range base {
		out[k] = v
	}
	out["item"] = item
	out["itemIndex"] = idx
	return out
}

func lookupField(base any, field string) any {
	switch m := base.(type) {
	case map[string]any:
		return m[field]
	case map[string]string:
		return m[field]
	default:
		rv := reflect.ValueOf(base)
		if rv.Kind() == reflect.Ptr {
			if rv.IsNil() {
				return nil
			}
			rv = rv.Elem()
		}
		if rv.Kind() == reflect.Map && rv.Type().Key().Kind() == reflect.String {
			val := rv.MapIndex(reflect.ValueOf(field))
			if !val.IsValid() {
				return nil
			}
			return val.Interface()
		}
		if rv.Kind() == reflect.Struct {
			rt := rv.Type()
			for i := 0; i < rt.NumField(); i++ {
				sf := rt.Field(i)
				tag := strings.Split(sf.Tag.Get("json"), ",")[0]
				if tag == field || strings.EqualFold(sf.Name, field) {
					return rv.Field(i).Interface()
				}
			}
		}
	}
	return nil
}

func asFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func valuesEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if fa, okA := asFloat(a); okA {
		if fb, okB := asFloat(b); okB {
			return fa == fb
		}
	}
	return reflect.DeepEqual(a, b)
}

func compareValues(a, b any) (int, bool) {
	if fa, okA := asFloat(a); okA {
		if fb, okB := asFloat(b); okB {
			switch {
			case fa < fb:
				return -1, true
			case fa > fb:
				return 1, true
			default:
				return 0, true
			}
		}
	}
	sa, okA := a.(string)
	sb, okB := b.(string)
	if okA && okB {
		switch {
		case sa < sb:
			return -1, true
		case sa > sb:
			return 1, true
		default:
			return 0, true
		}
	}
	return 0, false
}

func exprLength(v any) int {
	if v == nil {
		return 0
	}
	if s, ok := v.(string); ok {
		return len(s)
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map:
		return rv.Len()
	default:
		return 0
	}
}

func exprContains(container, needle any) bool {
	if container == nil {
		return false
	}
	if s, ok := container.(string); ok {
		ns, ok2 := needle.(string)
		if ok2 {
			return strings.Contains(s, ns)
		}
		return false
	}
	rv := reflect.ValueOf(container)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		for i := 0; i < rv.Len(); i++ {
			if valuesEqual(rv.Index(i).Interface(), needle) {
				return true
			}
		}
	case reflect.Map:
		if ks, ok := needle.(string); ok && rv.Type().Key().Kind() == reflect.String {
			return rv.MapIndex(reflect.ValueOf(ks)).IsValid()
		}
	}
	return false
}

func toAnySlice(v any) []any {
	if v == nil {
		return nil
	}
	if s, ok := v.([]any); ok {
		return s
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return nil
	}
	out := make([]any, rv.Len())
	for i := 0; i < rv.Len(); i++ {
		out[i] = rv.Index(i).Interface()
	}
	return out
}
