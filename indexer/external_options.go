package indexer

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/flanksource/uir/internal/canonicalhash"
	"github.com/flanksource/uir/storage"
	"github.com/google/uuid"
)

// PublishOptions identifies a producer and selects whether publication advances its location head.
// The zero value publishes a head. GitCommit identifies committed input. A document
// with GitPath binds original bytes; other external sources are stored in blobs.
type PublishOptions struct {
	// ManifestGit resolves GitPath against the caller's pinned side instead of a fixed repository.
	ManifestGit bool   `json:"manifest_git,omitempty"`
	NonGit      bool   `json:"non_git,omitempty"`
	Historical  bool   `json:"historical,omitempty"`
	GitCommit   string `json:"git_commit,omitempty"`
	Producer    string `json:"producer,omitempty"`
	// BaseSnapshotID pins a historical base or requires the current head to match.
	BaseSnapshotID string `json:"base_snapshot_id,omitempty"`
}

var gitObjectID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

func (options PublishOptions) validate() error {
	if options.GitCommit != "" && !gitObjectID.MatchString(options.GitCommit) {
		return errors.New("options.git_commit must be a resolved Git object ID")
	}
	if options.NonGit && (options.GitCommit != "" || options.ManifestGit) {
		return errors.New("options.non_git conflicts with a Git binding")
	}
	if options.Historical && ((!options.NonGit && options.GitCommit == "") || strings.TrimSpace(options.Producer) == "") {
		return errors.New("historical publication requires options.git_commit and options.producer")
	}
	if options.BaseSnapshotID != "" {
		if _, err := uuid.Parse(options.BaseSnapshotID); err != nil {
			return fmt.Errorf("options.base_snapshot_id: %w", err)
		}
	}
	return nil
}

func (options PublishOptions) reason() storage.SnapshotReason {
	if options.Historical {
		return storage.ReasonHistorical
	}
	return storage.ReasonImport
}

func (options PublishOptions) configurationHash() string {
	digest := canonicalhash.New(externalConfigurationVersion)
	digest.Text(ExternalIndexerVersion)
	digest.Text(options.Producer)
	return digest.Sum()
}
