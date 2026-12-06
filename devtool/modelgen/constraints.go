package main

import (
	"fmt"
	"go/ast"
	"go/build/constraint"
)

// sourceConstraint returns the file's //go:build constraint. A //go:build line wins over // +build.
func sourceConstraint(file *ast.File, filename string) (string, error) {
	var explicit constraint.Expr
	var legacy constraint.Expr
	for _, group := range file.Comments {
		if group.Pos() > file.Package {
			break
		}
		for _, comment := range group.List {
			text := comment.Text
			if !constraint.IsGoBuild(text) && !constraint.IsPlusBuild(text) {
				continue
			}
			expr, err := constraint.Parse(text)
			if err != nil {
				return "", fmt.Errorf("%s: %w", filename, err)
			}
			if constraint.IsGoBuild(text) {
				explicit = expr
			} else {
				legacy = andConstraint(legacy, expr)
			}
		}
	}
	if explicit == nil {
		explicit = legacy
	}
	if explicit == nil {
		return "", nil
	}

	return explicit.String(), nil
}

func andConstraint(a, b constraint.Expr) constraint.Expr {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}

	return &constraint.AndExpr{X: a, Y: b}
}
