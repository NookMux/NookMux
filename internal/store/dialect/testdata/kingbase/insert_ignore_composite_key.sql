INSERT INTO "dialect_contract_composite_rows" ("group", "model", "text") VALUES ($1, $2, $3), ($4, $5, $6) ON CONFLICT ("group", "model") DO NOTHING
