-- Structural signature of the Arclet-owned schema on PostgreSQL 18.
-- No OIDs, row data, sequence positions, owners, ACLs or statistics.
WITH ns AS (
  SELECT oid FROM pg_namespace WHERE nspname = 'arclet_core'
), rel AS (
  SELECT c.* FROM pg_class c JOIN ns ON c.relnamespace = ns.oid
  WHERE c.relname <> 'schema_version' AND NOT EXISTS (
    SELECT FROM pg_index i JOIN pg_class t ON t.oid = i.indrelid
    WHERE i.indexrelid = c.oid AND t.relnamespace = ns.oid AND t.relname = 'schema_version'
  )
), shape AS (
  SELECT jsonb_build_array('schema') AS item FROM ns
  UNION ALL
  SELECT jsonb_build_array('relation', relname, relkind, relpersistence,
    relrowsecurity, relforcerowsecurity, relreplident, relispartition, reloptions)
  FROM rel
  UNION ALL
  SELECT jsonb_build_array('column', relname, attnum, attname, format_type(atttypid, atttypmod),
    attnotnull, attidentity, attgenerated, a.attcollation::regcollation::text,
    pg_get_expr(d.adbin, d.adrelid))
  FROM rel JOIN pg_attribute a ON a.attrelid = rel.oid
  LEFT JOIN pg_attrdef d ON d.adrelid = rel.oid AND d.adnum = a.attnum
  WHERE relkind NOT IN ('i', 'I') AND attnum > 0 AND NOT attisdropped
  UNION ALL
  SELECT jsonb_build_array('constraint', relname, conname, pg_get_constraintdef(c.oid),
    convalidated, conenforced)
  FROM rel JOIN pg_constraint c ON c.conrelid = rel.oid
  UNION ALL
  SELECT jsonb_build_array('index', pg_get_indexdef(i.indexrelid), indisvalid, indisready, indislive,
    indisreplident, indisclustered)
  FROM rel JOIN pg_index i ON i.indexrelid = rel.oid
  UNION ALL
  SELECT jsonb_build_array('sequence', relname, seqtypid::regtype::text, seqstart, seqincrement,
    seqmax, seqmin, seqcache, seqcycle, d.refobjid::regclass::text, d.refobjsubid)
  FROM rel JOIN pg_sequence s ON s.seqrelid = rel.oid
  LEFT JOIN pg_depend d ON d.classid = 'pg_class'::regclass AND d.objid = rel.oid
    AND d.refclassid = 'pg_class'::regclass AND d.deptype IN ('a','i')
  UNION ALL
  SELECT jsonb_build_array('trigger', pg_get_triggerdef(t.oid), tgenabled)
  FROM rel JOIN pg_trigger t ON t.tgrelid = rel.oid WHERE NOT tgisinternal
  UNION ALL
  SELECT jsonb_build_array('routine', p.oid::regprocedure::text,
    CASE WHEN prokind <> 'a' THEN pg_get_functiondef(p.oid) END)
  FROM ns JOIN pg_proc p ON p.pronamespace = ns.oid
  UNION ALL
  SELECT jsonb_build_array('rule', pg_get_ruledef(r.oid), ev_enabled)
  FROM rel JOIN pg_rewrite r ON r.ev_class = rel.oid
  UNION ALL
  SELECT jsonb_build_array('policy', relname, polname, polcmd, polpermissive, polroles::text,
    pg_get_expr(polqual, polrelid), pg_get_expr(polwithcheck, polrelid))
  FROM rel JOIN pg_policy p ON p.polrelid = rel.oid
  UNION ALL
  SELECT jsonb_build_array('inheritance', inhrelid::regclass::text, inhparent::regclass::text, inhseqno)
  FROM pg_inherits WHERE inhrelid IN (SELECT oid FROM rel) OR inhparent IN (SELECT oid FROM rel)
  UNION ALL
  -- Catch additional schema-scoped objects (types, operators, collations, etc.).
  SELECT jsonb_build_array('object', o.type, o.identity)
  FROM ns JOIN pg_depend d ON d.refclassid = 'pg_namespace'::regclass AND d.refobjid = ns.oid
  CROSS JOIN LATERAL pg_identify_object(d.classid, d.objid, d.objsubid) o
  WHERE d.classid <> 'pg_class'::regclass OR d.objid IN (SELECT oid FROM rel)
)
SELECT encode(sha256(convert_to(coalesce(string_agg(item::text, E'\n' ORDER BY item::text COLLATE "C"), ''), 'UTF8')), 'hex')
FROM shape;
