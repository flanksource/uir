package symboldiff

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/token"
	"go/types"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Edit is what changed inside a symbol whose source was read on both sides. Two symbols with equal
// Exact fingerprints received the same edit; Loose also matches when the edit's local identifiers
// differ (a renamed variable, another receiver), keeping selectors, builtins, and keywords.
type Edit struct {
	Exact string `json:"exact"`
	Loose string `json:"loose"`
	// Sample is the changed lines, "-" for the old side and "+" for the new, indentation dropped.
	Sample string `json:"sample"`
}

var identifierPattern = regexp.MustCompile(`^[\p{L}_][\p{L}\p{N}_]*$`)

// withEdit adds what Options.Edits reports to a pairing's row: its symbol id, edit, and effect delta.
func withEdit(row Row, pair *pairing, tokenizer Tokenizer) Row {
	if id := pair.reported().symbol.ID; id != nil {
		row.SymbolID = *id
	}
	if row.Class != ClassFormat {
		row.Edit = editOf(pair, tokenizer)
	}
	row.EffectsAdded, row.EffectsRemoved = effectDelta(pair)
	return row
}

// editOf fingerprints the changed lines of a pairing's extents: for an added or removed symbol, every
// line of the side it exists on, so equal symbols added twice share a fingerprint and CrossMoves can
// find the code a symbol left or arrived with. It is nil when a present side's source was not read or
// the extents differ only in whitespace.
func editOf(pair *pairing, tokenizer Tokenizer) *Edit {
	var before, after, beforeName, afterName string
	for _, side := range []struct {
		entry      *entry
		text, name *string
	}{{pair.before, &before, &beforeName}, {pair.after, &after, &afterName}} {
		if side.entry == nil {
			continue
		}
		if !side.entry.decoded() {
			return nil
		}
		if *side.text, *side.name = extentText(side.entry); *side.text == "" {
			return nil
		}
	}
	var sample []string
	var sides [2][]string
	for _, line := range DiffShapes(before, after, tokenizer) {
		text := strings.TrimSpace(line.Text)
		if text == "" {
			continue
		}
		switch line.Op {
		case OpDelete:
			sides[0] = append(sides[0], text)
			sample = append(sample, "-"+text)
		case OpInsert:
			sides[1] = append(sides[1], text)
			sample = append(sample, "+"+text)
		}
	}
	if len(sample) == 0 {
		return nil
	}
	own := map[string]bool{beforeName: true, afterName: true}
	kind := pair.reported().symbol.Kind
	return &Edit{
		Exact:  fingerprint(kind, sides, tokenizer, own, false),
		Loose:  fingerprint(kind, sides, tokenizer, own, true),
		Sample: strings.Join(sample, "\n"),
	}
}

// extentText is the source of an entry's declaration and the declared name.
func extentText(entry *entry) (string, string) {
	source := entry.file.source
	extent, name := entry.symbol.ExtentBytes, entry.symbol.NameBytes
	if source == nil || extent[1] <= extent[0] || extent[1] > len(source) {
		return "", ""
	}
	declared := ""
	if name[1] > name[0] && name[1] <= len(source) {
		declared = string(source[name[0]:name[1]])
	}
	return string(source[extent[0]:extent[1]]), declared
}

// fingerprint hashes the tokens of the deleted and inserted lines. The symbol's own name is $self so a
// renamed symbol's edit still matches; loose numbers every other local identifier by first appearance
// across both sides. A selector (the token after a dot), a keyword, and a predeclared name stay as
// written: they are what makes "logger.Info(ctx, msg)" a distinct edit.
func fingerprint(kind string, sides [2][]string, tokenizer Tokenizer, own map[string]bool, loose bool) string {
	numbered := map[string]string{}
	var canonical strings.Builder
	canonical.WriteString(kind)
	for side, lines := range sides {
		for _, line := range lines {
			canonical.WriteString([]string{"\n-", "\n+"}[side])
			tokens, _ := tokenizer.scan(line)
			for i, scanned := range tokens {
				text := scanned.text
				switch {
				case own[text]:
					text = "$self"
				case loose && local(text) && (i == 0 || tokens[i-1].text != "."):
					if numbered[text] == "" {
						numbered[text] = fmt.Sprintf("$%d", len(numbered))
					}
					text = numbered[text]
				}
				canonical.WriteString(text)
				canonical.WriteByte(' ')
			}
		}
	}
	sum := sha256.Sum256([]byte(canonical.String()))
	return hex.EncodeToString(sum[:8])
}

func local(text string) bool {
	return identifierPattern.MatchString(text) && !token.IsKeyword(text) && types.Universe.Lookup(text) == nil
}

// effectDelta is the effects a changed declaration gained and lost; nil unless both sides were read.
func effectDelta(pair *pairing) (added, removed []string) {
	if pair.before == nil || pair.after == nil || !pair.before.decoded() || !pair.after.decoded() {
		return nil, nil
	}
	old, current := pair.before.symbol.Effects, pair.after.symbol.Effects
	for effect := range current {
		if _, ok := old[effect]; !ok {
			added = append(added, string(effect))
		}
	}
	for effect := range old {
		if _, ok := current[effect]; !ok {
			removed = append(removed, string(effect))
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	return slices.Clip(added), slices.Clip(removed)
}
