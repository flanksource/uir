package symboldiff

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/flanksource/uir/indexer"
	"github.com/flanksource/uir/storage"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// selectedSide is one commit and the snapshot selected for it.
type selectedSide struct {
	commit   string
	snapshot storage.ModuleSnapshot
}

func (side selectedSide) info() Side {
	if side.snapshot.ID == uuid.Nil {
		return Side{Commit: side.commit}
	}
	return Side{Commit: side.commit, SnapshotID: side.snapshot.ID.String(), WorktreeState: string(side.snapshot.WorktreeState)}
}

// Diff compares two commits of one root: the newest clean snapshot of each (or the explicit
// overrides), their changed files, symbols classified by identity from symbol deltas, and with Stat
// the line counts of every symbol from hash-verified Git blobs. An external root's revisions are the
// producer's published revisions: each selects its newest import or historical snapshot, and line
// counts come from verified Git bindings or stored blobs.
func Diff(ctx context.Context, database *gorm.DB, options Options) (Result, error) {
	visibility, err := ParseVisibility(string(options.Visibility))
	if err != nil {
		return Result{}, err
	}
	changeTypes, err := ParseChangeTypes(options.ChangeTypes)
	if err != nil {
		return Result{}, err
	}
	scope, err := loadScope(ctx, database, options)
	if err != nil {
		return Result{}, err
	}
	if options.AutoIndex && scope.external {
		return Result{}, scope.errExternal("its revisions cannot be indexed from Git; republish a missing revision with uir import")
	}
	resolution, err := scope.resolveRevisions(ctx, options.Revisions)
	if err != nil {
		return Result{}, err
	}
	if resolution.Worktree {
		return Result{}, fmt.Errorf("revision %q is compared against the worktree of %s, which is diffed as a git patch, not from the index", options.Revisions[0], resolution.Checkout)
	}
	before, after, err := selectSides(ctx, database, scope, resolution, options)
	if err != nil {
		return Result{}, err
	}
	files, pairings, markers, err := compareSnapshots(ctx, database, [2]selectedSide{before, after}, visibility, options.Stat || options.EmitPatch || options.Edits)
	if err != nil {
		return Result{}, err
	}
	pairings, err = snapshotRenames(ctx, database, scope, files, pairings, [2]selectedSide{before, after})
	if err != nil {
		return Result{}, err
	}
	result := Result{RootKey: scope.root.RootKey, From: before.info(), To: after.info(), Visibility: visibility, ChangeTypes: changeTypes, Stat: options.Stat, Packages: []PackageDiff{}}
	if options.EmitPatch {
		result.Patch, err = snapshotPatch(ctx, scope, files, pairings, markers, [2]selectedSide{before, after}, rowFilter{visibility: visibility, changeTypes: changeTypes, edits: options.Edits})
		if err != nil {
			return Result{}, err
		}
	}
	var attribution *lineAttribution
	var manifests []FileDiff
	if scope.external && (options.Stat || options.Edits) {
		for i, side := range [2]selectedSide{before, after} {
			reader := [2]storage.GitSourceReader{options.GitReaderFrom, options.GitReaderTo}[i]
			if err := readExternalSide(ctx, database, side, files, i, scope, reader); err != nil {
				return Result{}, err
			}
		}
	}
	if options.Stat {
		if attribution, manifests, err = statLines(ctx, scope, files, pairings, [2]selectedSide{before, after}, &result); err != nil {
			return Result{}, err
		}
	}
	rows, err := buildRows(files, pairings, attribution, markers, rowFilter{visibility: visibility, changeTypes: changeTypes, edits: options.Edits}, scope.tokenizer())
	if err != nil {
		return Result{}, err
	}
	result.Packages = assemble(files, rows, attribution, markers, manifests, scope.root.RootKey, len(changeTypes) > 0)
	return result, nil
}

