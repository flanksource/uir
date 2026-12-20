package catalog

import (
	"strconv"

	"github.com/flanksource/uir"
)

type objectLocations map[string]uir.Location

func columnKey(table string, index int) string {
	return table + "\x00column\x00" + strconv.Itoa(index)
}

func (locations objectLocations) detach(key string, source *uir.SourceCode) {
	if source.Location != (uir.Location{}) {
		locations[key] = source.Location
		source.Location = uir.Location{}
	}
}

func (locations objectLocations) restore(key string, source *uir.SourceCode) {
	if location, found := locations[key]; found {
		source.Location = location
	}
}
