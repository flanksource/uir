package symboldiff

import (
	"cmp"
	"slices"
	"strings"
)

// MoveKind is how code travelled between symbols.
type MoveKind string

const (
	// MoveMove is code a removed symbol held, now in one other symbol.
	MoveMove MoveKind = "move"
	// MoveExtract is code that left a symbol that remains, now in one other symbol.
	MoveExtract MoveKind = "extract"
	// MoveDuplicate is code that left one symbol and now appears in several.
	MoveDuplicate MoveKind = "duplicate"
	// MoveMerge is code from several symbols now in one.
	MoveMerge MoveKind = "merge"
)

// MoveSite is a symbol a move starts or ends in.
type MoveSite struct {
	Path   string `json:"path"`
	Symbol string `json:"symbol"`
}

// Move is code deleted from From and inserted into To. Lines counts the deleted lines found again.
type Move struct {
	Kind  MoveKind   `json:"kind"`
	From  []MoveSite `json:"from"`
	To    []MoveSite `json:"to"`
	Lines int        `json:"lines"`
}

// minMoveLines is the shortest run of lines a move is reported for, and minMoveChars the least
// non-space text such a run carries, so closing braces and "return nil" never make a move.
const (
	minMoveLines = 3
	minMoveChars = 24
)

type moveLink struct{ from, to MoveSite }

// CrossMoves finds code that moved between symbols, from the edits of rows diffed with Options.Edits:
// a run of at least minMoveLines lines deleted from one symbol and inserted, in order, into another.
// A symbol both sides pair 1:1 is already a moved or renamed row; CrossMoves finds the rest: code
// extracted into a new helper, duplicated into several, or merged from several into one.
func CrossMoves(rows []Row) []Move {
	deleted, inserted := map[string][]windowAt{}, map[string][]windowAt{}
	classes := map[MoveSite]Class{}
	for _, row := range rows {
		if row.MovedAway || row.Edit == nil {
			continue
		}
		site := MoveSite{Path: cmp.Or(row.PathAfter, row.PathBefore), Symbol: row.DisplayName()}
		classes[site] = row.Class
		minus, plus := sampleSides(row.Edit.Sample)
		indexWindows(deleted, site, minus)
		indexWindows(inserted, site, plus)
	}
	covered := map[moveLink]map[int]bool{}
	for key, sources := range deleted {
		// A run deleted from several symbols, or inserted into more than maxMoveTargets, is
		// boilerplate (error checks, flag wiring) and says nothing about where code went.
		if distinctSites(sources) != 1 || distinctSites(inserted[key]) > maxMoveTargets {
			continue
		}
		for _, source := range sources {
			for _, target := range inserted[key] {
				if source.site == target.site {
					continue
				}
				link := moveLink{source.site, target.site}
				if covered[link] == nil {
					covered[link] = map[int]bool{}
				}
				for line := range minMoveLines {
					covered[link][source.line+line] = true
				}
			}
		}
	}
	return groupMoves(covered, classes)
}

// maxMoveTargets is the most symbols one deleted run may be found again in to count as duplicated.
const maxMoveTargets = 4

type windowAt struct {
	site MoveSite
	line int
}

func distinctSites(windows []windowAt) int {
	sites := map[MoveSite]bool{}
	for _, window := range windows {
		sites[window.site] = true
	}
	return len(sites)
}

func sampleSides(sample string) (minus, plus []string) {
	for _, line := range strings.Split(sample, "\n") {
		switch {
		case strings.HasPrefix(line, "-"):
			minus = append(minus, line[1:])
		case strings.HasPrefix(line, "+"):
			plus = append(plus, line[1:])
		}
	}
	return minus, plus
}

func indexWindows(index map[string][]windowAt, site MoveSite, lines []string) {
	for start := 0; start+minMoveLines <= len(lines); start++ {
		window := lines[start : start+minMoveLines]
		chars := 0
		for _, line := range window {
			chars += len(strings.Join(strings.Fields(line), ""))
		}
		if chars < minMoveChars {
			continue
		}
		key := strings.Join(window, "\n")
		index[key] = append(index[key], windowAt{site: site, line: start})
	}
}

// groupMoves turns line coverage per source and target into moves: a target fed by several sources is
// a merge; a source feeding several targets a duplicate; else a move or an extract, by whether the
// source symbol was removed.
func groupMoves(covered map[moveLink]map[int]bool, classes map[MoveSite]Class) []Move {
	sourcesOf, targetsOf := map[MoveSite][]MoveSite{}, map[MoveSite][]MoveSite{}
	lines := map[moveLink]int{}
	for link, set := range covered {
		lines[link] = len(set)
		sourcesOf[link.to] = append(sourcesOf[link.to], link.from)
		targetsOf[link.from] = append(targetsOf[link.from], link.to)
	}
	var moves []Move
	merged := map[MoveSite]bool{}
	for target, sources := range sourcesOf {
		if len(sources) < 2 {
			continue
		}
		total := 0
		for _, source := range sources {
			total += lines[moveLink{source, target}]
			merged[source] = true
		}
		moves = append(moves, Move{Kind: MoveMerge, From: sortedSites(sources), To: []MoveSite{target}, Lines: total})
	}
	for source, targets := range targetsOf {
		if merged[source] {
			continue
		}
		total := 0
		for _, target := range targets {
			total = max(total, lines[moveLink{source, target}])
		}
		kind := MoveExtract
		switch {
		case len(targets) > 1:
			kind = MoveDuplicate
		case classes[source] == ClassRemoved:
			kind = MoveMove
		}
		moves = append(moves, Move{Kind: kind, From: []MoveSite{source}, To: sortedSites(targets), Lines: total})
	}
	slices.SortFunc(moves, func(a, b Move) int {
		return cmp.Or(compareSite(a.To[0], b.To[0]), compareSite(a.From[0], b.From[0]))
	})
	return moves
}

func sortedSites(sites []MoveSite) []MoveSite {
	sites = slices.Clone(sites)
	slices.SortFunc(sites, compareSite)
	return sites
}

func compareSite(a, b MoveSite) int {
	return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Symbol, b.Symbol))
}
