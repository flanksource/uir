table "artifact_blobs" {
  schema = schema.public
  column "kind" {
    type = text
    null = false
  }
  column "content_hash" {
    type = text
    null = false
  }
  column "content" {
    type = bytea
    null = false
  }
  column "touched_at" {
    type = bigint
    null = false
  }
  column "expires_at" {
    type = bigint
    null = false
  }
  primary_key { columns = [column.kind, column.content_hash] }
  index "artifact_blobs_expiry" { columns = [column.expires_at] }
  check "artifact_blobs_hash" { expr = "length(content_hash) = 64" }
}
