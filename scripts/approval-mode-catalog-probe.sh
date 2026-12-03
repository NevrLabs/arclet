#!/bin/bash
set -euo pipefail
{
    printf '%s\n' 'BEGIN;' 'SET LOCAL search_path=public;'
    for f in internal/engine/migrations/0*.sql; do
        printf '\\i %s\n' "$f"
        if [[ $f == *0018_session_workspace.sql ]]; then
            printf '%s\n' '\i internal/engine/migrations/catalog.sql'
        fi
    done
    printf '%s\n' '\i internal/engine/migrations/catalog.sql' 'ROLLBACK;'
} | "$ARCLET_TEST_PSQL" -XqAt -v ON_ERROR_STOP=1 "$ARCLET_TEST_DSN"
