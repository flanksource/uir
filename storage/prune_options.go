package storage

import "github.com/google/uuid"

type HistoryPruneOptions struct {
	Keep               int
	PreserveHistorical bool
	// Candidates limits removal to the given snapshots when non-nil. With
	// an explicit candidate set, Keep may be zero.
	Candidates map[uuid.UUID]bool
}
