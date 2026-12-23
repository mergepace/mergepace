package setupcheck

import "testing"

// Both rows are warnings: optional, never a problem, so they never count
// against "Setup is done".
func TestRulesRowIsOptional(t *testing.T) {
	t.Parallel()
	r := RulesRow("Only the basic rules from this server apply here.")
	if r.Key != KeyRules || r.State != Optional || r.Title != "Only the basic rules from this server apply here." || r.Detail == "" {
		t.Fatalf("row %+v", r)
	}
}

func TestReferencesRow(t *testing.T) {
	t.Parallel()
	if _, ok := ReferencesRow(nil); ok {
		t.Fatal("a row with every reference readable")
	}
	one, ok := ReferencesRow([]UnreadableRef{{Ref: "web:https://a.example", Why: "can't read it", Level: "repository"}})
	if !ok || one.Key != KeyReferences || one.State != Optional || one.Title != "A reference can't be read" || len(one.Refs.Refs) != 1 {
		t.Fatalf("one: %+v", one)
	}
	many, _ := ReferencesRow([]UnreadableRef{{Ref: "a"}, {Ref: "b"}})
	if many.Title != "Some references can't be read" {
		t.Errorf("title %q", many.Title)
	}
}
