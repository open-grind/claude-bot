package review

import (
	"reflect"
	"testing"
)

func TestUnits(t *testing.T) {
	one := NewPlan(changed("cmd/app/main.go", 30), 100, 6)
	two := NewPlan(changed("cmd/app/main.go", 100, "web/app.ts", 100), 100, 6)
	lensed := func(p Plan, lenses ...Lens) Plan {
		p.Lenses = lenses
		return p
	}
	tests := []struct {
		name  string
		plan  Plan
		units []Unit
		solo  bool
	}{
		{"no changed files", lensed(Plan{}, Lenses()...), []Unit{}, true},
		{"one shard without lenses", one, []Unit{{Shard: 0}}, true},
		{"shards without lenses", two, []Unit{{Shard: 0}, {Shard: 1}}, false},
		{"one shard through every lens", lensed(one, Lenses()...), []Unit{{0, Correctness}, {0, Security}, {0, Conventions}, {0, Tests}}, false},
		{"one shard through one lens", lensed(one, Security), []Unit{{0, Security}}, false},
		{"shards through two lenses", lensed(two, Tests, Correctness), []Unit{{0, Tests}, {0, Correctness}, {1, Tests}, {1, Correctness}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.plan.Units(); !reflect.DeepEqual(got, tt.units) {
				t.Errorf("units = %+v, want %+v", got, tt.units)
			}
			if got := tt.plan.Solo(); got != tt.solo {
				t.Errorf("solo = %v, want %v", got, tt.solo)
			}
		})
	}
}

func TestLensList(t *testing.T) {
	if got := LensList(Lenses()); got != "correctness, security, conventions, tests" {
		t.Fatalf("LensList = %q", got)
	}
	if got := LensList(nil); got != "" {
		t.Fatalf("LensList(nil) = %q", got)
	}
}