func selectSides(ctx context.Context, database *gorm.DB, scope rootScope, resolution Resolution, options Options) (selectedSide, selectedSide, error) {
	if options.AbsentFrom || options.AbsentTo {
		if !scope.external || options.AbsentFrom && options.AbsentTo || options.AbsentFrom && options.SnapshotFrom != "" || options.AbsentTo && options.SnapshotTo != "" {
			return selectedSide{}, selectedSide{}, errors.New("only one external side without a snapshot override can be absent")
		}
	}
	var sides [2]selectedSide
	for index, request := range []struct{ commit, override, flag string }{
		{resolution.From, options.SnapshotFrom, "--snapshot-from"}, {resolution.To, options.SnapshotTo, "--snapshot-to"},
	} {
		if [2]bool{options.AbsentFrom, options.AbsentTo}[index] {
			sides[index].commit = request.commit
			continue
		}
		var snapshot storage.ModuleSnapshot
		var err error
		if options.AutoIndex && request.override == "" {
			indexed, indexErr := autoIndex(ctx, database, scope, request.commit, options)
			if indexErr != nil {
				return selectedSide{}, selectedSide{}, indexErr
			}
			snapshot, err = scope.overrideSnapshot(ctx, database, request.commit, indexed.SnapshotID, request.flag)
		} else {
			snapshot, err = scope.selectSnapshot(ctx, database, request.commit, request.override, request.flag)
		}
		if err != nil {
			return selectedSide{}, selectedSide{}, err
		}
		sides[index] = selectedSide{commit: request.commit, snapshot: snapshot}
	}
	if !options.AbsentFrom && !options.AbsentTo && sides[0].snapshot.ConfigurationHash != sides[1].snapshot.ConfigurationHash {
		return selectedSide{}, selectedSide{}, fmt.Errorf("snapshots %s and %s were indexed under different configuration hashes (%s, %s), so their shape and body hashes are not comparable",
			sides[0].snapshot.ID, sides[1].snapshot.ID, sides[0].snapshot.ConfigurationHash, sides[1].snapshot.ConfigurationHash)
	}
	return sides[0], sides[1], nil
}

// autoIndex uses the commit's reusable snapshot when it has one. Otherwise it indexes the commit as a
// module-index run under options.TaskContext, joining the run of a concurrent diff of the same commit,
// and waits for it under ctx alone.
func autoIndex(ctx context.Context, database *gorm.DB, scope rootScope, commit string, options Options) (indexer.ModuleResult, error) {
	if options.TaskContext == nil {
		return indexer.ModuleResult{}, fmt.Errorf("auto-index needs a task context to index commit %s of %q", commit, scope.root.RootKey)
	}
	checkout, err := scope.checkoutFor(ctx, commit)
	if err != nil {
		return indexer.ModuleResult{}, err
	}
	engine, err := indexer.New(database)
	if err != nil {
		return indexer.ModuleResult{}, err
	}
	revision := indexer.RevisionOptions{
		RootKey: scope.root.RootKey, Checkout: checkout, Commit: commit, IncludeTests: options.IncludeTests, Reason: storage.ReasonHistorical,
	}
	reusable, found, err := engine.ReusableRevision(ctx, revision)
	if err != nil || found {
		return reusable, err
	}
	run, err := indexer.StartRevisionTask(options.TaskContext, engine, revision)
	if err != nil {
		return indexer.ModuleResult{}, err
	}
	return run.Wait(ctx)
}

// compareSnapshots finds the changed files from both snapshots' document headers, classifies their
// symbols from symbol deltas, and reads only the documents the output needs: all changed ones with
// line counts, otherwise keyed and excluded ones and those holding shapes of visible rows.
func compareSnapshots(ctx context.Context, database *gorm.DB, sides [2]selectedSide, visibility Visibility, stat bool) ([]changedFile, []*pairing, coverageMarkers, error) {
	var headers [2]map[string]storage.ActiveDocument
	for index, side := range sides {
		if side.snapshot.ID == uuid.Nil {
			continue
		}
		var err error
		if headers[index], err = storage.ActiveDocuments(ctx, database, side.snapshot.ID, storage.ActiveDocumentOptions{}); err != nil {
			return nil, nil, coverageMarkers{}, err
		}
	}
	files := changedFiles(headers[0], headers[1])
	plan, err := planSymbols(ctx, database, [2]uuid.UUID{sides[0].snapshot.ID, sides[1].snapshot.ID}, files, visibility, stat)
	if err != nil {
		return nil, nil, coverageMarkers{}, err
	}
	if err := readDocuments(ctx, database, files, plan.read); err != nil {
		return nil, nil, coverageMarkers{}, err
	}
	pairings, err := pairSymbols(ctx, database, files, plan, stat)
	if err != nil {
		return nil, nil, coverageMarkers{}, err
	}
	if unread := unreadMoveSides(moveCandidates(pairings)); len(unread) > 0 {
		if err := readDocuments(ctx, database, files, unread); err != nil {
			return nil, nil, coverageMarkers{}, err
		}
		if pairings, err = pairSymbols(ctx, database, files, plan, stat); err != nil {
			return nil, nil, coverageMarkers{}, err
		}
	}
	pairings, err = pairAcrossPackages(pairings)
	return files, pairings, coverageMarkers{before: headers[0], after: headers[1]}, err
}

