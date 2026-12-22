-- Deduplicate quality flags and prevent identical flags from accumulating on re-upload.
DELETE FROM data_quality_flags a
USING data_quality_flags b
WHERE a.id > b.id
  AND a.factory_id IS NOT DISTINCT FROM b.factory_id
  AND a.machine_id IS NOT DISTINCT FROM b.machine_id
  AND a.ts IS NOT DISTINCT FROM b.ts
  AND a.kind = b.kind
  AND a.detail = b.detail;

CREATE UNIQUE INDEX IF NOT EXISTS uq_data_quality_flags_identity
    ON data_quality_flags (factory_id, machine_id, ts, kind, detail) NULLS NOT DISTINCT;
