package bladec

import (
	"fmt"
	"strings"
	"testing"
)

// testScope has the variables user and loop, the function money, and the
// exposed name OrderStatus with the members Shipped and Label.
type testScope struct{}

func (testScope) ident(name string) (string, error) {
	if name == "user" || name == "loop" {
		return "$" + name, nil
	}
	if isExported(name) {
		return "$." + name, nil
	}

	return "", fmt.Errorf("undefined: %s", name)
}

func (testScope) root() string { return "$" }

func (testScope) local(name string) bool { return name == "user" || name == "loop" }

func (testScope) exposed(name, member string) (bool, bool) {
	if name != "OrderStatus" {
		return false, false
	}

	return true, member == "Shipped" || member == "Label"
}

func (testScope) hasFunc(name string) bool { return name == "money" || name == "route" }

func TestCompileExpr(t *testing.T) {
	tests := []struct{ src, want string }{
		{`Title`, `$.Title`},
		{`user.ID`, `$user.ID`},
		{`Order.Customer.Name`, `$.Order.Customer.Name`},
		{`user.Can("edit", Post)`, `(bladeCall $user "Can" "edit" $.Post)`},
		{`IsError()`, `(bladeCall $ "IsError")`},
		{`Items["sku"]`, `(bladeIndex $.Items "sku")`},
		{`Items[0]`, `(bladeIndex $.Items 0)`},
		{`Items[1:3]`, `(slice $.Items 1 3)`},
		{`Items[:2]`, `(slice $.Items 0 2)`},
		{`len(Items)`, `(bladeLen $.Items)`},
		{`"Hi " + Name`, `(bladeAdd "Hi " $.Name)`},
		{"`raw \\n`", `"raw \\n"`},
		{`A > 1 && !B`, `(and (bladeGt $.A 1) (not (bladeTruthy $.B)))`},
		{`A == nil || B != 2`, `(or (bladeEq $.A nil) (not (bladeEq $.B 2)))`},
		{`cond(user != nil, user.Name, "guest")`, `(bladeCond (not (bladeEq $user nil)) $user.Name "guest")`},
		{`or(Name, "Anon")`, `(bladeOr $.Name "Anon")`},
		{`A + B*2`, `(bladeAdd $.A (bladeMul $.B 2))`},
		{`-A`, `(bladeNeg $.A)`},
		{`-1.5`, `-1.5`},
		{`1_000`, `1000`},
		{`int(Count)`, `(bladeConvert "int" $.Count)`},
		{`string(user.Status)`, `(bladeConvert "string" $user.Status)`},
		{`[]string{"a", "b"}`, `(bladeList "a" "b")`},
		{`M{"p-4": true, "bg-red": Error}`, `(bladeArray "p-4" true "bg-red" $.Error)`},
		{`M{}`, `(bladeArray)`},
		{`[]M{{"a": 1}}`, `(bladeList (bladeArray "a" 1))`},
		{`map[string]int{"a": 1}`, `(bladeArray "a" 1)`},
		{`OrderStatus.Shipped`, `(bladeStatic "OrderStatus" "Shipped")`},
		{`OrderStatus.Label(user.Status)`, `(bladeStaticCall "OrderStatus" "Label" $user.Status)`},
		{`money(Total)`, `(money $.Total)`},
		{`route("posts.show", "post", Post.ID)`, `(route "posts.show" "post" $.Post.ID)`},
		{`printf("%.2f", Total)`, `(printf "%.2f" $.Total)`},
		{`loop.Parent.Iteration`, `$loop.Parent.Iteration`},
		{`true`, `true`},
		{`nil`, `nil`},
		{`'x'`, `'x'`},
	}
	for _, test := range tests {
		got, err := compileExpr(test.src, testScope{})
		if err != nil {
			t.Errorf("%s: %v", test.src, err)
			continue
		}
		if got != test.want {
			t.Errorf("%s\n got: %s\nwant: %s", test.src, got, test.want)
		}
	}
}

func TestCompileExprRejectsUnsupportedSyntax(t *testing.T) {
	tests := map[string]string{
		`$title`:                    `syntax error`,
		`func() int { return 1 }()`: `can't declare functions`,
		`unknown(1)`:                `undefined: unknown`,
		`title`:                     `undefined: title`,
		`OrderStatus.Missing`:       `OrderStatus has no member Missing`,
		`A << 2`:                    `the << operator isn't supported`,
		`Point{X: 1}`:               `not struct literals`,
		`*user`:                     `read through pointers`,
		`money(Items...)`:           `can't spread`,
		`append(Items, 1)`:          `undefined: append`,
		`len(A, B)`:                 `len takes 1 argument, not 2`,
		`"x".Name`:                  `has no field Name`,
	}
	for src, want := range tests {
		_, err := compileExpr(src, testScope{})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want an error containing %q", src, err, want)
		}
	}
}