// unreadMoveSides are the documents of move candidates that were not read: pairing them across
// packages compares their shapes and hashes.
func unreadMoveSides(candidates [][2]*pairing) map[*fileSide]bool {
	unread := map[*fileSide]bool{}
	for _, candidate := range candidates {
		for _, side := range []*entry{candidate[0].before, candidate[1].after} {
			if !side.decoded() {
				unread[side.file] = true
			}
		}
	}
	return unread
}

func readExternalSide(ctx context.Context, db *gorm.DB, side selectedSide, files []changedFile, index int, scope rootScope, reader storage.GitSourceReader) error {
	if side.snapshot.ID == uuid.Nil {
		return nil
	}
	request := storage.ExternalSources{Snapshot: side.snapshot, GitReader: reader}
	for _, location := range scope.locations {
		if location.ID == side.snapshot.LocationID {
			request.Location = location
			break
		}
	}
	if request.Location.ID == uuid.Nil {
		return fmt.Errorf("snapshot %s has no registered location", side.snapshot.ID)
	}
	var documents []*fileSide
	for _, file := range files {
		if doc := file.sides()[index]; doc != nil {
			request.Revisions = append(request.Revisions, doc.active.Source)
			documents = append(documents, doc)
		}
	}
	for i, read := range storage.ReadExternalSources(ctx, db, request) {
		if read.Err != nil {
			return read.Err
		}
		documents[i].source = read.Content
	}
	return nil
}

// statLines locates both commits' checkouts, attributes lines, and compares the manifests. A missing
// checkout fails every file's line counts, and the result says why. An external root's bytes are its
// stored blobs, and it has no manifests.
func statLines(ctx context.Context, scope rootScope, files []changedFile, pairings []*pairing, sides [2]selectedSide, result *Result) (*lineAttribution, []FileDiff, error) {
	sources := [2]blobSource{newBlobSource(ctx, scope, sides[0].commit), newBlobSource(ctx, scope, sides[1].commit)}
	result.From.Checkout, result.To.Checkout = sources[0].checkout, sources[1].checkout
	attribution := attributeLines(ctx, files, pairings, sources[0], sources[1])
	if err := errors.Join(sources[0].err, sources[1].err); err != nil {
		result.LinesError = err.Error()
		return &attribution, nil, nil
	}
	if scope.external {
		return &attribution, nil, nil
	}
	manifests, err := compareManifests(ctx, sources, [2]storage.ModuleSnapshot{sides[0].snapshot, sides[1].snapshot})
	return &attribution, manifests, err
}

// coverageMarkers reads the coverage of each side's active document at a path.
type coverageMarkers struct {
	before, after map[string]storage.ActiveDocument
}

func (markers coverageMarkers) of(paths ...string) []string {
	found := map[storage.Coverage]bool{}
	for _, path := range paths {
		for _, active := range []map[string]storage.ActiveDocument{markers.before, markers.after} {
			if document, ok := active[path]; ok {
				found[document.Document.Coverage] = true
			}
		}
	}
	var result []string
	for _, coverage := range []storage.Coverage{storage.CoveragePartial, storage.CoverageSyntax, storage.CoverageExcluded} {
		if found[coverage] {
			result = append(result, string(coverage))
		}
	}
	return result
}

func (markers coverageMarkers) ofPairing(pair *pairing) []string {
	var paths []string
	for _, side := range []*entry{pair.before, pair.after} {
		if side != nil {
			paths = append(paths, side.file.path)
		}
	}
	return markers.of(paths...)
}

// reportedRow is a row with the pairing it describes, the file it is reported under, and whether the
// visibility and change-type filters keep it.
type reportedRow struct {
	row     Row
	pair    *pairing
	path    string
	pkg     string
	visible bool
}

