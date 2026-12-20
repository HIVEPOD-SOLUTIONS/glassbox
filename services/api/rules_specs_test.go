package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Every rule file in specs/rules must parse and find its facts schema. A published rule keeps using its schema for as
// long as it is in effect, so a schema must not be removed while any rule that names it can still be published or run.
func TestEveryRuleHasItsSchema(t *testing.T) {
	files, err := filepath.Glob("../../specs/rules/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no rule files: %v", err)
	}
	a := &App{specsDir: "../../specs", schemas: map[string]map[string]any{}}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		c, err := ParseRule(raw)
		if err != nil {
			t.Errorf("%s: %v", filepath.Base(f), err)
			continue
		}
		if _, err := a.factsSchema(c.def.FactsSchema); err != nil {
			t.Errorf("%s: facts schema: %v", filepath.Base(f), err)
		}
	}
}
