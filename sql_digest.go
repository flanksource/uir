package uir

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
)

// SQLStructuralDigest excludes changing row-count estimates from schema identity.
func (document UIR) SQLStructuralDigest() (string, error) {
	document.Tables = slices.Clone(document.Tables)
	for i := range document.Tables {
		document.Tables[i].RowCount = nil
	}
	h := sha256.New()
	if err := json.NewEncoder(h).Encode(document); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}
