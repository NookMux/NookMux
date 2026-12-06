SELECT COUNT(*) AS "total" FROM "dbstore_handle_rows" WHERE "dbstore_handle_rows"."deleted_at" IS NULL GROUP BY "model","group","dbstore_handle_rows"."key","at" - (("at" + 0) % 86400)
