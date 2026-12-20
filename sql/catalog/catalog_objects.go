package catalog

import (
	"fmt"

	"github.com/flanksource/uir"
)

func (records objectRecords) addCatalogObjects(header *manifest) error {
	if header.Document.SQLCatalog == nil {
		return nil
	}
	catalog := *header.Document.SQLCatalog
	for _, sequence := range catalog.Sequences {
		if err := records.add("sequence\x00"+sequence.Schema+"\x00"+sequence.Name, sequence, &header.Sequences); err != nil {
			return err
		}
	}
	for _, typ := range catalog.TableTypes {
		if err := records.add("table-type\x00"+typ.Schema+"\x00"+typ.Name, typ, &header.TableTypes); err != nil {
			return err
		}
	}
	catalog.Sequences, catalog.TableTypes = nil, nil
	header.Document.SQLCatalog = &catalog
	return nil
}

func (records objectRecords) restoreCatalogObjects(doc *uir.UIR, header manifest) error {
	if doc.SQLCatalog == nil {
		if len(header.Sequences)+len(header.TableTypes) != 0 {
			return fmt.Errorf("SQL catalog objects require catalog metadata")
		}
		return nil
	}
	if err := restoreMembers(&doc.SQLCatalog.Sequences, records, header.Sequences); err != nil {
		return err
	}
	return restoreMembers(&doc.SQLCatalog.TableTypes, records, header.TableTypes)
}
