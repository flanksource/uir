table "symbols" {
  schema = schema.public

  column "id" {
    type = text
    null = false
  }
  column "identity_version" {
    type = integer
    null = false
  }
  column "canonical_key" {
    type = text
    null = false
  }
  column "module_key" {
    type = text
    null = false
  }
  column "package_path" {
    type = text
    null = false
  }
  column "kind" {
    type = text
    null = false
  }
  column "owner_id" {
    type = text
    null = true
  }
  column "name" {
    type = text
    null = false
  }
  column "search_name" {
    type = text
    null = false
  }
  column "visibility" {
    type = text
    null = false
  }
  column "parameter_types" {
    type = jsonb
    null = false
  }
  column "handle" {
    type = bigint
    null = false
  }

  primary_key { columns = [column.id] }
  foreign_key "symbols_owner_id_fkey" {
    columns     = [column.owner_id]
    ref_columns = [table.symbols.column.id]
    on_update   = NO_ACTION
    on_delete   = NO_ACTION
  }
  // A symbol's kind is a builtin or a custom kind registered in symbol_kinds (10_symbol_kinds.hcl).
  foreign_key "symbols_kind_fkey" {
    columns     = [column.kind]
    ref_columns = [table.symbol_kinds.column.name]
    on_update   = NO_ACTION
    on_delete   = NO_ACTION
  }
  unique "symbols_canonical_key_key" { columns = [column.canonical_key] }
  unique "symbols_handle_key" { columns = [column.handle] }
  index "symbols_lookup_idx" { columns = [column.module_key, column.package_path, column.kind, column.owner_id, column.name] }
  index "symbols_search_idx" { columns = [column.search_name, column.module_key, column.id] }
  // A walk lists the members of each type it reaches, which symbols_lookup_idx cannot serve by owner alone.
  index "symbols_owner_idx" { columns = [column.owner_id, column.id] }
  check "symbols_id_check" { expr = "length(id) = 64" }
  check "symbols_handle_check" { expr = "handle >= 0" }
  check "symbols_identity_version_check" { expr = "identity_version >= 1" }
  check "symbols_visibility_check" { expr = "visibility IN ('exported', 'internal')" }
  check "symbols_name_check" { expr = "length(name) > 0" }
  check "symbols_canonical_key_check" { expr = "length(canonical_key) > 0" }
  check "symbols_module_key_check" {
    expr = "((kind = 'builtin' AND length(module_key) = 0) OR (kind <> 'builtin' AND length(module_key) > 0))"
  }
}

table "documents" {
  schema = schema.public

  column "id" {
    type = uuid
    null = false
  }
  column "root_id" {
    type = uuid
    null = false
  }
  column "path_key" {
    type = text
    null = false
  }
  column "source_revision_id" {
    type = uuid
    null = false
  }
  column "package_path" {
    type = text
    null = false
  }
  column "input_hash" {
    type = text
    null = false
  }
  column "indexer_version" {
    type = text
    null = false
  }
  column "coverage" {
    type = text
    null = false
  }
  column "symbol_count" {
    type = integer
    null = false
  }
  column "occurrence_count" {
    type = integer
    null = false
  }
  column "content" {
    type = jsonb
    null = false
  }
  column "ordinal" {
    type = bigint
    null = false
  }
  // content_digest is storage.DocumentDigest: the document's key within its root and path. It is null
  // only on a document a database published before document membership whose digest an earlier
  // document of its path already holds; snapshots still bind it by ordinal, and no publication selects
  // it by digest. input_hash stays as provenance: the package input hash the document was rendered under.
  column "content_digest" {
    type = text
    null = true
  }

  primary_key { columns = [column.id] }
  foreign_key "documents_root_id_fkey" {
    columns     = [column.root_id]
    ref_columns = [table.modules.column.id]
    on_update   = NO_ACTION
    on_delete   = CASCADE
  }
  foreign_key "documents_source_revision_fkey" {
    columns     = [column.root_id, column.path_key, column.source_revision_id]
    ref_columns = [table.source_revisions.column.root_id, table.source_revisions.column.path_key, table.source_revisions.column.id]
    on_update   = NO_ACTION
    on_delete   = NO_ACTION
  }
  unique "documents_root_id_id_key" { columns = [column.root_id, column.id] }
  unique "documents_root_id_path_key_content_digest_key" { columns = [column.root_id, column.path_key, column.content_digest] }
  unique "documents_root_id_path_key_ordinal_key" { columns = [column.root_id, column.path_key, column.ordinal] }
  unique "documents_ordinal_key" { columns = [column.ordinal] }
  index "documents_source_idx" { columns = [column.source_revision_id] }
  check "documents_ordinal_check" { expr = "ordinal >= 1" }
  check "documents_input_hash_check" { expr = "length(input_hash) = 64" }
  check "documents_path_key_check" { expr = "length(path_key) > 0" }
  check "documents_indexer_version_check" { expr = "length(indexer_version) > 0" }
  check "documents_coverage_check" { expr = "coverage IN ('indexed', 'partial', 'syntax', 'excluded')" }
  check "documents_symbol_count_check" { expr = "symbol_count >= 0" }
  check "documents_occurrence_count_check" { expr = "occurrence_count >= 0" }
  check "documents_excluded_check" { expr = "(coverage <> 'excluded' OR (symbol_count = 0 AND occurrence_count = 0))" }
}

