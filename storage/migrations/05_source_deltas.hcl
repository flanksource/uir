table "source_revisions" {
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
  column "content_hash" {
    type = text
    null = false
  }
  column "package_path" {
    type = text
    null = false
  }
  column "git_path" {
    type    = text
    null    = false
    default = ""
  }
  column "size_bytes" {
    type = bigint
    null = false
  }

  primary_key { columns = [column.id] }
  foreign_key "source_revisions_root_id_fkey" {
    columns     = [column.root_id]
    ref_columns = [table.modules.column.id]
    on_update   = NO_ACTION
    on_delete   = CASCADE
  }
  unique "source_revisions_root_id_path_key_id_key" { columns = [column.root_id, column.path_key, column.id] }
  unique "source_revisions_root_id_path_key_content_hash_package_path_key" {
    columns = [column.root_id, column.path_key, column.content_hash, column.package_path, column.git_path]
  }
  // A prune looks up whether any root still uses a source blob.
  index "source_revisions_content_hash_idx" { columns = [column.content_hash] }
  check "source_revisions_path_key_check" { expr = "length(path_key) > 0" }
  check "source_revisions_content_hash_check" { expr = "length(content_hash) = 64" }
  check "source_revisions_size_bytes_check" { expr = "size_bytes >= 0" }
}

table "source_deltas" {
  schema = schema.public

  column "snapshot_id" {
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
  column "revision_id" {
    type = uuid
    null = true
  }
  column "operation" {
    type = text
    null = false
  }

  primary_key { columns = [column.snapshot_id, column.path_key] }
  foreign_key "source_deltas_snapshot_fkey" {
    columns     = [column.root_id, column.snapshot_id]
    ref_columns = [table.snapshots.column.root_id, table.snapshots.column.id]
    on_update   = NO_ACTION
    on_delete   = CASCADE
  }
  foreign_key "source_deltas_revision_fkey" {
    columns     = [column.root_id, column.path_key, column.revision_id]
    ref_columns = [table.source_revisions.column.root_id, table.source_revisions.column.path_key, table.source_revisions.column.id]
    on_update   = NO_ACTION
    on_delete   = NO_ACTION
  }
  index "source_deltas_revision_id_idx" { columns = [column.revision_id] }
  check "source_deltas_operation_check" {
    expr = "((operation = 'set' AND revision_id IS NOT NULL) OR (operation = 'delete' AND revision_id IS NULL))"
  }
}
