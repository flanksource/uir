package catalog

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/flanksource/uir"
)

type tableMembers struct {
	Indexes     []string `json:"indexes,omitempty"`
	ForeignKeys []string `json:"foreignKeys,omitempty"`
	Checks      []string `json:"checks,omitempty"`
	Triggers    []string `json:"triggers,omitempty"`
}

func (members tableMembers) count() int {
	return len(members.Indexes) + len(members.ForeignKeys) + len(members.Checks) + len(members.Triggers)
}

type objectRecords map[string]json.RawMessage

func (records objectRecords) add(key string, value any, order *[]string) error {
	if _, found := records[key]; found {
		return fmt.Errorf("duplicate SQL object %q", key)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode SQL object %q: %w", key, err)
	}
	records[key] = raw
	*order = append(*order, key)
	return nil
}

func (records objectRecords) addTable(table uir.RecordTable, header *manifest) error {
	key := "table\x00" + table.Package + "\x00" + table.Type
	if table.RecordType == uir.RecordTypeView {
		key = "view\x00" + table.Package + "\x00" + table.Type
	}
	var members tableMembers
	for _, index := range table.Indexes {
		if err := records.add("index\x00"+key+"\x00"+index.Field, index, &members.Indexes); err != nil {
			return err
		}
	}
	for _, foreignKey := range table.ForeignKeys {
		if err := records.add("foreign-key\x00"+key+"\x00"+foreignKey.Field, foreignKey, &members.ForeignKeys); err != nil {
			return err
		}
	}
	for _, check := range table.Checks {
		if err := records.add("check\x00"+key+"\x00"+check.Name, check, &members.Checks); err != nil {
			return err
		}
	}
	for _, trigger := range table.Triggers {
		triggerKey := "trigger\x00" + key + "\x00" + trigger.Method
		header.Locations.detach(triggerKey, &trigger.SourceCode)
		if err := records.add(triggerKey, trigger, &members.Triggers); err != nil {
			return err
		}
	}
	if members.count() != 0 {
		header.Members[key] = members
	}
	if table.RowCount != nil {
		header.RowCounts[key] = *table.RowCount
	}
	table.RowCount, table.Indexes, table.ForeignKeys, table.Checks, table.Triggers = nil, nil, nil, nil, nil
	header.Locations.detach(key, &table.SourceCode)
	table.Columns = slices.Clone(table.Columns)
	for i := range table.Columns {
		header.Locations.detach(columnKey(key, i), &table.Columns[i].SourceCode)
	}
	return records.add(key, table, &header.Tables)
}

func (members tableMembers) restore(table *uir.RecordTable, records objectRecords) error {
	if err := restoreMembers(&table.Indexes, records, members.Indexes); err != nil {
		return err
	}
	if err := restoreMembers(&table.ForeignKeys, records, members.ForeignKeys); err != nil {
		return err
	}
	if err := restoreMembers(&table.Checks, records, members.Checks); err != nil {
		return err
	}
	return restoreMembers(&table.Triggers, records, members.Triggers)
}

func restoreMembers[T any](values *[]T, records objectRecords, keys []string) error {
	for _, key := range keys {
		var item T
		if err := json.Unmarshal(records[key], &item); err != nil {
			return fmt.Errorf("decode SQL object %q: %w", key, err)
		}
		*values = append(*values, item)
	}
	return nil
}
