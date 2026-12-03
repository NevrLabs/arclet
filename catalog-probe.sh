#!/bin/bash
set -euo pipefail
cd internal/engine/migrations
{
  printf 'BEGIN; SET LOCAL search_path = pg_catalog;\n'
  cat 00{01..16}_*.sql
  printf 'SET LOCAL search_path = pg_catalog;\n'
  cat catalog.sql 0017_session_children.sql catalog.sql
  printf 'ROLLBACK;\n'
} | "$ARCLET_TEST_PSQL" -XqAt -v ON_ERROR_STOP=1 "$ARCLET_TEST_DSN"