// symbol_postings keys every row by compact surrogates: the document's ordinal, the root's ordinal as
// the discriminator a reference lookup filters on, the symbol's H64b handle, and the role as 0
// (definition), 1 (reference), or 2 (implements).
table "symbol_postings" {
  schema = schema.public

  column "document_ordinal" {
    type = bigint
    null = false
  }
  column "root_ordinal" {
    type = integer
    null = false
  }
  column "symbol_handle" {
    type = bigint
    null = false
  }
  column "role" {
    type = integer
    null = false
  }
  column "occurrence_count" {
    type = integer
    null = false
  }

  primary_key { columns = [column.document_ordinal, column.symbol_handle, column.role] }
  foreign_key "symbol_postings_document_fkey" {
    columns     = [column.document_ordinal]
    ref_columns = [table.documents.column.ordinal]
    on_update   = NO_ACTION
    on_delete   = CASCADE
  }
  foreign_key "symbol_postings_root_fkey" {
    columns     = [column.root_ordinal]
    ref_columns = [table.modules.column.ordinal]
    on_update   = NO_ACTION
    on_delete   = CASCADE
  }
  foreign_key "symbol_postings_symbol_fkey" {
    columns     = [column.symbol_handle]
    ref_columns = [table.symbols.column.handle]
    on_update   = NO_ACTION
    on_delete   = NO_ACTION
  }
  index "symbol_postings_symbol_idx" { columns = [column.symbol_handle, column.role, column.root_ordinal, column.document_ordinal] }
  check "symbol_postings_role_check" { expr = "role IN (0, 1, 2, 3, 4, 5)" }
  check "symbol_postings_occurrence_count_check" { expr = "occurrence_count >= 1" }
}

table "package_coverage" {
  schema = schema.public

  column "snapshot_id" {
    type = uuid
    null = false
  }
  column "root_id" {
    type = uuid
    null = false
  }
  column "package_path" {
    type = text
    null = false
  }
  column "input_hash" {
    type = text
    null = false
  }
  column "export_shape_hash" {
    type = text
    null = true
  }
  column "coverage" {
    type = text
    null = false
  }
  column "file_count" {
    type = integer
    null = false
  }
  column "diagnostics" {
    type = jsonb
    null = false
  }

  primary_key { columns = [column.snapshot_id, column.package_path] }
  foreign_key "package_coverage_snapshot_fkey" {
    columns     = [column.root_id, column.snapshot_id]
    ref_columns = [table.snapshots.column.root_id, table.snapshots.column.id]
    on_update   = NO_ACTION
    on_delete   = CASCADE
  }
  index "package_coverage_input_idx" { columns = [column.root_id, column.package_path, column.input_hash] }
  // Without it SQLite finds the coverage a deleted snapshot cascades to by root_id alone, reading the
  // coverage of every snapshot of the root.
  index "package_coverage_snapshot_idx" { columns = [column.root_id, column.snapshot_id] }
  check "package_coverage_input_hash_check" { expr = "length(input_hash) = 64" }
  check "package_coverage_export_shape_hash_check" { expr = "(export_shape_hash IS NULL OR length(export_shape_hash) = 64)" }
  check "package_coverage_coverage_check" { expr = "coverage IN ('indexed', 'partial', 'syntax', 'excluded')" }
  check "package_coverage_indexed_check" { expr = "(coverage <> 'indexed' OR export_shape_hash IS NOT NULL)" }
  check "package_coverage_package_path_check" { expr = "length(package_path) > 0" }
  check "package_coverage_file_count_check" { expr = "file_count >= 0" }
}