var classOrder = map[Class]int{ClassRemoved: 0, ClassAdded: 1, ClassSignature: 2, ClassStructure: 3, ClassBody: 4, ClassFormat: 5, ClassMoved: 6, ClassRenamed: 7, ClassImport: 8}

// buildRows turns changed pairings, and the changed imports of files, into rows. An unchanged pairing
// whose source bytes differ (comments or layout inside the extent) is a format row: compared byte for
// byte when both sides' bytes are at hand, as a patch has them, else from its line counts.
func buildRows(files []changedFile, pairings []*pairing, attribution *lineAttribution, markers coverageMarkers, filter rowFilter, tokenizer Tokenizer) ([]reportedRow, error) {
	rows, err := importRows(files, markers, filter)
	if err != nil {
		return nil, err
	}
	for _, pair := range pairings {
		class := pair.class
		var count *LineCount
		if attribution != nil {
			if lines, ok := attribution.pairs[pair]; ok {
				count = &lines
			}
		}
		if class == "" {
			if !sourceChanged(pair, count) {
				continue
			}
			class = ClassFormat
		}
		row, err := newRow(pair, class, markers.ofPairing(pair), tokenizer)
		if err != nil {
			return nil, err
		}
		if filter.edits {
			row = withEdit(row, pair, tokenizer)
		}
		row.Lines = count
		reported, visible := pair.reported(), pair.visibleAs(filter.visibility, class) && filter.changeTypes.shows(class)
		if visible && !pair.shapesRead() {
			return nil, fmt.Errorf("the %s row of %s in %q shows a shape whose document was not read", pair.class, row.DisplayName(), reported.file.path)
		}
		rows = append(rows, reportedRow{row: row, pair: pair, path: reported.file.path, pkg: reported.file.active.Source.PackagePath, visible: visible})
		if pair.before != nil && pair.before.file.path != reported.file.path {
			away := row
			away.Lines, away.MovedAway = nil, true
			rows = append(rows, reportedRow{row: away, pair: pair, path: pair.before.file.path, pkg: pair.before.file.active.Source.PackagePath, visible: visible})
		}
	}
	groupRetypedPairs(rows, tokenizer)
	sort.SliceStable(rows, func(i, j int) bool {
		left, right := rows[i], rows[j]
		if left.path != right.path {
			return left.path < right.path
		}
		if left.row.DisplayName() != right.row.DisplayName() {
			return left.row.DisplayName() < right.row.DisplayName()
		}
		return classOrder[left.row.Class] < classOrder[right.row.Class]
	})
	return rows, nil
}

// sourceChanged reports whether a pairing with equal hashes changed its source text: its extents'
// bytes when both sides carry them, else whether its line counts are nonzero.
func sourceChanged(pair *pairing, count *LineCount) bool {
	before, after := pair.before.file.source, pair.after.file.source
	if before != nil && after != nil {
		old, current := pair.before.symbol.ExtentBytes, pair.after.symbol.ExtentBytes
		return !bytes.Equal(before[old[0]:old[1]], after[current[0]:current[1]])
	}
	return count != nil && *count != (LineCount{})
}

// groupRetypedPairs groups a parameter-type change: exactly one removed and one added canonical
// symbol of the same package, kind, owner, and name. The added row carries the old shape and the
// shape diff, so the change reads as one signature edit.
func groupRetypedPairs(rows []reportedRow, tokenizer Tokenizer) {
	type groupKey struct{ pkg, kind, owner, name string }
	removed, added := map[groupKey][]int{}, map[groupKey][]int{}
	for index, row := range rows {
		key := groupKey{row.pkg, row.row.Kind, row.row.Owner, row.row.Name}
		switch {
		case row.row.Class == ClassRemoved && row.pair.before.symbol.ID != nil:
			removed[key] = append(removed[key], index)
		case row.row.Class == ClassAdded && row.pair.after.symbol.ID != nil:
			added[key] = append(added[key], index)
		}
	}
	for key, removedRows := range removed {
		if len(removedRows) != 1 || len(added[key]) != 1 {
			continue
		}
		old, current := &rows[removedRows[0]].row, &rows[added[key][0]].row
		old.Group, current.Group = old.DisplayName(), old.DisplayName()
		current.ShapeBefore = old.ShapeBefore
		current.ShapeDiff = DiffShapes(old.ShapeBefore, current.ShapeAfter, tokenizer)
	}
}
