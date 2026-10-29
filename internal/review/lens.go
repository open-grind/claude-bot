package review

import "strings"

type Lens string

const (
	Correctness Lens = "correctness"
	Security    Lens = "security"
	Conventions Lens = "conventions"
	Tests       Lens = "tests"
)

func Lenses() []Lens {
	return []Lens{Correctness, Security, Conventions, Tests}
}

func LensList(lenses []Lens) string {
	names := make([]string, len(lenses))
	for i, lens := range lenses {
		names[i] = string(lens)
	}
	return strings.Join(names, ", ")
}

type Unit struct {
	Shard int
	Lens  Lens
}

func (p Plan) Units() []Unit {
	lenses := p.Lenses
	if len(lenses) == 0 {
		lenses = []Lens{""}
	}
	units := make([]Unit, 0, len(p.Shards)*len(lenses))
	for shard := range p.Shards {
		for _, lens := range lenses {
			units = append(units, Unit{Shard: shard, Lens: lens})
		}
	}
	return units
}

func (p Plan) Solo() bool {
	return len(p.Shards) == 0 || len(p.Shards) == 1 && len(p.Lenses) == 0
}
